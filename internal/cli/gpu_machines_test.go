package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

const (
	machineAPI       = "/api/gpu/machines"
	machineCapsJSON  = `{"version":1,"available":true,"runtime":"pytorch-v1","min_minutes":15,"max_minutes":120,"part_bytes":8388608,"project_bytes":536870912,"output_bytes":536870912,"checkpoint_bytes":134217728}`
	machineQuoteJSON = `{"quote_id":"` + gpuID + `","runtime":"pytorch-v1","sha256":"` + gpuIsolatedBundleSHA + `","minutes":120,"collection_seconds":600,"gpu":"RTX 4090","region":"Europe","hourly_micros":450000,"max_micros":1252500,"expires_at":"2030-01-01T10:00:00Z"}`
	machineJSON      = `{"id":"` + gpuID + `","project_id":"` + gpuID + `","quote_id":"` + gpuID + `","sha256":"` + gpuIsolatedBundleSHA + `","minutes":120,"gpu":"RTX 4090","region":"Europe","status":"ready","phase":"running","failure_code":"","cost_micros":100,"max_micros":1252500}`
)

func machineNoRequest(t *testing.T) http.HandlerFunc {
	return func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
}

func machinePackFixture(t *testing.T, data []byte) (string, []byte) {
	t.Helper()
	dir, archive := t.TempDir(), filepath.Join(t.TempDir(), "project.tar")
	for path, body := range map[string][]byte{"main.py": []byte("print('private-code')"), "sub/d.bin": data, "sub.bin": []byte("test")} {
		name := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runGPU(t, "", machineNoRequest(t), "machines", "pack", dir, "--out", archive, "--json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "pack", out, "main.py", "sub/d.bin", "sub.bin", isolatedBundleDigest(raw), "local_only")
	if strings.Contains(out, "private-code") || strings.Contains(out, dir) {
		t.Fatalf("leak: %s", out)
	}
	return archive, raw
}

func TestGPUMachinePack(t *testing.T) {
	_, a := machinePackFixture(t, []byte("data"))
	_, b := machinePackFixture(t, []byte("data"))
	if !bytes.Equal(a, b) {
		t.Error("expected deterministic archive")
	}
	r := tar.NewReader(bytes.NewReader(a))
	for _, name := range []string{"main.py", "sub.bin", "sub/d.bin"} {
		h, err := r.Next()
		if err != nil || h.Name != name || h.Format != tar.FormatUSTAR || h.Typeflag != tar.TypeReg || h.Mode != 0o600 || h.ModTime.Unix() != 0 {
			t.Fatalf("header %+v err %v", h, err)
		}
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("end %v", err)
	}
}

func TestGPUMachineUnsafePack(t *testing.T) {
	for _, bad := range []string{"missing", "empty", "symlink", "hardlink", "invalid path", ".env", "priv.pem", "id_ed25519", "credentials.json", "oversize", "secret"} {
		t.Run(bad, func(t *testing.T) {
			dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "project.tar")
			main := filepath.Join(dir, "main.py")
			if bad != "missing" {
				if err := os.WriteFile(main, []byte("pass"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			switch bad {
			case "missing":
			case "empty":
				err = os.Truncate(main, 0)
			case "symlink":
				err = os.Symlink(main, filepath.Join(dir, "other"))
			case "hardlink":
				err = os.Link(main, filepath.Join(dir, "other"))
			case "oversize":
				err = os.Truncate(main, 512<<20)
			case "secret":
				err = os.WriteFile(main, []byte("-----BEGIN PRIVATE KEY-----"), 0o600)
			default:
				err = os.WriteFile(filepath.Join(dir, bad), []byte("private-data"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := runGPU(t, "", machineNoRequest(t), "machines", "pack", dir, "--out", dst, "--json")
			if err == nil || out != "" {
				t.Fatalf("accepted unsafe pack %s", out)
			}
			if _, err := os.Lstat(dst); !os.IsNotExist(err) {
				t.Error("left an unsafe archive")
			}
		})
	}
}

func TestGPUMachineUploadAndResume(t *testing.T) {
	archive, raw := machinePackFixture(t, make([]byte, api.GPUChunkSize))
	sha := isolatedBundleDigest(raw)
	var calls atomic.Int32
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("wrong credentials")
		}
		cursor := 0
		complete := false
		switch n := calls.Add(1); n {
		case 1, 7:
			if r.URL.Path != machineAPI+"/capabilities" {
				t.Error("missing preflight")
			}
			_, _ = io.WriteString(w, machineCapsJSON)
			return
		case 2:
			body, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || r.URL.Path != machineAPI+"/projects" || !sameGPUJSON(string(body), fmt.Sprintf(`{"sha256":"%s","bytes":%d,"accept_external":true}`, sha, len(raw))) {
				t.Error("wrong create request")
			}
		case 3, 4, 5, 6, 9:
			i := 0
			if n != 3 {
				i = 1
			}
			body, _ := io.ReadAll(r.Body)
			cursor = min((i+1)*api.GPUChunkSize, len(raw))
			if r.Method != "PUT" || r.URL.Path != machineAPI+"/projects/"+gpuID+fmt.Sprintf("/parts/%d", i) || !bytes.Equal(body, raw[i*api.GPUChunkSize:cursor]) {
				t.Error("part mismatch")
			}
			if n >= 4 && n <= 6 {
				w.WriteHeader(503)
				return
			}
		case 8:
			if r.Method != "GET" || r.URL.Path != machineAPI+"/projects/"+gpuID {
				t.Error("wrong resume request")
			}
			cursor = api.GPUChunkSize
		case 10:
			if r.Method != "POST" || r.URL.Path != machineAPI+"/projects/"+gpuID+"/finish" {
				t.Error("wrong finish request")
			}
			cursor = len(raw)
			complete = true
		default:
			t.Errorf("unexpected request %d", n)
		}
		_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":%t}`, gpuID, sha, len(raw), cursor, complete)
	}
	args := []string{"machines", "upload", archive, "--sha256", sha, "--accept-external", "--json"}
	out, err := runGPU(t, "session", serve, args...)
	if err == nil || out != "" || !strings.Contains(gpuFailure(err).Message, "--resume "+gpuID) {
		t.Fatalf("missing resume hint %q %v", out, err)
	}
	out, err = runGPU(t, "session", serve, append(args, "--resume", gpuID)...)
	if err != nil || calls.Load() != 10 || !strings.Contains(out, gpuID) {
		t.Fatalf("resume failed %q %v", out, err)
	}
}

func TestGPUMachineRejectUnsafeUpload(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	for _, tc := range []struct {
		caps  string
		flags []string
	}{
		{"", nil},
		{"", []string{"--sha256", isolatedBundleDigest(raw)}},
		{strings.Replace(machineCapsJSON, "true", "false", 1), []string{"--sha256", isolatedBundleDigest(raw), "--accept-external"}},
		{machineCapsJSON, []string{"--sha256", gpuIsolatedBundleSHA, "--accept-external"}},
	} {
		serve := func(w http.ResponseWriter, r *http.Request) {
			if tc.caps == "" || r.URL.Path != machineAPI+"/capabilities" {
				t.Errorf("unexpected request %s", r.URL.Path)
			}
			_, _ = io.WriteString(w, tc.caps)
		}
		if _, err := runGPU(t, "session", serve, append([]string{"machines", "upload", archive}, tc.flags...)...); err == nil {
			t.Error("accepted invalid upload")
		}
	}
}

func TestGPUMachineLifecycle(t *testing.T) {
	blenderQuote := strings.Replace(machineQuoteJSON, "pytorch-v1", "blender-4.5-v1", 1)
	blenderCmd := "quote " + gpuID + " --minutes 120 --runtime blender-4.5-v1"
	blenderRequest := `{"project_id":"` + gpuID + `","minutes":120,"runtime":"blender-4.5-v1"`
	for _, tc := range []struct{ args, method, path, request, response string }{
		{"capabilities", "GET", "/capabilities", "", machineCapsJSON},
		{"quote " + gpuID + " --minutes 120 --runtime pytorch-v1", "POST", "/quote", `{"project_id":"` + gpuID + `","minutes":120}`, machineQuoteJSON},
		{blenderCmd, "POST", "/quote", blenderRequest + "}", blenderQuote},
		{blenderCmd + " --resume " + gpuID, "POST", "/quote", blenderRequest + `,"resume_id":"` + gpuID + `"}`, blenderQuote[:len(blenderQuote)-1] + `,"checkpoint_sha256":"` + gpuIsolatedBundleSHA + `"}`},
		{"quote " + gpuID + " --minutes 120", "POST", "/quote", `{"project_id":"` + gpuID + `","minutes":120}`, machineQuoteJSON},
		{"quote " + gpuID + " --minutes 120 --resume " + gpuID, "POST", "/quote", `{"project_id":"` + gpuID + `","minutes":120,"resume_id":"` + gpuID + `"}`, machineQuoteJSON[:len(machineQuoteJSON)-1] + `,"checkpoint_sha256":"` + gpuIsolatedBundleSHA + `"}`},
		{"start " + gpuID + " --max-micros 1252500", "POST", "/start", `{"quote_id":"` + gpuID + `","max_micros":1252500}`, machineJSON},
		{"get " + gpuID, "GET", "/" + gpuID, "", machineJSON},
		{"stop " + gpuID, "POST", "/" + gpuID + "/stop", "{}", strings.Replace(machineJSON, "ready", "stopping", 1)},
		{"list", "GET", "", "", `{"machines":[` + machineJSON + `]}`},
	} {
		t.Run(tc.args, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if r.Method != tc.method || r.URL.Path != machineAPI+tc.path || string(raw) != tc.request && !sameGPUJSON(string(raw), tc.request) {
					t.Errorf("request %s %s %s", r.Method, r.URL.Path, raw)
				}
				_, _ = io.WriteString(w, `{"untrusted":"private",`+tc.response[1:])
			}
			for _, jsonMode := range []bool{false, true} {
				args := strings.Fields("machines " + tc.args)
				if jsonMode {
					args = append(args, "--json")
				}
				out, err := runGPU(t, "session", serve, args...)
				if strings.HasPrefix(tc.args, blenderCmd) && !strings.Contains(out, "blender-4.5-v1") {
					t.Errorf("missing quoted runtime: %s", out)
				}
				if err != nil || out == "" || strings.Contains(out, "private") || jsonMode && !sameGPUJSON(out, tc.response) {
					t.Fatalf("output %s err %v", out, err)
				}
			}
		})
	}
}

func TestGPUMachineStartUnknown(t *testing.T) {
	for _, response := range []string{"", "invalid", strings.Replace(machineJSON, "1252500", "1252501", 1), strings.Replace(machineJSON, "running", "bogus", 1)} {
		var calls atomic.Int32
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			if response == "" {
				w.WriteHeader(504)
			}
			_, _ = io.WriteString(w, response)
		}, "machines", "start", gpuID, "--max-micros", "1252500", "--json")
		if err == nil || gpuFailure(err).Code != "start_outcome_unknown" || calls.Load() != 1 || out != "" {
			t.Errorf("%s %v", out, err)
		}
	}
	for _, args := range []string{"start " + gpuID, "start " + gpuID + " --max-micros -1", "quote " + gpuID + " --minutes 481", "quote " + gpuID + " --minutes 15 --resume x", "get bad", "stop bad"} {
		if _, err := runGPU(t, "session", machineNoRequest(t), strings.Fields("machines "+args)...); err == nil {
			t.Error("accepted " + args)
		}
	}
}

func TestGPUMachineDownload(t *testing.T) {
	data := []byte("private-output")
	for _, kind := range []string{"output", "checkpoint"} {
		for _, mode := range []string{"ok", "truncated", "wrong-digest", "missing", "wrong-type"} {
			outPath := filepath.Join(t.TempDir(), "file")
			serve := func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case machineAPI + "/" + gpuID:
					if mode == "missing" {
						_, _ = io.WriteString(w, machineJSON)
						return
					}
					_, _ = fmt.Fprintf(w, `%s,"%s":{"id":"%s","bytes":%d,"sha256":"%s","expires_at":"2030-01-01T10:00:00Z"}}`, machineJSON[:len(machineJSON)-1], kind, gpuID, len(data), isolatedBundleDigest(data))
				case machineAPI + "/" + gpuID + "/files/" + gpuID + "/parts/0":
					if mode != "wrong-type" {
						w.Header().Set("Content-Type", "application/octet-stream")
					}
					switch mode {
					case "truncated":
						_, _ = w.Write(data[:2])
					case "wrong-digest":
						_, _ = w.Write(make([]byte, len(data)))
					default:
						_, _ = w.Write(data)
					}
				default:
					t.Error("wrong file request")
				}
			}
			out, err := runGPU(t, "session", serve, "machines", kind, gpuID, "--out", outPath, "--json")
			raw, readErr := os.ReadFile(outPath)
			if mode == "ok" {
				if err != nil || !bytes.Equal(raw, data) || !json.Valid([]byte(out)) || strings.Contains(out, "private-output") {
					t.Fatalf("%s %v", out, err)
				}
			} else if err == nil || !os.IsNotExist(readErr) {
				t.Errorf("published bad download: %s %v", out, err)
			}
		}
	}
}

