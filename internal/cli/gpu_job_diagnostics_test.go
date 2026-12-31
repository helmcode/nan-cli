package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	diagnosticLaunch  = "jobs launch " + gpuID + " --max-eur 1.25"
	diagnosticShow    = "jobs show " + gpuID
	diagnosticJob     = `"id":"` + gpuID + `","job":{"kind":"train"},"job_state":"failed","failure":"price_changed"`
	diagnosticPrice   = `"failure_reason":"price_increased"`
	diagnosticAmounts = `"new_hourly_micros":1234567,"new_max_cost_micros":991234`
	diagnosticPair    = diagnosticPrice + "," + diagnosticAmounts
)

func TestGPUJobDiagnostics(t *testing.T) {
	for _, tc := range []struct{ args, key string }{
		{diagnosticShow, "job"}, {diagnosticLaunch, "deployment"}, {"jobs ls", "jobs"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			job := "{" + diagnosticJob + "," + diagnosticPair + "}"
			if tc.key == "jobs" {
				job = "[" + job + "]"
			}
			reply := fmt.Sprintf(`{%q:%s}`, tc.key, job)
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); _, _ = io.WriteString(w, reply) }
			out, err := runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
			if err != nil || !sameJobWithAdvice(t, out, reply, tc.key, "price increased") {
				t.Fatalf("JSON %s %v", out, err)
			}
			out, err = runGPU(t, "session", serve, strings.Fields(tc.args)...)
			if err != nil || calls.Load() != 2 {
				t.Fatalf("%v calls %d", err, calls.Load())
			}
			wantAll(t, tc.key, out, "price_changed", "price increased", "1,234567 €/hour", "0,991234 €", "estimate", "new quote", "approval")
			if strings.Contains(out, "--max-eur") {
				t.Fatalf("offered purchase %s", out)
			}
		})
	}
}

func TestGPUJobDiagnosticFiltering(t *testing.T) {
	for _, tc := range []struct{ sent, want string }{
		{diagnosticPair, diagnosticPair},
		{diagnosticPrice, diagnosticPrice},
		{diagnosticPrice + `,"new_hourly_micros":1`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":1`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":1,"new_hourly_micros":"1000"`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":1,"new_hourly_micros":0`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":-2,"new_hourly_micros":1`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":123.1,"new_hourly_micros":1`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":9223372036854775808,"new_hourly_micros":1`, diagnosticPrice},
		{diagnosticPrice + `,"new_max_cost_micros":{"model":"private"},"new_hourly_micros":1`, diagnosticPrice},
		{diagnosticAmounts, ""},
		{`"failure_reason":"private",` + diagnosticAmounts, ""},
		{`"failure_reason":{"model":"private"}`, ""},
		{`"failure_reason":"price_increased\n"`, ""},
		{`"failure_reason":"capacity_unavailable",` + diagnosticAmounts, `"failure_reason":"capacity_unavailable"`},
	} {
		t.Run(tc.sent, func(t *testing.T) {
			expected := `{"job":{` + diagnosticJob
			if tc.want != "" {
				expected += "," + tc.want
			}
			expected += "}}"
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"job":{`+diagnosticJob+","+tc.sent+`,"provider":"private","raw_micros":111}}`)
			}, strings.Fields(diagnosticShow+" --json")...)
			hint := ""
			if tc.want != "" {
				hint = "approval"
			}
			if err != nil || !sameJobWithAdvice(t, out, expected, "job", hint) {
				t.Errorf("wrong job %q %v", out, err)
			}
			human, diag := gpuRefusal(t, diagnosticLaunch+" --json", 409, `{"error":"quote_expired","message":"private",`+tc.sent+`,"provider":"private","cost_micros":111}`)
			var d map[string]any
			if err := json.Unmarshal([]byte(diag), &d); err != nil || d["error"] != "quote_expired" || d["status"] != float64(409) || d["message"] != human {
				t.Fatalf("diagnostic %s %s", diag, human)
			}
			for _, key := range []string{"message", "status", "error"} {
				delete(d, key)
			}
			filtered, _ := json.Marshal(d)
			if !sameGPUJSON(string(filtered), "{"+tc.want+"}") {
				t.Errorf("wrong error %s", diag)
			}
			if tc.want == diagnosticPair {
				wantAll(t, "price", human, "price increased", "1,234567 €/hour", "0,991234 €", "estimate", "new quote", "approval")
			} else if strings.Contains(human, "€") {
				t.Errorf("unverified price %s", human)
			}
		})
	}
}

func TestGPUJobDiagnosticReasons(t *testing.T) {
	for _, tc := range []struct{ reason, hint string }{
		{"price_increased", "price increased"}, {"capacity_unavailable", "capacity"}, {"quote_terms_changed", "terms"}, {"offer_changed", "offer"}, {"startup_budget_exhausted", "startup"}, {"allocation_rejected_or_unconfirmed", "allocation"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			detail := fmt.Sprintf(`"failure_reason":%q`, tc.reason)
			human, diag := gpuRefusal(t, diagnosticLaunch, 409, `{"error":"quote_expired",`+detail+`}`)
			wantAll(t, "reason", diag, tc.reason, "quote_expired")
			wantAll(t, "advice", human, tc.hint, "new quote", "approval")
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"job":{`+diagnosticJob+","+detail+"}}")
			}, strings.Fields(diagnosticShow)...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, "show", out, tc.hint, "new quote", "approval")
		})
	}
}

