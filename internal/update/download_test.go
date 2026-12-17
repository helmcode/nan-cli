package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

type assetTransport func(*http.Request) (*http.Response, error)

func (f assetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockAsset(t *testing.T, f assetTransport) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = old })
}

func assetDigest(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func TestDownloadOfficialAsset(t *testing.T) {
	t.Setenv("NAN_TOKEN", "unused")
	t.Setenv("NAN_API_URL", "https://example.invalid")
	exe, ext := "nan", ".tar.gz"
	if runtime.GOOS == "windows" {
		exe, ext = "nan.exe", ".zip"
	}
	name := "nan-cli_v0.2.8_" + runtime.GOOS + "_" + runtime.GOARCH + ext
	if archiveName("0.2.8") != name {
		t.Fatal("asset name differs from release.yml")
	}
	data := makeAsset(t, runtime.GOOS == "windows", assetEntry{exe, "binary", 0}, noticeEntry)
	for _, host := range []string{"release-assets.githubusercontent.com", "objects.githubusercontent.com"} {
		t.Run(host, func(t *testing.T) {
			first := "https://github.com/helmcode/nan-cli/releases/download/v0.2.8/" + name
			second := "https://" + host + "/artifact?sig=private"
			var calls int
			mockAsset(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodGet || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
					t.Fatal("expected an anonymous GET")
				}
				if _, ok := req.Context().Deadline(); !ok {
					t.Fatal("missing deadline")
				}
				switch req.URL.String() {
				case first:
					return &http.Response{StatusCode: 302, Header: http.Header{"Location": {second}}, Body: http.NoBody}, nil
				case second:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
				default:
					t.Fatalf("unexpected URL %s", req.URL)
					return nil, nil
				}
			})
			got, err := download(t.Context(), "0.2.8", assetDigest(data))
			if err != nil || string(got) != "binary" || calls != 2 {
				t.Fatalf("download = %q, %v (%d requests)", got, err, calls)
			}
		})
	}
}

func TestDownloadRejectsInvalidMetadataBeforeRequest(t *testing.T) {
	mockAsset(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("sent a request for invalid metadata")
		return nil, nil
	})
	digest := assetDigest(nil)
	for _, version := range []string{"", "v1.2.3", "1.02.3", "1.2", "1.2.3 ", "1.2.3-rc", "1.2.3+build", "1.2.3/../other", "1.2.3?token"} {
		t.Run(version, func(t *testing.T) {
			if _, err := download(t.Context(), version, digest); err == nil {
				t.Error("accepted invalid version")
			}
		})
	}
	for _, bad := range []string{"", digest[7:], digest[:70], digest + "a", "sha256:" + strings.ToUpper(digest[7:]), digest[:70] + "g"} {
		t.Run(bad, func(t *testing.T) {
			if _, err := download(t.Context(), "0.2.8", bad); err == nil {
				t.Error("accepted invalid digest")
			}
		})
	}
}

func TestDownloadRejectsRedirects(t *testing.T) {
	for _, target := range []string{
		"http://release-assets.githubusercontent.com", "https://objects.githubusercontent.com:443",
		"https://user@release-assets.githubusercontent.com", "https://release-assets.githubusercontent.com.example.org",
		"https://example.org", "https://raw.githubusercontent.com", "https://127.0.0.1",
	} {
		t.Run(target, func(t *testing.T) {
			mockAsset(t, func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "github.com" {
					t.Fatal("followed unsafe redirect")
				}
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": {target + "?sig=private"}}, Body: http.NoBody}, nil
			})
			if _, err := download(t.Context(), "0.2.8", assetDigest(nil)); err == nil || strings.Contains(err.Error(), "private") {
				t.Errorf("unsafe redirect or leaked signed URL: %v", err)
			}
		})
	}
}

func TestDownloadFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		length int64
		want   string
	}{
		{"missing", 404, -1, "404"},
		{"partial", 206, -1, "206"},
		{"oversized", 200, 1 << 30, "large"},
		{"checksum before unpack", 200, -1, "SHA-256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockAsset(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, ContentLength: tc.length, Body: io.NopCloser(strings.NewReader("private"))}, nil
			})
			got, err := download(t.Context(), "0.2.8", assetDigest(nil))
			if got != nil || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
				t.Errorf("unexpected result: %q, %v", got, err)
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		mockAsset(t, func(req *http.Request) (*http.Response, error) {
			return nil, req.Context().Err()
		})
		if _, err := download(ctx, "0.2.8", assetDigest(nil)); !errors.Is(err, context.Canceled) {
			t.Errorf("expected cancellation, got %v", err)
		}
	})
}

type assetEntry struct {
	name, content string
	mode          fs.FileMode
}

var noticeEntry = assetEntry{"THIRD-PARTY-NOTICES.txt", "notice", 0}

