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
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	hallShot  = `{"map":"/Game/Maps/Hall","sequence":"/Game/Seq/Signal.Signal","preset":"/Game/Film.Film","frames":2}`
	queueShot = `{"queue":"/Game/Queue.Queue","frames":1}`
)

func mrqShotsFixture(t *testing.T, data string) (string, []string) {
	t.Helper()
	dir, args := mrqFixture(t)
	writeMRQFile(t, dir, "Content/Queue.uasset", "Queue")
	writeMRQFile(t, dir, "shots.json", data)
	return dir, slices.Concat(args[:4], []string{"--shots", filepath.Join(dir, "shots.json")}, args[12:])
}

func TestUnrealEditorShots(t *testing.T) {
	dir, args := mrqShotsFixture(t, "")
	var first mrqManifest
	for i, data := range []string{
		`{"shots":[` + hallShot + "," + queueShot + `]}`,
		`{ "shots" : [` + hallShot + ", " + queueShot + `] }`,
		`{"shots":[` + queueShot + "," + hallShot + `]}`,
		`{"shots":[` + hallShot + "," + strings.Replace(queueShot, "1", "2", 1) + `]}`,
	} {
		writeMRQFile(t, dir, "shots.json", data)
		out := filepath.Join(t.TempDir(), "project.tar")
		args[len(args)-1] = out
		result, err := runGPU(t, "", machineNoRequest(t), args...)
		if err != nil {
			t.Fatal(err)
		}
		var m mrqManifest
		if json.Unmarshal([]byte(result), &m) != nil || !m.LocalOnly || strings.Contains(result, dir) || strings.Contains(result, "shots.json") {
			t.Fatal(result)
		}
		if i == 0 {
			first = m
			if m.Settings.Total != 3 || m.Settings.Batch != 3 {
				t.Fatal("incorrect total", m)
			}
			wantAll(t, "ordered shots", result, `"-LevelSequence=/Game/Seq/Signal.Signal"`, `"-MoviePipelineConfig=/Game/Queue.Queue"`, `"shots"`)
		} else if (i == 1) != (first.Plan == m.Plan) || (i == 1) != (first.SHA256 == m.SHA256) {
			t.Fatal("plan must bind shot order and counts but ignore JSON whitespace", i)
		}
	}
}

func TestUnrealEditorShotsInvalid(t *testing.T) {
	for _, tc := range []struct{ name, shots string }{
		{"empty", ""},
		{"empty shot", "{}"},
		{"null", "null"},
		{"trailing", hallShot + `]}{}`},
		{"case", strings.Replace(queueShot, "frames", "Frames", 1)},
		{"duplicate", strings.Replace(queueShot, "1", `1,"\u0066rames":1`, 1)},
		{"unicode alias", strings.Replace(hallShot, "sequence", `\u017fequence`, 1)},
		{"unknown", strings.Replace(queueShot, "1", `1,"args":"EXAMPLE_PRIVATE_VALUE"`, 1)},
		{"mix", strings.Replace(hallShot, "2", `2,"queue":"/Game/Queue.Queue"`, 1)},
		{"empty map", strings.Replace(queueShot, "1", `1,"map":""`, 1)},
		{"null queue", strings.Replace(hallShot, "2", `2,"queue":null`, 1)},
		{"zero", strings.Replace(queueShot, "1", "0", 1)},
		{"unsafe", strings.Replace(hallShot, "Film.Film", "Film.Film -bad", 1)},
		{"missing", hallShot + "," + strings.Replace(queueShot, "Queue.Queue", "Missing.Missing", 1)},
		{"missing case", strings.Replace(hallShot, "Hall", "hall", 1)},
		{"integer overflow", strings.Replace(queueShot, "1", "9223372036854775807", 1) + "," + hallShot},
		{"total overflow", strings.Replace(queueShot, "1", "4096", 1) + "," + hallShot},
		{"too many", strings.Repeat(hallShot+",", 32) + hallShot},
		{"too large", strings.Repeat(" ", 64<<10) + hallShot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, args := mrqShotsFixture(t, `{"shots":[`+tc.shots+`]}`)
			res, err := runGPU(t, "", machineNoRequest(t), args...)
			if err == nil || strings.Contains(res+err.Error(), "EXAMPLE_PRIVATE_VALUE") || strings.Contains(res+err.Error(), dir) {
				t.Fatal("invalid input accepted or sensitive value printed")
			}
			if _, err = os.Stat(args[len(args)-1]); !os.IsNotExist(err) {
				t.Fatal("partial output")
			}
		})
	}
	for _, flag := range []string{"--map=", "--frames=0", "--sequence=", "--preset=", "--height=2160", "symlink", "hardlink"} {
		t.Run(flag, func(t *testing.T) {
			dir, args := mrqShotsFixture(t, `{"shots":[`+hallShot+","+hallShot+`]}`)
			switch flag {
			case "symlink", "hardlink":
				fn := os.Symlink
				if flag == "hardlink" {
					fn = os.Link
				}
				if err := fn(args[5], filepath.Join(dir, "alias")); err != nil {
					t.Fatal(err)
				}
				args[5] = filepath.Join(dir, "alias")
			case "--height=2160":
				args = append(args, flag, "--width=3840")
				writeMRQFile(t, dir, "shots.json", `{"shots":[`+strings.Replace(hallShot, "2", "70", 1)+","+strings.Replace(hallShot, "2", "70", 1)+`]}`)
			default:
				args = append(args, flag)
			}
			if _, err := runGPU(t, "", machineNoRequest(t), args...); err == nil {
				t.Fatal("unexpected success")
			}
		})
	}
}

