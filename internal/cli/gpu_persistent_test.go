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
	persistentFlag    = " --persistent-recovery"
	persistentTerm    = `"persistent_recovery":true`
	persistentProgram = recoverTerms + "," + persistentTerm
	recoveryTime      = "2026-12-26T17:15:00Z"
)

func TestGPUPersistentRecovery(t *testing.T) {
	bundle := isolatedBundle(t)
	quote := "jobs isolated quote --python " + programInput(t, bundle) + " --mode http --continuous --recover"
	deployment := "{" + persistentTerm + "," + continuousDeployment[1:]
	offer := "{" + persistentTerm + "," + continuousOffer[1:]
	for _, tc := range []struct {
		name, args, request, reply, mismatch, failure string
		want                                          []string
	}{
		{
			"quote", "quote test/model --continuous --engine vllm",
			`{"model":"test/model","inference_engine":"vllm","minutes":0,"recovery":"continuous","persistent_recovery":true,"billing_mode":"allocation","currency":"eur"}`,
			`{"currency":"eur","quotes":[` + offer + `]}`,
			`{"currency":"eur","quotes":[` + offer + "," + continuousOffer + `]}`, "continuous_quote_mismatch",
			[]string{"--continuous --persistent-recovery", "transient", "startup", "search"},
		},
		{
			"launch", continuousLaunch, "{" + persistentTerm + "," + continuousBody[1:],
			`{"deployment":` + deployment + `}`, `{"deployment":` + continuousDeployment + `}`, "launch_outcome_unknown",
			[]string{"transient", "startup", "search", stableEndpoint},
		},
		{
			"program quote", quote,
			fmt.Sprintf(`{"runtime":"python","bundle_b64":%q,"sha256":%q,"mode":"http","minutes":0,"recovery":"checkpoint","persistent_recovery":true}`, base64.StdEncoding.EncodeToString(bundle), isolatedBundleDigest(bundle)),
			programQuote(t, persistentProgram, 0), programQuote(t, recoverTerms, 0), "invalid_response",
			[]string{recoverStart + persistentFlag, "checkpoint", "nonzero", "VM loss", "replacement startup timeout", "unconfirmed", "VM validation", "without a checkpoint"},
		},
		{
			"program start", recoverStart,
			`{"quote_id":"` + gpuID + `","mode":"http","continuous":true,"max_hourly_micros":450000,"max_first_window_micros":342000,"recovery":"checkpoint","persistent_recovery":true}`,
			programJob(persistentProgram), programJob(recoverTerms), "start_outcome_unknown",
			[]string{"checkpoint", "nonzero", "VM loss", "replacement startup timeout", "unconfirmed", "VM validation", "without a checkpoint"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || !sameGPUJSON(string(body), tc.request) {
					t.Errorf("request %s %v", body, err)
				}
				_, _ = io.WriteString(w, tc.reply)
			}
			args := strings.Fields(tc.args + persistentFlag)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, tc.want...)
			wantAll(t, tc.name, out, "rolling 24", "3", "wait", "credit", "no total cap")
			if strings.Contains(out, "stable operation") || strings.Contains(out, "per chain") {
				t.Fatalf("obsolete terms %s", out)
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("%s %v", out, err)
			}
			for _, bad := range []struct{ args, reply string }{
				{tc.args, tc.reply},
				{tc.args + persistentFlag, tc.mismatch},
				{tc.args + persistentFlag, strings.Replace(tc.reply, persistentTerm, `"persistent_recovery":false`, 1)},
			} {
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bad.reply) }, strings.Fields(bad.args+" --json")...)
				if err == nil || out != "" || gpuFailure(err).Code != tc.failure {
					t.Fatalf("mismatch %s %s %v", bad.args, out, err)
				}
			}
		})
	}
}

func TestGPUPersistentInvalidFlags(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t))
	for _, args := range []string{"quote test/model --minutes 15", "launch " + gpuID + " --max-eur 1", quote, quote + " --mode http --continuous", httpStart, fixedStart, recoverStart + " --max-micros 1"} {
		t.Run(args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args+persistentFlag)...)
			if err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" {
				t.Fatalf("flags %s %v", out, err)
			}
		})
	}
}

