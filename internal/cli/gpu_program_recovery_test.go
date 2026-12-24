package cli

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	recoverTerms = httpProgram + `,"recovery":"checkpoint"`
	recoverStart = httpStart + " --recover"
	nextProgram  = "27bb1cfb-8213-413f-a37c-b2938834a565"
	priorProgram = "a8056781-2db1-44db-b72d-6d33852e641c"
)

func TestGPUProgramRecoveryConsent(t *testing.T) {
	bundle := isolatedBundle(t)
	path := programInput(t, bundle)
	for _, mode := range []string{"http", "background"} {
		t.Run(mode, func(t *testing.T) {
			terms := strings.Replace(recoverTerms, "http", mode, 1)
			start := strings.Replace(recoverStart, "http", mode, 1)
			for _, tc := range []struct{ action, args, request, response string }{
				{
					"quote", "jobs isolated quote --python " + path + " --mode " + mode + " --continuous --recover",
					fmt.Sprintf(`{"runtime":"python","bundle_b64":"%s","sha256":"%s","mode":"%s","minutes":0,"recovery":"checkpoint"}`, base64.StdEncoding.EncodeToString(bundle), isolatedBundleDigest(bundle), mode), programQuote(t, terms, 0),
				},
				{
					"start", start, fmt.Sprintf(`{"quote_id":"%s","mode":"%s","continuous":true,"max_hourly_micros":450000,"max_first_window_micros":342000,"recovery":"checkpoint"}`, gpuID, mode),
					programJob(terms + `,"recovery_attempts":0`),
				},
			} {
				t.Run(tc.action, func(t *testing.T) {
					serve := func(w http.ResponseWriter, r *http.Request) {
						wire, _ := io.ReadAll(r.Body)
						if r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/isolated/"+tc.action || !sameGPUJSON(string(wire), tc.request) {
							t.Errorf("wire %s", wire)
						}
						_, _ = io.WriteString(w, tc.response)
					}
					out, err := runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
					if err != nil || !sameGPUJSON(out, tc.response) {
						t.Fatalf("JSON %s %v", out, err)
					}
					out, err = runGPU(t, "session", serve, strings.Fields(tc.args)...)
					if err != nil || strings.Contains(out, "no automatic replacement") || strings.Contains(out, "No automatic replacement") {
						t.Fatalf("human %s %v", out, err)
					}
					wantAll(t, tc.action, out, "checkpoint", "no total cap", "3", "startup", "repeat")
					if tc.action == "quote" {
						wantAll(t, tc.action, out, "nan gpu "+start, "same region", "VRAM as the original GPU", "release")
					} else {
						wantAll(t, tc.action, out, "no confirmed checkpoint", "isolated stop "+gpuID)
					}
				})
			}
		})
	}
}

func TestGPUProgramRecoveryInvalidFlags(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t)) + " "
	for _, args := range []string{
		quote + "--recover", quote + "--mode background --minutes 5 --recover", quote + "--mode http --continuous --recover=false",
		programStart + " --max-micros 342000 --recover", fixedStart + " --recover", httpStart + " --recover=false",
		programStart + " --mode background --continuous --recover --max-hourly-micros 450000",
		programStart + " --mode http --continuous --recover --max-first-window-micros 342000",
		recoverStart + " --max-micros 342000",
	} {
		t.Run(args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
			if err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" {
				t.Fatalf("invalid flags %s %v", out, err)
			}
		})
	}
}

func TestGPUProgramRecoveryChain(t *testing.T) {
	job := programJob(recoverTerms + `,"checkpoint_at":"2026-12-24T10:56:14Z","recovery_attempts":1,"previous_id":"` + priorProgram + `","replacement_id":"` + nextProgram + `"`)
	job = strings.Replace(job, `"status":"queued"`, `"status":"failed"`, 1)
	job = strings.Replace(job, `"failure_code":""`, `"failure_code":"interrupted"`, 1)
	for _, tc := range []struct{ args, method, path, response string }{
		{"get " + gpuID, "GET", "/" + gpuID, job},
		{"stop " + gpuID, "POST", "/" + gpuID + "/stop", job},
		{"list", "GET", "", `{"jobs":[` + job + `]}`},
	} {
		t.Run(tc.args, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != "/api/gpu/jobs/isolated"+tc.path {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_, _ = io.WriteString(w, strings.Replace(tc.response, `"checkpoint_at"`, `"checkpoint_b64":"private","checkpoint_at"`, 1))
			}
			args := strings.Fields("jobs isolated " + tc.args)
			out, err := runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.response) {
				t.Fatalf("JSON %s %v", out, err)
			}
			out, err = runGPU(t, "session", serve, args...)
			if err != nil || strings.Contains(out, "private") || strings.Contains(out, "before retrying") || strings.Contains(out, "searching") || strings.Contains(out, "Recovery ended") {
				t.Fatalf("human %s %v", out, err)
			}
			wantAll(t, tc.args, out, "2026-12-24T10:56:14Z", "1/3", priorProgram, "isolated get "+nextProgram)
			if tc.method == "POST" {
				wantAll(t, tc.args, out, "last", "stop")
			}
		})
	}
}

