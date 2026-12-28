package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const mrqDescriptor = `{"FileVersion":3,"EngineAssociation":"5.9","Plugins":[{"Name":"MovieRenderPipeline","Enabled":true}]}`

func mrqFixture(t *testing.T) (string, []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("offline project packing requires Linux or macOS")
	}
	dir := t.TempDir()
	for name, contents := range map[string]string{
		"Hall.uproject": mrqDescriptor, "Config/DefaultEngine.ini": "[Renderer]\n",
		"Content/Maps/Hall.umap": "Map", "Content/Seq/Signal.uasset": "Sequence", "Content/Film.uasset": "Preset",
		"Saved/Renders/old.png": "secret", "Intermediate/build": "secret", "build_scene.py": "secret", ".env": "secret",
	} {
		writeMRQFile(t, dir, name, contents)
	}
	return dir, []string{
		"machines", "unreal", "editor-pack", filepath.Join(dir, "Hall.uproject"),
		"--map", "/Game/Maps/Hall", "--sequence", "/Game/Seq/Signal.Signal", "--preset", "/Game/Film.Film",
		"--frames", "2", "--width", "64", "--height", "64", "--fps", "24", "--json", "--out", filepath.Join(t.TempDir(), "mrq.tar"),
	}
}

func writeMRQFile(t *testing.T, dir, file, contents string) {
	t.Helper()
	name := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnrealEditorPack(t *testing.T) {
	dir, args := mrqFixture(t)
	writeMRQFile(t, dir, "Content/Maps/.DS_Store", "excluded")
	writeMRQFile(t, dir, "Config/.DS_Store", "excluded")
	var prevSHA string
	for range 2 {
		file := filepath.Join(t.TempDir(), "project.tar")
		args[len(args)-1] = file
		result, err := runGPU(t, "", machineNoRequest(t), args...)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			machineManifest
			Plan string
		}
		buf, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal([]byte(result), &m) != nil || !m.LocalOnly || m.Bytes != int64(len(buf)) || m.SHA256 != isolatedBundleDigest(buf) || (prevSHA != "" && prevSHA != m.SHA256) || strings.Contains(result, dir) || bytes.Contains(buf, []byte(dir)) {
			t.Fatal(result)
		}
		prevSHA = m.SHA256
		wantAll(t, "pack", result, "unreal-editor-linux-v1", "large-v1")
		want := []string{"Config/DefaultEngine.ini", "Content/Film.uasset", "Content/Maps/Hall.umap", "Content/Seq/Signal.uasset", "Hall.uproject", "main.py", "render.json"}
		tr := tar.NewReader(bytes.NewReader(buf))
		for _, name := range want {
			h, e := tr.Next()
			if e != nil || h.Name != name || h.Format != tar.FormatUSTAR {
				t.Fatal(h, e)
			}
			raw, e := io.ReadAll(tr)
			if e != nil {
				t.Fatal(e)
			}
			if name == "render.json" && isolatedBundleDigest(raw) != m.Plan {
				t.Fatal("plan mismatch")
			}
		}
		if _, err = tr.Next(); !errors.Is(err, io.EOF) {
			t.Fatal("unexpected archive file")
		}
		if _, err = runGPU(t, "", machineNoRequest(t), args...); err == nil {
			t.Fatal("overwrote output")
		}
	}
}

func TestUnrealEditorPackTimeout(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want int
	}{
		{"", 2700}, {"1s", 1}, {"6h", 21600}, {"6h1s", 0}, {"0s", 0}, {"1.5s", 0},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			_, args := mrqFixture(t)
			if tc.arg != "" {
				args = append(args, "--timeout", tc.arg)
			}
			res, err := runGPU(t, "", machineNoRequest(t), args...)
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "6h") {
					t.Fatal("expected timeout range error", err)
				}
				return
			}
			var m struct {
				Settings struct {
					Seconds int `json:"timeout_seconds"`
				}
			}
			if err != nil || json.Unmarshal([]byte(res), &m) != nil || m.Settings.Seconds != tc.want {
				t.Fatal("unexpected timeout", m, err)
			}
		})
	}
}