func TestGPUPersistentRetry(t *testing.T) {
	retry := `,"recovery_retry_at":"` + recoveryTime + `"`
	dep := strings.Replace(continuousDeployment, `"status":"ready","recovery_attempts":2`, `"status":"stopping","recovering":true,"recovery_attempts":3,`+persistentTerm+retry, 1)
	job := programJob(persistentProgram + retry + `,"recovery_attempts":3,"checkpoint_at":"2026-12-25T10:00:00Z"`)
	job = strings.Replace(job, `"status":"queued"`, `"status":"stopping"`, 1)
	for _, tc := range []struct{ name, args, reply string }{
		{"status", "status", `{"currency":"eur","deployments":[` + dep + `]}`},
		{"interrupted", "jobs isolated get " + gpuID, strings.Replace(job, `"failure_code":""`, `"failure_code":"interrupted"`, 1)},
		{"execution failure", "jobs isolated get " + gpuID, strings.Replace(job, `"failure_code":""`, `"failure_code":"execution_failed"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }
			args := strings.Fields(tc.args)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, recoveryTime, "3/3", "wait", "rolling 24", "stop")
			for _, bad := range []string{"another quote", "15 minutes from", "ends the program", "replacement limit"} {
				if strings.Contains(out, bad) {
					t.Errorf("misleading %s", out)
				}
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("%s %v", out, err)
			}
			out, _ = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, strings.Replace(tc.reply, recoveryTime, "private", 1))
			}, append(args, "--json")...)
			if strings.Contains(out, "private") {
				t.Fatal("unvalidated retry time")
			}
		})
	}
}

func TestGPUPersistentHelp(t *testing.T) {
	root := newGPUCmd(func() *app { return nil })
	for _, action := range []string{"quote", "launch", "jobs isolated quote", "jobs isolated start", "jobs isolated request"} {
		cmd, _, err := root.Find(strings.Fields(action))
		if err != nil {
			t.Fatal(err)
		}
		if action == "jobs isolated request" {
			wantAll(t, action, cmd.Long, "root job ID", "program_id", "specific", "replay", "GET /health")
			continue
		}
		if strings.HasPrefix(action, "jobs isolated") {
			wantAll(t, action, cmd.Long, "65536", "1 MiB with --persistent-recovery", "one full encoded line", "1 MiB per second", "never dispatched", "entire chain")
		}
		wantAll(t, action, cmd.Long, "--persistent-recovery", "rolling 24", "no total cap", "wait")
	}
}

func TestGPUPersistentConsentRefusal(t *testing.T) {
	human, diag := gpuRefusal(t, continuousLaunch, 409, `{"error":"persistent_consent_required","message":"private"}`)
	wantAll(t, "consent", diag, "persistent_consent_required")
	wantAll(t, "consent", human, "--persistent-recovery", "quote", "no total cap")
}

func TestGPUPersistentInvalidProgram(t *testing.T) {
	for _, terms := range []string{
		httpProgram + "," + persistentTerm, fixedProgram + "," + persistentTerm,
		recoverTerms + `,"recovery_retry_at":"` + recoveryTime + `"`,
		persistentProgram + `,"recovery_retry_at":"private"`,
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, programJob(terms)) }, "jobs", "isolated", "get", gpuID, "--json")
		if err == nil || gpuFailure(err).Code != "invalid_response" || out != "" {
			t.Fatalf("invalid policy %s %v", out, err)
		}
	}
}

func TestGPUPersistentProgramRefusal(t *testing.T) {
	human, diag := gpuRefusal(t, recoverStart+persistentFlag, 409, `{"error":"spend_limit_required","message":"private"}`)
	wantAll(t, "spend limit", diag, "spend_limit_required")
	wantAll(t, "spend limit", human, "--persistent-recovery", "--recover", "--max-hourly-micros", "--max-first-window-micros")
}

func TestGPUPersistentNoCheckpoint(t *testing.T) {
	job := strings.Replace(programJob(persistentProgram), `"status":"queued"`, `"status":"stopping"`, 1)
	for _, failure := range []string{"interrupted", "execution_failed"} {
		t.Run(failure, func(t *testing.T) {
			reply := strings.Replace(job, `"failure_code":""`, `"failure_code":"`+failure+`"`, 1)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }, "jobs", "isolated", "get", gpuID)
			if err != nil || strings.Contains(out, "searching") || strings.Contains(out, "cancel") {
				t.Fatalf("%s %v", out, err)
			}
			wantAll(t, failure, out, "no confirmed checkpoint", "will not restart")
		})
	}
}

func TestGPUPersistentFirstStartupTimeout(t *testing.T) {
	job := strings.Replace(programJob(persistentProgram), `"status":"queued"`, `"status":"stopping"`, 1)
	job = strings.Replace(job, `"failure_code":""`, `"failure_code":"startup_timeout"`, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, job) }, "jobs", "isolated", "get", gpuID)
	if err != nil || strings.Contains(out, "will not restart") {
		t.Fatalf("%s %v", out, err)
	}
	wantAll(t, "first timeout", out, "no confirmed checkpoint", "never dispatched", "entire chain", "without a checkpoint", "isolated stop")
}

func TestGPUProgramRootID(t *testing.T) {
	root := `,"program_id":"` + priorProgram + `"`
	for _, tc := range []struct{ name, terms, want string }{
		{"original", recoverTerms + `,"program_id":"` + gpuID + `"`, gpuID},
		{"replacement", persistentProgram + root + `,"previous_id":"` + nextProgram + `"`, priorProgram},
		{"bad uuid", recoverTerms + `,"program_id":"private"`, ""},
		{"zero uuid", recoverTerms + `,"program_id":"00000000-0000-0000-0000-000000000000"`, ""},
		{"unexpected policy", httpProgram + root, ""},
		{"root points forward", recoverTerms + root + `,"replacement_id":"` + priorProgram + `"`, ""},
		{"self with predecessor", recoverTerms + `,"program_id":"` + gpuID + `","previous_id":"` + nextProgram + `"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := programJob(tc.terms)
			serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, job) }
			out, err := runGPU(t, "session", serve, "jobs", "isolated", "get", gpuID, "--json")
			if tc.want == "" {
				if err == nil || out != "" || gpuFailure(err).Code != "invalid_response" {
					t.Fatalf("invalid root %s %v", out, err)
				}
				return
			}
			if err != nil || !sameGPUJSON(out, job) {
				t.Fatalf("%s %v", out, err)
			}
			out, err = runGPU(t, "session", serve, "jobs", "isolated", "get", gpuID)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, "program_id "+tc.want, "nan gpu budget show "+tc.want)
		})
	}
}