func TestUnrealEditorShotsLauncher(t *testing.T) {
	if testing.Short() {
		t.Skip("uses Python and a fake editor")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	for _, tc := range []string{"queue", "repeat", "slow-final", "slow-first", "duplicate", "missing", "timeout", "failure", "symlink"} {
		t.Run(tc, func(t *testing.T) {
			second := hallShot
			if tc == "queue" {
				second = queueShot
			}
			_, args := mrqShotsFixture(t, `{"shots":[`+hallShot+","+second+`]}`)
			out := args[len(args)-1]
			if tc == "timeout" {
				args = append(args, "--timeout", "1s")
			}
			res, err := runGPU(t, "", machineNoRequest(t), args...)
			if err != nil {
				t.Fatal(err)
			}
			var m mrqManifest
			if json.Unmarshal([]byte(res), &m) != nil {
				t.Fatal(res)
			}
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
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
				if h.Name == "render.json" && isolatedBundleDigest(data) != m.Plan {
					t.Fatal("plan mismatch")
				}
				writeMRQFile(t, project, h.Name, string(data))
			}
			exe := filepath.Join(dir, tc)
			stub := `#!/usr/bin/env python3
from pathlib import Path
import os,struct,subprocess,sys,time,zlib
assert os.environ.get("TEST_PRIVATE") is None
assert os.environ.get("NAN_EDITOR_INSTALL_MS") is None
case = Path(__file__).name
root = Path(sys.argv[1]).parent
ddc = Path(os.environ["UE-LocalDataCachePath"])/"marker"
frames = root/"Saved/Renders"
assert not frames.exists()
second = ddc.exists()
if second:
    assert ddc.read_text() == "warm"
    if case == "failure":
        print("EXAMPLE_PRIVATE_VALUE",file=sys.stderr)
        sys.exit(1)
    if case == "missing":
        sys.exit(0)
    if case == "symlink":
        frames.symlink_to(root)
        sys.exit(0)
    if case == "repeat":
        import fcntl
        with open("locked","r") as f:
            fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)
else:
    ddc.write_text("warm")
    if case == "repeat":
        proc = subprocess.Popen([sys.executable,"-c","import fcntl,time; f=open('locked','w'); fcntl.flock(f,fcntl.LOCK_EX); print('ok',flush=True); time.sleep(5)"],stdout=subprocess.PIPE)
        assert proc.stdout.readline() == b"ok\n"
if case == "timeout":
    time.sleep(0.65)
queued = second and case == "queue"
if queued:
    assert "-MoviePipelineConfig=/Game/Queue.Queue" in sys.argv and "-game" in sys.argv
else:
    assert sys.argv[2] == "/Game/Maps/Hall" and "-LevelSequence=/Game/Seq/Signal.Signal" in sys.argv
frames.mkdir(parents=True)
def chunk(kind,data):
    return struct.pack(">I",len(data))+kind+data+struct.pack(">I",zlib.crc32(kind+data))
for i in range(1 if queued else 2):
    pixel = 0 if second and case == "duplicate" else i
    data = b"\x89PNG\r\n\x1a\n"+chunk(b"IHDR",struct.pack(">IIBBBBB",64,64,8,2,0,0,0))
    data += chunk(b"IDAT", zlib.compress((b"\x00"+bytes([pixel,12,222])*64)*64))+chunk(b"IEND",b"")
    (frames/f"Signal.{i:04d}.png").write_bytes(data)
`
			if err := os.WriteFile(exe, []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, py, "-I", "-B", "-c", `
import pathlib,runpy,sys,time,types
run = runpy.run_path("main.py")["run"]
exe = pathlib.Path(sys.argv[1])
if exe.name in ("slow-final", "slow-first"):
    # Advance only the launcher clock during collection. Final validation
    # may finish after timeout, but another editor launch must still fail.
    original = run.__globals__["collect"]
    calls = 0
    def collect(*args):
        global calls
        calls += 1
        if calls == (2 if exe.name == "slow-final" else 1):
            run.__globals__["time"] = types.SimpleNamespace(monotonic=lambda: time.monotonic()+86400)
        return original(*args)
    run.__globals__["collect"] = collect
run(exe)
`, exe)
			cmd.Dir = project
			ms := "321"
			if tc == "queue" {
				ms = "999999999 EXAMPLE_PRIVATE_VALUE"
			}
			cmd.Env = append(os.Environ(), "TEST_PRIVATE=1", "NAN_EDITOR_INSTALL_MS="+ms)
			if out, e := cmd.CombinedOutput(); e != nil || len(out) > 0 {
				t.Fatal(e, string(out))
			}
			result := filepath.Join(dir, "output.bin")
			receipt, verifyErr := verifyUnreal(t.Context(), result, m.Plan, false)
			z, e := zip.OpenReader(result)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = z.Close() }()
			log, e := fs.ReadFile(&z.Reader, "engine.log")
			if e != nil || bytes.Contains(log, []byte("EXAMPLE_PRIVATE_VALUE")) {
				t.Fatal("unsafe log", e)
			}
			if tc == "repeat" || tc == "queue" || tc == "slow-final" {
				if !bytes.Contains(log, []byte("Shot 2 of 2. Editor runtime ")) || bytes.Contains(log, []byte("Editor installation 321 ms.")) != (tc != "queue") {
					t.Fatal("missing or unsafe timing", string(log))
				}
				if verifyErr != nil || receipt.Next != m.Settings.Total || receipt.Frames[0] != receipt.Frames[2] {
					t.Fatal("bad combined result", receipt, verifyErr)
				}
				if _, e := verifyUnreal(t.Context(), result, m.Plan, true); e == nil {
					t.Fatal("global --distinct should reject repeated frames")
				}
				return
			}
			if verifyErr == nil {
				t.Fatal("accepted failed shot")
			}
			if len(z.File) != 2 || !bytes.Contains(log, []byte("Shot 2")) {
				t.Fatal("bad failure report", e, string(log))
			}
		})
	}
}

