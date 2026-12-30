package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const (
	sessionAPIBase        = machineAPI + "/sessions"
	sessionKeyFixture     = "d1f0139e-82a4-4db4-bc60-efb49392b68c"
	sessionProfileFixture = `{"version":1,"available":true,"runtimes":["pytorch-v1","blender-4.5-v1"],"snapshot_bytes":134217728,"retention_days":30,"idle_seconds":900,"capture_reserve_seconds":840}`
)

func TestGPUReusableSessionCaps(t *testing.T) {
	for _, profile := range []string{sessionProfileFixture, "null", "false", strings.Replace(sessionProfileFixture, "840", "0", 1), strings.Replace(sessionProfileFixture, "pytorch-v1", "unreal-linux-v1", 1)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, strings.TrimSuffix(machineCapsJSON, "}")+`,"sessions":`+profile+`}`)
		}, "machines", "capabilities", "--json")
		if err != nil || strings.Contains(out, `"sessions":`) != (profile == sessionProfileFixture) {
			t.Fatal(out, err)
		}
	}
}

func TestGPUReusableSessionAdmission(t *testing.T) {
	quote := strings.Replace(machineQuoteJSON, `"collection_seconds":600`, `"collection_seconds":840,"session_id":"`+sessionKeyFixture+`"`, 1)
	resume := strings.TrimSuffix(quote, "}") + `,"checkpoint_sha256":"` + gpuIsolatedBundleSHA + `"}`
	start := `{"idle_seconds":600,"session_id":"` + sessionKeyFixture + `","quote_id":"` + gpuID + `","rental_id":"` + gpuID + `","max_micros":1252500,"limit_micros":3000000}`
	for _, tt := range []struct {
		args, body, want string
		ok               bool
	}{
		{"quote --project " + gpuID + " --minutes 120", quote, "project_id", true},
		{"quote --resume " + sessionKeyFixture + " --minutes 120", resume, "resume_id", true},
		{"quote --resume " + strings.ToUpper(sessionKeyFixture) + " --minutes 120", resume, "resume_id", true},
		{"start " + strings.ToUpper(gpuID) + " --max-micros 1252500 --limit-micros 3000000", start, "limit_micros", true},
		{"quote --resume " + gpuID + " --minutes 120", resume, "resume_id", false},
		{"quote --project " + gpuID + " --minutes 120", resume, "project_id", false},
		{"quote --resume " + sessionKeyFixture + " --minutes 120", quote, "resume_id", false},
		{"quote --project " + gpuID + " --minutes 120", strings.Replace(quote, "1252500", "1", 1), "project_id", false},
		{"start " + gpuID + " --max-micros 1252500 --limit-micros 3000000", start, "limit_micros", true},
		{"start " + gpuID + " --max-micros 1252500 --limit-micros 3000000", strings.Replace(start, "3000000", "3000001", 1), "limit_micros", false},
	} {
		args := strings.Fields(tt.args)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if args[0] == "start" && r.Method == "GET" && r.URL.Path == machineAPI+"/capabilities" {
				_, _ = fmt.Fprint(w, quickMachineCaps())
				return
			}
			if r.Method != "POST" || r.URL.Path != sessionAPIBase+"/"+args[0] {
				t.Error(r.URL.Path)
			}
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req[tt.want] == nil || (args[0] == "quote" && (len(req) != 3 || req["runtime"] != machineRuntime || req["minutes"] != float64(120))) || (args[0] == "start" && (len(req) != 4 || req["idle_seconds"] != float64(600) || req["quote_id"] != gpuID || req["limit_micros"] != float64(3000000) || req["max_micros"] != float64(1252500))) {
				t.Error(req)
			}
			_, _ = fmt.Fprint(w, tt.body)
		}, append([]string{"machines", "sessions", "--json"}, args...)...)
		if (err == nil) != tt.ok || (tt.ok && !strings.Contains(out, sessionKeyFixture)) {
			t.Fatal(tt.args, out, err)
		}
		if !tt.ok && args[0] == "start" && gpuFailure(err).Code != "start_outcome_unknown" {
			t.Fatal(err)
		}
	}
}

func TestGPUReusableSessionRejects(t *testing.T) {
	for _, args := range []string{"quote --minutes 60", "quote --project " + gpuID + " --resume " + gpuID + " --minutes 60", "quote --project " + gpuID + " --minutes 15", "quote --project " + gpuID + " --minutes 60 --runtime unreal-linux-v1", "start " + gpuID + " --max-micros 100", "start " + gpuID + " --max-micros 100 --limit-micros 90"} {
		if _, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "sessions"}, strings.Fields(args)...)...); err == nil {
			t.Fatal(args)
		}
	}
}

func TestGPUReusableSessionDiagnostics(t *testing.T) {
	for _, code := range []string{"session_not_settled", "session_pausing", "command_not_active", "command_id_conflict", "session_busy", "session_not_ready", "session_window_exhausted", "minutes_too_short", "budget_conflict"} {
		_, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(409)
			_, _ = fmt.Fprintf(w, `{"error":"%s","min_minutes":25,"message":"private"}`, code)
		}, "machines", "sessions", "quote", "--resume", gpuID, "--minutes", "20")
		if err == nil || gpuFailure(err).Code != code || strings.Contains(err.Error(), "private") || (code == "minutes_too_short" && !strings.Contains(err.Error(), "--minutes 25")) {
			t.Fatal(code, err)
		}
	}
}

func TestGPUReusableSessionQuota(t *testing.T) {
	const usage = `{"used_bytes":4096,"available_bytes":107374178304,"session_bytes":4096,"limit_bytes":107374182400,"versions":1,"drafts":1,"limit_versions":128,"limit_drafts":8}`
	for _, tt := range []struct {
		wire string
		want bool
	}{
		{usage, true},
		{strings.Replace(usage, "4096", "-1", 1), false},
		{strings.Replace(usage, "107374178304", "0", 1), false},
		{strings.Replace(usage, `"session_bytes":4096`, `"session_bytes":4097`, 1), false},
		{strings.Replace(usage, `"drafts":1`, `"drafts":2`, 1), false},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"volumes":[],"usage":`+tt.wire+"}")
		}, "machines", "volume", "list", "--json")
		if (err == nil) != tt.want || (tt.want && !strings.Contains(out, "session_bytes")) {
			t.Fatal(tt.wire, out, err)
		}
	}
}
