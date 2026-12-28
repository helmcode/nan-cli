package cli

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnrealZIPIndex(t *testing.T) {
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	if err := writer.SetComment("Release"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		w, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	if _, err := openUnrealZIP(bytes.NewReader(b), int64(len(b)), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := openUnrealZIP(bytes.NewReader(b), int64(len(b)), 1); err == nil {
		t.Fatal("too many entries")
	}
	t.Run("shared entry bytes", func(t *testing.T) {
		raw := bytes.Clone(b)
		pos := bytes.LastIndex(raw, []byte("PK\x01\x02"))
		binary.LittleEndian.PutUint32(raw[pos+42:], 0)
		if _, err := openUnrealZIP(bytes.NewReader(raw), int64(len(raw)), 2); err == nil {
			t.Fatal("accepted overlapping entries")
		}
	})
	t.Run("extra index bytes", func(t *testing.T) {
		pos := len(b) - 22 - len("Release")
		raw := append(bytes.Clone(b[:pos]), 0)
		raw = append(raw, b[pos:]...)
		length := raw[pos+1+12:]
		binary.LittleEndian.PutUint32(length, binary.LittleEndian.Uint32(length)+1)
		if _, err := openUnrealZIP(bytes.NewReader(raw), int64(len(raw)), 2); err == nil {
			t.Fatal("accepted invalid index length")
		}
	})
	t.Run("fake ZIP64 footer", func(t *testing.T) {
		pos := len(b) - 22 - len("Release")
		raw := append(bytes.Clone(b[:pos]), make([]byte, 76)...)
		raw = append(raw, b[pos:]...)
		if _, err := openUnrealZIP(bytes.NewReader(raw), int64(len(raw)), 2); err == nil {
			t.Fatal("accepted invalid footer")
		}
	})
	for _, tc := range []struct {
		name  string
		pos   int
		value uint32
	}{
		{"sentinel record count", 8, 0xffffffff},
		{"oversized index", 12, 0xff000000},
		{"fabricated offset", 16, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := bytes.Clone(b)
			binary.LittleEndian.PutUint32(raw[len(raw)-22-len("Release")+tc.pos:], tc.value)
			if _, err := openUnrealZIP(bytes.NewReader(raw), int64(len(raw)), 2); err == nil {
				t.Fatal("invalid index")
			}
		})
	}
}

func renderPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 96, 64))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func renderArchive(t *testing.T, manifest map[string]any, files map[string][]byte, fault string) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	switch fault {
	case "duplicate key":
		raw = append([]byte(`{"captured":false,`), raw[1:]...)
	case "large manifest":
		raw = append(raw, bytes.Repeat([]byte(" "), 1<<20)...)
	}
	files["result.json"] = raw
	for name, data := range files {
		h := &zip.FileHeader{Name: name}
		if name == "frame.png" {
			switch fault {
			case "deflate":
				h.Method = zip.Deflate
			case "symlink":
				h.SetMode(os.ModeSymlink | 0o600)
			case "duplicate":
				if _, err = w.CreateHeader(&zip.FileHeader{Name: name}); err != nil {
					t.Fatal(err)
				}
			}
		}
		file, e := w.CreateHeader(h)
		if e != nil {
			t.Fatal(e)
		}
		if _, err = file.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "private-path.zip")
	if err = os.WriteFile(file, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func renderReceipt(data []byte) map[string]any {
	return map[string]any{"version": 1, "captured": true, "mode": "still", "start": 0, "next": 1, "total": 1, "width": 96, "height": 64, "fps": 24, "frames": []string{fmt.Sprintf("%x", sha256.Sum256(data))}, "plan": gpuIsolatedBundleSHA}
}

func TestUnrealVerify(t *testing.T) {
	if !LocalOnly(gpuCommands(nil).unrealVerify()) {
		t.Fatal("requires login")
	}
	data := renderPNG(t)
	for _, tc := range []struct {
		mode               string
		start, next, total int
	}{
		{"still", 0, 1, 1}, {"sequence", 100, 102, 103}, {"sequence", 102, 103, 103}, {"movie", 0, 3, 3},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			m := renderReceipt(data)
			m["mode"], m["start"], m["next"], m["total"] = tc.mode, tc.start, tc.next, tc.total
			files := map[string][]byte{"engine.log": []byte("private-token")}
			hashes := make([]string, tc.next-tc.start)
			for i := range hashes {
				hashes[i] = fmt.Sprintf("%x", sha256.Sum256(data))
				name := fmt.Sprintf("frames/%08d.png", i+tc.start)
				if tc.mode == "still" {
					name = "frame.png"
				}
				files[name] = data
			}
			m["frames"] = hashes
			source := renderArchive(t, m, files, "")
			out, err := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "verify", source, "--plan", gpuIsolatedBundleSHA, "--json")
			if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "private-") {
				t.Fatalf("%v %q", err, out)
			}
			wantAll(t, "verified", out, `"verified": true`, `"local_only": true`, fmt.Sprintf(`"complete": %t`, tc.next == tc.total), fmt.Sprintf(`"start": %d`, tc.start), hashes[0])
		})
	}
}

func TestUnrealVerifyRejectsCorrupt(t *testing.T) {
	valid := renderPNG(t)
	for _, fault := range []string{"wrong digest", "wrong plan", "invalid png", "trailing png", "truncated png", "missing frame", "unexpected path", "diagnostics only", "version", "mode", "width", "height", "fps", "total", "next", "start", "missing start", "null start", "movie range", "sequence gap", "duplicate", "duplicate key", "symlink", "deflate", "large log", "large manifest"} {
		t.Run(fault, func(t *testing.T) {
			data := valid
			switch fault {
			case "invalid png":
				data = []byte("private-token")
			case "trailing png":
				data = append(bytes.Clone(valid), 1)
			case "truncated png":
				data = valid[:len(valid)-1]
			}
			m := renderReceipt(data)
			files := map[string][]byte{"frame.png": data}
			switch fault {
			case "wrong digest":
				m["frames"] = []string{gpuIsolatedBundleSHA}
			case "wrong plan":
				m["plan"] = strings.Repeat("a", 64)
			case "missing frame":
				delete(files, "frame.png")
			case "unexpected path":
				files["../private-token"] = data
			case "diagnostics only":
				m = map[string]any{"captured": false, "error": "private-token"}
			case "missing start":
				delete(m, "start")
			case "null start":
				m["start"] = nil
			case "movie range", "sequence gap":
				m["mode"] = "movie"
				m["total"] = 2
				files["frames/00000000.png"] = data
				delete(files, "frame.png")
				if fault == "sequence gap" {
					m["mode"] = "sequence"
					m["start"] = 1
					m["next"] = 2
				}
			case "version", "mode", "width", "height", "fps", "total", "next", "start":
				m[fault] = -1
			case "large log":
				files["engine.log"] = make([]byte, 128<<10+1)
			}
			source := renderArchive(t, m, files, fault)
			out, err := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "verify", source, "--plan", gpuIsolatedBundleSHA, "--json")
			if err == nil || out != "" || strings.Contains(err.Error(), "private-") {
				t.Fatalf("expected safe failure, got %v %q", err, out)
			}
		})
	}
}