func TestGPUMachineApprovalErrors(t *testing.T) {
	for code, hint := range map[string]string{
		"spend_limit_required":  "--max-micros",
		"quote_type_mismatch":   "machines quote",
		"capacity_busy":         "busy",
		"isolation_unavailable": "machines capabilities",
		"endpoint_limit":        "shared rental limit",
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(409)
			_, _ = fmt.Fprintf(w, `{"error":"%s","detail":"private-value"}`, code)
		}, "machines", "start", gpuID, "--max-micros", "1", "--json")
		if err == nil || out != "" || gpuFailure(err).Code != code || !strings.Contains(gpuFailure(err).Message, hint) || strings.Contains(err.Error(), "private-value") {
			t.Errorf("bad error for %s: %v", code, err)
		}
		if code == "endpoint_limit" && err != nil {
			wantAll(t, code, gpuFailure(err).Message, "nan gpu machines list", "nan gpu jobs isolated list", "nan gpu jobs ls", "nan gpu status")
		}
	}
}

func TestGPUMachineUploadRejectsArchiveTail(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	for _, tampered := range [][]byte{raw[:len(raw)-512], append(bytes.Clone(raw), make([]byte, 512)...)} {
		if err := os.WriteFile(archive, tampered, 0o600); err != nil {
			t.Fatal(err)
		}
		serve := func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != machineAPI+"/capabilities" {
				t.Error("transferred unverified data")
			}
			_, _ = io.WriteString(w, machineCapsJSON)
		}
		if _, err := runGPU(t, "session", serve, "machines", "upload", archive, "--sha256", isolatedBundleDigest(tampered), "--accept-external"); err == nil {
			t.Fatal("accepted noncanonical tar")
		}
	}
}

