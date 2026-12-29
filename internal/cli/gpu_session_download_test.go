package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

func snapRecord(kind, mode byte, name, content string) string {
	h := []byte{kind, mode}
	h = binary.BigEndian.AppendUint16(h, uint16(len(name)))
	h = binary.BigEndian.AppendUint32(h, uint32(len(content)))
	return string(h) + name + content
}

func snapFixture(entries ...string) []byte {
	h := binary.BigEndian.AppendUint16([]byte("NANSNAP1\x07"), uint16(len(entries)))
	h = append(h, strings.Join(entries, "")...)
	trailer := sha256.Sum256(h)
	return append(h, trailer[:]...)
}

func snapHandler(t *testing.T, data []byte, digest string, size int64) http.HandlerFunc {
	t.Helper()
	const prefix = machineAPI + "/sessions/" + gpuID + "/snapshot"
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("expected GET")
		}
		switch r.URL.Path {
		case prefix:
			_, _ = fmt.Fprintf(w, `{"format":"NANSNAP1","bytes":%d,"sha256":%q,"part_bytes":%d,"expires_at":"2031-02-01T10:00:00Z"}`, size, digest, api.GPUChunkSize)
		case prefix + "/" + digest + "/parts/0":
			if size > 128<<20 || !gpuIsolatedSHA.MatchString(digest) {
				t.Error("fetched invalid manifest")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(data)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}
}

func TestGPUSessionDownload(t *testing.T) {
	data := snapFixture(snapRecord('d', 5, "data", ""), snapRecord('f', 7, "data/é 😀", "private-content"), snapRecord('d', 7, "empty", ""))
	digest := isolatedBundleDigest(data)
	for _, extract := range []bool{false, true} {
		dir := t.TempDir()
		out, dest := filepath.Join(dir, "project.snap"), filepath.Join(dir, "project")
		args := []string{"machines", "sessions", "download", gpuID, "--out", out}
		if extract {
			args = append(args, "--extract", dest, "--json")
		}
		output, err := runGPU(t, "session", snapHandler(t, data, digest, int64(len(data))), args...)
		if err != nil || !strings.Contains(output, digest) || strings.Contains(output, "private-content") || strings.Contains(output, "😀") || strings.Contains(output, dir) {
			t.Fatal(err, output)
		}
		if b, err := os.ReadFile(out); err != nil || !bytes.Equal(b, data) {
			t.Fatal(err)
		}
		if info, err := os.Stat(out); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatal(err, info)
		}
		if !extract {
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			continue
		}
		file := filepath.Join(dest, "data", "é 😀")
		if b, err := os.ReadFile(file); err != nil || string(b) != "private-content" {
			t.Fatal(err)
		}
		for _, p := range []string{dest, filepath.Join(dest, "data"), filepath.Join(dest, "empty"), file} {
			info, err := os.Stat(p)
			if err != nil || runtime.GOOS != "windows" && (info.Mode().Perm()&0o077 != 0 || !info.IsDir() && info.Mode().Perm()&0o111 != 0) {
				t.Fatal(err, info)
			}
		}
	}
}

func TestGPUSessionDownloadRejectsCorrupt(t *testing.T) {
	valid := snapFixture(snapRecord('f', 6, "private-name", "data"))
	badTrailer := bytes.Clone(valid)
	badTrailer[len(badTrailer)-1] ^= 1
	for name, tc := range map[string]struct {
		data   []byte
		digest string
		size   int64
	}{
		"outer":  {valid, strings.Repeat("0", 64), int64(len(valid))},
		"inner":  {badTrailer, isolatedBundleDigest(badTrailer), int64(len(badTrailer))},
		"path":   {valid, "../wrong", int64(len(valid))},
		"size":   {valid, isolatedBundleDigest(valid), machineMaxCheckpoint + 1},
		"length": {valid, isolatedBundleDigest(valid), int64(len(valid) - 1)},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			output, err := runGPU(t, "session", snapHandler(t, tc.data, tc.digest, tc.size), "machines", "sessions", "download", gpuID, "--out", filepath.Join(dir, "snap"), "--extract", filepath.Join(dir, "extract"))
			if err == nil || strings.Contains(output+err.Error(), "private-name") {
				t.Fatal(err, output)
			}
			if name == "inner" && gpuFailure(err).Code != "snapshot_invalid" {
				t.Fatal(gpuFailure(err))
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
				t.Fatal(err, left)
			}
		})
	}
}

