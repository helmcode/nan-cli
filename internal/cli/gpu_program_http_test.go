package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func programHTTPArgs(method, path, out string) []string {
	return []string{"jobs", "isolated", "request", gpuID, "--method", method, "--path", path, "--out", out}
}

func TestGPUProgramRequest(t *testing.T) {
	for _, tc := range []struct {
		method, path, input string
		status              int
		body                []byte
	}{
		{"GET", "/health-1/v_2", "", 200, []byte("private\x1b[2J\x00")},
		{"POST", "/", "", 204, nil},
		{"POST", "/predict", `{"text":"private"}`, 400, []byte("private")},
		{"POST", "/" + strings.Repeat("a", 511), `"` + strings.Repeat("a", (256<<10)-2) + `"`, 599, bytes.Repeat([]byte{0xfc}, 1<<20)},
	} {
		t.Run(fmt.Sprintf("%s%d", tc.method, tc.status), func(t *testing.T) {
			for _, jsonMode := range []bool{false, true} {
				dest := filepath.Join(t.TempDir(), "private.untrusted")
				args := programHTTPArgs(tc.method, tc.path, dest)
				if tc.input != "" {
					args = append(args, "--input", programInput(t, []byte(tc.input)))
				}
				if jsonMode {
					args = append(args, "--json")
				}
				var calls atomic.Int32
				out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					data, _ := io.ReadAll(r.Body)
					want := fmt.Sprintf(`{"method":%q,"path":%q,"body_b64":"%s"}`, tc.method, tc.path, base64.StdEncoding.EncodeToString([]byte(tc.input)))
					if r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/jobs/isolated/"+gpuID+"/http" || !sameGPUJSON(string(data), want) {
						t.Error("wrong request")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"status": tc.status, "body_b64": base64.StdEncoding.EncodeToString(tc.body), "extra": "private"})
				}, args...)
				if err != nil || calls.Load() != 1 || strings.Contains(out, "private") || strings.Contains(out, "cHJpdmF0ZQ") || !strings.Contains(out, fmt.Sprint(tc.status)) {
					t.Fatalf("%v %d %q", err, calls.Load(), out)
				}
				if jsonMode && !sameGPUJSON(out, fmt.Sprintf(`{"id":%q,"status":%d,"output_bytes":%d}`, gpuID, tc.status, len(tc.body))) {
					t.Fatalf("metadata %s", out)
				}
				body, err := os.ReadFile(dest)
				if err != nil || !bytes.Equal(body, tc.body) {
					t.Fatalf("output %d %v", len(body), err)
				}
				if info, err := os.Stat(dest); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
					t.Errorf("permissions %v %v", info, err)
				}
			}
		})
	}
}

func TestGPUProgramRequestRejectsLocal(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "new")
	file := programInput(t, []byte("{}"))
	reject := func(args []string) {
		t.Helper()
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, args...)
		if out != "" || err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	for _, path := range []string{"", "http://host", "//host", "/a//b", "/../", "/one?arg", "/a.b", "/a#x", "/a%20", "/ñ", "/a\n", "/" + strings.Repeat("a", 512)} {
		reject(programHTTPArgs("GET", path, dest))
	}
	for _, method := range []string{"", "PUT", "get", "DELETE"} {
		reject(programHTTPArgs(method, "/", dest))
	}
	for _, path := range []string{"", "-", file} {
		reject(programHTTPArgs("GET", "/", path))
	}
	reject(append(programHTTPArgs("GET", "/", dest), "--input", file))
	for _, path := range []string{"", t.TempDir(), programInput(t, []byte("oops")), programInput(t, []byte{'"', 255, '"'}), programInput(t, []byte(`"`+strings.Repeat("a", 256<<10)+`"`))} {
		reject(append(programHTTPArgs("POST", "/", dest), "--input", path))
	}
}

func TestGPUProgramRequestUnknown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"lost", 504, `{"message":"private"}`}, {"redirect", 307, ""}, {"invalid", 200, "{"}, {"embedded redirect", 200, `{"status":302,"body_b64":""}`}, {"low", 200, `{"status":199,"body_b64":""}`}, {"high", 200, `{"status":600,"body_b64":""}`}, {"missing", 200, `{"status":200}`}, {"bad encoding", 200, `{"status":200,"body_b64":"YQ==\n"}`}, {"oversize", 200, `{"status":200,"body_b64":"` + base64.StdEncoding.EncodeToString(make([]byte, 1<<20+1)) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "private")
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/private")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}, programHTTPArgs("POST", "/", dest)...)
			if calls.Load() != 1 || err == nil || gpuFailure(err).Code != "request_outcome_unknown" || strings.Contains(err.Error(), "private") || out != "" {
				t.Fatalf("%d %v %s", calls.Load(), err, out)
			}
			if files, err := os.ReadDir(filepath.Dir(dest)); err != nil || len(files) != 0 {
				t.Errorf("partial files %v %v", files, err)
			}
		})
	}
}

func TestGPUProgramRequestOutputRace(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "existing")
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if e := os.WriteFile(dest, []byte("existing"), 0o600); e != nil {
			t.Error(e)
		}
		_, _ = io.WriteString(w, `{"status":200,"body_b64":"YQ=="}`)
	}, programHTTPArgs("POST", "/", dest)...)
	if calls.Load() != 1 || err == nil || gpuFailure(err).Code != "output_not_saved" || out != "" {
		t.Fatalf("calls %d, err %v, out %q", calls.Load(), err, out)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "existing" {
		t.Errorf("overwrote destination %q %v", data, err)
	}
}

func TestGPUProgramRequestRejectsSymlink(t *testing.T) {
	input := programInput(t, []byte("{}"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(input, link); err != nil {
		t.Skip(err)
	}
	args := programHTTPArgs("POST", "/", filepath.Join(t.TempDir(), "new"))
	_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, append(args, "--input", link)...)
	if err == nil {
		t.Fatal("symlink input accepted")
	}
}

func TestGPUProgramRequestNotReady(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "result")
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"program_not_ready","message":"private"}`)
	}, programHTTPArgs("GET", "/", dest)...)
	if err == nil || gpuFailure(err).Code != "program_not_ready" || strings.Contains(err.Error(), "private") || out != "" {
		t.Fatalf("err %v, out %q", err, out)
	}
}
