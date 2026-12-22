package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	checkpointFile = "b7633781-0a6a-4501-9ae6-860f82fe8297"
	checkpointHash = "ab123456ab123456ab123456ab123456ab123456ab123456ab123456ab123456"
	checkpointJob  = `"id":"` + gpuID + `","job":{"kind":"finetune"},"status":"ready","job_state":"running","step":1432,"total":2833,"has_checkpoint":true`
)

func TestGPUCheckpointProgress(t *testing.T) {
	const progress = `{` + checkpointJob + `,"checkpoint_step":27,"checkpoint_at":"2026-12-22T13:03:06Z","checkpoint_expires_at":"2026-12-23T13:03:06Z","checkpoint_lag_steps":1405,"checkpoint_status":"retrying","next_checkpoint_seconds":30,"restored_step":17,"restored_at":"2026-12-22T13:02:54Z","restored_examples":68,"optimizer_restored":false,"restored_fingerprint":"` + checkpointHash + `","replayed_steps":7,"cumulative_cost_micros":41638208,"steps_per_second":0.25,"eta_seconds":90}`
	for _, tc := range []struct{ args, reply string }{
		{"jobs ls", `{"jobs":[` + progress + `]}`}, {"jobs show " + gpuID, `{"job":` + progress + `}`},
	} {
		for _, jsonMode := range []bool{false, true} {
			args := strings.Fields(tc.args)
			if jsonMode {
				args = append(args, "--json")
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, args...)
			if err != nil {
				t.Fatal(err)
			}
			if jsonMode {
				if !sameGPUJSON(out, tc.reply) {
					t.Errorf("missing checkpoint diagnostics in %s", out)
				}
			} else {
				wantAll(t, tc.args, out, "1432/2833", "saved step 27", "retrying", "1405 steps", "2026-12-22T13:03:06Z", "2026-12-23T13:03:06Z", "next save", "30s", "restored step 17", "2026-12-22T13:02:54Z", "68 examples", "optimizer not restored", checkpointHash, "7 replayed steps", "41,638208 €", "0,25 steps/s", "1m30s", "nan gpu jobs stop "+gpuID)
			}
		}
	}
}

