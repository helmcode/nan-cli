package cli

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type farmTestEntry struct {
	name string
	data []byte
}

func farmVerifyFixture(t *testing.T) (farmRange, farmTestEntry, farmTestEntry, farmTestEntry) {
	t.Helper()
	spec := farmRange{Plan: strings.Repeat("a", 32), Index: 0, Frames: []int{9, 12, 14}, Width: 96, Height: 64, Samples: 32, Minutes: 90}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	frame := func(name string, shade uint8) farmTestEntry {
		img := image.NewRGBA(image.Rect(0, 0, spec.Width, spec.Height))
		draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: shade, A: 255}), image.Point{}, draw.Src)
		var data bytes.Buffer
		if err := png.Encode(&data, img); err != nil {
			t.Fatal(err)
		}
		return farmTestEntry{name, data.Bytes()}
	}
	return spec, farmTestEntry{"manifest.json", raw}, frame("frame-000009.png", 13), frame("frame-000014.png", 24)
}

func farmVerifyArchive(t *testing.T, fault string, entries ...farmTestEntry) string {
	t.Helper()
	var data bytes.Buffer
	w := zip.NewWriter(&data)
	for i, entry := range entries {
		h := &zip.FileHeader{Name: entry.name}
		if i == len(entries)-1 {
			switch fault {
			case "link":
				h.SetMode(os.ModeSymlink | 0o600)
			case "compressed":
				h.Method = zip.Deflate
			case "encrypted":
				h.Flags = 1
			}
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw := data.Bytes()
	switch fault {
	case "crc":
		raw[bytes.LastIndex(raw, []byte("PK\x01\x02"))+16] ^= 1
	case "truncated":
		raw = raw[:len(raw)-1]
	}
	path := filepath.Join(t.TempDir(), "output.bin")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func farmVerifyDest(t *testing.T) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "frames")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	return dest
}

func TestFarmVerifyPartialAndResume(t *testing.T) {
	spec, m, a, b := farmVerifyFixture(t)
	dest := farmVerifyDest(t)
	log := farmTestEntry{"render.log", bytes.Repeat([]byte("x"), 64<<10)}
	for _, tc := range []struct {
		entries []farmTestEntry
		want    []int
	}{
		{[]farmTestEntry{log, m}, nil},
		{[]farmTestEntry{b, m}, []int{14}},
		{[]farmTestEntry{b, log, a, m}, []int{9, 14}},
		{[]farmTestEntry{a, m, b}, []int{9, 14}},
	} {
		got, err := farmVerify(farmVerifyArchive(t, "", tc.entries...), dest, spec)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("got %v, %v, want %v", got, err, tc.want)
		}
		files, err := os.ReadDir(dest)
		if err != nil || len(files) != len(tc.want) {
			t.Fatalf("unexpected files %v, %v", files, err)
		}
	}
	for _, frame := range []farmTestEntry{a, b} {
		path := filepath.Join(dest, frame.name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("invalid frame mode %v, %v", info, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, frame.data) {
			t.Fatalf("frame changed, %v", err)
		}
	}
}

func TestFarmVerifyRejectsArchiveBeforePublishing(t *testing.T) {
	spec, m, a, b := farmVerifyFixture(t)
	badCRC := bytes.Clone(b.data)
	badCRC[len(badCRC)-1] ^= 1
	addChunk := func(name string) []byte {
		chunk := binary.BigEndian.AppendUint32(nil, 1)
		chunk = append(chunk, name...)
		chunk = append(chunk, 0)
		chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
		i := len(b.data) - 12
		return bytes.Join([][]byte{b.data[:i], chunk, b.data[i:]}, nil)
	}
	badDimension := spec
	badDimension.Width++
	raw, err := json.Marshal(badDimension)
	if err != nil {
		t.Fatal(err)
	}
	manifest := func(s string) farmTestEntry { return farmTestEntry{m.name, []byte(s)} }
	missing := strings.Replace(string(m.data), `"index":0,`, "", 1)
	for _, tc := range []struct {
		name    string
		entries []farmTestEntry
	}{
		{"missing manifest", []farmTestEntry{a}},
		{"duplicate manifest", []farmTestEntry{a, m, m}},
		{"wrong plan", []farmTestEntry{a, manifest(strings.ReplaceAll(string(m.data), spec.Plan, strings.Repeat("b", 32)))}},
		{"missing zero index", []farmTestEntry{a, manifest(missing)}},
		{"unknown key", []farmTestEntry{a, manifest(`{"extra":1,` + string(m.data[1:]))}},
		{"duplicate key", []farmTestEntry{a, manifest(`{"index":0,` + string(m.data[1:]))}},
		{"null index", []farmTestEntry{a, manifest(`{"index":null,` + missing[1:])}},
		{"wrong frames", []farmTestEntry{a, manifest(strings.ReplaceAll(string(m.data), "[9,12,14]", "[9]"))}},
		{"duplicate frame", []farmTestEntry{a, m, a}},
		{"foreign frame", []farmTestEntry{a, m, {"frame-000010.png", b.data}}},
		{"bad name", []farmTestEntry{a, m, {"frame-14.png", b.data}}},
		{"nested", []farmTestEntry{a, m, {"../" + b.name, b.data}}},
		{"unknown file", []farmTestEntry{a, m, {"notes", nil}}},
		{"oversize log", []farmTestEntry{a, m, {"render.log", make([]byte, (64<<10)+1)}}},
		{"duplicate log", []farmTestEntry{a, m, {"render.log", nil}, {"render.log", nil}}},
		{"dimensions", []farmTestEntry{a, {m.name, raw}}},
		{"rgba", []farmTestEntry{a, m, {b.name, renderPNG(t)}}},
		{"partial image", []farmTestEntry{a, m, {b.name, b.data[:40]}}},
		{"bad PNG checksum", []farmTestEntry{a, m, {b.name, badCRC}}},
		{"trailing data", []farmTestEntry{a, m, {b.name, append(bytes.Clone(b.data), 0)}}},
		{"animated", []farmTestEntry{a, m, {b.name, addChunk("acTL")}}},
		{"unknown critical chunk", []farmTestEntry{a, m, {b.name, addChunk("ABCD")}}},
		{"extra image data", []farmTestEntry{a, m, {b.name, addChunk("IDAT")}}},
		{"oversize frame", []farmTestEntry{a, m, {b.name, make([]byte, farmFrameBytes(spec)+1)}}},
		{"link", []farmTestEntry{a, m, b}},
		{"compressed", []farmTestEntry{a, m, b}},
		{"encrypted", []farmTestEntry{a, m, b}},
		{"crc", []farmTestEntry{a, m, {"render.log", []byte("sensitive log")}}},
		{"truncated", []farmTestEntry{a, m, b}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := farmVerifyDest(t)
			want := spec
			if tc.name == "dimensions" {
				want = badDimension
			}
			got, err := farmVerify(farmVerifyArchive(t, tc.name, tc.entries...), dest, want)
			if err == nil || len(got) > 0 || strings.Contains(err.Error(), "sensitive log") {
				t.Fatalf("unsafe result %v, %v", got, err)
			}
			if files, err := os.ReadDir(dest); err != nil || len(files) > 0 {
				t.Fatalf("partial publish %v, %v", files, err)
			}
		})
	}
}

