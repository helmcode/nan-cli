package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	stableEndpoint   = "8c20d5b9-4add-4716-834b-eaab7f39a908"
	continuousOffer  = `{"id":"` + gpuID + `","model":"test/model","inference_engine":"vllm","revision":"` + inferenceCommit + `","minutes":0,"reservation_minutes":15,"spot":false,"unlimited":true,"recovery":"continuous","hourly_micros":1234567,"demand_cap_micros":1234567,"max_cost_micros":700001,"first_window_cost_micros":700001,"billing_mode":"allocation"}`
	continuousLaunch = "launch " + gpuID + " --continuous --max-hourly-eur 1.234567 --max-first-window-eur 0.700001"
	continuousBody   = `{"quote_id":"` + gpuID + `","continuous":true,"billing_mode":"allocation","max_hourly_micros":1234567,"max_first_window_micros":700001}`
)

var continuousDeployment = `{"endpoint_id":"` + stableEndpoint + `","status":"ready","recovery_attempts":2,` + continuousOffer[1:]

func TestGPUContinuous(t *testing.T) {
	for _, tc := range []struct {
		name, args, request, body, reply string
		want                             []string
	}{
		{
			"quote", "quote test/model --continuous --engine vllm --revision " + inferenceCommit, "POST /api/gpu/quotes?regions=2",
			`{"model":"test/model","revision":"` + inferenceCommit + `","inference_engine":"vllm","minutes":0,"recovery":"continuous","billing_mode":"allocation","currency":"eur"}`,
			`{"currency":"eur","quotes":[` + continuousOffer + `]}`,
			[]string{"--max-hourly-eur 1.234567 --max-first-window-eur 0.700001", "auto-recharge"},
		},
		{"launch", continuousLaunch, "POST /api/gpu/deployments", continuousBody, `{"deployment":` + continuousDeployment + `}`, []string{"nan gpu stop " + stableEndpoint}},
		{"consents", continuousLaunch + " --accept-unverified --accept-restricted", "POST /api/gpu/deployments", `{"accept_restricted":true,"accept_unverified":true,` + continuousBody[1:], `{"deployment":` + continuousDeployment + `}`, []string{"dedicated/" + stableEndpoint}},
		{"status", "status", "GET /api/gpu", "", `{"currency":"eur","deployments":[` + strings.Replace(continuousDeployment, `"max_cost_micros":700001`, `"max_cost_micros":912345`, 1) + `]}`, []string{"nan gpu stop " + stableEndpoint, "nan gpu budget show " + stableEndpoint, "no total cap by default", "2/3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method+" "+r.URL.RequestURI() != tc.request || (tc.body != "" && !sameGPUJSON(string(body), tc.body)) || (tc.body == "" && len(body) > 0) {
					t.Errorf("unexpected request %s %s %s %v", r.Method, r.URL, body, err)
				}
				_, _ = io.WriteString(w, tc.reply)
			}
			args := strings.Fields(tc.args)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, tc.want...)
			wantAll(t, tc.name, out, "Continuous", "1,234567 €", "0,700001 €", "15 minutes", "credit", "no total cap", "startup", "replacements", "24 hours", "pause", "same endpoint", "replay")
			if strings.Contains(out, " 0 min") {
				t.Fatalf("misleading duration %q", out)
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) || calls.Load() != 2 {
				t.Fatalf("response %s, error %v, calls %d", out, err, calls.Load())
			}
		})
	}
}

func TestGPUContinuousInvalidFlags(t *testing.T) {
	for _, args := range []string{
		"quote test/model --continuous --spot", "quote test/model --continuous --spot=false", "quote test/model --continuous --minutes 15", "quote test/model --continuous --minutes 0",
		"check test/model --continuous", "jobs quote simulation --minutes 5 --continuous", "jobs " + continuousLaunch, "jobs launch " + gpuID + " --max-eur 1 --max-hourly-eur 2",
		continuousLaunch + " --max-eur 1", continuousLaunch + " --max-eur=", "launch " + gpuID + " --max-eur 1 --max-hourly-eur 1", "launch " + gpuID + " --max-eur 1 --max-first-window-eur=",
		"launch " + gpuID + " --continuous", "launch " + gpuID + " --continuous --max-hourly-eur 1", "launch " + gpuID + " --continuous --max-first-window-eur 1",
		strings.Replace(continuousLaunch, "1.234567", "0", 1), strings.Replace(continuousLaunch, "0.700001", "0.7000001", 1), strings.Replace(continuousLaunch, "1.234567", "9223372036854.775808", 1),
	} {
		t.Run(args, func(t *testing.T) {
			_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
			if err == nil {
				t.Fatal("accepted invalid flags")
			}
		})
	}
}