func TestGPUMachineQuoteTerms(t *testing.T) {
	for _, s := range []string{"15", "120"} {
		quote := strings.Replace(machineQuoteJSON, `"minutes":120`, `"minutes":`+s, 1)
		if s == "15" {
			quote = strings.Replace(quote, "1252500", "465000", 1)
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, quote) }, "machines", "quote", gpuID, "--minutes", s)
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, "quote", out, "600 seconds", "45 min", "2 min", "failure", "last confirmed checkpoint", "--max-micros")
	}
	for _, bad := range []string{strings.Replace(machineQuoteJSON, "600", "0", 1), strings.Replace(machineQuoteJSON, "1252500", "1252501", 1), strings.Replace(machineQuoteJSON, "RTX 4090", "Bearer token", 1)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bad) }, "machines", "quote", gpuID, "--minutes", "120", "--json")
		if err == nil || out != "" {
			t.Error("bad quote accepted")
		}
	}
}

func TestGPUMachineLongRental(t *testing.T) {
	for _, minutes := range []string{"120", "480", "481"} {
		response := strings.Replace(machineCapsJSON, `"max_minutes":120`, `"max_minutes":`+minutes, 1)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, response) }, "machines", "capabilities", "--json")
		if minutes == "481" {
			if err == nil {
				t.Error("accepted unsupported duration")
			}
			continue
		}
		if err != nil || !sameGPUJSON(out, response) {
			t.Fatalf("bad capabilities %s %v", out, err)
		}
	}
	quote := strings.NewReplacer(`"minutes":120`, `"minutes":480`, `"max_micros":1252500`, `"max_micros":3952500`).Replace(machineQuoteJSON)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, quote) }, "machines", "quote", gpuID, "--minutes", "480")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "8h quote", out, "28200", "3952500")
}