func TestFarmVerifyRejectsLinksAndConflicts(t *testing.T) {
	spec, m, a, b := farmVerifyFixture(t)
	for _, tc := range []string{"conflict", "symlink", "hard link", "archive link", "directory link"} {
		t.Run(tc, func(t *testing.T) {
			src := farmVerifyArchive(t, "", m, a, b)
			dest := farmVerifyDest(t)
			target := filepath.Join(dest, b.name)
			original := filepath.Join(t.TempDir(), "existing.png")
			if err := os.WriteFile(original, b.data, 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch tc {
			case "conflict":
				err = os.WriteFile(target, a.data, 0o600)
			case "symlink":
				err = os.Symlink(original, target)
			case "hard link":
				err = os.Link(original, target)
			case "archive link":
				link := filepath.Join(t.TempDir(), "link")
				err = os.Symlink(src, link)
				src = link
			case "directory link":
				link := filepath.Join(t.TempDir(), "link")
				err = os.Symlink(dest, link)
				dest = link
			}
			if err != nil {
				t.Skip(err)
			}
			if _, err := farmVerify(src, dest, spec); err == nil {
				t.Fatal("accepted unsafe path or different content")
			}
			if _, err := os.Lstat(filepath.Join(dest, a.name)); !os.IsNotExist(err) {
				t.Fatalf("partial publish %v", err)
			}
			if tc == "conflict" {
				if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, a.data) {
					t.Fatalf("destination changed, %v", err)
				}
			}
		})
	}
}
