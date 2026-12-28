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
	budgetShow    = "budget show " + gpuID
	budgetSet     = "budget set " + gpuID + " --max-eur 42.000001 --confirm"
	budgetReceipt = `{"endpoint_id":"` + gpuID + `","limit_micros":42000001,"spent_micros":2100000,"held_micros":1000000}`
)

func TestGPUBudgetCommands(t *testing.T) {
	for _, tc := range []struct {
		name, args, method, body, reply string
		want                            []string
	}{
		{"set", budgetSet, "PUT", `{"limit_micros":42000001,"confirm":true}`, budgetReceipt, []string{"42,000001 €", "38,900001 €", "cannot be raised or removed"}},
		{"uppercase", "budget show " + strings.ToUpper(gpuID), "GET", "", budgetReceipt, []string{"42,000001 €"}},
		{"show", budgetShow, "GET", "", budgetReceipt, []string{"42,000001 €", "38,900001 €"}},
		{"uncapped", budgetShow, "GET", "", strings.Replace(budgetReceipt, "42000001", "0", 1), []string{"no total cap", "nan gpu budget set " + gpuID}},
		{"committed", budgetShow, "GET", "", strings.Replace(budgetReceipt, "42000001", "3100000", 1), []string{"3,1 €", "remaining 0 €"}},
		{"maximum", strings.Replace(budgetSet, "42.000001", "1000000", 1), "PUT", `{"limit_micros":1000000000000,"confirm":true}`, strings.Replace(budgetReceipt, "42000001", "1000000000000", 1), []string{"cannot be raised or removed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != tc.method || r.URL.RequestURI() != "/api/gpu/budgets/"+gpuID || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
					t.Error("unexpected request")
				}
				b, err := io.ReadAll(r.Body)
				if err != nil || tc.body == "" && len(b) > 0 || tc.body != "" && (!sameGPUJSON(string(b), tc.body) || r.Header.Get("Content-Type") != "application/json") {
					t.Errorf("unexpected body %s", b)
				}
				_, _ = io.WriteString(w, strings.Replace(tc.reply, "{", `{"api_key":"private",`, 1))
			}
			out, err := runGPU(t, "session", serve, strings.Fields(tc.args)...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("out=%s err=%v", out, err)
			}
			wantAll(t, tc.name, out, gpuID, "spent 2,1 €", "held 1 €")
			wantAll(t, tc.name, out, tc.want...)
			out, err = runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) || calls.Load() != 2 {
				t.Fatalf("out=%s err=%v calls=%d", out, err, calls.Load())
			}
		})
	}
}

func TestGPUBudgetValidation(t *testing.T) {
	unexpected := func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }
	for _, cmd := range []string{
		"budget show", "budget show not-a-uuid", budgetShow + " extra",
		strings.Replace(budgetSet, gpuID, "00000000-0000-0000-0000-000000000000", 1),
		"budget set " + gpuID + " --confirm", strings.TrimSuffix(budgetSet, " --confirm"), budgetSet + "=false",
		strings.Replace(budgetSet, "42.000001", "0", 1), strings.Replace(budgetSet, "42.000001", "0.0000001", 1),
		strings.Replace(budgetSet, "42.000001", "1000000.000001", 1), strings.Replace(budgetSet, "42.000001", "1e2", 1),
	} {
		out, err := runGPU(t, "session", unexpected, strings.Fields(cmd+" --json")...)
		if err == nil || gpuFailure(err).Code != "invalid_arguments" || out != "" {
			t.Errorf("%s: %v %q", cmd, err, out)
		}
	}
	_, err := runGPU(t, "", unexpected, strings.Fields(budgetSet)...)
	if err == nil || gpuFailure(err).Code != "not_logged_in" {
		t.Errorf("expected session required, got %v", err)
	}
}

func TestGPUBudgetErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "budget_conflict"}, {409, "budget_limit"}, {400, "invalid_budget"}, {404, "not_found"}} {
		human, d := gpuRefusal(t, budgetSet, tc.status, `{"error":"`+tc.code+`","message":"private"}`)
		wantAll(t, tc.code, d, tc.code, fmt.Sprint(tc.status))
		if tc.code == "budget_conflict" {
			wantAll(t, tc.code, human, "charges and holds")
		}
		if tc.status == 409 {
			wantAll(t, tc.code, human, "nan gpu budget show")
		}
	}
}

func TestGPUBudgetUnverifiedReceipts(t *testing.T) {
	for _, bad := range []string{
		`{}`, strings.Replace(budgetReceipt, gpuID, planCurrent, 1),
		strings.Replace(budgetReceipt, `"spent_micros":2100000,`, "", 1),
		strings.Replace(budgetReceipt, `"limit_micros":42000001,`, "", 1),
		strings.Replace(budgetReceipt, `"held_micros":1000000`, `"held_micros":null`, 1),
		strings.Replace(budgetReceipt, "2100000", "-1", 1),
		strings.Replace(budgetReceipt, "1000000", "9223372036854775807", 1),
		strings.Replace(budgetReceipt, "42000001", "1000000000001", 1),
		strings.Replace(budgetReceipt, "42000001", "3099999", 1),
		strings.Replace(budgetReceipt, "{", `{"limit_micros":1,`, 1),
		strings.Replace(budgetReceipt, "{", `{"HELD_MICROS":1,`, 1),
	} {
		_, d := gpuRefusal(t, budgetShow, 200, bad)
		wantAll(t, "invalid response", d, "invalid_budget")
		_, d = gpuRefusal(t, budgetSet, 200, bad)
		wantAll(t, "unconfirmed", d, "budget_outcome_unknown")
	}
	for _, tc := range []struct {
		status int
		reply  string
	}{
		{503, `{"error":"unavailable","message":"private"}`},
		{408, `{"error":"private"}`},
		{200, `{"endpoint_id":`},
		{200, strings.Replace(budgetReceipt, "42000001", "42000002", 1)},
	} {
		human, d := gpuRefusal(t, budgetSet+" --json", tc.status, tc.reply)
		wantAll(t, "ambiguous", d, "budget_outcome_unknown", "nan gpu budget show "+gpuID)
		wantAll(t, "ambiguous", human, "before retrying", "billing")
	}
}

func TestGPUBudgetFailureGuidance(t *testing.T) {
	root := stableEndpoint
	for _, program := range []bool{false, true} {
		var out strings.Builder
		p := &Printer{out: &out, errOut: &out, width: 120}
		if program {
			isolatedJobNotes(p, gpuIsolatedJob{ID: gpuID, ProgramID: &root, FailureCode: "budget_limit", Status: "failed"})
		} else {
			v := gpuViewData{ID: gpuID, EndpointID: root, Failure: "budget_limit", Status: "paused", Recovery: "continuous"}
			v.progress(p)
		}
		wantAll(t, "budget exhausted", out.String(), "cannot be raised", "nan gpu budget show "+root)
		if strings.Contains(out.String(), "Check credit and capacity") {
			t.Fatal(out.String())
		}
	}
}

func TestGPUBudgetPeriods(t *testing.T) {
	for _, period := range []string{"daily", "monthly"} {
		for _, args := range []string{budgetShow, budgetSet} {
			reply := strings.Replace(strings.Replace(budgetReceipt, "2100000", "0", 1), "{", `{"period":"`+period+`",`, 1)
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/gpu/budgets/"+gpuID+"/"+period {
					t.Error(r.URL.Path)
				}
				_, _ = io.WriteString(w, reply)
			}
			out, err := runGPU(t, "session", serve, strings.Fields(args+" --period "+period)...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, period, out, period, "UTC", "41,000001 €")
			reply = budgetReceipt
			if _, err = runGPU(t, "session", serve, strings.Fields(args+" --period "+period)...); err == nil {
				t.Fatal("accepted lifetime receipt")
			}
		}
	}
	if _, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Fatal("sent invalid request") }, strings.Fields(budgetSet+" --period hourly")...); err == nil {
		t.Fatal("invalid period")
	}
}
