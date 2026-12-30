package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMachineQuoteFilters(t *testing.T) {
	const base = `"minutes":120,"project_id":"` + gpuID + `"`
	const gpu = `"gpu":"RTX 4090"`
	const region = `"region":"North America"`
	const checkpoint = `,"checkpoint_sha256":"` + gpuIsolatedBundleSHA + `"}`
	caps := `{"quote_filters":true,"sessions":` + sessionProfileFixture + `,` + largeCapsJSON[1:]
	east := strings.Replace(machineQuoteJSON, "Europe", "North America", 1)
	session := strings.Replace(east, `"collection_seconds":600`, `"collection_seconds":840,"session_id":"`+sessionKeyFixture+`"`, 1)
	for _, tc := range []struct {
		name                  string
		args                  []string
		route, body, response string
	}{
		{"machine gpu", []string{"quote", gpuID, "--gpu", "RTX 4090"}, machineAPI, base + "," + gpu, machineQuoteJSON},
		{"machine region resume", []string{"quote", gpuID, "--resume", gpuID, "--region", "North America"}, machineAPI, base + "," + region + `,"resume_id":"` + gpuID + `"`, strings.TrimSuffix(east, "}") + checkpoint},
		{"storage", []string{"quote", gpuID, "--gpu", "RTX 4090", "--region", "North America", "--storage", "medium-v1"}, machineAPI, base + "," + region + "," + gpu + `,"storage":"medium-v1"`, strings.Replace(east, `"collection_seconds":600`, `"storage":"medium-v1","collection_seconds":1908`, 1)},
		{"session", []string{"sessions", "quote", "--project", gpuID, "--region", "North America"}, sessionAPIBase, base + "," + region + `,"runtime":"pytorch-v1"`, session},
		{"session resume", []string{"sessions", "quote", "--resume", sessionKeyFixture, "--region", "North America", "--gpu", "RTX 4090"}, sessionAPIBase, gpu + "," + region + `,"runtime":"pytorch-v1","minutes":120,"resume_id":"` + sessionKeyFixture + `"`, strings.TrimSuffix(session, "}") + checkpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			args := append([]string{"machines", "--json"}, tc.args...)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					if r.Method != "GET" || r.URL.Path != machineAPI+"/capabilities" {
						t.Error(r.URL.Path)
					}
					_, _ = io.WriteString(w, caps)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != tc.route+"/quote" || !sameGPUJSON(string(raw), "{"+tc.body+"}") {
					t.Error(r.URL.Path, string(raw))
				}
				_, _ = io.WriteString(w, tc.response)
			}, append(args, "--minutes", "120")...)
			if err != nil || calls.Load() != 2 || !sameGPUJSON(out, tc.response) {
				t.Fatal(out, err)
			}
		})
	}
}

func TestMachineQuoteFilterRejections(t *testing.T) {
	for _, cmd := range []string{"machines quote " + gpuID, "machines sessions quote --project " + gpuID} {
		t.Run(cmd, func(t *testing.T) {
			args := strings.Fields(cmd + " --minutes 120 --json")
			for _, bad := range []string{"--gpu=", "--gpu=4090", "--gpu=RTX 6000", "--region=", "--region=usa", "--region=Europe "} {
				if _, err := runGPU(t, "session", machineNoRequest(t), append(args, bad)...); err == nil {
					t.Error("accepted", bad)
				}
			}
			q := machineQuoteJSON
			if strings.Contains(cmd, "sessions") {
				q = strings.Replace(q, `"collection_seconds":600`, `"collection_seconds":840,"session_id":"`+sessionKeyFixture+`"`, 1)
			}
			caps := `{"quote_filters":true,` + quickMachineCaps()[1:]
			for _, tc := range []struct{ name, caps, reply, code string }{
				{"legacy", quickMachineCaps(), "", "quote_filters_unavailable"},
				{"ambiguous capability", `{"quote_filters":false,` + caps[1:], "", "invalid_response"},
				{"unavailable", strings.Replace(caps, `"available":true`, `"available":false`, 1), "", "machines_unavailable"},
				{"disabled", strings.Replace(caps, `"quote_filters":true`, `"quote_filters":false`, 1), "", "quote_filters_unavailable"},
				{"gpu", caps, strings.Replace(q, "RTX 4090", "RTX 3090", 1), "invalid_response"},
				{"region", caps, strings.Replace(q, "Europe", "Asia", 1), "invalid_response"},
				{"ambiguous", caps, `{"gpu":"RTX 3090",` + q[1:], "invalid_response"},
				{"no match", caps, `{"error":"machine_no_match","detail":"private-value"}`, "machine_no_match"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var calls atomic.Int32
					out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
						if calls.Add(1) == 1 {
							if r.Method != "GET" || r.URL.Path != machineAPI+"/capabilities" {
								t.Error(r.URL.Path)
							}
							_, _ = io.WriteString(w, tc.caps)
							return
						}
						if tc.code == "machine_no_match" {
							w.WriteHeader(409)
						}
						_, _ = fmt.Fprint(w, tc.reply)
					}, append(args, "--gpu", "RTX 4090", "--region", "Europe")...)
					want := int32(2)
					if tc.reply == "" {
						want = 1
					}
					if err == nil || out != "" || calls.Load() != want || gpuFailure(err).Code != tc.code {
						t.Fatal(out, err, calls.Load())
					}
					if tc.code == "machine_no_match" && (!strings.Contains(gpuFailure(err).Message, "region") || strings.Contains(err.Error(), "private-value")) {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestMachineQuoteFilterDiscovery(t *testing.T) {
	caps := `{"quote_filters":true,` + machineCapsJSON[1:]
	h := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, caps) }
	out, err := runGPU(t, "session", h, "machines", "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, caps) {
		t.Fatal(out, err)
	}
	out, err = runGPU(t, "session", h, "machines", "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "quote filters", out, "--gpu", "--region")
}
