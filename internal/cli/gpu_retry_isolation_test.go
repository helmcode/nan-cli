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
	retryFlag    = " --retry-isolation"
	retryTerm    = `"retry_isolation":true`
	retryProgram = persistentProgram + "," + retryTerm
	retryCap     = " --max-total-micros 9000000"
)

func TestGPURetryIsolationConsent(t *testing.T) {
	bundle := isolatedBundle(t)
	quote := "jobs isolated quote --python " + programInput(t, bundle) + " --mode http --continuous --recover" + persistentFlag
	start := recoverStart + persistentFlag + retryCap
	for _, tc := range []struct{ name, args, request, reply, failure string }{
		{"quote", quote, fmt.Sprintf(`{"runtime":"python","bundle_b64":%q,"sha256":%q,"mode":"http","minutes":0,"recovery":"checkpoint","persistent_recovery":true,"retry_isolation":true}`, base64.StdEncoding.EncodeToString(bundle), isolatedBundleDigest(bundle)), programQuote(t, retryProgram, 0), "invalid_response"},
		{"start", start, `{"quote_id":"` + gpuID + `","mode":"http","continuous":true,"max_hourly_micros":450000,"max_first_window_micros":342000,"max_total_micros":9000000,"recovery":"checkpoint","persistent_recovery":true,"retry_isolation":true}`, programJob(retryProgram + `,"max_total_micros":9000000`), "start_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || !sameGPUJSON(string(body), tc.request) {
					t.Errorf("request %s %v", body, err)
				}
				_, _ = io.WriteString(w, tc.reply)
			}
			args := strings.Fields(tc.args + retryFlag)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, "isolation_unavailable", "checkpoint", "verified release", "credential cleanup", "rolling 24", "billable", "lifetime cap")
			if strings.Contains(out, "no total cap") {
				t.Fatal(out)
			}
			if tc.name == "quote" {
				wantAll(t, tc.name, out, recoverStart+persistentFlag+retryFlag+" --max-total-micros APPROVED_TOTAL")
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("%s %v", out, err)
			}
			for _, bad := range []struct{ args, reply string }{
				{tc.args, tc.reply},
				{tc.args + retryFlag, strings.Replace(tc.reply, ","+retryTerm, "", 1)},
				{tc.args + retryFlag, strings.Replace(tc.reply, retryTerm, `"retry_isolation":false`, 1)},
				{tc.args + retryFlag, strings.Replace(tc.reply, retryTerm, `"retry_isolation":false,`+retryTerm, 1)},
				{tc.args + retryFlag, strings.Replace(tc.reply, retryTerm, `"RETRY_ISOLATION":true`, 1)},
			} {
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bad.reply) }, strings.Fields(bad.args+" --json")...)
				if err == nil || out != "" || gpuFailure(err).Code != tc.failure {
					t.Fatalf("mismatch %s %s %v", bad.reply, out, err)
				}
			}
		})
	}
}

func TestGPURetryIsolationFlags(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t))
	for _, args := range []string{quote + retryFlag, quote + " --mode background --continuous --recover" + retryFlag, fixedStart + retryFlag, recoverStart + retryFlag + retryCap, recoverStart + persistentFlag + retryFlag, recoverStart + persistentFlag + retryFlag + "=false" + retryCap} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
		if err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" {
			t.Fatalf("flags %s %v", out, err)
		}
	}
	human, diag := gpuRefusal(t, recoverStart+persistentFlag+retryFlag+retryCap, 409, `{"error":"persistent_consent_required","message":"private"}`)
	wantAll(t, "refusal", diag, "persistent_consent_required")
	wantAll(t, "refusal", human, "--retry-isolation", "--max-total-micros", "quote")
}

func TestGPURetryIsolationStatus(t *testing.T) {
	get := "jobs isolated get " + gpuID
	previous := `,"previous_id":"` + priorProgram + `"`
	checkpoint := `,"checkpoint_at":"2026-12-25T10:00:00Z"`
	stopping := func(terms string) string {
		job := strings.Replace(programJob(terms), `"status":"queued"`, `"status":"stopping"`, 1)
		return strings.Replace(job, `"failure_code":""`, `"failure_code":"isolation_unavailable"`, 1)
	}
	waiting := stopping(retryProgram + previous + checkpoint + `,"recovery_attempts":3,"recovery_retry_at":"` + recoveryTime + `"`)
	for _, tc := range []struct{ args, reply string }{
		{get, waiting}, {"jobs isolated list", `{"jobs":[` + waiting + `]}`},
	} {
		serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }
		args := strings.Fields(tc.args)
		out, err := runGPU(t, "session", serve, args...)
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, tc.args, out, "isolation retry", recoveryTime, "rolling 24", "verified release", "credential cleanup", "stop")
		if strings.Contains(out, "capabilities") {
			t.Fatal(out)
		}
		out, err = runGPU(t, "session", serve, append(args, "--json")...)
		if err != nil || !sameGPUJSON(out, tc.reply) {
			t.Fatalf("%s %v", out, err)
		}
	}
	for _, s := range []string{stopping(persistentProgram + previous + checkpoint), stopping(retryProgram + checkpoint), stopping(retryProgram + previous), strings.Replace(stopping(retryProgram+previous+checkpoint), "stopping", "failed", 1)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }, strings.Fields(get)...)
		if err != nil || strings.Contains(out, "credential cleanup") {
			t.Fatalf("%s %v", out, err)
		}
	}
	for _, s := range []string{programJob(recoverTerms + "," + retryTerm), programJob(fixedProgram + "," + retryTerm)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }, strings.Fields(get+" --json")...)
		if err == nil || out != "" || gpuFailure(err).Code != "invalid_response" {
			t.Fatalf("%s %v", out, err)
		}
	}
}

func TestGPURetryIsolationBackground(t *testing.T) {
	args := strings.Fields(strings.Replace(recoverStart+persistentFlag+retryFlag+retryCap, "http", "background", 1))
	for _, capTerm := range []string{"", `,"max_total_micros":9000001`, `,"max_total_micros":9000000`} {
		reply := programJob(strings.Replace(retryProgram, "http", "background", 1) + capTerm)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }, append(args, "--json")...)
		if capTerm == `,"max_total_micros":9000000` {
			if err != nil || !sameGPUJSON(out, reply) {
				t.Fatalf("%s %v", out, err)
			}
		} else if err == nil || out != "" || gpuFailure(err).Code != "start_outcome_unknown" {
			t.Fatalf("bad cap %s %v", out, err)
		}
	}
}

func TestGPURetryIsolationHelp(t *testing.T) {
	root := newGPUCmd(func() *app { return nil })
	for _, action := range []string{"quote", "start"} {
		cmd, _, err := root.Find([]string{"jobs", "isolated", action})
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, action, cmd.Long, "--retry-isolation", "--max-total-micros", "isolation_unavailable", "credential cleanup")
		wantAll(t, action, cmd.Example, "--retry-isolation")
	}
}