func TestGPUMachineWait(t *testing.T) {
	for _, state := range []string{"stopped", "failed"} {
		response := strings.NewReplacer(`"minutes":120`, `"minutes":480`, `"status":"ready"`, `"status":"`+state+`"`, `"phase":"running"`, `"phase":"failed"`).Replace(machineJSON)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != machineAPI+"/"+gpuID {
				t.Error("expected a read-only request")
			}
			_, _ = io.WriteString(w, response)
		}, "machines", "wait", gpuID, "--timeout", "9h", "--json")
		if err != nil || !sameGPUJSON(out, response) {
			t.Fatalf("wait %s %v", out, err)
		}
	}
	for _, args := range []string{"", "--timeout 0", "--timeout -1s"} {
		if _, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "wait", gpuID}, strings.Fields(args)...)...); err == nil {
			t.Error("unbounded wait accepted")
		}
	}
}

func TestGPUMachineWaitReadOnly(t *testing.T) {
	for _, mode := range []string{"timeout", "failure", "invalid"} {
		var calls atomic.Int32
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "GET" || r.URL.Path != machineAPI+"/"+gpuID {
				t.Error("issued mutation")
			}
			switch mode {
			case "failure":
				w.WriteHeader(503)
				_, _ = io.WriteString(w, `{"error":"private-error"}`)
			case "invalid":
				_, _ = io.WriteString(w, `{"id":"private-id"}`)
			default:
				_, _ = io.WriteString(w, machineJSON)
			}
		}, "machines", "wait", gpuID, "--timeout", "200ms", "--json")
		if err == nil || out != "" || calls.Load() != 1 || !strings.Contains(gpuFailure(err).Message, "does not cancel") || strings.Contains(gpuFailure(err).Message, "private") {
			t.Errorf("%s %q %v", mode, out, err)
		}
		if mode == "timeout" && gpuFailure(err).Code != "wait_timeout" {
			t.Error("wrong wait timeout code")
		}
	}
}

func TestGPUMachineWaitPoll(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		count := 0
		poll := func(_ context.Context) (machineRun, error) {
			count++
			if cancelled {
				cancel()
			}
			if count == 1 {
				return machineRun{Status: "stopping", Phase: "done"}, nil
			}
			return machineRun{Status: "stopped"}, nil
		}
		m, err := waitForMachine(ctx, gpuID, time.Millisecond, poll)
		cancel()
		if cancelled {
			if err == nil || gpuFailure(err).Code != "wait_cancelled" || count != 1 {
				t.Errorf("%v count %d", err, count)
			}
		} else if err != nil || m.Status != "stopped" || count != 2 {
			t.Errorf("%v %v %d", m, err, count)
		}
	}
}

func TestGPUMachineStopUnknown(t *testing.T) {
	for _, status := range []int{504, 200} {
		for _, jsonMode := range []bool{false, true} {
			args := []string{"machines", "stop", gpuID}
			if jsonMode {
				args = append(args, "--json")
			}
			var calls atomic.Int32
			_, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "{}")
			}, args...)
			if err == nil {
				t.Fatal("unconfirmed stop accepted")
			}
			diagnostic := gpuFailure(err)
			if calls.Load() != 1 || diagnostic.Code != "stop_outcome_unknown" || !strings.Contains(diagnostic.Message, "nan gpu machines get "+gpuID) || !strings.Contains(diagnostic.Message, "billing") {
				t.Fatal(diagnostic)
			}
		}
	}
}

func TestGPUMachineRejectedPart(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	sha := isolatedBundleDigest(raw)
	for _, status := range []int{400, 401, 403, 409} {
		_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case machineAPI + "/capabilities":
				_, _ = io.WriteString(w, machineCapsJSON)
			case machineAPI + "/projects":
				_, _ = fmt.Fprintf(w, `{"id":"%s","bytes":%d,"sha256":"%s","uploaded_bytes":0,"complete":false}`, gpuID, len(raw), sha)
			case machineAPI + "/projects/" + gpuID + "/parts/0":
				w.WriteHeader(status)
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}, "machines", "upload", archive, "--sha256", sha, "--accept-external", "--json")
		if err == nil || gpuFailure(err).Code == "upload_interrupted" {
			t.Fatal(status, err)
		}
		if status == 401 && (gpuFailure(err).Code != "session_expired" || gpuFailure(err).Status != 401 || !strings.Contains(gpuFailure(err).Message, "--resume "+gpuID) || !strings.Contains(err.Error(), "nan auth login")) {
			t.Error("expired upload lost project ID")
		}
	}
}

