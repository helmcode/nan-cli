package cli

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type cacheMember struct {
	name, data string
	mode       os.FileMode
}

func cacheFixture(t *testing.T, members ...cacheMember) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, m := range members {
		h := zip.FileHeader{Name: m.name, Method: zip.Deflate}
		h.SetMode(m.mode)
		f, err := w.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(f, m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var (
	cacheVersion = cacheMember{"Engine/Build/Build.version", `{"MajorVersion":5,"MinorVersion":9}`, 0o644}
	cacheBinary  = cacheMember{"Engine/Binaries/Linux/UnrealEditor", "\x7fELF\x02\x01" + strings.Repeat("\x00", 12) + "\x3e\x00", 0o755}
)

func TestUnrealEditorCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline editor cache requires macOS or Linux")
	}
	dir := t.TempDir()
	keep := []cacheMember{
		cacheVersion, cacheBinary,
		{"Engine/Plugins/Test/Binaries/Linux/plugin.so", "plugin", 0o755},
		{"Engine/DerivedDataCache/Compressed.ddp", "ddc", 0o644},
		{"Engine/Elsewhere/an.o", "preserve", 0o644},
		{"Engine/Intermediate/Build/Linux/runtime.a", "runtime", 0o644},
	}
	skip := []cacheMember{
		{"Templates/T/foo", "template", 0o644},
		{"Engine/Binaries/Linux/UnrealEditor.debug", "debug", 0o644},
		{"Engine/Plugins/Test/Binaries/Linux/plugin.sym", "sym", 0o644},
		{"Engine/Intermediate/Build/Linux/an.o", "object", 0o644},
		{"Engine/Plugins/Test/Intermediate/Build/Linux/an.o", "object", 0o644},
	}
	data := cacheFixture(t, slices.Concat(keep, skip)...)
	src, out := filepath.Join(dir, "private.zip"), filepath.Join(dir, "pruned.zip")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"machines", "unreal", "editor-cache", src, "--out", out, "--json"}
	result, err := runGPU(t, "", machineNoRequest(t), args...)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		LocalOnly     bool `json:"local_only"`
		Bytes         int
		SourceBytes   int `json:"source_bytes"`
		ExpandedBytes int `json:"expanded_bytes"`
		Kept          int `json:"kept_entries"`
		Skipped       int `json:"skipped_entries"`
		SHA256        string
	}
	expanded := 0
	for _, f := range keep {
		expanded += len(f.data)
	}
	if json.Unmarshal([]byte(result), &m) != nil || !m.LocalOnly || m.Bytes != len(saved) || m.SourceBytes != len(data) || m.Kept != len(keep) || m.Skipped != len(skip) || m.ExpandedBytes != expanded || m.SHA256 != isolatedBundleDigest(saved) || strings.Contains(result, dir) || strings.Contains(result, "Engine/") {
		t.Fatal(result)
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("output permissions", err)
	}
	z, err := zip.NewReader(bytes.NewReader(saved), int64(len(saved)))
	if err != nil || len(z.File) != len(keep) {
		t.Fatal("bad output", err)
	}
	orig, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range z.File {
		if f.Name != keep[i].name || f.Mode() != keep[i].mode {
			t.Fatal(f.Name, f.Mode())
		}
		raw, err := f.OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		origRaw, err := orig.File[i].OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		a, e1 := io.ReadAll(raw)
		b, e2 := io.ReadAll(origRaw)
		if e1 != nil || e2 != nil || !bytes.Equal(a, b) {
			t.Fatal("compressed payload changed")
		}
	}
	link := filepath.Join(dir, "input-link")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	if _, err := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "editor-cache", link, "--out", filepath.Join(dir, "linked.zip"), "--json"); err == nil {
		t.Fatal("followed input symlink")
	}
	for _, existing := range []string{src, out} {
		args[5] = existing
		if _, err := runGPU(t, "", machineNoRequest(t), args...); err == nil {
			t.Fatal("overwrite")
		}
	}
	if after, err := os.ReadFile(src); err != nil || !bytes.Equal(data, after) {
		t.Fatal("source changed")
	}
}

