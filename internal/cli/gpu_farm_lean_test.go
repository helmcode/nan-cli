package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFarmLeanPlan(t *testing.T) {
	dir := t.TempDir()
	scene := filepath.Join(dir, "scene.blend")
	if err := os.WriteFile(scene, []byte("BLENDER-v405fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, lean := range []bool{false, true} {
		out := filepath.Join(t.TempDir(), "plan")
		args := []string{"machines", "farm", "plan", scene, "--out", out, "--last", "2", "--json"}
		want := "blender-4.5-v1"
		if lean {
			args = append(args, "--lean")
			want = "blender-farm-4.5-v1"
		}
		result, err := runGPU(t, "", machineNoRequest(t), args...)
		if err != nil {
			t.Fatal(result, err)
		}
		var display struct {
			Runtime string `json:"runtime"`
			Digest  string `json:"plan_sha256"`
		}
		if json.Unmarshal([]byte(result), &display) != nil || display.Runtime != want {
			t.Fatal(result)
		}
		j, err := openFarm(out)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(j.close)
		plan, err := j.load()
		if err != nil || plan.digest() != display.Digest {
			t.Fatal(plan, err)
		}
		data, err := j.root.ReadFile("plan.json")
		if err != nil || strings.Contains(string(data), `"runtime":`) != lean || lean && !strings.Contains(string(data), want) {
			t.Fatalf("plan %s %v", data, err)
		}
	}
}

func TestFarmLeanApprovalAndRecovery(t *testing.T) {
	j, p, s, a := farmFixture(t)
	legacyDigest := p.digest()
	p.Runtime = "blender-farm-4.5-v1"
	if !p.valid() || p.digest() == legacyDigest || a.valid(p) || j.launch(t.Context(), p, a, s) == nil || len(s.counts) > 0 {
		t.Fatal("old approval used for lean runtime")
	}
	a.Digest = p.digest()
	s.quoted.Runtime = "blender-farm-4.5-v1"
	if err := j.launch(t.Context(), p, a, s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.counts, []string{"upload", "upload", "quote", "start", "quote", "start"}) {
		t.Fatal(s.counts)
	}
	runs, err := j.runs(t.Context(), p, s)
	if err != nil || len(runs) != 2 || runs[0].ID == "" || runs[1].ID == "" {
		t.Fatal(runs, err)
	}
	var intent farmIntent
	if j.read(farmQuoteName(0), &intent) != nil || intent.Quote.Runtime != string(p.Runtime) {
		t.Fatal(intent)
	}
	intent.Quote.Runtime = machineBlenderRuntime
	data, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(j.path(farmQuoteName(0)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	runs, err = j.runs(t.Context(), p, s)
	if err != nil || runs[0].Status != "uncertain" || runs[1].ID == "" {
		t.Fatal(runs, err)
	}
	if next, e := (farmReport{Settled: true}).resumePlan(p); e != nil || next.Runtime != p.Runtime {
		t.Fatal("resume changed runtime", next, e)
	}
	if err = j.saveVerified(p, farmReport{Complete: true, hashes: map[int]string{1: "frame"}}); err != nil {
		t.Fatal(err)
	}
	p.Runtime = ""
	if _, err = j.runs(t.Context(), p, s); err == nil {
		t.Fatal("recovered lean farm with standard plan")
	}
	if err = j.saveVerified(p, farmReport{Complete: true, hashes: map[int]string{1: "frame"}}); err == nil {
		t.Fatal("assembly verification reused across runtimes")
	}
	p.Runtime = "other"
	if p.valid() {
		t.Fatal("accepted unknown runtime")
	}
}

func TestFarmLeanDeclinesChangedRuntime(t *testing.T) {
	for _, lean := range []bool{false, true} {
		j, p, s, a := farmFixture(t)
		if lean {
			p.Runtime = "blender-farm-4.5-v1"
		} else {
			s.quoted.Runtime = "blender-farm-4.5-v1"
		}
		a.Digest = p.digest()
		if j.launch(t.Context(), p, a, s) == nil || slices.Contains(s.counts, "start") || j.exists(farmQuoteName(0)) {
			t.Fatal(s.counts)
		}
	}
}

func TestFarmLeanAvailabilityBeforeUpload(t *testing.T) {
	enabled := `{"blender_farm_runtime":"blender-farm-4.5-v1",` + largeCapsJSON[1:]
	for _, tc := range []struct {
		name, caps string
		ok         bool
	}{
		{"enabled", enabled, true},
		{"old server", largeCapsJSON, false},
		{"unknown format", `{"blender_farm_runtime":{},` + largeCapsJSON[1:], false},
		{"unknown runtime", strings.Replace(enabled, "blender-farm-4.5-v1", "blender-farm-4.6-v1", 1), false},
		{"no medium Blender", strings.Replace(enabled, `,"blender-4.5-v1"`, "", 1), false},
		{"duplicate", `{"blender_farm_runtime":"blender-farm-4.5-v1",` + enabled[1:], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected write")
				}
				switch r.URL.Path {
				case machineAPI + "/capabilities":
					_, _ = io.WriteString(w, tc.caps)
				case "/api/auth/me":
					_, _ = io.WriteString(w, `{"userUUID":"`+gpuID+`","email":"user@example.test"}`)
				case "/api/gpu":
					_, _ = io.WriteString(w, `{"currency":"eur","balance_micros":5000000,"available_micros":1234567}`)
				default:
					t.Error(r.URL.Path)
				}
			})
			c.runtime = "blender-farm-4.5-v1"
			if _, err := c.preflight(t.Context()); (err == nil) != tc.ok {
				t.Fatalf("preflight %v", err)
			}
			if !tc.ok {
				if tc.name == "unknown format" {
					standard := c
					standard.runtime = ""
					if _, err := standard.profile(t.Context()); err != nil {
						t.Fatal("future farm extension blocked regular Blender", err)
					}
				}
				path, data := machinePackFixture(t, []byte("scene"))
				if _, err := c.upload(t.Context(), path, isolatedBundleDigest(data)); err == nil {
					t.Fatal("uploaded without lean support")
				}
			}
		})
	}
}

func TestFarmLeanClientRejectsSubstitution(t *testing.T) {
	for _, rt := range []string{"blender-4.5-v1", "blender-farm-4.5-v1"} {
		t.Run(rt, func(t *testing.T) {
			q := farmTestQuote()
			q.Runtime = rt
			var starts atomic.Int32
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case machineAPI + "/quote":
					b, _ := io.ReadAll(r.Body)
					if !sameGPUJSON(string(b), `{"project_id":"`+gpuID+`","storage":"medium-v1","runtime":"blender-farm-4.5-v1","minutes":120}`) {
						t.Error("wrong runtime", string(b))
					}
					_ = json.NewEncoder(w).Encode(q)
				case machineAPI + "/start":
					starts.Add(1)
					_, _ = io.WriteString(w, farmTestRun)
				default:
					t.Error(r.URL.Path)
				}
			})
			c.runtime = "blender-farm-4.5-v1"
			want := rt == string(c.runtime)
			if _, err := c.quote(t.Context(), gpuID, q.SHA256, q.Minutes, machineQuoteFilters{}); (err == nil) != want {
				t.Fatal(err)
			}
			if _, err := c.start(t.Context(), q, false); (err == nil) != want || starts.Load() > 1 || (starts.Load() == 1) != want {
				t.Fatal(err, starts.Load())
			}
		})
	}
}