func TestGPUCheckpointUnknown(t *testing.T) {
	for _, extra := range []string{"", `,"checkpoint_status":"unknown"`, `,"checkpoint_status":"private","checkpoint_step":-1,"checkpoint_lag_steps":1.5,"checkpoint_at":"private","checkpoint_expires_at":{},"restored_fingerprint":"private","optimizer_restored":"private","eta_seconds":[],"steps_per_second":"private","cumulative_cost_micros":-10,"restored_step":false,"restored_at":"private"`} {
		for _, args := range [][]string{{"jobs", "ls"}, {"jobs", "ls", "--json"}} {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"jobs":[{`+checkpointJob+extra+`}]}`)
			}, args...)
			if err != nil || strings.Contains(out, "private") || !strings.Contains(out, gpuID) {
				t.Fatalf("invalid diagnostics broke job %s %v", out, err)
			}
			if len(args) == 2 {
				wantAll(t, "legacy", out, "saved step unknown")
			}
		}
	}
}

func TestGPUCheckpointResumeQuote(t *testing.T) {
	const resume = "jobs quote finetune --resume-from " + gpuID + " --minutes 15"
	const file = `,"resume_file":"` + checkpointFile + `"`
	const evidence = file + `,"resume_step":27,"resume_fingerprint":"` + checkpointHash + `"`
	for _, tc := range []struct{ name, args, fields, evidence, code string }{
		{"fresh", " --min-checkpoint-step 27", `,"min_checkpoint_step":27`, evidence, ""},
		{"reviewed", " --min-checkpoint-step 27 --allow-stale-checkpoint", `,"min_checkpoint_step":27,"allow_stale_checkpoint":true`, evidence, ""},
		{"too old even with override", " --min-checkpoint-step 28 --allow-stale-checkpoint", `,"min_checkpoint_step":28,"allow_stale_checkpoint":true`, evidence, "checkpoint_too_old"},
		{"missing fingerprint", "", "", file + `,"resume_step":27`, "checkpoint_too_old"},
		{"unknown requires consent", "", "", file, "checkpoint_too_old"},
		{"reviewed unknown", " --allow-stale-checkpoint", `,"allow_stale_checkpoint":true`, file, ""},
		{"unbound", " --allow-stale-checkpoint", `,"allow_stale_checkpoint":true`, "", "invalid_checkpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			job := `{"kind":"finetune","resume_from":"` + gpuID + `"}`
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/quotes" || !sameGPUJSON(string(body), `{"currency":"eur","billing_mode":"allocation","minutes":15,"job":`+job+tc.fields+`}`) {
					t.Errorf("unexpected request %s %s", r.URL.Path, body)
				}
				_, _ = fmt.Fprintf(w, `{"currency":"eur","quotes":[{"id":"%s","max_cost_micros":342000,"job":%s%s}}]}`, gpuID, job[:len(job)-1], tc.evidence)
			}, strings.Fields(resume+tc.args)...)
			if calls.Load() != 1 {
				t.Errorf("expected a single free quote, calls=%d", calls.Load())
			}
			if tc.code != "" {
				if err == nil || gpuFailure(err).Code != tc.code || out != "" {
					t.Fatalf("expected %s, got %v %q", tc.code, err, out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, "resume offer", out, checkpointFile, "0,342 €")
			if tc.evidence == file {
				wantAll(t, "unknown", out, "resume step unknown")
			} else {
				wantAll(t, "pinned", out, "resume step 27", checkpointHash)
			}
		})
	}
}

func TestGPUCheckpointGuardErrors(t *testing.T) {
	for _, extra := range []string{"--min-checkpoint-step 1", "--allow-stale-checkpoint", "--resume-from " + gpuID + " --min-checkpoint-step 0", "--resume-from " + gpuID + " --min-checkpoint-step -1"} {
		_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields("jobs quote simulation --minutes 5 "+extra)...)
		if err == nil || gpuFailure(err).Code != "invalid_arguments" {
			t.Errorf("expected invalid args for %s, got %v", extra, err)
		}
	}
	human, d := gpuRefusal(t, "jobs quote train --minutes 5 --resume-from "+gpuID, 409, `{"error":"checkpoint_too_old","message":"private"}`)
	wantAll(t, "guard", d, "checkpoint_too_old", "--min-checkpoint-step")
	wantAll(t, "guard", human, "nan gpu jobs show", "--allow-stale-checkpoint")
	human, d = gpuRefusal(t, "jobs launch "+gpuID+" --max-eur 1", 409, `{"error":"checkpoint_already_resumed"}`)
	wantAll(t, "duplicate", d, "checkpoint_already_resumed")
	wantAll(t, "duplicate", human, "nan gpu jobs ls")
}

func TestGPUCheckpointDifferentPins(t *testing.T) {
	const offer = `{"id":"` + gpuID + `","max_cost_micros":342000,"job":{"kind":"finetune","resume_from":"` + gpuID + `","resume_file":"` + checkpointFile + `","resume_step":27,"resume_fingerprint":"` + checkpointHash + `"}}`
	for _, other := range []string{strings.Replace(offer, checkpointFile, gpuID, 1), strings.Replace(offer, `"resume_step":27`, `"resume_step":28`, 1), strings.Replace(offer, checkpointHash, strings.Repeat("a", 64), 1)} {
		_, diag := gpuRefusal(t, "jobs quote finetune --resume-from "+gpuID+" --allow-stale-checkpoint --minutes 15 --json", 200, `{"currency":"eur","quotes":[`+offer+","+other+`]}`)
		wantAll(t, "different resume pins", diag, "invalid_checkpoint")
	}
}