func TestGPUMachineStagingBudget(t *testing.T) {
	quote := strings.Replace(machineQuoteJSON, `"collection_seconds":600`, `"collection_seconds":780`, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, quote) }, "machines", "quote", gpuID, "--minutes", "120")
	if err != nil {
		t.Error(err)
	} else {
		wantAll(t, "new quote", out, "6420 seconds", "780 seconds", "8 seconds", "60 seconds")
	}
	for _, minimum := range []string{"26", "14", "481", `"private"`, "15", "0"} {
		_, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(409)
			_, _ = fmt.Fprintf(w, `{"error":"minutes_too_short","min_minutes":%s,"text":"private"}`, minimum)
		}, "machines", "quote", gpuID, "--minutes", "15", "--json")
		if err == nil {
			t.Fatal("missing error")
		}
		d := gpuFailure(err)
		raw, _ := json.Marshal(d)
		if strings.Contains(string(raw), "private") {
			t.Fatal("echoed server detail")
		}
		if minimum == "26" {
			if d.Code != "minutes_too_short" || d.Status != 409 || !strings.Contains(err.Error(), "--minutes 26") || !bytes.Contains(raw, []byte(`"min_minutes":26`)) {
				t.Errorf("missing actionable minimum: %s %v", raw, err)
			}
		} else if bytes.Contains(raw, []byte("min_minutes")) {
			t.Errorf("unsafe minimum %s", raw)
		}
	}
}

func TestGPUMachineCheckpointWarnings(t *testing.T) {
	for _, limited := range []string{"true", "false"} {
		saved := "2026-12-24T11:02:03Z"
		record := strings.NewReplacer(`"ready"`, `"failed"`, `"running"`, `"failed"`).Replace(strings.TrimSuffix(machineJSON, "}")) + `,"checkpoint_limited":` + limited + `,"checkpoint":{"id":"` + gpuID + `","sha256":"` + gpuIsolatedBundleSHA + `","bytes":123,"saved_at":"` + saved + `","expires_at":"2026-12-25T11:02:03Z"}}`
		for _, cmd := range []string{"get " + gpuID, "list", "wait " + gpuID + " --timeout 1s", "stop " + gpuID} {
			body := record
			if cmd == "list" {
				body = `{"machines":[` + body + `]}`
			}
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
			args := strings.Fields("machines " + cmd)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil || !strings.Contains(out, saved) || strings.Contains(out, "Checkpoint collection limited") != (limited == "true") {
				t.Errorf("%s unexpected checkpoint %q %v", cmd, out, err)
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, body) {
				t.Errorf("checkpoint metadata dropped on %s", cmd)
			}
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, strings.Replace(record, saved, "private", 1))
		}, "machines", "get", gpuID, "--json")
		if err == nil || out != "" {
			t.Error("accepted invalid checkpoint saved_at")
		}
	}
}

func TestGPUMachineFailureHints(t *testing.T) {
	for code, hint := range map[string]string{"time_limit": "duration", "memory_limit": "memory", "nonzero_exit": "main.py", "output_missing": "/tmp/output.bin", "output_too_large": "512 MiB", "staging_timeout": "staging", "execution_failed": "runtime", "collection_failed": "the result could not be saved"} {
		record := strings.NewReplacer(`"ready"`, `"failed"`, `"running"`, `"failed"`, `"failure_code":""`, `"failure_code":"`+code+`"`).Replace(machineJSON)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, record) }, "machines", "get", gpuID)
		if code == "collection_failed" {
			wantAll(t, code, out, "program finished", "last confirmed checkpoint", "Do not resume automatically")
		}
		if err != nil || !strings.Contains(out, hint) || strings.Contains(out, "--resume") {
			t.Errorf("bad guidance for %s: %s %v", code, out, err)
		}
	}
}

func TestGPUMachineWaitTransient(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503, 504, 400} {
		for _, recoverable := range []bool{false, true} {
			calls := 0
			poll := func(_ context.Context) (machineRun, error) {
				calls++
				if recoverable && calls == 3 {
					return machineRun{Status: "stopped"}, nil
				}
				return machineRun{}, &api.Error{Status: status}
			}
			m, err := waitForMachine(t.Context(), gpuID, time.Millisecond, poll)
			switch {
			case status == 400:
				if err == nil || calls != 1 {
					t.Errorf("retried client rejection %d", calls)
				}
			case recoverable:
				if err != nil || calls != 3 || m.Status != "stopped" {
					t.Errorf("did not recover %v %d", err, calls)
				}
			default:
				if err == nil || calls != 4 {
					t.Errorf("expected three retries, got %d calls", calls)
				}
			}
		}
	}
}

