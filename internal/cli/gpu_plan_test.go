package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const planCurrent = "cf3dad26-c7a8-415e-8eb4-9c846ad67ab0"

func planFixture() (args, request, response string) {
	return planFixtureFor(6 * time.Hour)
}

func planFixtureFor(duration time.Duration) (args, request, response string) {
	deadline := time.Now().UTC().Truncate(time.Second).Add(duration)
	args = "jobs plan enable " + gpuID + " --max-eur 42.000001 --max-segments 3 --until " + deadline.In(time.FixedZone("CET", 3600)).Format(time.RFC3339) + " --confirm"
	stamp := deadline.Format(time.RFC3339)
	request = `{"budget_micros":42000001,"max_segments":3,"until":"` + stamp + `","confirm":true}`
	response = `{"plan":{"root_id":"` + gpuID + `","current_id":"` + planCurrent + `","state":"active","budget_micros":42000001,"spent_micros":2100000,"until":"` + stamp + `","segments":2,"max_segments":3,"gpu":"H200 SXM","region":"North America","spot":true,"minutes":20}}`
	return
}

func TestGPUPlanCommands(t *testing.T) {
	enable, request, response := planFixture()
	for _, tc := range []struct {
		name, args, method, body, reply string
		want                            []string
	}{
		{"enable", enable, "POST", request, response, []string{"active", "automatic", "CLI", "nan gpu jobs plan cancel " + gpuID + " --confirm"}},
		{"cancel", "jobs plan cancel " + gpuID + " --confirm", "DELETE", "", strings.Replace(response, `"active"`, `"cancelled","reason":"cancelled"`, 1), []string{"cancelled", "future", "nan gpu jobs show " + planCurrent, "nan gpu jobs stop " + planCurrent}},
		{"show", "jobs plan show " + gpuID, "GET", "", strings.Replace(response, `"active"`, `"blocked","reason":"budget_limit"`, 1), []string{"blocked", "budget_limit"}},
		{"done", "jobs plan show " + gpuID, "GET", "", strings.Replace(response, `"active"`, `"completed"`, 1), []string{"completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != tc.method || r.URL.RequestURI() != "/api/gpu/jobs/"+gpuID+"/plan" || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
					t.Error("unexpected request")
				}
				b, err := io.ReadAll(r.Body)
				if err != nil || tc.body == "" && len(b) > 0 || tc.body != "" && (!sameGPUJSON(string(b), tc.body) || r.Header.Get("Content-Type") != "application/json") {
					t.Errorf("unexpected body %s", b)
				}
				_, _ = io.WriteString(w, strings.Replace(tc.reply, `"plan":{`, `"provider":"private","plan":{"api_key":"private",`, 1))
			}
			out, err := runGPU(t, "session", serve, strings.Fields(tc.args)...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("out=%s err=%v", out, err)
			}
			wantAll(t, tc.name, out, gpuID, planCurrent, "42,000001 €", "2,1 €", "2/3", "H200 SXM", "North America", "Spot", "20 min", "until")
			wantAll(t, tc.name, out, tc.want...)
			out, err = runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) || calls.Load() != 2 {
				t.Fatalf("out=%s err=%v calls=%d", out, err, calls.Load())
			}
		})
	}
}

func TestGPUPlanValidation(t *testing.T) {
	enable, _, _ := planFixture()
	deadline := strings.Fields(enable)[9]
	for _, cmd := range []string{
		"jobs plan cancel " + gpuID, "jobs plan cancel " + gpuID + " --confirm=false", "jobs plan show not-a-uuid", "jobs plan enable " + gpuID + " --confirm",
		strings.TrimSuffix(enable, " --confirm"), strings.Replace(enable, "--confirm", "--confirm=false", 1),
		strings.Replace(enable, "--max-segments 3", "--max-segments 1", 1), strings.Replace(enable, "--max-segments 3", "--max-segments 11", 1),
		strings.Replace(enable, "42.000001", "0", 1), strings.Replace(enable, "42.000001", "0.0000001", 1), strings.Replace(enable, "42.000001", "9007199254.740992", 1),
		strings.Replace(enable, deadline, "2001-01-01T10:00:00Z", 1), strings.Replace(enable, deadline, "2099-12-01T10:00:00", 1), strings.Replace(enable, deadline, "2099-12-01T10:00:00+24:00", 1),
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(cmd+" --json")...)
		if err == nil || gpuFailure(err).Code != "invalid_arguments" || out != "" {
			t.Errorf("%s: %v %q", cmd, err, out)
		}
	}
	_, err := runGPU(t, "", func(http.ResponseWriter, *http.Request) { t.Error("unsigned request") }, strings.Fields(enable)...)
	if err == nil || gpuFailure(err).Code != "not_logged_in" {
		t.Errorf("expected session required, got %v", err)
	}
}