func TestUnrealEditorDDC(t *testing.T) {
	const pak = "DerivedDataCache/DDC.ddp"
	for _, tc := range []string{"opt-in", "ignored", "empty", "symlink", "hardlink", "directory link", "wrong case", "external", "credential"} {
		t.Run(tc, func(t *testing.T) {
			dir, args := mrqFixture(t)
			path := filepath.Join(dir, pak)
			writeMRQFile(t, dir, "DerivedDataCache/Other.bin", "private")
			switch tc {
			case "symlink", "hardlink":
				link := os.Symlink
				if tc == "hardlink" {
					link = os.Link
				}
				if err := link(filepath.Join(dir, "Content/Film.uasset"), path); err != nil {
					t.Fatal(err)
				}
			case "directory link":
				cache := filepath.Dir(path)
				if err := os.Rename(cache, cache+"2"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(cache+"2", cache); err != nil {
					t.Fatal(err)
				}
				writeMRQFile(t, dir, pak, "cache")
			case "wrong case":
				writeMRQFile(t, dir, "DerivedDataCache/ddc.ddp", "cache")
			case "empty":
				writeMRQFile(t, dir, pak, "")
			case "credential":
				writeMRQFile(t, dir, pak, "-----BEGIN RSA PRIVATE KEY-----")
			case "external":
				elsewhere := t.TempDir()
				writeMRQFile(t, elsewhere, pak, "other project")
				path = filepath.Join(elsewhere, pak)
			default:
				writeMRQFile(t, dir, pak, "cache")
			}
			if tc != "ignored" {
				args = append(args, "--ddc", path)
			}
			res, err := runGPU(t, "", machineNoRequest(t), args...)
			if tc != "ignored" && tc != "opt-in" {
				if err == nil || strings.Contains(err.Error(), dir) {
					t.Fatal("unsafe or empty DDC file", err)
				}
				return
			}
			if err != nil || strings.Contains(res, "Other.bin") || strings.Contains(res, pak) != (tc == "opt-in") {
				t.Fatal("unexpected DDC manifest", err, res)
			}
			if tc == "opt-in" {
				var first, second mrqManifest
				writeMRQFile(t, dir, pak, "newcache")
				args[len(args)-3] = filepath.Join(t.TempDir(), "next.tar")
				next, err := runGPU(t, "", machineNoRequest(t), args...)
				if err != nil || json.Unmarshal([]byte(res), &first) != nil || json.Unmarshal([]byte(next), &second) != nil || first.Plan == second.Plan {
					t.Fatal("plan did not bind DDC bytes", err)
				}
			}
		})
	}
}