func TestGPUMachinePackSecretFilename(t *testing.T) {
	for _, file := range []string{"main.py", "ngpu_" + strings.Repeat("a", 64)} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte("pass"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte("-----BEGIN PRIVATE KEY-----"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runGPU(t, "", machineNoRequest(t), "machines", "pack", dir, "--out", filepath.Join(t.TempDir(), "out.tar"), "--json")
		if err == nil || out != "" {
			t.Fatal("unsafe pack")
		}
		msg := gpuFailure(err).Message
		if strings.Contains(msg, dir) || strings.Contains(msg, "PRIVATE KEY") || strings.Contains(msg, file) != (file == "main.py") {
			t.Fatal(msg)
		}
	}
}

func TestGPUMachineWaitWarnings(t *testing.T) {
	for _, status := range []int{200, 429, 503} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, strings.TrimSuffix(machineJSON, "}")+`,"checkpoint_limited":true,"guest":"private-guest"}`)
		}, "machines", "wait", gpuID, "--timeout", "250ms")
		want := "Retrying up to three reads"
		if status == 200 {
			want = "Checkpoint collection limited"
		}
		if err == nil || gpuFailure(err).Code != "wait_timeout" || !strings.Contains(out, want) || strings.Contains(out, "private-guest") {
			t.Errorf("status %d: %s %v", status, out, err)
		}
	}
}

func TestGPUMachineExpiredUploadCanResume(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	for _, phase := range []string{"capabilities", "project", "finish"} {
		_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if phase != "capabilities" && r.URL.Path == machineAPI+"/capabilities" {
				_, _ = io.WriteString(w, machineCapsJSON)
				return
			}
			if phase == "finish" && r.URL.Path == machineAPI+"/projects/"+gpuID {
				_, _ = fmt.Fprintf(w, `{"id":"%s","bytes":%d,"sha256":"%s","uploaded_bytes":%d,"complete":false}`, gpuID, len(raw), isolatedBundleDigest(raw), len(raw))
				return
			}
			w.WriteHeader(401)
		}, "machines", "upload", archive, "--sha256", isolatedBundleDigest(raw), "--resume", gpuID, "--accept-external", "--json")
		if err == nil {
			t.Fatal("expected expired session")
		}
		d := gpuFailure(err)
		if d.Status != 401 || d.Code != "session_expired" || d.ProjectID != gpuID || !strings.Contains(d.Message, "--resume "+gpuID) {
			t.Errorf("missing project ID at %s: %+v", phase, d)
		}
	}
}

func TestGPUMachineWaitNetworkErrors(t *testing.T) {
	wrap := func(err error) error {
		return fmt.Errorf("%w: %w", api.ErrUnreachable, &url.Error{Op: "Get", URL: "private-url", Err: err})
	}
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{api.ErrUnreachable, true},
		{wrap(&net.OpError{Op: "read", Err: io.EOF}), true},
		{wrap(&net.DNSError{IsTemporary: true}), true},
		{io.ErrUnexpectedEOF, true},
		{&url.Error{Op: "Get", Err: context.DeadlineExceeded}, true},
		{wrap(&net.DNSError{IsNotFound: true}), true},
		{wrap(x509.UnknownAuthorityError{}), false},
		{wrap(context.Canceled), false},
		{api.ErrSessionExpired, false},
		{api.ErrInvalidGPUResponse, false},
		{machineInvalid(), false},
	} {
		calls := 0
		_, err := waitForMachine(t.Context(), gpuID, time.Millisecond, func(context.Context) (machineRun, error) {
			calls++
			return machineRun{}, tc.err
		})
		want := 1
		if tc.retry {
			want = 4
		}
		if err == nil || calls != want || strings.Contains(err.Error(), "private-url") {
			t.Errorf("%T: expected %d calls, got %d, error %v", tc.err, want, calls, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	_, err := waitForMachine(ctx, gpuID, time.Millisecond, func(context.Context) (machineRun, error) {
		calls++
		cancel()
		return machineRun{}, api.ErrUnreachable
	})
	if err == nil || gpuFailure(err).Code != "wait_cancelled" || calls != 1 {
		t.Errorf("cancellation during transport failure: %v, %d calls", err, calls)
	}
}

func TestGPUMachineWaitReconnect(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		var calls atomic.Int32
		limited := strings.TrimSuffix(machineJSON, "}") + `,"checkpoint_limited":true}`
		done := strings.NewReplacer(`"ready"`, `"stopped"`, `"running"`, `"done"`).Replace(limited)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != machineAPI+"/"+gpuID {
				t.Error("wait must only read status")
			}
			switch calls.Add(1) {
			case 1, 4:
				_, _ = io.WriteString(w, limited)
			case 2:
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, `{"id":`)
			case 3:
				_, _ = io.WriteString(w, strings.Replace(limited, "true", "false", 1))
			default:
				_, _ = io.WriteString(w, done)
			}
		}))
		var out bytes.Buffer
		a := &app{session: &session.Session{Token: "session"}, client: api.New("session", api.WithBaseURL(server.URL)), p: &Printer{out: &out, errOut: &out, width: 100, asJSON: jsonMode}}
		cmd := gpuCommands(func() *app { return a }).machineWait(time.Millisecond)
		cmd.SetArgs([]string{gpuID, "--timeout", "3s"})
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		err := cmd.ExecuteContext(t.Context())
		server.Close()
		if err != nil || calls.Load() != 5 {
			t.Fatalf("reconnect failed after %d calls: %v", calls.Load(), err)
		}
		if jsonMode {
			if !sameGPUJSON(out.String(), done) {
				t.Errorf("changed final JSON: %s", out.String())
			}
		} else if strings.Count(out.String(), "Checkpoint collection limited") != 1 || !strings.Contains(out.String(), "Retrying up to three reads") {
			t.Errorf("unexpected notices: %s", out.String())
		}
	}
}

