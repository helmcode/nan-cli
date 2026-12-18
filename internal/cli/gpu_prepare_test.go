package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGPUPreparePython(t *testing.T) {
	dir := t.TempDir()
	source := "print(\"private-code-marker\")\n# <safe>&\n"
	input := []byte{0x00, 0x01, 0x02, 0xff, 0x10}
	src := filepath.Join(dir, "private-source-name.py")
	in := filepath.Join(dir, "private-input-name.bin")
	out := filepath.Join(dir, "private-output-name.json")
	if err := os.WriteFile(src, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, input, 0o600); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	handler := func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		t.Error("unexpected network request")
	}
	stdout, err := runGPU(t, "session", handler, "jobs", "prepare-python", src, "--input", in, "--out", out, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("prepare-python contacted the network")
	}
	if strings.Contains(stdout, "private-code-marker") || strings.Contains(stdout, "private-source-name") || strings.Contains(stdout, "private-input-name") || strings.Contains(stdout, "private-output-name") || strings.Contains(stdout, dir) {
		t.Fatalf("output disclosed private data: %q", stdout)
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("output is not JSON: %v: %q", err, stdout)
	}
	if len(result) != 5 || result["local_only"] != true {
		t.Fatalf("unexpected JSON output: %q", stdout)
	}
	for _, key := range []string{"local_only", "sha256", "source_bytes", "input_bytes", "output_bytes"} {
		if _, ok := result[key]; !ok {
			t.Errorf("missing output field %q in %q", key, stdout)
		}
	}

	payload, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(payload, "\r\n") || !bytes.HasSuffix(payload, []byte("}")) {
		t.Fatalf("bundle is not compact without a trailing newline: %q", payload)
	}
	var bundle struct {
		Version  int    `json:"version"`
		Source   string `json:"source"`
		InputB64 string `json:"input_b64"`
	}
	if err := json.Unmarshal(payload, &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.Version != 1 || bundle.Source != source || bundle.InputB64 != base64.StdEncoding.EncodeToString(input) {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}
	var fields map[string]any
	if err := json.Unmarshal(payload, &fields); err != nil || len(fields) != 3 {
		t.Fatalf("bundle has unexpected shape: %s (%v)", payload, err)
	}
	if !strings.HasPrefix(string(payload), `{"version":1,"source":`) || !strings.Contains(string(payload), `,"input_b64":"`) {
		t.Fatalf("bundle is not the exact compact object: %s", payload)
	}
	decoded, err := base64.StdEncoding.DecodeString(bundle.InputB64)
	if err != nil || !bytes.Equal(decoded, input) {
		t.Fatalf("input did not round trip: %x (%v)", decoded, err)
	}

	sum := sha256.Sum256(payload)
	if got := result["sha256"]; got != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %v, want %x", got, sum)
	}
	for key, want := range map[string]int{
		"source_bytes": len(source),
		"input_bytes":  len(input),
		"output_bytes": len(payload),
	} {
		if got := result[key]; got != float64(want) {
			t.Errorf("%s = %v, want %d", key, got, want)
		}
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("output mode = %o, want 0600", info.Mode().Perm())
	}

	humanOut := filepath.Join(dir, "private-human-output.json")
	human, err := runGPU(t, "", handler, "jobs", "prepare-python", src, "--input", in, "--out", humanOut)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(human)
	for _, want := range []string{"no upload", "no rental", "hosted custom code is not yet available", hex.EncodeToString(sum[:]), "source"} {
		if !strings.Contains(lower, want) {
			t.Errorf("human output lacks %q: %q", want, human)
		}
	}
	for _, forbidden := range []string{"private-code-marker", "private-source-name", "private-input-name", "private-output-name", "private-human-output", dir} {
		if strings.Contains(human, forbidden) {
			t.Errorf("human output disclosed %q: %q", forbidden, human)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("prepare-python contacted the network")
	}
}

func TestGPUPreparePythonNoInput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hasInput bool
		body     string
	}{
		{"omitted", false, ""},
		{"empty", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "main.py")
			out := filepath.Join(dir, "bundle.json")
			if err := os.WriteFile(src, []byte("print('ok')\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"jobs", "prepare-python", src, "--out", out, "--json"}
			if tc.hasInput {
				in := filepath.Join(dir, "input.bin")
				if err := os.WriteFile(in, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				args = []string{"jobs", "prepare-python", src, "--input", in, "--out", out, "--json"}
			}
			stdout, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, args...)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			var bundle struct {
				Version  int    `json:"version"`
				Source   string `json:"source"`
				InputB64 string `json:"input_b64"`
			}
			if err := json.Unmarshal(payload, &bundle); err != nil {
				t.Fatal(err)
			}
			if bundle.Version != 1 || bundle.Source != "print('ok')\n" || bundle.InputB64 != "" || !strings.Contains(string(payload), `"input_b64":""`) {
				t.Fatalf("unexpected bundle %s", payload)
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(stdout), &fields); err != nil || fields["input_bytes"] != float64(0) || fields["local_only"] != true {
				t.Fatalf("unexpected output %q (%v)", stdout, err)
			}
		})
	}
}