func TestUnrealEditorPackInvalid(t *testing.T) {
	for _, tc := range []struct{ name, file, contents string }{
		{"engine", "Hall.uproject", strings.ReplaceAll(mrqDescriptor, "5.9", "5.8")},
		{"C++", "Hall.uproject", strings.ReplaceAll(mrqDescriptor, `"FileVersion"`, `"Modules":[{"Name":"Foo"}],"FileVersion"`)},
		{"disabled", "Hall.uproject", strings.ReplaceAll(mrqDescriptor, "true", "false")},
		{"missing plugin", "Hall.uproject", strings.ReplaceAll(mrqDescriptor, "MovieRenderPipeline", "Other")},
		{"plugin", "Plugins/Local/Local.uplugin", "{}"},
		{"unsafe script", "Content/Python/init_unreal.py", "bad"},
		{"credential", "Config/DefaultEngine.ini", "SecurityToken=EXAMPLE_PRIVATE_VALUE"},
		{"asset credential", "Content/SecretAsset.uasset", "-----BEGIN RSA PRIVATE KEY-----"},
		{"secret config", "Config/Secrets.ini", "EXAMPLE_PRIVATE_VALUE"},
		{"hidden", "Content/.env", "bad"},
		{"unknown path", "--map", "/Game/Missing"},
		{"wrong case", "--map", "/Game/Maps/hall"},
		{"empty preset", "Content/Film.uasset", ""},
		{"text key", "Config/DefaultInput.ini", "api_key = EXAMPLE_PRIVATE_VALUE"},
		{"UTF16", "Config/DefaultInput.ini", "S\x00e\x00"},
		{"source", "Source/Project.h", "example"},
		{"too much output", "--width", "3841"},
		{"unsafe path", "--preset", "/Game/Film.Film -foo"},
		{"unsafe sequence", "--sequence", "/Game/../Signal.Signal"},
		{"oversize", "--frames", "4097"},
		{"fps", "--fps", "0"},
		{"linked", "Content/Link.uasset", "symlink"},
		{"linked finder metadata", "Content/.DS_Store", "symlink"},
		{"aliased", "Config/Alias.ini", "hardlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, args := mrqFixture(t)
			switch {
			case strings.HasPrefix(tc.file, "--"):
				for i, k := range args {
					if k == tc.file {
						args[i+1] = tc.contents
					}
				}
			case tc.contents == "symlink":
				if err := os.Symlink(filepath.Join(dir, "Hall.uproject"), filepath.Join(dir, tc.file)); err != nil {
					t.Fatal(err)
				}
			case tc.contents == "hardlink":
				if err := os.Link(filepath.Join(dir, "Hall.uproject"), filepath.Join(dir, tc.file)); err != nil {
					t.Fatal(err)
				}
			default:
				writeMRQFile(t, dir, tc.file, tc.contents)
			}
			res, err := runGPU(t, "", machineNoRequest(t), args...)
			if err == nil || strings.Contains(res+err.Error(), "EXAMPLE_PRIVATE_VALUE") {
				t.Fatal("invalid input accepted or sensitive value printed")
			}
			if strings.Contains(res+err.Error(), dir) {
				t.Fatal("local path disclosed")
			}
			switch tc.name {
			case "linked finder metadata":
				if !strings.Contains(res+err.Error(), "regular files without links") {
					t.Fatal("unclear Finder metadata requirement", err)
				}
			case "linked", "aliased", "credential", "unsafe script", "UTF16", "engine", "empty preset":
				if !strings.Contains(res+err.Error(), tc.file) {
					t.Fatal("missing relative filename", err)
				}
			}
			if _, err = os.Stat(args[len(args)-1]); !os.IsNotExist(err) {
				t.Fatal("published partial file")
			}
		})
	}
}

const mrqFakeEditor = `#!/usr/bin/env python3
from pathlib import Path
import os,sys,struct,zlib
assert os.environ.get("TEST_PRIVATE") is None
assert os.environ.get("UE-LocalDataCachePath")
assert Path(sys.argv[1]).is_file() and sys.argv[2]=="/Game/Maps/Hall"
assert {"-DDC=(ProjectPak,InstalledEnginePak,Local)","-RenderOffscreen","-vulkan","-nosound","-unattended","-game","-LevelSequence=/Game/Seq/Signal.Signal","-MoviePipelineConfig=/Game/Film.Film"}.issubset(sys.argv)
print("EXAMPLE_PRIVATE_VALUE",file=sys.stderr)
case=Path(__file__).name
if case=="timeout":
    import subprocess,time
    subprocess.Popen([sys.executable,"-c","import fcntl,time; f=open('locked','w'); fcntl.flock(f,fcntl.LOCK_EX); time.sleep(5)"])
    time.sleep(5)
if case=="verbose":
    assert {"-stdout","-FullStdOutLogOutput","-NODEFAULTLOG"}.issubset(sys.argv) and "-NoLog" not in sys.argv
    print("LogShaderCompilers: Error: discarded", flush=True)
    for i in range(128):
        sys.stdout.buffer.write(b"!"*65536)
    sys.stdout.flush()
    print("LogVulkanRHI: Error: VK_ERROR_DEVICE_LOST EXAMPLE_PRIVATE_VALUE",file=sys.stderr)
    sys.exit(3)
if case=="output":
    print("LogMovieRenderPipelineIO: Error: Failed to create directory /EXAMPLE_PRIVATE_VALUE")
    sys.exit(3)
if case=="exit":
    sys.exit(7)
d=Path(sys.argv[1]).parent/"Saved/Renders"
d.mkdir(parents=True)
def chunk(kind,data):
    return struct.pack(">I",len(data))+kind+data+struct.pack(">I",zlib.crc32(kind+data))
for i in range(1 if case=="missing" else 2):
    b=b"\x89PNG\r\n\x1a\n"+chunk(b"IHDR",struct.pack(">IIBBBBB",64,65 if case=="size" else 64,8,2,0,0,0))
    data=(b"\x00"+bytes([0 if case in ("same","metadata") else i,12,222])*64)*64
    if case=="metadata":
        b+=chunk(b"tEXt",b"Frame\x00"+str(i).encode())
    b+=chunk(b"IDAT",zlib.compress(data))+chunk(b"IEND",b"")
    n=i*2 if case=="gap" else i
    (d/f"Signal.{n:04d}.png").write_bytes(b[:-1]+b"x" if case=="crc" else b)
`