func makeAsset(t *testing.T, windows bool, entries ...assetEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if windows {
		zw := zip.NewWriter(&buf)
		for _, e := range entries {
			h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
			h.SetMode(e.mode | 0o755)
			w, err := zw.CreateHeader(h)
			check(err)
			_, err = io.WriteString(w, e.content)
			check(err)
		}
		check(zw.Close())
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, e := range entries {
			h := &tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.content)), Typeflag: tar.TypeReg}
			if e.mode == fs.ModeSymlink {
				h.Typeflag, h.Linkname = tar.TypeSymlink, "target"
			}
			check(tw.WriteHeader(h))
			_, err := io.WriteString(tw, e.content)
			check(err)
		}
		check(tw.Close())
		check(gz.Close())
	}
	return buf.Bytes()
}

func TestExtractAsset(t *testing.T) {
	for _, format := range []struct {
		exe     string
		windows bool
	}{{"nan", false}, {"nan.exe", true}} {
		t.Run(format.exe, func(t *testing.T) {
			bin := assetEntry{format.exe, "binary", 0}
			data := makeAsset(t, format.windows, noticeEntry, bin)
			got, err := extractAsset(data, format.windows)
			if err != nil || string(got) != "binary" {
				t.Fatalf("extract = %q, %v", got, err)
			}
			for name, entries := range map[string][]assetEntry{
				"missing notices":      {bin},
				"missing executable":   {noticeEntry},
				"duplicate executable": {bin, bin, noticeEntry},
				"duplicate notices":    {bin, noticeEntry, noticeEntry},
				"empty executable":     {{bin.name, "", 0}, noticeEntry},
				"empty notices":        {bin, {noticeEntry.name, "", 0}},
				"linked executable":    {{bin.name, "", fs.ModeSymlink}, noticeEntry},
				"linked notices":       {bin, {noticeEntry.name, "", fs.ModeSymlink}},
				"parent path":          {{"../" + bin.name, "binary", 0}, noticeEntry},
				"extra file":           {bin, noticeEntry, {"other", "data", 0}},
				"oversized notices":    {bin, {noticeEntry.name, strings.Repeat("x", 1<<20+1), 0}},
			} {
				t.Run(name, func(t *testing.T) {
					if got, err := extractAsset(makeAsset(t, format.windows, entries...), format.windows); err == nil || got != nil {
						t.Error("accepted malformed archive")
					}
				})
			}
			if got, err := extractAsset(data[:len(data)-1], format.windows); err == nil || got != nil {
				t.Error("accepted truncated archive")
			}
			if got, err := extractAsset(data, !format.windows); err == nil || got != nil {
				t.Error("accepted wrong archive format")
			}
		})
	}
}

func TestDownloadDoesNotForwardOrLogSignedURLs(t *testing.T) {
	const target = "https://release-assets.githubusercontent.com/asset?sig=private"
	for _, failure := range []string{"redirect chain", "network", "read"} {
		t.Run(failure, func(t *testing.T) {
			requests := 0
			mockAsset(t, func(*http.Request) (*http.Response, error) {
				requests++
				if requests > 2 {
					t.Fatal("followed a second redirect")
				}
				if requests == 2 {
					switch failure {
					case "network":
						return nil, errors.New("connection failed")
					case "read":
						return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(errors.New(target)))}, nil
					}
				}
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": {target}}, Body: http.NoBody}, nil
			})
			got, err := download(t.Context(), "0.2.8", assetDigest(nil))
			if got != nil || err == nil || requests != 2 || strings.Contains(err.Error(), "private") {
				t.Errorf("expected safe failure after two requests, got %d requests and error %v", requests, err)
			}
		})
	}
}

func TestBoundedRead(t *testing.T) {
	if got, err := readBounded(strings.NewReader("abc"), 3); string(got) != "abc" || err != nil {
		t.Fatalf("rejected exact limit: %q, %v", got, err)
	}
	r := strings.NewReader("abcdef")
	if got, err := readBounded(r, 3); got != nil || !errors.Is(err, errTooLarge) || r.Len() != 2 {
		t.Fatalf("failed to stop reading at the first excess byte: %q, %v", got, err)
	}
}

func TestExtractAssetChecksIntegrity(t *testing.T) {
	data := makeAsset(t, false, assetEntry{"nan", "binary", 0}, noticeEntry)
	if _, err := extractAsset(bytes.Repeat(data, 2), false); err == nil {
		t.Error("accepted a second gzip member")
	}
	data[len(data)-8] ^= 1
	if _, err := extractAsset(data, false); err == nil {
		t.Error("accepted invalid gzip checksum")
	}

	data = makeAsset(t, true, assetEntry{"nan.exe", "binary", 0}, noticeEntry)
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	offset, err := z.File[1].DataOffset()
	if err != nil {
		t.Fatal(err)
	}
	data[offset+1] ^= 0xff
	if _, err := extractAsset(data, true); err == nil {
		t.Error("accepted corrupt notices")
	}
}