func TestGPUPlanAmbiguousChanges(t *testing.T) {
	enable, _, response := planFixture()
	cancel := "jobs plan cancel " + gpuID + " --confirm"
	for _, tc := range []struct {
		args   string
		status int
		reply  string
	}{
		{enable, 503, `{"error":"unavailable","message":"private"}`},
		{cancel, 408, `{"error":"private"}`},
		{cancel, 200, response},
		{enable, 200, `{"plan":null}`},
		{enable, 200, `{"plan":`},
		{enable, 200, strings.Replace(response, gpuID, planCurrent, 1)},
		{enable, 200, strings.Replace(response, "42000001", "42000002", 1)},
		{enable, 200, strings.Replace(response, `"max_segments":3`, `"max_segments":4`, 1)},
		{enable, 200, strings.Replace(response, `"until":`, `"until":"2099-12-30T00:00:00Z","other":`, 1)},
		{enable, 200, strings.Replace(response, `"spot":true`, `"spot":null`, 1)},
	} {
		human, d := gpuRefusal(t, tc.args+" --json", tc.status, tc.reply)
		wantAll(t, "ambiguous", d, "plan_outcome_unknown", "nan gpu jobs plan show "+gpuID)
		wantAll(t, "ambiguous", human, "before retrying", "billing")
	}
}

func TestGPUPlanErrors(t *testing.T) {
	enable, _, response := planFixture()
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "plan_limit"}, {409, "plan_conflict"}, {404, "not_found"}} {
		human, d := gpuRefusal(t, enable, tc.status, `{"error":"`+tc.code+`","message":"private"}`)
		wantAll(t, tc.code, d, tc.code, fmt.Sprint(tc.status))
		if tc.status == 409 {
			wantAll(t, tc.code, human, "nan gpu jobs plan show")
		}
	}
	for _, bad := range []string{
		strings.Replace(response, planCurrent, "private", 1), strings.Replace(response, "active", "private", 1),
		strings.Replace(response, "North America", "private", 1), strings.Replace(response, "H200 SXM", "Bearer private", 1),
		strings.Replace(response, `"spent_micros":2100000`, `"spent_micros":null`, 1), strings.Replace(response, `"segments":2`, `"segments":7`, 1),
	} {
		_, d := gpuRefusal(t, "jobs plan show "+gpuID, 200, bad)
		wantAll(t, "invalid response", d, "invalid_plan")
	}
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(response, `"active"`, `"blocked","reason":"private"`, 1))
	}, "jobs", "plan", "show", gpuID, "--json")
	if err != nil || strings.Contains(out, "private") || !sameGPUJSON(out, strings.Replace(response, `"active"`, `"blocked","reason":"unknown"`, 1)) {
		t.Fatalf("unrecognized reason: %s %v", out, err)
	}
}

func TestGPUPlanOnDemandRoot(t *testing.T) {
	enable, request, reply := planFixture()
	reply = strings.NewReplacer(planCurrent, gpuID, `"spot":true`, `"spot":false`, `"segments":2`, `"segments":1`, `"spent_micros":2100000`, `"spent_micros":0`).Replace(reply)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if !sameGPUJSON(string(data), request) {
			t.Errorf("unexpected request %s", data)
		}
		_, _ = io.WriteString(w, reply)
	}, strings.Fields(enable)...)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "on demand", out, "On-demand", "1/3", "settled", "0 €", "42,000001 €")
}

func TestGPUPlanLongRunning(t *testing.T) {
	enable, request, response := planFixtureFor(31 * 24 * time.Hour)
	for _, count := range []int{11, 1008} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			args := strings.Replace(enable, "--max-segments 3", fmt.Sprintf("--max-segments %d", count), 1) + " --long-running --retain-input"
			withConsent := func(body string) string {
				return strings.Replace(body, `"max_segments":3`, fmt.Sprintf(`"max_segments":%d,"long_running":true,"retain_input":true`, count), 1)
			}
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					b, _ := io.ReadAll(r.Body)
					if !sameGPUJSON(string(b), withConsent(request)) {
						t.Errorf("unexpected consent %s", b)
					}
				}
				reply := withConsent(response)
				if r.Method == "DELETE" {
					reply = strings.Replace(reply, `"active"`, `"cancelled"`, 1)
				}
				_, _ = io.WriteString(w, reply)
			}
			out, err := runGPU(t, "session", serve, strings.Fields(args)...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, "enable", out, "automatic purchases", "encrypted", "24 hours", "3 hours", "latest", "checkpoint")
			out, err = runGPU(t, "session", serve, "jobs", "plan", "show", gpuID, "--json")
			if err != nil || !sameGPUJSON(out, withConsent(response)) {
				t.Fatalf("show %q %v", out, err)
			}
			out, err = runGPU(t, "session", serve, "jobs", "plan", "cancel", gpuID, "--confirm")
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, "cancel", out, "extensions", "checkpoint", "charges")
		})
	}
}