func TestUnrealEditorPackLauncher(t *testing.T) {
	if testing.Short() {
		t.Skip("uses Python and a fake editor")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	_, args := mrqFixture(t)
	res, err := runGPU(t, "", machineNoRequest(t), args...)
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Plan string }
	if json.Unmarshal([]byte(res), &m) != nil {
		t.Fatal(res)
	}
	raw, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"ok", "missing", "size", "same", "metadata", "gap", "crc", "exit", "verbose", "output", "timeout"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			project := filepath.Join(dir, "project")
			tr := tar.NewReader(bytes.NewReader(raw))
			for {
				h, e := tr.Next()
				if errors.Is(e, io.EOF) {
					break
				}
				if e != nil || !filepath.IsLocal(h.Name) {
					t.Fatal(e)
				}
				data, e := io.ReadAll(tr)
				if e != nil {
					t.Fatal(e)
				}
				writeMRQFile(t, project, h.Name, string(data))
			}
			exe := filepath.Join(dir, tc)
			if err := os.WriteFile(exe, []byte(mrqFakeEditor), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc == "timeout" {
				data, err := os.ReadFile(filepath.Join(project, "render.json"))
				if err != nil {
					t.Fatal(err)
				}
				writeMRQFile(t, project, "render.json", strings.Replace(string(data), `"timeout_seconds":2700`, `"timeout_seconds":1`, 1))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, py, "-I", "-B", "-c", `import runpy,sys,pathlib
exe=pathlib.Path(sys.argv[1])
runpy.run_path("main.py")["run"](exe)
if exe.name=="timeout":
    import fcntl
    with open(exe.parent/"locked","r") as f:
        fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)
`, exe)
			cmd.Dir = project
			cmd.Env = append(os.Environ(), "TEST_PRIVATE=1")
			out, e := cmd.CombinedOutput()
			if e != nil || len(out) > 0 {
				t.Fatal(e, string(out))
			}
			path := filepath.Join(dir, "output.bin")
			if tc == "metadata" {
				if _, e := runGPU(t, "", machineNoRequest(t), "machines", "unreal", "verify", path, "--plan", m.Plan); e != nil {
					t.Fatal("default verification must allow held frames", e)
				}
			}
			receipt, e := verifyUnreal(t.Context(), path, m.Plan, true)
			if tc == "ok" {
				if e != nil || !receipt.Captured || receipt.Next != 2 || receipt.FPS != 24 || receipt.Mode != "movie" {
					t.Fatal(receipt, e)
				}
			} else if e == nil {
				t.Fatal("bad capture accepted")
			}
			z, e := zip.OpenReader(path)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = z.Close() }()
			logs, e := fs.ReadFile(&z.Reader, "engine.log")
			if e != nil || len(logs) > 1024 || bytes.Contains(logs, []byte("EXAMPLE_PRIVATE_VALUE")) {
				t.Fatal(e, "invalid diagnostic")
			}
			if tc == "verbose" && (!bytes.Contains(logs, []byte("Vulkan")) || bytes.Contains(logs, []byte("Shader")) || bytes.Contains(logs, []byte("VK_ERROR_DEVICE_LOST"))) {
				t.Fatal("expected a safe category from the log tail", string(logs))
			}
			if tc == "timeout" && !bytes.Contains(logs, []byte("timed out")) {
				t.Fatal("expected timeout", string(logs))
			}
			if tc == "output" && !bytes.Contains(logs, []byte("Movie Render Queue output failed")) {
				t.Fatal("missing MRQ output diagnostic", string(logs))
			}
			if tc == "verbose" || tc == "timeout" || tc == "output" {
				data, err := fs.ReadFile(&z.Reader, "result.json")
				if err != nil || len(data) > 1024 || bytes.Contains(data, []byte("EXAMPLE_PRIVATE_VALUE")) {
					t.Fatal("unsafe diagnostic manifest")
				}
			}
		})
	}
}