func TestGPUMachineDiagnosticScope(t *testing.T) {
	_, quote := gpuRefusal(t, "machines quote "+gpuID+" --minutes 15", 409,
		`{"error":"minutes_too_short","min_minutes":26,`+diagnosticPair+`}`)
	if !strings.Contains(quote, `"min_minutes":26`) || strings.Contains(quote, "failure_reason") || strings.Contains(quote, "new_hourly") {
		t.Errorf("unexpected machine quote diagnostic %s", quote)
	}

	_, job := gpuRefusal(t, diagnosticLaunch, 409,
		`{"error":"quote_expired","min_minutes":"private",`+diagnosticPair+`}`)
	if strings.Contains(job, "min_minutes") || !strings.Contains(job, diagnosticPrice) || !strings.Contains(job, diagnosticAmounts) {
		t.Errorf("unexpected managed job diagnostic %s", job)
	}

	if _, err := runGPU(t, "session", machineNoRequest(t), "machines", "start", gpuID, "--max-micros", "123", "--continuous"); err == nil {
		t.Error("machine accepted continuous inference billing")
	}
}

func TestGPUMachineRecoveryIsExplicit(t *testing.T) {
	for _, args := range []string{
		"machines quote " + gpuID + " --minutes 120 --resume " + gpuID + " --recover",
		"machines start " + gpuID + " --max-micros 1252500 --recover",
		"machines start " + gpuID + " --max-micros 1252500 --resume " + gpuID,
		recoverStart + " --resume " + gpuID,
	} {
		if _, err := runGPU(t, "session", machineNoRequest(t), strings.Fields(args)...); err == nil {
			t.Errorf("mixed recovery terms accepted: %s", args)
		}
	}

	// Even a response carrying program replacement fields must never cause a
	// machine wait to follow another ID or request a new rental.
	failed := strings.NewReplacer(`"ready"`, `"failed"`, `"running"`, `"failed"`, `"failure_code":""`, `"failure_code":"interrupted"`).Replace(machineJSON)
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != machineAPI+"/"+gpuID {
			t.Errorf("unexpected recovery request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"recovery":"checkpoint","replacement_id":"`+nextProgram+`",`+failed[1:])
	}, "machines", "wait", gpuID, "--timeout", "1s", "--json")
	if err != nil || calls.Load() != 1 || !sameGPUJSON(out, failed) {
		t.Errorf("machine followed program recovery: %s, %v, %d calls", out, err, calls.Load())
	}
}