func TestGPUProgramRecoveryRejectsWrongTerms(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t)) + " --mode http --continuous"
	get := "jobs isolated get " + gpuID
	for _, tc := range []struct{ name, args, reply string }{
		{"missing consent quote", quote + " --recover", programQuote(t, httpProgram, 0)},
		{"unexpected consent quote", quote, programQuote(t, recoverTerms, 0)},
		{"missing consent start", recoverStart, programJob(httpProgram)},
		{"unexpected consent start", httpStart, programJob(recoverTerms)},
		{"higher hourly", recoverStart, strings.Replace(programJob(recoverTerms), "450000", "450001", 1)},
		{"higher first hold", recoverStart, strings.ReplaceAll(programJob(recoverTerms), "342000", "342001")},
		{"bad mode", get, programJob(httpProgram + `,"recovery":"private"`)},
		{"fixed duration", get, programJob(fixedProgram + `,"recovery":"checkpoint"`)},
		{"wrong policy", get, programJob(httpProgram + `,"recovery_attempts":0`)},
		{"bad timestamp", get, programJob(recoverTerms + `,"checkpoint_at":"private"`)},
		{"wrong attempts", get, programJob(recoverTerms + `,"recovery_attempts":-1`)},
		{"too many attempts", get, programJob(recoverTerms + `,"recovery_attempts":4`)},
		{"bad previous id", get, programJob(recoverTerms + `,"previous_id":"private"`)},
		{"bad next id", get, programJob(recoverTerms + `,"replacement_id":"private"`)},
		{"self", get, programJob(recoverTerms + `,"replacement_id":"` + strings.ToUpper(gpuID) + `"`)},
		{"cycle", get, programJob(recoverTerms + `,"replacement_id":"` + priorProgram + `","previous_id":"` + priorProgram + `"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args+" --json")...)
			if err == nil || out != "" || strings.HasPrefix(tc.args, programStart) && gpuFailure(err).Code != "start_outcome_unknown" {
				t.Fatalf("accepted %s %v", out, err)
			}
		})
	}
}

func TestGPUProgramRecoveryHelp(t *testing.T) {
	root := newGPUCmd(func() *app { return nil })
	for _, action := range []string{"quote", "start", "get", "stop", "request"} {
		t.Run(action, func(t *testing.T) {
			cmd, _, err := root.Find([]string{"jobs", "isolated", action})
			if err != nil || cmd.Name() != action {
				t.Fatalf("missing action %s", action)
			}
			switch action {
			case "quote", "start":
				wantAll(t, action, cmd.Long, "--recover", "--continuous", "3 paid", "checkpoint_at", "replacement_id", "/nan-resume.bin", "NAN_CHECKPOINT_V1", "65536", "billable", "repeat")
			case "get":
				wantAll(t, action, cmd.Long, "replacement_id", "previous_id")
			case "stop":
				wantAll(t, action, cmd.Long, "original", "active replacement", "last job")
			case "request":
				wantAll(t, action, cmd.Long, "replacement_id", "GET /health", "POST")
			}
		})
	}
}

func TestGPUProgramRecoveryLimit(t *testing.T) {
	job := programJob(recoverTerms + `,"recovery_attempts":3,"previous_id":"` + priorProgram + `"`)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, job) }, "jobs", "isolated", "get", gpuID)
	if err != nil || strings.Contains(out, "may start up to 3") {
		t.Fatalf("limit %s %v", out, err)
	}
	wantAll(t, "limit", out, "3/3", "replacement limit", "isolated stop "+gpuID)
}

func TestGPUProgramRecoveryOutputLimit(t *testing.T) {
	job := strings.Replace(programJob(recoverTerms), `"status":"queued"`, `"status":"failed"`, 1)
	job = strings.Replace(job, `"failure_code":""`, `"failure_code":"output_limit"`, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, job) }, "jobs", "isolated", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "limit", out, "ordinary stdout", "checkpoint lines", "1 MiB per second")
}

func TestGPUProgramInterrupted(t *testing.T) {
	const confirmed = recoverTerms + `,"checkpoint_at":"2026-12-24T10:56:14Z","recovery_attempts":1`
	for _, tc := range []struct {
		name, terms, status string
		want, avoid         []string
	}{
		{"search", confirmed, "stopping", []string{"may be searching", "15 minutes from the interruption", "cancel", "isolated stop " + gpuID, "isolated get " + gpuID}, []string{"discarded", "Recovery ended"}},
		{"settled", confirmed, "failed", []string{"Recovery ended", "discarded", "checkpoint"}, []string{"searching", "isolated stop"}},
		{"stopped", confirmed, "stopped", []string{"Recovery ended", "discarded", "checkpoint"}, []string{"searching", "isolated stop"}},
		{"no state", recoverTerms, "stopping", []string{"no confirmed checkpoint", "interrupted"}, []string{"searching", "discarded"}},
		{"limit", recoverTerms + `,"recovery_attempts":3,"checkpoint_at":"2026-12-24T10:56:14Z"`, "stopping", []string{"replacement limit"}, []string{"searching"}},
		{"no consent", httpProgram, "failed", []string{"interrupted", "automatic replacement"}, []string{"searching", "discarded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := strings.Replace(programJob(tc.terms), `"status":"queued"`, `"status":"`+tc.status+`"`, 1)
			job = strings.Replace(job, `"failure_code":""`, `"failure_code":"interrupted"`, 1)
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, job) }
			out, err := runGPU(t, "session", serve, "jobs", "isolated", "get", gpuID)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, tc.want...)
			for _, avoid := range tc.avoid {
				if strings.Contains(out, avoid) {
					t.Errorf("unexpected %q in %s", avoid, out)
				}
			}
			if tc.status == "stopping" {
				out, err = runGPU(t, "session", serve, "jobs", "isolated", "stop", gpuID)
				if err != nil || strings.Contains(out, "may be searching") || !strings.Contains(out, "Stop requested") {
					t.Fatalf("unexpected stop instructions %s %v", out, err)
				}
			}
			out, err = runGPU(t, "session", serve, "jobs", "isolated", "get", gpuID, "--json")
			if err != nil || !sameGPUJSON(out, job) {
				t.Fatalf("JSON %s %v", out, err)
			}
		})
	}
}