func TestGPUPlanLongRunningConsent(t *testing.T) {
	enable, _, response := planFixture()
	long := strings.Replace(enable, "--max-segments 3", "--max-segments 11", 1)
	const consent = " --long-running --retain-input"
	for _, cmd := range []string{
		long + " --long-running", long + " --retain-input", long + " --long-running --retain-input=false",
		enable + consent, enable + " --retain-input", enable + " --long-running",
		strings.Replace(long, "--max-segments 11", "--max-segments 1009", 1) + consent,
		strings.Replace(long, strings.Fields(long)[9], time.Now().UTC().Add(32*24*time.Hour).Format(time.RFC3339), 1) + consent,
	} {
		_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(cmd)...)
		if err == nil || gpuFailure(err).Code != "invalid_arguments" {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	for _, fields := range []string{
		`"max_segments":11`, `"max_segments":11,"long_running":true`, `"max_segments":11,"retain_input":true`,
		`"max_segments":11,"long_running":true,"retain_input":false`,
		`"max_segments":1009,"long_running":true,"retain_input":true`,
		`"max_segments":3,"long_running":true,"retain_input":true`,
		`"max_segments":3,"long_running":false`, `"max_segments":3,"retain_input":null`,
		`"max_segments":11,"long_running":"true","retain_input":true`,
	} {
		serve := func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, strings.Replace(response, `"max_segments":3`, fields, 1))
		}
		_, err := runGPU(t, "session", serve, "jobs", "plan", "show", gpuID, "--json")
		if err == nil || gpuFailure(err).Code != "invalid_plan" {
			t.Errorf("show %s: %v", fields, err)
		}
		_, err = runGPU(t, "session", serve, strings.Fields(long+consent)...)
		if err == nil || gpuFailure(err).Code != "plan_outcome_unknown" {
			t.Errorf("enable %s: %v", fields, err)
		}
	}
}

func TestGPUPlanInJobViews(t *testing.T) {
	_, _, response := planFixture()
	plan := strings.Replace(response[1:len(response)-1], `"max_segments":3`, `"max_segments":11,"long_running":true,"retain_input":true`, 1)
	for _, tc := range []struct{ args, key string }{{"jobs show " + gpuID, "job"}, {"jobs ls", "jobs"}} {
		job := fmt.Sprintf(`{"id":%q,"job":{"kind":"train"},"job_state":"running",%s}`, gpuID, plan)
		if tc.key == "jobs" {
			job = "[" + job + "]"
		}
		want := fmt.Sprintf(`{%q:%s}`, tc.key, job)
		serve := func(w http.ResponseWriter, _ *http.Request) {
			reply := strings.Replace(want, `"plan":{`, `"plan":{"api_key":"private",`, 1)
			_, _ = io.WriteString(w, strings.Replace(reply, `"kind":"train"`, `"kind":"train","plan":{"reason":"private"}`, 1))
		}
		out, err := runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
		if err != nil || !sameGPUJSON(out, want) {
			t.Errorf("%s %q %v", tc.args, out, err)
		}
		out, err = runGPU(t, "session", serve, strings.Fields(tc.args)...)
		if err != nil || strings.Contains(out, "private") {
			t.Errorf("%s %q %v", tc.args, out, err)
		}
		wantAll(t, tc.key, out, "2/11", "automatic purchases", "encrypted")
	}
}

func TestGPUPlanStandardDeadline(t *testing.T) {
	// The long-running horizon must not restrict existing standard plans.
	cmd, want, reply := planFixtureFor(32 * 24 * time.Hour)
	serve := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !sameGPUJSON(string(b), want) {
			t.Errorf("unexpected request %s", b)
		}
		_, _ = io.WriteString(w, reply)
	}
	if _, err := runGPU(t, "session", serve, strings.Fields(cmd)...); err != nil {
		t.Fatal(err)
	}
}

func TestGPUPlanCompletedRetention(t *testing.T) {
	_, _, response := planFixture()
	response = strings.Replace(response, `"max_segments":3`, `"max_segments":11,"long_running":true,"retain_input":true`, 1)
	response = strings.Replace(response, `"active"`, `"completed"`, 1)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, response)
	}, "jobs", "plan", "show", gpuID)
	if err != nil || !strings.Contains(out, "extensions stopped") || strings.Contains(out, "keeps its expiry") {
		t.Errorf("completed plan %q %v", out, err)
	}
}