func TestUnrealEditorCacheRejectsInvalid(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline editor cache requires macOS or Linux")
	}
	cases := map[string][]byte{
		"empty":             {},
		"missing version":   cacheFixture(t, cacheBinary),
		"missing binary":    cacheFixture(t, cacheVersion),
		"incorrect version": cacheFixture(t, cacheBinary, cacheMember{cacheVersion.name, `{"MajorVersion":5,"MinorVersion":8}`, 0o644}),
		"incorrect binary":  cacheFixture(t, cacheVersion, cacheMember{cacheBinary.name, "not ELF", 0o755}),
		"duplicate":         cacheFixture(t, cacheVersion, cacheBinary, cacheVersion),
		"link":              cacheFixture(t, cacheVersion, cacheBinary, cacheMember{"Templates/foo", "bar", os.ModeSymlink | 0o777}),
	}
	for _, name := range []string{"Engine/../escape", "/absolute", "Engine/a//b", "Engine/./path", "Engine\\bad", "C:/win", "Engine/Build/Build.version/foo", "engine/build/BUILD.VERSION", "Engine/a\x00b", "Engine/path. "} {
		cases[name] = cacheFixture(t, cacheVersion, cacheBinary, cacheMember{name, "bad", 0o644})
	}
	for name, offset := range map[string]int{"encrypted": 8, "oversized": 24, "offset": 42} {
		data := cacheFixture(t, cacheVersion, cacheBinary)
		index := bytes.Index(data, []byte("PK\x01\x02"))
		binary.LittleEndian.PutUint32(data[index+offset:], 0xffffffff)
		cases[name] = data
	}
	for name, offset := range map[string]int{"local encryption": 6, "local name": 30} {
		data := cacheFixture(t, cacheVersion, cacheBinary)
		data[offset] ^= 1
		cases[name] = data
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src, out := filepath.Join(dir, "private.zip"), filepath.Join(dir, "pruned.zip")
			if err := os.WriteFile(src, data, 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "editor-cache", src, "--out", out, "--json")
			if err == nil || strings.Contains(err.Error()+result, dir) {
				t.Fatal("expected redacted error", err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatal("unexpected output", err)
			}
		})
	}
}

// Exercise the ZIP64 footer used by Epic without allocating a multi-GiB file.
func TestUnrealEditorCacheZIP64(t *testing.T) {
	data := cacheFixture(t, cacheVersion, cacheBinary)
	pos := len(data) - 22
	end := data[pos:]
	le := binary.LittleEndian
	var ext [76]byte
	le.PutUint32(ext[:], 0x06064b50)
	le.PutUint64(ext[4:], 44)
	le.PutUint64(ext[24:], 2)
	le.PutUint64(ext[32:], 2)
	le.PutUint64(ext[40:], uint64(le.Uint32(end[12:])))
	le.PutUint64(ext[48:], uint64(le.Uint32(end[16:])))
	le.PutUint32(ext[56:], 0x07064b50)
	le.PutUint64(ext[64:], uint64(pos))
	le.PutUint32(ext[72:], 1)
	le.PutUint32(end[8:], 0xffffffff)
	le.PutUint32(end[16:], 0xffffffff)
	data = slices.Concat(data[:pos], ext[:], end)
	if _, err := readEditorArchive(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	// The classic and ZIP64 directories may use sentinels, but cannot disagree.
	inconsistent := bytes.Clone(data)
	inconsistent[len(inconsistent)-10] ^= 1
	if _, err := readEditorArchive(bytes.NewReader(inconsistent), int64(len(inconsistent))); err == nil {
		t.Fatal("accepted inconsistent index lengths")
	}
	for _, off := range []int{0, 4, 16, 24, 32, 40, 48, 56, 60, 64, 72} {
		buf := bytes.Clone(data)
		buf[pos+off] ^= 0xff
		if _, err := readEditorArchive(bytes.NewReader(buf), int64(len(buf))); err == nil {
			t.Fatalf("accepted malformed ZIP64 footer field at %d", off)
		}
	}
}
