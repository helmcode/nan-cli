package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGPUAllocationHint(t *testing.T) {
	machine := strings.NewReplacer(`"ready"`, `"failed"`, `"running"`, `"failed"`, `"failure_code":""`, `"failure_code":"allocation_failed"`).Replace(machineJSON)
	session := strings.NewReplacer(`"stopped"`, `"failed"`, `"paused"`, `"failed","failure_code":"allocation_failed"`).Replace(settledSessionView())
	for _, tc := range []struct{ cmd, path, body string }{
		{"get " + gpuID, "/" + gpuID, machine},
		{"sessions get " + gpuID, "/sessions/" + gpuID, session},
		{"sessions list", "/sessions", `{"rentals":[` + session + `]}`},
		{"sessions wait " + gpuID + " --until settled", "/sessions/" + gpuID, session},
		{"sessions wait " + gpuID + " --until idle", "/sessions/" + gpuID, session},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			for _, asJSON := range []bool{false, true} {
				args := strings.Fields("machines " + tc.cmd)
				if asJSON {
					args = append(args, "--json")
				}
				var calls atomic.Int32
				out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != http.MethodGet || r.URL.RequestURI() != machineAPI+tc.path {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					_, _ = io.WriteString(w, tc.body)
				}, args...)
				if calls.Load() != 1 {
					t.Fatal(calls.Load())
				}
				idle := strings.HasSuffix(tc.cmd, "--until idle")
				if idle {
					if err == nil || gpuFailure(err).Code != "session_ended" || (asJSON && (out != "" || strings.Contains(err.Error(), "allocation_failed"))) {
						t.Fatal(out, err)
					}
					out += err.Error()
				} else if err != nil || asJSON && !sameGPUJSON(out, tc.body) {
					t.Fatal(out, err)
				}
				if !asJSON {
					wantAllocationHint(t, out)
				}
			}
		})
	}
}

func wantAllocationHint(t *testing.T, out string) {
	t.Helper()
	wantAll(t, "allocation failure", out, "allocation_failed", "not confirmed", "settlement", "cost", "held funds", "new quote", "automatically")
}

func TestFarmAllocationHint(t *testing.T) {
	report := farmReport{Parts: []farmResult{{Status: "failed", Failure: "allocation_failed"}, {Index: 1, Status: "uncertain", Quote: gpuID}}}
	var out bytes.Buffer
	p := &Printer{out: &out, errOut: &out, width: 100}
	if err := report.show(p); err != nil {
		t.Fatal(err)
	}
	wantAllocationHint(t, out.String())
	wantAll(t, "other range", out.String(), "Unconfirmed quote", gpuID)
	out.Reset()
	p.asJSON = true
	b, err := json.Marshal(report)
	if err != nil || report.show(p) != nil || !sameGPUJSON(out.String(), string(b)) {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	p.asJSON = false
	report.Parts[0].Failure = "output_missing"
	if err := report.show(p); err != nil || strings.Contains(out.String(), "held funds") || strings.Contains(out.String(), "output.bin") {
		t.Fatal(out.String(), err)
	}
}