func TestGPUSessionSnapshotValidation(t *testing.T) {
	record := snapRecord('f', 6, "x", "data")
	raw := snapFixture(record)
	check := func(data []byte, want bool) {
		t.Helper()
		ok := decodeSessionSnapshot(t.Context(), bytes.NewReader(data), int64(len(data)), nil) == nil
		if ok != want {
			t.Fatalf("got %t want %t (%d bytes)", ok, want, len(data))
		}
	}
	check(raw, true)
	check(snapFixture(), true)
	for end := range len(raw) {
		check(raw[:end], false)
	}
	check(append(raw, 0), false)
	for _, i := range []int{0, 8} {
		corrupt := bytes.Clone(raw)
		corrupt[i] = 0
		digest := sha256.Sum256(corrupt[:len(corrupt)-sha256.Size])
		copy(corrupt[len(corrupt)-sha256.Size:], digest[:])
		check(corrupt, false)
	}
	for _, tc := range []struct{ count, length int }{{33, 1}, {6, 175}} {
		components := make([]string, 0, tc.count)
		for i := 1; i <= tc.count; i++ {
			p := strings.Repeat(strings.Repeat("x", tc.length)+"/", i)
			components = append(components, snapRecord('d', 7, strings.TrimSuffix(p, "/"), ""))
		}
		check(snapFixture(components[:tc.count-1]...), true)
		check(snapFixture(components...), false)
	}
	for _, s := range []string{"", "..", "../escape", "/absolute", "\\bad", "a\x00b", "\x1b[0m", "\xff", "\u202e", "\u2028", "e\u0301", strings.Repeat("x", 256), "a/../b", "./b", "a//b", "a/"} {
		check(snapFixture(snapRecord('f', 6, s, "")), false)
	}
	for _, b := range [][]byte{
		snapFixture(snapRecord('l', 6, "x", "")),
		snapFixture(snapRecord('f', 8, "x", "")),
		snapFixture(snapRecord('d', 4, "x", "")),
		snapFixture(snapRecord('d', 7, "x", "content")),
		snapFixture(record, record),
		snapFixture(record, snapRecord('f', 6, "x/y", "")),
		snapFixture(snapRecord('f', 6, "x/y", "")),
		snapFixture(record, snapRecord('f', 6, "a", "")),
		snapFixture("f\x06\x00\x01\xff\xff\xff\xffx"),
	} {
		check(b, false)
	}
	entries := make([]string, 0, 4097)
	for i := range 4097 {
		entries = append(entries, snapRecord('f', 6, fmt.Sprintf("file-%04d", i), ""))
	}
	check(snapFixture(entries[:4096]...), true)
	check(snapFixture(entries...), false)
}

func TestGPUSessionSnapshotDestinations(t *testing.T) {
	dir := t.TempDir()
	out, dest := filepath.Join(dir, "snap"), filepath.Join(dir, "existing")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"--out", "-"}, {"--out", dest}, {"--out", out, "--extract", dest}, {"--out", out, "--extract", out}, {"--out", out, "--extract", ""}} {
		if _, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "sessions", "download", gpuID}, args...)...); err == nil {
			t.Fatal(args)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), out); err == nil {
		if _, err := runGPU(t, "session", machineNoRequest(t), "machines", "sessions", "download", gpuID, "--out", filepath.Join(dir, "other"), "--extract", out); err == nil {
			t.Fatal("followed symlink")
		}
	}
	fresh := filepath.Join(dir, "fresh")
	if err := os.Mkdir(fresh, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishSessionDirectory(fresh, dest); err == nil {
		t.Fatal("replaced existing empty directory")
	}
}

func TestGPUSessionSnapshotPublishRace(t *testing.T) {
	data := snapFixture(snapRecord('f', 6, "private-file", "data"))
	dir := t.TempDir()
	out, dest := filepath.Join(dir, "project.snap"), filepath.Join(dir, "project")
	serve := snapHandler(t, data, isolatedBundleDigest(data), int64(len(data)))
	h := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/parts/0") {
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Error(err)
			}
		}
		serve(w, r)
	}
	_, err := runGPU(t, "session", h, "machines", "sessions", "download", gpuID, "--out", out, "--extract", dest)
	if err == nil || gpuFailure(err).Code != "snapshot_publish_failed" {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dest); err != nil || len(files) != 0 {
		t.Fatal(err, files)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal(err, files)
	}
	if b, err := os.ReadFile(out); err != nil || !bytes.Equal(b, data) {
		t.Fatal(err)
	}
}
