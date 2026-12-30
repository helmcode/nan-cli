package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func quickMachineCaps() string {
	return strings.TrimSuffix(machineCapsJSON, "}") + `,"alternate_host":true,"sessions":` + strings.TrimSuffix(sessionProfileFixture, "}") + `,"quick_idle_seconds":600}}`
}

func TestGPUMachineStartOptions(t *testing.T) {
	const (
		single    = "machines start " + gpuID + " --max-micros 1252500"
		session   = "machines sessions start " + gpuID + " --max-micros 1252500 --limit-micros 3000000"
		alternate = " --alternate-host"
		base      = `{"quote_id":"` + gpuID + `","max_micros":1252500`
		rental    = base + `,"limit_micros":3000000,"idle_seconds":600`
		receipt   = rental + `,"rental_id":"` + gpuID + `","session_id":"` + sessionKeyFixture + `"}`
		conflict  = `{"error":"start_options_conflict","detail":"private-value"}`
	)
	caps := quickMachineCaps()
	legacy := strings.Replace(caps, `,"quick_idle_seconds":600`, "", 1)
	noAlt := strings.Replace(caps, `,"alternate_host":true`, "", 1)
	for _, tc := range []struct {
		name, args, caps, body string
		status                 int
		reply, code            string
	}{
		{"pinned", single, "", base + "}", 200, machineJSON, ""},
		{"single alternative", single + alternate, caps, base + `,"alternate_host":true}`, 200, machineJSON, ""},
		{"ten minute default", session, noAlt, rental + "}", 200, receipt, ""},
		{"session alternative", session + alternate, caps, rental + `,"alternate_host":true}`, 200, receipt, ""},
		{"replay while unavailable", session, strings.ReplaceAll(caps, `"available":true`, `"available":false`), rental + "}", 200, receipt, ""},
		{"old server", session, legacy, "", 0, "", "quick_idle_unavailable"},
		{"no session", session, machineCapsJSON, "", 0, "", "quick_idle_unavailable"},
		{"invalid idle", session, strings.Replace(caps, "600", "601", 1), "", 0, "", "quick_idle_unavailable"},
		{"legacy alternate", single + alternate, machineCapsJSON, "", 0, "", "alternate_host_unavailable"},
		{"session missing alternate", session + alternate, noAlt, "", 0, "", "alternate_host_unavailable"},
		{"alternate disabled", session + alternate, strings.Replace(caps, `"alternate_host":true`, `"alternate_host":false`, 1), "", 0, "", "alternate_host_unavailable"},
		{"unconfirmed idle", session, caps, rental + "}", 200, strings.Replace(receipt, `,"idle_seconds":600`, "", 1), "start_outcome_unknown"},
		{"wrong idle", session, caps, rental + "}", 200, strings.Replace(receipt, "600", "900", 1), "start_outcome_unknown"},
		{"uncertain", single + alternate, caps, base + `,"alternate_host":true}`, 502, "{}", "start_outcome_unknown"},
		{"single conflict", single, "", base + "}", 409, conflict, "start_options_conflict"},
		{"session conflict", session, caps, rental + "}", 409, conflict, "start_options_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			path := machineAPI
			if strings.HasPrefix(tc.args, session) {
				path = sessionAPIBase
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && tc.caps != "" {
					if r.Method != "GET" || r.URL.Path != machineAPI+"/capabilities" {
						t.Errorf("expected capability check, got %s %s", r.Method, r.URL.Path)
					}
					_, _ = io.WriteString(w, tc.caps)
					return
				}
				raw, readErr := io.ReadAll(r.Body)
				if tc.body == "" || readErr != nil || r.Method != "POST" || r.URL.Path != path+"/start" || !sameGPUJSON(string(raw), tc.body) {
					t.Errorf("unexpected start %s %s %s", r.Method, r.URL.Path, raw)
					w.WriteHeader(400)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}, strings.Fields(tc.args+" --json")...)
			want := int32(1)
			if tc.caps != "" && tc.body != "" {
				want++
			}
			if calls.Load() != want {
				t.Errorf("%d requests, want %d", calls.Load(), want)
			}
			if tc.code == "" {
				if err != nil || !strings.Contains(out, gpuID) || path == sessionAPIBase && !sameGPUJSON(out, receipt) {
					t.Fatal(out, err)
				}
				return
			}
			if err == nil || out != "" || gpuFailure(err).Code != tc.code || strings.Contains(err.Error(), "private-value") {
				t.Fatal(out, err)
			}
			if tc.code == "start_options_conflict" {
				list := "nan gpu machines list"
				if path == sessionAPIBase {
					list = "nan gpu machines sessions list"
				}
				wantAll(t, tc.name, gpuFailure(err).Message, list, "Do not start")
			}
		})
	}
}

func TestGPUMachineIdleDisplay(t *testing.T) {
	for _, seconds := range []int{600, 900, 42} {
		view := strings.TrimSuffix(rentalViewBase, "}") + fmt.Sprintf(`,"idle_seconds":%d}`, seconds)
		for _, tc := range []struct{ args, path, body string }{
			{"get " + gpuID, "/" + gpuID, view},
			{"list", "", `{"rentals":[` + view + `]}`},
		} {
			out, err := runGPU(t, "session", rentalViewResponse(t, tc.path, tc.body), strings.Fields("machines sessions "+tc.args)...)
			if seconds == 42 {
				if err == nil || out != "" {
					t.Fatal(out, err)
				}
			} else if err != nil || !strings.Contains(out, fmt.Sprintf("%d minutes", seconds/60)) {
				t.Fatal(out, err)
			}
		}
	}
	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, quickMachineCaps()) }
	out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !sameGPUJSON(out, quickMachineCaps()) {
		t.Fatal(out)
	}
	out, err = runGPU(t, "session", serve, "machines", "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "capabilities", out, "10 minutes", "--alternate-host")
	legacy := strings.Replace(quickMachineCaps(), `,"quick_idle_seconds":600`, "", 1)
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, legacy)
	}, "machines", "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "legacy capabilities", out, "15 minutes", "Wait for the server update")
}