func TestGPUMachineRentalLimit(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		valid       bool
	}{
		{"legacy", "", true},
		{"shared", `"max_active_rentals":5,`, true},
		{"invalid", `"max_active_rentals":-1,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := "{" + tc.field + machineCapsJSON[1:]
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, response) }
			out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
			if !tc.valid {
				if err == nil || out != "" {
					t.Fatalf("invalid rental limit accepted: %s %v", out, err)
				}
				return
			}
			if err != nil || !sameGPUJSON(out, response) {
				t.Errorf("unexpected capabilities %s %v", out, err)
			}
			out, err = runGPU(t, "session", serve, "machines", "capabilities")
			if err != nil || strings.Contains(out, "Active rental limit") != (tc.field != "") {
				t.Fatalf("rental limit %s %v", out, err)
			}
			if tc.field != "" {
				wantAll(t, "shared rental limit", out, "limit of 5", "endpoints", "jobs", "stopping")
			}
		})
	}
}

func TestGPUMachineRuntimeCapabilities(t *testing.T) {
	for _, values := range []string{`["pytorch-v1"]`, `["pytorch-v1","blender-4.5-v1"]`, `["blender-4.5-v1","pytorch-v1"]`} {
		response := strings.Replace(machineCapsJSON, `"version":1`, `"version":1,"runtimes":`+values, 1)
		serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, response) }
		out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
		if err != nil || !sameGPUJSON(out, response) {
			t.Errorf("unexpected capabilities %s %v", out, err)
		}
		out, err = runGPU(t, "session", serve, "machines", "capabilities")
		if err != nil || strings.Contains(out, "blender-4.5-v1") != strings.Contains(values, "blender-4.5-v1") {
			t.Errorf("runtime availability for %s: %s %v", values, out, err)
		}
	}
	for _, invalid := range []string{`["pytorch-v1","pytorch-v1"]`, `["blender-4.5-v1"]`, `["pytorch-v1","bad\nescape"]`, `[]`} {
		response := strings.Replace(machineCapsJSON, `"version":1`, `"version":1,"runtimes":`+invalid, 1)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, response) }, "machines", "capabilities", "--json")
		if err == nil || out != "" {
			t.Errorf("bad capabilities %s %v", out, err)
		}
	}
}

func TestGPUMachineRefusesRuntimeFallback(t *testing.T) {
	const runtime = "blender-4.5-v1"
	quote := strings.Replace(machineQuoteJSON, "pytorch-v1", runtime, 1)
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}, "machines", "quote", gpuID, "--minutes", "120", "--runtime", runtime, "--json")
	if err == nil || out != "" || calls.Load() != 1 {
		t.Fatalf("unavailable runtime: output %s error %v requests %d", out, err, calls.Load())
	}
	for _, choice := range []string{"", "image:latest", "blender", "BLENDER-4.5-V1"} {
		_, err := runGPU(t, "session", machineNoRequest(t), "machines", "quote", gpuID, "--minutes", "120", "--runtime", choice)
		if err == nil {
			t.Errorf("accepted %q", choice)
		}
	}
	for _, m := range []struct{ choice, reply string }{{runtime, machineQuoteJSON}, {"pytorch-v1", quote}} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, m.reply) }, "machines", "quote", gpuID, "--minutes", "120", "--runtime", m.choice, "--json")
		if err == nil || out != "" {
			t.Errorf("runtime substitution %s %v", out, err)
		}
	}
}

func TestGPUMachineStartupTiming(t *testing.T) {
	const bill = "2030-01-01T10:00:00.25Z"
	const ready = "2030-01-01T11:01:06.000+01:00"
	timed := strings.TrimSuffix(machineJSON, "}") + `,"billing_started_at":"` + bill + `","ready_at":"` + ready + `"}`
	for _, cmd := range []string{"start " + gpuID + " --max-micros 1252500", "get " + gpuID, "list", "wait " + gpuID + " --timeout 5s", "stop " + gpuID} {
		t.Run(cmd, func(t *testing.T) {
			want := timed
			switch strings.Fields(cmd)[0] {
			case "list":
				want = `{"machines":[` + timed + `,` + machineJSON + `]}`
			case "wait", "stop":
				want = strings.NewReplacer(`"status":"ready"`, `"status":"stopped"`, `"phase":"running"`, `"phase":"done"`).Replace(timed)
			}
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, want) }
			for _, jsonMode := range []bool{false, true} {
				args := strings.Fields("machines " + cmd)
				if jsonMode {
					args = append(args, "--json")
				}
				out, err := runGPU(t, "session", serve, args...)
				if err != nil {
					t.Fatal(err)
				}
				if jsonMode {
					if !sameGPUJSON(out, want) {
						t.Errorf("timestamp fields lost or changed: %s", out)
					}
				} else {
					wantAll(t, cmd, out, "Billing started: "+bill, "VM ready for staging: "+ready, "VM startup before staging: 1m5.75s")
					if strings.Count(out, "VM startup before staging:") != 1 {
						t.Error("missing or duplicate startup")
					}
				}
			}
		})
	}
}

func TestGPUMachinePartialTiming(t *testing.T) {
	const bill = `"billing_started_at":"2030-01-01T10:00:00Z"`
	const ready = `"ready_at":"2030-01-01T10:00:00Z"`
	failed := strings.NewReplacer(`"status":"ready"`, `"status":"failed"`, `"phase":"running"`, `"phase":"failed"`).Replace(machineJSON)
	for _, tc := range []struct {
		fields, expected string
		billing, ready   bool
	}{
		{`"billing_started_at":null,"ready_at":null`, "", false, false},
		{bill, "", true, false},
		{ready, "", false, true},
		{bill + "," + ready, "0s", true, true},
		{bill + "," + strings.Replace(ready, "10:00:00", "09:59:59", 1), "", true, true},
	} {
		run := strings.TrimSuffix(failed, "}") + "," + tc.fields + "}"
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, run) }, "machines", "get", gpuID)
		if err != nil || !strings.Contains(out, "failed") ||
			strings.Contains(out, "Billing started:") != tc.billing ||
			strings.Contains(out, "VM ready for staging:") != tc.ready ||
			strings.Contains(out, "VM startup before staging:") != (tc.expected != "") ||
			(tc.expected != "" && !strings.Contains(out, "VM startup before staging: "+tc.expected)) {
			t.Errorf("%s: %v %q", tc.fields, err, out)
		}
	}
}

func TestGPUMachineMalformedTiming(t *testing.T) {
	for _, name := range []string{"billing_started_at", "ready_at"} {
		for _, bad := range []string{`"private"`, `"2030-01-01"`, `"2030-02-31T12:00:00Z"`, `"2030-01-01T12:00:00"`, `"2030-01-01T12:00:00+24:00"`, `"2030-01-01T1:00:00Z"`, `""`, `123`} {
			reply := strings.TrimSuffix(machineJSON, "}") + `,"` + name + `":` + bad + `}`
			for _, cmd := range []string{"get " + gpuID, "start " + gpuID + " --max-micros 1252500"} {
				var calls atomic.Int32
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					_, _ = io.WriteString(w, reply)
				}, strings.Fields("machines "+cmd+" --json")...)
				if out != "" || err == nil || calls.Load() != 1 || strings.Contains(err.Error(), "private") || strings.HasPrefix(cmd, "start ") && gpuFailure(err).Code != "start_outcome_unknown" {
					t.Errorf("%s accepted unsafe %s: %v", cmd, name, err)
				}
			}
		}
	}
}
