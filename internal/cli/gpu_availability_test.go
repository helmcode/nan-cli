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

func gpuRefusal(t *testing.T, args string, status int, body string) (string, string) {
	t.Helper()
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}, strings.Fields(args)...)
	if calls.Load() != 1 || out != "" || err == nil {
		t.Fatalf("calls=%d, stdout=%q, err=%v", calls.Load(), out, err)
	}
	d, marshalErr := json.Marshal(gpuFailure(err))
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(err.Error()+string(d), "private") {
		t.Fatalf("unsafe error %v / %s", err, d)
	}
	return err.Error(), string(d)
}

func TestGPUCapacityEstimates(t *testing.T) {
	const alternatives = `[null,{"region":"private","spot":true,"gpu_count":1,"hourly_micros":1},
		{"region":"Europe","gpu_count":1,"hourly_micros":1},
		{"region":"Europe","spot":"private","gpu_count":1,"hourly_micros":1},
		{"region":"Europe","spot":false,"gpu_count":0,"hourly_micros":1},
		{"region":"Europe","spot":false,"gpu_count":2,"hourly_micros":-1},
		{"region":"Europe","spot":false,"gpu_count":1,"hourly_micros":500000,"gpu":"private","provider":"private"},
		{"region":"Europe","spot":false,"gpu_count":1,"hourly_micros":600000},
		{"region":"North America","spot":true,"gpu_count":2,"hourly_micros":1234567},
		{"region":"Oceania","spot":false,"gpu_count":3,"hourly_micros":3000000},
		{"region":"Africa","spot":false,"gpu_count":4,"hourly_micros":4}]`
	const expected = `[{"region":"Europe","spot":false,"gpu_count":1,"hourly_micros":500000},
		{"region":"North America","spot":true,"gpu_count":2,"hourly_micros":1234567},
		{"region":"Oceania","spot":false,"gpu_count":3,"hourly_micros":3000000}]`
	for _, tc := range []struct {
		name, args, code string
		status           int
		suggest          bool
	}{
		{"inference", "quote test/model --minutes 5", "no_capacity", 409, true},
		{"continuous", "quote test/model --continuous", "no_recovery_capacity", 409, false},
		{"job", "jobs quote simulation --minutes 5", "no_capacity_for_hardware_floor", 409, true},
		{"recovery", "quote test/model --minutes 5 --spot", "no_recovery_capacity", 409, true},
		{"spot outage", "jobs quote simulation --minutes 5 --spot", "unavailable", 503, true},
		{"other outage", "quote test/model --minutes 5", "unavailable", 503, false},
		{"wrong status", "quote test/model --minutes 5", "no_capacity", 503, false},
		{"other refusal", "quote test/model --minutes 5", "endpoint_limit", 409, false},
		{"not a quote", "status", "no_capacity", 409, false},
		{"uncertain purchase", "jobs launch " + gpuID + " --max-eur 1", "unavailable", 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"error":%q,"message":"private","alternatives":%s}`, tc.code, alternatives)
			human, _ := gpuRefusal(t, tc.args, tc.status, body)
			_, diagnostic := gpuRefusal(t, tc.args+" --json", tc.status, body)
			if !tc.suggest {
				if strings.Contains(diagnostic, "alternatives") || strings.Contains(human, "Europe") {
					t.Fatalf("unexpected estimates %s / %s", human, diagnostic)
				}
				return
			}
			wantAll(t, "human", human, "estimates", "new quote", "1 GPU", "0,5 €/hr total", "2 GPUs", "1,234567 €/hr", `--region "North America"`, "--spot=true", "--spot=false")
			if strings.Contains(human, "Africa") || strings.Contains(human, "0,6 €/hr") {
				t.Fatalf("unexpected alternatives %s", human)
			}
			var d struct {
				Error, Message string
				Status         int
				Alternatives   json.RawMessage
			}
			if json.Unmarshal([]byte(diagnostic), &d) != nil || d.Error != tc.code || d.Status != tc.status ||
				!sameGPUJSON(string(d.Alternatives), expected) || !strings.Contains(d.Message, "estimates") || !strings.Contains(d.Message, "new quote") {
				t.Errorf("unexpected diagnostic %s", diagnostic)
			}
		})
	}
}

func TestGPUModelIssueHints(t *testing.T) {
	for _, tc := range []struct {
		code, issue, hint string
		status            int
	}{
		{"unsupported_weights", "gguf_only", "Quantizations", 422},
		{"unsupported_model", "adapter_only", "--lora", 422},
		{"unsupported_weights", "missing_weight_metadata", "sizes", 422},
		{"unsupported_model", "missing_checkpoint", "checkpoint", 422},
		{"variant_search_unavailable", "private", "public", 422},
		{"unsupported_weights", "private", "shard layout", 422},
		{"unsupported_model", "adapter_only", "unsupported model", 409},
	} {
		t.Run(tc.code+"/"+tc.issue, func(t *testing.T) {
			human, diagnostic := gpuRefusal(t, "check test/model", tc.status, fmt.Sprintf(`{"error":%q,"model_issue":%q}`, tc.code, tc.issue))
			wantAll(t, "human", human, tc.hint)
			wantAll(t, "json", diagnostic, tc.code, tc.hint)
			if tc.status == 422 && tc.issue != "private" {
				wantAll(t, "issue", diagnostic, `"model_issue":"`+tc.issue+`"`)
			} else if strings.Contains(diagnostic, "model_issue") {
				t.Fatalf("unexpected model issue %s", diagnostic)
			}
		})
	}
}
