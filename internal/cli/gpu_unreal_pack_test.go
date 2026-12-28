package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testUnrealZip(t *testing.T, name string, body []byte, mode os.FileMode, duplicate bool) string {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	files := []string{"Linux/Hall/Binaries/Linux/Hall", name}
	if duplicate {
		files = append(files, name)
	}
	for i, n := range files {
		h := &zip.FileHeader{Name: n, Method: zip.Deflate}
		data := body
		if i == 0 {
			data = append([]byte("\x7fELF\x02\x01"+strings.Repeat("\x00", 12)), 62, 0)
		} else {
			h.SetMode(mode)
		}
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "Build.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUnrealPack(t *testing.T) {
	build := testUnrealZip(t, "Content/file name.pak", []byte("scene"), 0o600, false)
	var prior []byte
	for range 2 {
		out := filepath.Join(t.TempDir(), "scene.tar")
		args := []string{"machines", "unreal", "pack", build, "--mode", "sequence", "--frames", "120", "--batch-frames", "24", "--out", out, "--json"}
		res, err := runGPU(t, "", machineNoRequest(t), args...)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if prior != nil && !bytes.Equal(b, prior) {
			t.Fatal("unstable tar")
		}
		prior = b
		tr := tar.NewReader(bytes.NewReader(b))
		for _, n := range []string{"build.zip", "main.py", "render.json"} {
			h, e := tr.Next()
			if e != nil || h.Name != n {
				t.Fatal(h, e)
			}
			data, e := io.ReadAll(tr)
			if e != nil {
				t.Fatal(e)
			}
			if n == "render.json" {
				var config map[string]any
				if json.Unmarshal(data, &config) != nil || config["batch"] != float64(24) || config["total"] != float64(120) {
					t.Fatal(string(data))
				}
				wantAll(t, "pack", res, isolatedBundleDigest(data), isolatedBundleDigest(b), "local_only", "medium-v1")
			}
		}
		if _, err = runGPU(t, "", machineNoRequest(t), args...); err == nil {
			t.Fatal("overwrote output")
		}
	}
}

func TestUnrealUnsafe(t *testing.T) {
	for _, c := range []struct {
		name, data string
		mode       os.FileMode
		dup        bool
	}{
		{"Hall/prod.Env.local", "data", 0o600, false},
		{"Hall/.ENV.production", "data", 0o600, false},
		{"Hall/Plugins/.env.local", "data", 0o600, false},
		{"Hall/.git/config", "data", 0o600, false},
		{"Linux/Hall/Binaries", "file as parent", 0o600, false},
		{"Linux/Hall/Binaries/Linux/Hall/Content", "file as parent", 0o600, false},
		{strings.Repeat("x", 256), "bad", 0o600, false},
		{"../bad", "bad", 0o600, false},
		{"file", "link", os.ModeSymlink, false},
		{"dup", "data", 0o600, true},
		{"safe", "-----BEGIN RSA PRIVATE KEY-----", 0o600, false},
		{"Config/.env", "x", 0o600, false},
		{"test.pem", "x", 0o600, false},
	} {
		build := testUnrealZip(t, c.name, []byte(c.data), c.mode, c.dup)
		dst := filepath.Join(t.TempDir(), "scene.tar")
		if _, e := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "pack", build, "--out", dst); e == nil {
			t.Errorf("accepted %q", c.name)
			continue
		}
		if _, e := os.Stat(dst); !os.IsNotExist(e) {
			t.Fatal("published partial file")
		}
	}
}

func TestUnrealWrongLimits(t *testing.T) {
	for _, args := range [][]string{{"--width", "0"}, {"--height", "4096"}, {"--frames", "3"}, {"--mode", "sequence", "--frames", "300", "--batch-frames", "256"}, {"--fps", "0"}, {"--mode", "oops"}, {"--storage", "other"}} {
		_, err := runGPU(t, "", machineNoRequest(t), append([]string{"machines", "unreal", "pack", testUnrealZip(t, "a", []byte("asset"), 0o600, false), "--out", filepath.Join(t.TempDir(), "scene.tar")}, args...)...)
		if err == nil {
			t.Error(args)
		}
	}
}

func TestUnrealCompiledStrings(t *testing.T) {
	for _, fixture := range []struct {
		name, body string
		secret     bool
	}{
		{"Engine/Content/Internationalization/icudt64l/translit/root.res", "\x00sk-fonipa-t-sk\x00sk-sk_FONIPA\x00", false},
		{"Engine/Content/Internationalization/icudt64l/translit/root.res", "\x00sk-sk_FONIPA\x00sk-1234567890", true},
		{"Engine/Binaries/Linux/game", "Authorization: Bearer %s\r\n=Bearer %s\x01\x01\x00", false},
		{"Engine/Binaries/Linux/game", "Authorization: Bearer %s\r\nBearer ABC123", true},
		{"config.ini", "Bearer ABC123", true},
	} {
		build := testUnrealZip(t, fixture.name, []byte(fixture.body), 0o600, false)
		_, err := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "pack", build, "--out", filepath.Join(t.TempDir(), "scene.tar"))
		if (err != nil) != fixture.secret {
			t.Errorf("%s unexpected error: %v", fixture.name, err)
		}
	}
}

func TestUnrealMovie(t *testing.T) {
	build := testUnrealZip(t, "Content/movie.pak", []byte("scene"), 0o600, false)
	for i, flags := range [][]string{nil, {"--batch-frames", "1"}, {"--seed", "4"}, {"--frames", "200"}} {
		out := filepath.Join(t.TempDir(), "movie.tar")
		args := []string{"machines", "unreal", "pack", build, "--mode", "movie", "--frames", "90", "--out", out, "--json"}
		res, err := runGPU(t, "", machineNoRequest(t), append(args, flags...)...)
		if i == 0 {
			if err != nil {
				t.Fatal(err)
			}
			var m unrealManifest
			if json.Unmarshal([]byte(res), &m) != nil || m.Settings.Batch != 90 {
				t.Fatal(res)
			}
		} else if err == nil {
			t.Fatal(flags)
		}
	}
}

func TestUnrealDisableRayTracing(t *testing.T) {
	build := testUnrealZip(t, "Content/movie.pak", []byte("scene"), 0o600, false)
	var prior string
	for _, disable := range []bool{false, true} {
		out := filepath.Join(t.TempDir(), "scene.tar")
		args := []string{"machines", "unreal", "pack", build, "--out", out, "--json"}
		if disable {
			args = append(args, "--no-ray-tracing")
		}
		res, err := runGPU(t, "", machineNoRequest(t), args...)
		if err != nil {
			t.Fatal(err)
		}
		var m unrealManifest
		if json.Unmarshal([]byte(res), &m) != nil || strings.Contains(res, "no_ray_tracing") != disable || m.Plan == prior {
			t.Fatal(res)
		}
		prior = m.Plan
	}
}