func TestGPUPlanUnverifiedJob(t *testing.T) {
	for _, cmd := range []string{"jobs show " + gpuID, "jobs ls"} {
		for _, field := range []string{"", `,"plan":null`, `,"plan":{"reason":"private"}`} {
			job := strings.TrimSuffix(gpuJob, "}") + field + "}"
			response := `{"job":` + job + "}"
			if cmd == "jobs ls" {
				response = `{"jobs":[` + job + "]}"
			}
			serve := func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, response)
			}
			out, err := runGPU(t, "session", serve, strings.Fields(cmd)...)
			if err != nil || strings.Contains(out, "private") || strings.Contains(out, "Could not verify the continuation plan") != (field != "") {
				t.Errorf("%s %s: %q %v", cmd, field, out, err)
			}
			want := strings.Replace(response, `{"reason":"private"}`, "null", 1)
			out, err = runGPU(t, "session", serve, strings.Fields(cmd+" --json")...)
			if err != nil || !sameGPUJSON(out, want) {
				t.Errorf("%s %s: %q %v", cmd, field, out, err)
			}
		}
	}
}

func TestGPUPlanListPrefersCurrentSegment(t *testing.T) {
	_, _, response := planFixture()
	root := strings.TrimSuffix(gpuJob, "}") + "," + response[1:]
	current := strings.Replace(root, gpuID, planCurrent, 1)
	current = strings.Replace(current, `"kind":"train"`, `"kind":"train","resume_from":"`+gpuID+`"`, 1)
	const otherID = "7da16029-214e-475d-85e0-005fa11f914d"
	other := strings.ReplaceAll(root, gpuID, otherID)
	other = strings.Replace(other, planCurrent, "54d674c9-da9c-4179-af95-4b1f515aab72", 1)
	for _, rows := range []string{root + "," + current, current + "," + root} {
		body := `{"jobs":[` + rows + "," + other + "]}"
		serve := func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}
		out, err := runGPU(t, "session", serve, "jobs", "ls")
		if err != nil || strings.Count(out, "Plan "+gpuID) != 1 || strings.Count(out, "Plan "+otherID) != 1 || strings.Count(out, "automatic purchases") != 2 {
			t.Errorf("unexpected plan count %q %v", out, err)
		}
		before, _, _ := strings.Cut(out, "Plan "+gpuID)
		if !strings.Contains(before, planCurrent) || strings.LastIndex(before, planCurrent) < strings.LastIndex(before, gpuID) {
			t.Errorf("wrong segment %q", out)
		}
		out, err = runGPU(t, "session", serve, "jobs", "ls", "--json")
		if err != nil || !sameGPUJSON(out, body) {
			t.Errorf("missing plan in JSON %q %v", out, err)
		}
	}
}

func TestGPUPlanMissingJobSpec(t *testing.T) {
	_, _, response := planFixture()
	body := `{"job":{"id":"` + gpuID + `",` + response[1:] + "}"
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}, "jobs", "show", gpuID)
	if err != nil || !strings.Contains(out, "Could not verify the continuation plan") || strings.Contains(out, planCurrent) {
		t.Errorf("missing job spec %q %v", out, err)
	}
}

func TestGPUPlanProgressReceipt(t *testing.T) {
	_, _, base := planFixture()
	extended := strings.Replace(base, `"max_segments":3`, `"max_segments":11,"long_running":true,"retain_input":true`, 1)
	const progress = `"furthest_step":7,"total_steps":20,"held_micros":300000`
	inject := func(body, fields string) string { return strings.Replace(body, `"plan":{`, `"plan":{`+fields+",", 1) }
	response := inject(extended, progress)
	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, response) }
	out, err := runGPU(t, "session", serve, "jobs", "plan", "show", gpuID, "--json")
	if err != nil || !sameGPUJSON(out, response) {
		t.Fatal(out, err)
	}
	out, err = runGPU(t, "session", serve, "jobs", "plan", "show", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "plan progress", out, "7/20", "reported", "0,3 €", "held", "checkpoint")
	for _, bad := range []string{
		inject(base, progress),
		inject(extended, `"held_micros":5`),
		inject(extended, strings.Replace(progress, "300000", "-1", 1)),
		inject(extended, strings.Replace(progress, "300000", "40000000", 1)),
		inject(extended, strings.Replace(progress, "7", "21", 1)),
		inject(extended, strings.Replace(progress, "7", "-1", 1)),
		inject(extended, strings.Replace(progress, "20", "0", 1)),
		inject(extended, strings.Replace(progress, "20", "10001", 1)),
	} {
		_, d := gpuRefusal(t, "jobs plan show "+gpuID, 200, bad)
		wantAll(t, "invalid progress", d, "invalid_plan")
	}
}
