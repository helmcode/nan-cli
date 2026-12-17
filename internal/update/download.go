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
	"net/http"
	"regexp"
	"runtime"
	"time"

	"github.com/helmcode/nan-cli/internal/build"
)

const (
	maxArchive = 32 << 20
	maxBinary  = 64 << 20
	maxNotices = 1 << 20
)

var (
	releaseDigest   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	errInvalidAsset = errors.New("invalid nan release archive")
	errTooLarge     = errors.New("release archive or file too large")
)

// parse also accepts prereleases, build metadata and a leading v. Only a
// canonical stable version can be used as part of a download URL.
func validReleaseVersion(version string) bool {
	v, _, ok := parse(version)
	return ok && version == fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

func archiveName(version string) string {
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	return "nan-cli_v" + version + "_" + runtime.GOOS + "_" + runtime.GOARCH + ext
}

func assetRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) == 1 && u.Scheme == "https" && u.User == nil &&
		(u.Host == "release-assets.githubusercontent.com" || u.Host == "objects.githubusercontent.com") {
		return nil
	}
	return http.ErrUseLastResponse
}

func download(ctx context.Context, version, digest string) ([]byte, error) {
	if !validReleaseVersion(version) || !releaseDigest.MatchString(digest) {
		return nil, errors.New("missing or invalid release version or SHA-256 digest")
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	url := build.Repo + "/releases/download/v" + version + "/" + archiveName(version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := http.Client{CheckRedirect: assetRedirect}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Network errors can include the signed asset URL.
		return nil, errors.New("could not download the release from GitHub")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxArchive {
		return nil, errTooLarge
	}
	data, err := readBounded(resp.Body, maxArchive)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, errTooLarge) {
			return nil, errTooLarge
		}
		return nil, errors.New("could not read the release download")
	}
	if fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != digest {
		return nil, errors.New("release archive failed SHA-256 verification")
	}
	return extractAsset(data, runtime.GOOS == "windows")
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

// Only the two regular files published by release.yml are valid. Neither
// name is used as a path on the member's machine.
func extractAsset(data []byte, windows bool) ([]byte, error) {
	exe := build.Name
	if windows {
		exe += ".exe"
	}
	var binary []byte
	var notices bool
	add := func(name string, r io.Reader) error {
		switch {
		case name == exe && binary == nil:
			b, err := readBounded(r, maxBinary)
			if err != nil {
				return err
			}
			binary = b
		case name == "THIRD-PARTY-NOTICES.txt" && !notices:
			b, err := readBounded(r, maxNotices)
			if err != nil {
				return err
			}
			notices = len(b) > 0
		default:
			return errInvalidAsset
		}
		return nil
	}
	reader := bytes.NewReader(data)
	var err error
	if windows {
		err = readZip(reader, add)
	} else {
		err = readTarGz(reader, add)
	}
	if err != nil || len(binary) == 0 || !notices {
		return nil, errInvalidAsset
	}
	return binary, nil
}

func readZip(r *bytes.Reader, add func(string, io.Reader) error) error {
	z, err := zip.NewReader(r, r.Size())
	if err != nil || len(z.File) != 2 {
		return errInvalidAsset
	}
	for _, f := range z.File {
		if !f.Mode().IsRegular() {
			return errInvalidAsset
		}
		body, err := f.Open()
		if err != nil {
			return err
		}
		err = add(f.Name, body)
		_ = body.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func readTarGz(r *bytes.Reader, add func(string, io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	gz.Multistream(false)
	// Bound the tar reader itself too, including any extended headers.
	tr := tar.NewReader(io.LimitReader(gz, maxBinary+maxNotices+(1<<20)))
	for range 2 {
		h, err := tr.Next()
		if err != nil || h.Typeflag != tar.TypeReg {
			return errInvalidAsset
		}
		if err := add(h.Name, tr); err != nil {
			return err
		}
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		return errInvalidAsset
	}
	// Read through the gzip checksum. GNU tar pads to a 10 KiB record.
	padding, err := readBounded(gz, 10<<10)
	if err != nil || len(bytes.Trim(padding, "\x00")) != 0 || r.Len() != 0 {
		return errInvalidAsset
	}
	return nil
}