func TestGPUContinuousValidatesEveryOffer(t *testing.T) {
	for _, tc := range []struct {
		field string
		bad   any
	}{
		{"minutes", 15}, {"minutes", nil}, {"spot", true}, {"spot", nil}, {"unlimited", false}, {"recovery", "on_demand"}, {"reservation_minutes", 30}, {"inference_engine", "transformers"}, {"revision", pairAdapterRevision}, {"hourly_micros", 0}, {"demand_cap_micros", 1234568}, {"first_window_cost_micros", 1}, {"max_cost_micros", 0}, {"job", map[string]string{"kind": "simulation"}}, {"billing_mode", "ready"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			var offer map[string]any
			if err := json.Unmarshal([]byte(continuousOffer), &offer); err != nil {
				t.Fatal(err)
			}
			for _, missing := range []bool{false, true} {
				if missing && tc.field == "job" {
					continue
				}
				offer[tc.field] = tc.bad
				if missing {
					delete(offer, tc.field)
				}
				for _, mode := range []string{"", " --json"} {
					out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
						_ = json.NewEncoder(w).Encode(map[string]any{"currency": "eur", "quotes": []any{json.RawMessage(continuousOffer), offer}})
					}, strings.Fields("quote test/model --continuous"+mode)...)
					if err == nil || out != "" {
						t.Fatalf("accepted %v: %s %v", offer, out, err)
					}
				}
			}
		})
	}
}

func TestGPUContinuousRejectsMixedModes(t *testing.T) {
	for _, tc := range []struct{ args, reply string }{
		{"quote test/model --minutes 15", `{"currency":"eur","quotes":[` + continuousOffer + `]}`},
		{"jobs quote simulation --minutes 5", `{"currency":"eur","quotes":[` + continuousOffer + `]}`},
		{continuousLaunch, `{"deployment":` + gpuView + `}`},
		{"launch " + gpuID + " --max-eur 1", `{"deployment":` + continuousDeployment + `}`},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args+" --json")...)
			if err == nil || out != "" {
				t.Fatalf("mixed mode %q, err %v", out, err)
			}
			if strings.HasPrefix(tc.args, "launch") && gpuFailure(err).Code != "launch_outcome_unknown" {
				t.Fatalf("unreported paid launch risk: %v", err)
			}
		})
	}
}

func TestGPUContinuousRefusal(t *testing.T) {
	for _, code := range []string{"continuous_consent_required", "spend_limit_required", "quote_type_mismatch"} {
		human, diag := gpuRefusal(t, continuousLaunch, 409, `{"error":"`+code+`","message":"private"}`)
		wantAll(t, "continuous refusal", diag, code)
		wantAll(t, "continuous guidance", human, "--continuous")
	}
}

func TestGPUContinuousStatusAfterReplacement(t *testing.T) {
	for _, tc := range []struct{ status, extra, want string }{
		{"ready", `"reservation_expires_at":"2026-12-24T13:00:00Z"`, "reservation through 2026-12-24T13:00:00Z"},
		{"stopping", `"recovering":true`, "recovering"},
		{"paused", `"recovering":false`, "Renewals paused"},
		{"stopped", `"recovering":false`, "Renewals ended"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			deployment := strings.Replace(continuousDeployment, `"hourly_micros":1234567`, `"hourly_micros":991234`, 1)
			deployment = strings.Replace(deployment, `"status":"ready"`, `"status":"`+tc.status+`",`+tc.extra, 1)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"currency":"eur","deployments":[`+deployment+`]}`)
			}, "status")
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.status, out, tc.want, "maximum 1,234567 €/hour", "0,991234 €/hour", "dedicated/"+stableEndpoint)
			if (tc.status == "paused" || tc.status == "stopped") && strings.Contains(out, "Renews every") {
				t.Fatalf("misleading renewal %s", out)
			}
		})
	}
}

func TestGPUContinuousLaunchConfirmation(t *testing.T) {
	for _, args := range []string{
		strings.Replace(continuousLaunch, "1.234567", "1.234566", 1),
		strings.Replace(continuousLaunch, "0.700001", "0.70", 1),
	} {
		t.Run(args, func(t *testing.T) {
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, `{"deployment":`+continuousDeployment+`}`)
			}, strings.Fields(args)...)
			if err == nil || gpuFailure(err).Code != "launch_outcome_unknown" || calls.Load() != 1 || out != "" {
				t.Fatalf("unconfirmed limits %s, %v", out, err)
			}
		})
	}
}

func TestGPUContinuousReplayedLaunch(t *testing.T) {
	previous := strings.Replace(continuousDeployment, `"status":"ready"`, `"status":"stopped"`, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"deployment":`+previous+`}`)
	}, strings.Fields(continuousLaunch)...)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "terminal receipt", out, "replacement may still be billing", "nan gpu status", "nan gpu stop "+stableEndpoint)
}
