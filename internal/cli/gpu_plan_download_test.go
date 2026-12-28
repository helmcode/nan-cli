package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

func TestPlanDownload(t *testing.T) {
	_, _, plan := planFixture()
	for _, state := range []string{"completed", "active", "blocked", "cancelled", "wrong-root"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "archive.tar")
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected mutation")
					return
				}
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID + "/plan":
					body := strings.Replace(plan, `"active"`, fmt.Sprintf("%q", state), 1)
					if state == "wrong-root" {
						body = strings.ReplaceAll(strings.Replace(plan, gpuID, planCurrent, 1), `"active"`, `"completed"`)
					}
					_, _ = io.WriteString(w, body)
				case "/api/gpu/jobs/" + planCurrent:
					if state != "completed" {
						t.Error("early collection")
					}
					_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job_state":"done","artifact_bytes":4}}`, planCurrent)
				case "/api/gpu/jobs/" + planCurrent + "/artifact?part=0":
					w.Header().Set("Content-Type", "application/octet-stream")
					_, _ = io.WriteString(w, "data")
				default:
					t.Error(r.URL.RequestURI())
					w.WriteHeader(404)
				}
			}
			out, err := runGPU(t, "session", serve, "jobs", "download", gpuID, "--plan", "--out", path, "--json")
			if state != "completed" {
				if _, e := os.Stat(path); err == nil || !os.IsNotExist(e) {
					t.Fatal(out, err, e)
				}
				return
			}
			raw, e := os.ReadFile(path)
			if e != nil || err != nil || string(raw) != "data" || !strings.Contains(out, planCurrent) {
				t.Fatal(out, e, err)
			}
		})
	}
}

func TestPlanDownloadWaitRefusals(t *testing.T) {
	_, _, plan := planFixture()
	for _, state := range []string{"blocked", "cancelled", "elapsed"} {
		response := strings.Replace(plan, `"active"`, fmt.Sprintf("%q", state), 1)
		if state == "elapsed" {
			_, _, response = planFixtureFor(-2 * time.Hour)
		}
		calls := 0
		_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls > 1 || r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/plan") {
				t.Error("unexpected request")
				w.WriteHeader(400)
				return
			}
			_, _ = io.WriteString(w, response)
		}, "jobs", "download", gpuID, "--plan", "--wait", "--out", filepath.Join(t.TempDir(), "archive.tar"))
		if err == nil || calls != 1 {
			t.Fatal(err, calls)
		}
	}
}

func TestPlanCollectorAdvancesAndCancels(t *testing.T) {
	_, _, plan := planFixture()
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/gpu/jobs/"+gpuID+"/plan" {
				t.Error("wrong plan request")
			}
			if calls.Add(1) == 1 {
				_, _ = io.WriteString(w, plan)
				if stop {
					cancel()
				}
				return
			}
			_, _ = io.WriteString(w, strings.Replace(plan, `"active"`, `"completed"`, 1))
		}))
		a := &app{client: api.New("session", api.WithBaseURL(srv.URL))}
		cmd := &cobra.Command{}
		cmd.SetContext(ctx)
		id, err := completedPlanJob(a, cmd, gpuID, true, time.Millisecond)
		cancel()
		srv.Close()
		if stop {
			if err == nil || id != "" || calls.Load() != 1 {
				t.Fatal(id, err, calls.Load())
			}
		} else if err != nil || id != planCurrent || calls.Load() != 2 {
			t.Fatal(id, err, calls.Load())
		}
	}
}

func TestPlanDownloadRequiresPlanFlag(t *testing.T) {
	_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, "jobs", "download", gpuID, "--wait", "--out", filepath.Join(t.TempDir(), "archive.tar"))
	if err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Fatal(err)
	}
}