func TestGPUJobDiagnosticScope(t *testing.T) {
	for _, tc := range []struct{ args, reply string }{
		{"status", `{"currency":"eur","deployments":[{` + diagnosticJob + "," + diagnosticPair + `}]}`},
		{diagnosticShow, `{"job":{"id":"` + gpuID + `","job":{"kind":"train",` + diagnosticPair + `},"job_state":"running",` + diagnosticPair + `},` + diagnosticPair + `}`},
		{"jobs quote simulation --minutes 5", `{"currency":"eur","quotes":[{"id":"` + gpuID + `","max_cost_micros":1,` + diagnosticPair + `}]}`},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args+" --json")...)
		if err != nil || strings.Contains(out, "failure_reason") || strings.Contains(out, "new_hourly") {
			t.Errorf("%s %q %v", tc.args, out, err)
		}
	}
	for _, tc := range []struct {
		args, code string
		status     int
	}{
		{"launch " + gpuID + " --max-eur 1", "quote_expired", 409}, {diagnosticShow, "quote_expired", 409}, {diagnosticLaunch, "quote_terms_outdated", 409}, {diagnosticLaunch, "quote_expired", 400},
	} {
		human, diag := gpuRefusal(t, tc.args, tc.status, `{"error":"`+tc.code+`",`+diagnosticPair+`}`)
		if strings.Contains(diag, "failure_reason") || strings.Contains(diag, "new_hourly") || strings.Contains(human, "€") {
			t.Errorf("unexpected detail %s", diag)
		}
	}
}

// Keep checking every existing field and require the additive explanation
// only on managed failures with a known reason.
func sameJobWithAdvice(t *testing.T, got, want, key, hint string) bool {
	t.Helper()
	if hint == "" {
		return sameGPUJSON(got, want)
	}
	var obj map[string]any
	if json.Unmarshal([]byte(got), &obj) != nil {
		return false
	}
	value := obj[key]
	if key == "jobs" {
		items, ok := value.([]any)
		if !ok || len(items) != 1 {
			return false
		}
		value = items[0]
	}
	row, _ := value.(map[string]any)
	msg, _ := row["failure_message"].(string)
	if !strings.Contains(msg, hint) {
		t.Errorf("missing %q in failure_message %q", hint, msg)
	}
	delete(row, "failure_message")
	remaining, _ := json.Marshal(obj)
	return sameGPUJSON(string(remaining), want)
}
