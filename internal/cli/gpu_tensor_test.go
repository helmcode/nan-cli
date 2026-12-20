package cli

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTensorWorkflow(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "confidential.py")
	if err := os.WriteFile(file, []byte("import torch\nprivate_name = torch.tensor([[1, 2]])\nprint(private_name.sum())\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer session" || strings.Contains(string(raw), "private_name") {
			t.Error("wrong request")
		}
		switch calls.Add(1) {
		case 1:
			if r.URL.Path != "/api/gpu/jobs/data" || !sameGPUJSON(string(raw), `[["tensor",[[1,2]]],["sum",0]]`) {
				t.Errorf("plan: %q", raw)
			}
			_, _ = io.WriteString(w, `{"id":"`+gpuID+`"}`)
		case 2:
			if r.URL.RequestURI() != "/api/gpu/jobs/quotes?regions=2" || !sameGPUJSON(string(raw), `{"currency":"eur","billing_mode":"allocation","minutes":5,"spot":true,"job":{"kind":"tensor","data_id":"`+gpuID+`","steps":1,"seed":9}}`) {
				t.Errorf("quote: %q", raw)
			}
			_, _ = io.WriteString(w, `{"currency":"eur","quotes":[{"id":"`+gpuID+`","max_cost_micros":342000,"job":{"kind":"tensor"}}]}`)
		default:
			t.Error("unexpected purchase")
		}
	}
	out, err := runGPU(t, "session", handler, "jobs", "check-tensor", file, "--json")
	if err != nil || !strings.Contains(out, "local_only") || strings.Contains(out, "private_name") || calls.Load() != 0 {
		t.Fatalf("offline %s %v", out, err)
	}
	out, err = runGPU(t, "session", handler, "jobs", "tensor", file, "--spot", "--seed", "9", "--json")
	if err != nil || !strings.Contains(out, gpuID) || calls.Load() != 2 {
		t.Fatalf("request %s %v", out, err)
	}
}

func TestTensorNoExecution(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires python3")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "confidential.py")
	mark := filepath.Join(dir, "marker")
	for _, source := range []string{"import torch\nopen(" + "'" + mark + "', 'w')\n", "import torch\nprint(torch.ones(4096,4096))", "import torch\nprint(torch.ones(3,3))"} {
		if err := os.WriteFile(file, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"jobs", "tensor", file}
		want := "invalid_tensor"
		if strings.Contains(source, "3,3") {
			args = append(args, "--minutes", "4")
			want = "invalid_arguments"
		}
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("network") }, args...)
		if err == nil || gpuFailure(err).Code != want || strings.Contains(out+err.Error(), dir) || strings.Contains(out+err.Error(), "confidential") {
			t.Fatalf("%q %v", out, err)
		}
		if _, e := os.Stat(mark); !os.IsNotExist(e) {
			t.Fatal("executed user code")
		}
	}
}

func TestTensorUnavailableInterpreter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX test shim")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	file := filepath.Join(dir, "input.py")
	if err := os.WriteFile(file, []byte("import torch\nprint(torch.ones(1,1))"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, installed := range []bool{false, true} {
		if installed {
			if err := os.WriteFile(filepath.Join(dir, "python3"), []byte("#!/bin/sh\necho private >&2\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		_, err := compileTensor(t.Context(), file)
		if err == nil || gpuFailure(err).Code != "python_required" || strings.Contains(err.Error(), "private") {
			t.Fatalf("unavailable interpreter: %v", err)
		}
	}
}