func TestGPUPersistentPaused(t *testing.T) {
	dep := strings.Replace(continuousDeployment, `"status":"ready"`, `"status":"paused",`+persistentTerm, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"currency":"eur","deployments":[`+dep+`]}`)
	}, "status")
	if err != nil || !strings.Contains(out, "Renewals paused") || strings.Contains(out, "keeps searching") {
		t.Fatal(err, out)
	}
}

func TestGPUIncidents(t *testing.T) {
	row := fmt.Sprintf(`{"event":"gpu.interrupted","workload":"http","endpoint_id":%q,"deployment_id":%q,"occurred_at":"2026-12-25T10:00:00Z"}`, stableEndpoint, gpuID)
	valid := `{"incidents":[` + row + `]}`
	for _, reply := range []string{valid, `{"incidents":[]}`, `{}`, strings.Replace(valid, "http", "untrusted", 1), strings.Replace(valid, "gpu.interrupted", "untrusted", 1), strings.Replace(valid, gpuID, "private", 1), strings.Replace(valid, "2026-12-25", "private", 1), `{"incidents":[` + strings.Repeat(row+",", 100) + row + `]}`} {
		serve := func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/gpu/incidents") {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			_, _ = io.WriteString(w, reply)
		}
		out, err := runGPU(t, "session", serve, "incidents", "--json")
		if reply == valid || reply == `{"incidents":[]}` {
			if err != nil || !sameGPUJSON(out, reply) {
				t.Fatal(out, err)
			}
			if reply == valid {
				out, err = runGPU(t, "session", serve, "incidents")
				if err != nil {
					t.Fatal(err)
				}
				wantAll(t, "history", out, "gpu.interrupted", "http", gpuID, stableEndpoint)
			}
		} else if err == nil || out != "" {
			t.Fatal("untrusted response", out, err)
		}
	}
}