func TestGPUPreparePythonBounds(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.py")
	in := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(src, bytes.Repeat([]byte("a"), 256<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, bytes.Repeat([]byte{7}, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "bundle.json")
	stdout, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, "jobs", "prepare-python", src, "--input", in, "--out", out, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) > 2<<20 {
		t.Fatalf("bundle exceeded 2 MiB: %d", len(payload))
	}
	if result["source_bytes"] != float64(256<<10) || result["input_bytes"] != float64(1<<20) || result["output_bytes"] != float64(len(payload)) {
		t.Fatalf("unexpected boundary counts: %q", stdout)
	}
}

func TestGPUPreparePythonFailuresArePrivate(t *testing.T) {
	type testCase struct {
		name  string
		setup func(t *testing.T, dir, src, in, out string) []string
	}
	base := []string{"jobs", "prepare-python"}
	makeArgs := func(src, in, out string, useInput bool) []string {
		args := append([]string{}, base...)
		args = append(args, src)
		if useInput {
			args = append(args, "--input", in)
		}
		return append(args, "--out", out, "--json")
	}
	validSource := func(t *testing.T, _, src string) {
		t.Helper()
		if err := os.WriteFile(src, []byte("PRIVATE_CODE_MARKER = 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []testCase{
		{"missing source", func(_ *testing.T, _, src, in, out string) []string { return makeArgs(src, in, out, false) }},
		{"empty source", func(t *testing.T, _, src, in, out string) []string {
			if err := os.WriteFile(src, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"NUL source", func(t *testing.T, _, src, in, out string) []string {
			if err := os.WriteFile(src, []byte("PRIVATE_CODE_MARKER\x00"), 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"invalid UTF-8 source", func(t *testing.T, _, src, in, out string) []string {
			if err := os.WriteFile(src, []byte{0xff, 0xfe, 'x'}, 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"oversize source", func(t *testing.T, _, src, in, out string) []string {
			if err := os.WriteFile(src, bytes.Repeat([]byte("a"), 256<<10+1), 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"oversize input", func(t *testing.T, dir, src, in, out string) []string {
			validSource(t, dir, src)
			if err := os.WriteFile(in, bytes.Repeat([]byte{1}, 1<<20+1), 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, true)
		}},
		{"oversize total", func(t *testing.T, _, src, in, out string) []string {
			if err := os.WriteFile(src, bytes.Repeat([]byte{1}, 180<<10), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(in, bytes.Repeat([]byte{2}, 1<<20), 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, true)
		}},
		{"source directory", func(t *testing.T, _, src, in, out string) []string {
			if err := os.Mkdir(src, 0o700); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"source symlink", func(t *testing.T, dir, src, in, out string) []string {
			target := filepath.Join(dir, "target.py")
			validSource(t, dir, target)
			if err := os.Symlink(target, src); err != nil {
				t.Skip(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"source FIFO", func(t *testing.T, _, src, in, out string) []string {
			if testing.Short() || runtime.GOOS == "windows" {
				t.Skip("FIFO needs Unix")
			}
			mkfifo, err := exec.LookPath("mkfifo")
			if err != nil {
				t.Skip("mkfifo unavailable")
			}
			if out, err := exec.CommandContext(t.Context(), mkfifo, src).CombinedOutput(); err != nil {
				t.Fatalf("mkfifo: %v: %s", err, out)
			}
			return makeArgs(src, in, out, false)
		}},
		{"missing input", func(t *testing.T, dir, src, in, out string) []string {
			validSource(t, dir, src)
			return makeArgs(src, in, out, true)
		}},
		{"existing output", func(t *testing.T, dir, src, in, out string) []string {
			validSource(t, dir, src)
			if err := os.WriteFile(out, []byte("existing"), 0o600); err != nil {
				t.Fatal(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"output symlink", func(t *testing.T, dir, src, in, out string) []string {
			validSource(t, dir, src)
			target := filepath.Join(dir, "private-target")
			if err := os.Symlink(target, out); err != nil {
				t.Skip(err)
			}
			return makeArgs(src, in, out, false)
		}},
		{"missing out", func(t *testing.T, dir, src, _, _ string) []string {
			validSource(t, dir, src)
			return []string{"jobs", "prepare-python", src, "--json"}
		}},
		{"empty out", func(t *testing.T, dir, src, _, _ string) []string {
			validSource(t, dir, src)
			return []string{"jobs", "prepare-python", src, "--out", "", "--json"}
		}},
		{"empty input flag", func(t *testing.T, dir, src, _, out string) []string {
			validSource(t, dir, src)
			return []string{"jobs", "prepare-python", src, "--input", "", "--out", out, "--json"}
		}},
		{"unwritable output", func(t *testing.T, dir, src, in, out string) []string {
			validSource(t, dir, src)
			return makeArgs(src, in, out, false)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "private-source-name.py")
			in := filepath.Join(dir, "private-input-name.bin")
			out := filepath.Join(dir, "private-output-name.json")
			if tc.name == "unwritable output" {
				out = filepath.Join(dir, "missing-dir", "private-output-name.json")
			}

			args := tc.setup(t, dir, src, in, out)
			var calls atomic.Int32
			stdout, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) {
				calls.Add(1)
				t.Error("unexpected network request")
			}, args...)
			if err == nil || stdout != "" {
				t.Fatalf("expected safe failure, stdout %q, error %v", stdout, err)
			}
			if calls.Load() != 0 {
				t.Fatal("failed command contacted the network")
			}
			message := err.Error()
			for _, forbidden := range []string{
				"PRIVATE_CODE_MARKER", "PRIVATE_INPUT_MARKER",
				"private-source-name", "private-input-name", "private-output-name", "private-target", dir,
			} {
				if strings.Contains(message, forbidden) {
					t.Errorf("error disclosed %q: %q", forbidden, message)
				}
			}
			if diag := gpuFailure(err); diag.Message == "" || strings.Contains(diag.Message, dir) || strings.Contains(diag.Message, "PRIVATE") {
				t.Errorf("unsafe diagnostic: %+v", diag)
			}
			switch {
			case tc.name == "existing output":
				data, readErr := os.ReadFile(out)
				if readErr != nil || string(data) != "existing" {
					t.Errorf("existing output changed: %q (%v)", data, readErr)
				}
			case tc.name == "output symlink":
				if _, statErr := os.Lstat(out); statErr != nil {
					t.Errorf("output symlink changed: %v", statErr)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "private-target")); !os.IsNotExist(statErr) {
					t.Errorf("output symlink target was created: %v", statErr)
				}
			case tc.name != "unwritable output":
				if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
					t.Errorf("failure left output behind: %v", statErr)
				}
			}
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".nan-gpu-") {
					t.Errorf("failure left temporary file %q", entry.Name())
				}
			}
		})
	}
}

func TestGPUPreparePythonMissingFlagValues(t *testing.T) {
	cases := [][]string{
		{"jobs", "prepare-python", "main.py", "--out", "--json"},
		{"jobs", "prepare-python", "main.py", "--input", "--out", "result.json"},
		{"jobs", "prepare-python", "main.py", "--out", "--input", "record.bin"},
		{"jobs", "prepare-python", "--input", "--out", "out.json", "main.py"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			if err := os.WriteFile("main.py", []byte("print('ok')\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, args...)
			if err == nil || stdout != "" {
				t.Fatalf("missing flag value accepted: %q %v", stdout, err)
			}
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, entry := range entries {
				if entry.Name() != "main.py" {
					t.Errorf("unexpected file created: %q", entry.Name())
				}
			}
		})
	}
}

func TestGPUPreparePythonNoAuthNoPythonNoNetwork(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "python-ran")
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"python", "python3"} {
		script := "#!/bin/sh\necho ran > '" + marker + "'\nexit 99\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("NAN_TOKEN", "nan_pat_should_not_be_used")
	t.Setenv("HOME", filepath.Join(dir, "no-home"))
	src := filepath.Join(dir, "main.py")
	out := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(src, []byte("print('ok')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	stdout, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		t.Error("unexpected network request")
	}, "jobs", "prepare-python", src, "--out", out, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("prepare-python sent a request without a session")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Python was executed: %v", err)
	}
	if !strings.Contains(stdout, `"local_only": true`) {
		t.Fatalf("unexpected output: %q", stdout)
	}
}

func TestGPUPreparePythonHelp(t *testing.T) {
	cmd := newGPUCmd(func() *app { return nil })
	found, _, err := cmd.Find([]string{"jobs", "prepare-python"})
	if err != nil || found == nil || found.Name() != "prepare-python" {
		t.Fatalf("command not registered: %v", err)
	}
	text := strings.ToLower(found.Short + "\n" + found.Long + "\n" + found.Example)
	for _, want := range []string{"local", "upload", "rental", "hosted custom code", "not yet available"} {
		if !strings.Contains(text, want) {
			t.Errorf("help lacks %q: %q", want, text)
		}
	}
	if strings.Contains(found.Long, "\u2014") {
		t.Error("help contains an em-dash")
	}
}
