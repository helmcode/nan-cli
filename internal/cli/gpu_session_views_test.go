package cli

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

const (
	rentalViewSession = "f31f01aa-909e-4761-a62e-2f853575a09c"
	rentalViewAPI     = machineAPI + "/sessions"
	rentalViewBase    = `{"rental_id":"` + gpuID + `","session_id":"` + rentalViewSession + `","quote_id":"a9913712-ee0f-46a9-9b21-ac84a177fb8b","runtime":"pytorch-v1","gpu":"RTX 4090","region":"Europe","state":"ready","phase":"idle","pause_pending":false,"created_at":"2030-01-01T10:00:00Z","billing_started_at":"2030-01-01T10:01:00Z","ready_at":"2030-01-01T10:03:00Z","deadline":"2030-01-01T11:03:00Z","hourly_micros":450000,"max_micros":850000,"held_micros":850000,"cost_micros":100000,"limit_micros":2000000,"remaining_micros":1000000,"snapshot_bytes":0,"resumable":false}`
)

func rentalViewResponse(t *testing.T, path, data string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != rentalViewAPI+path || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Errorf("wrong session read %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, data)
	}
}

func settledSessionView() string {
	return strings.NewReplacer(`"ready"`, `"stopped"`, `"idle"`, `"paused"`, `"held_micros":850000`, `"held_micros":0`, `"snapshot_bytes":0`, `"snapshot_bytes":512,"snapshot_expires_at":"2030-01-31T10:10:00Z","billing_ended_at":"2030-01-01T10:10:00Z"`, `"resumable":false`, `"resumable":true`).Replace(rentalViewBase)
}

func TestGPUSessionViews(t *testing.T) {
	for _, tc := range []struct{ args, path, response string }{
		{"list", "", `{"rentals":[]}`},
		{"list", "", `{"rentals":[` + rentalViewBase + `]}`},
		{"get " + gpuID, "/" + gpuID, rentalViewBase},
		{"wait " + gpuID + " --until idle", "/" + gpuID, rentalViewBase},
		{"wait " + gpuID + " --until settled", "/" + gpuID, settledSessionView()},
		{"wait " + gpuID + " --until settled", "/" + gpuID, strings.NewReplacer(`"stopped"`, `"failed"`, `"paused"`, `"failed","failure_code":"interrupted"`).Replace(settledSessionView())},
	} {
		out, err := runGPU(t, "session", rentalViewResponse(t, tc.path, tc.response), strings.Fields("machines sessions "+tc.args+" --json")...)
		if err != nil || !sameGPUJSON(out, tc.response) {
			t.Fatalf("%s: %s %v", tc.args, out, err)
		}
	}
	out, err := runGPU(t, "session", rentalViewResponse(t, "/"+gpuID, rentalViewBase), "machines", "sessions", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "costs", out, gpuID, rentalViewSession, "idle", "0,85 €", "0,1 €", "2 €", "1 €", "2030-01-01T11:03:00Z")
	out, err = runGPU(t, "session", rentalViewResponse(t, "/"+gpuID, settledSessionView()), "machines", "sessions", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "resume", out, "paused", "512", "2030-01-31T10:10:00Z", "2030-01-01T10:10:00Z", "--resume", rentalViewSession)
}

func TestGPUSessionViewPrivacy(t *testing.T) {
	for _, warning := range []string{"snapshot_failed", "storage_full", "transfer_failed"} {
		extra := `"correction_needed","warning":"` + warning + `","log_base64":"private-data","command":"private-code"`
		if warning == "snapshot_failed" {
			extra += `,"snapshot_error":{"code":"snapshot_too_large","path":"private-name\u001b[0m"}`
		}
		response := strings.Replace(rentalViewBase, `"idle"`, extra, 1)
		for _, args := range []string{"get " + gpuID, "get " + gpuID + " --json", "wait " + gpuID + " --until idle --timeout 1s --json", "wait " + gpuID + " --until settled --timeout 1s"} {
			if warning == "transfer_failed" && strings.HasPrefix(args, "wait") {
				continue
			}
			out, err := runGPU(t, "session", rentalViewResponse(t, "/"+gpuID, response), strings.Fields("machines sessions "+args)...)
			if strings.HasPrefix(args, "wait") {
				wantCode := "correction_needed"
				if warning == "storage_full" {
					wantCode = "storage_full"
				}
				if err == nil || gpuFailure(err).Code != wantCode || strings.HasSuffix(args, "--json") && out != "" {
					t.Fatalf("%s: %q %v", args, out, err)
				}
				out += gpuFailure(err).Message
			} else if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, warning) || strings.Contains(out, "private-") || strings.Contains(out, "\x1b[0m") {
				t.Fatalf("warning %q", out)
			}
			if warning == "snapshot_failed" && !strings.Contains(out, "snapshot_too_large") {
				t.Fatalf("missing diagnostic %q", out)
			}
		}
	}
}

func TestGPUSessionViewRefusals(t *testing.T) {
	for _, args := range []string{"list extra", "get ../bad", "wait " + gpuID + " --until unknown", "wait " + gpuID + " --until idle --wait-for-space", "wait " + gpuID + " --until settled --timeout -1s", "wait " + gpuID + " --until idle --timeout 0"} {
		out, err := runGPU(t, "session", machineNoRequest(t), strings.Fields("machines sessions "+args+" --json")...)
		if err == nil || out != "" {
			t.Fatal(args, out, err)
		}
	}
	for _, change := range [][2]string{
		{gpuID, rentalViewSession},
		{"RTX 4090", `private\u001b[1m`},
		{"Europe", "ngpu_private"},
		{"pytorch-v1", "unreal-linux-v1"},
		{"idle", "paused"},
		{"ready\"", "failed\""},
		{`"held_micros":850000`, `"held_micros":850001`},
		{`"remaining_micros":1000000`, `"remaining_micros":2000001`},
		{`"cost_micros":100000`, `"cost_micros":-1`},
		{`"resumable":false`, `"resumable":true`},
		{`"snapshot_bytes":0`, `"snapshot_bytes":512`},
		{`"snapshot_bytes":0`, `"snapshot_bytes":134217729,"snapshot_expires_at":"2030-01-01T12:00:00Z"`},
		{`"pause_pending":false,`, ""},
		{`"held_micros":850000,`, ""},
		{"2030-01-01T10:00:00Z", "private"},
	} {
		body := strings.Replace(rentalViewBase, change[0], change[1], 1)
		out, err := runGPU(t, "session", rentalViewResponse(t, "/"+gpuID, body), "machines", "sessions", "get", gpuID, "--json")
		if err == nil || out != "" || gpuFailure(err).Code != "invalid_response" {
			t.Fatalf("%v: %q %v", change, out, err)
		}
	}
	for _, body := range []string{`{}`, `{"rentals":null}`, `{"rentals":[` + rentalViewBase + `,{}]}`, `{"rentals":[` + rentalViewBase + `,` + rentalViewBase + `]}`} {
		out, err := runGPU(t, "session", rentalViewResponse(t, "", body), "machines", "sessions", "list")
		if err == nil || out != "" {
			t.Fatal(out, err)
		}
	}
}

func TestGPUSessionViewsWait(t *testing.T) {
	for _, tc := range []struct{ target, body, code string }{
		{"idle", settledSessionView(), "session_ended"},
		{"idle", strings.Replace(rentalViewBase, `"idle"`, `"staging"`, 1), "wait_timeout"},
		{"settled", rentalViewBase, "wait_timeout"},
		{"settled", strings.NewReplacer(`"idle"`, `"correction_needed","warning":"snapshot_failed"`, `"pause_pending":false`, `"pause_pending":true`).Replace(rentalViewBase), "wait_timeout"},
		{"settled", strings.NewReplacer(`"ready"`, `"stopping"`, `"idle"`, `"stopping"`).Replace(rentalViewBase), "wait_timeout"},
	} {
		var calls atomic.Int32
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			rentalViewResponse(t, "/"+gpuID, tc.body)(w, r)
		}, "machines", "sessions", "wait", gpuID, "--until", tc.target, "--timeout", "250ms", "--json")
		if err == nil || out != "" || gpuFailure(err).Code != tc.code || calls.Load() != 1 {
			t.Fatal(tc.target, out, err, calls.Load())
		}
	}
}

func TestGPUSessionViewsPolling(t *testing.T) {
	for _, mode := range []string{"cancel", "recover", "exhaust", "permanent"} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		err := pollSession(ctx, gpuID, time.Millisecond, func(context.Context) (bool, error) {
			calls++
			switch mode {
			case "cancel":
				cancel()
			case "permanent":
				return false, machineInvalid()
			case "exhaust":
				return false, &api.Error{Status: 503}
			case "recover":
				if calls < 3 {
					return false, &api.Error{Status: 429}
				}
				return calls == 4, nil
			}
			return false, nil
		})
		cancel()
		switch mode {
		case "recover":
			if err != nil || calls != 4 {
				t.Fatal(mode, calls, err)
			}
		case "cancel":
			if err == nil || gpuFailure(err).Code != "wait_cancelled" || calls != 1 {
				t.Fatal(mode, calls, err)
			}
		case "exhaust":
			if err == nil || calls != 4 {
				t.Fatal(mode, calls, err)
			}
		case "permanent":
			if err == nil || calls != 1 {
				t.Fatal(mode, calls, err)
			}
		}
	}
}

func TestGPUSessionViewsProgress(t *testing.T) {
	for _, phase := range []string{"queued", "provisioning", "executing", "saving", "pausing", "staging", "idle"} {
		body := strings.Replace(rentalViewBase, `"idle"`, `"`+phase+`"`, 1)
		switch phase {
		case "queued", "provisioning":
			body = strings.Replace(body, `"ready"`, `"`+phase+`"`, 1)
		case "executing":
			body = strings.Replace(body, `"executing"`, `"executing","command_id":"`+gpuID+`"`, 1)
		case "pausing":
			body = strings.Replace(body, `"pause_pending":false`, `"pause_pending":true`, 1)
		}
		out, err := runGPU(t, "session", rentalViewResponse(t, "/"+gpuID, body), "machines", "sessions", "get", strings.ToUpper(gpuID))
		if err != nil {
			t.Fatal(phase, err)
		}
		wantAll(t, phase, out, phase, "committed 1 €", "remaining after holds 1 €")
		if phase == "pausing" {
			wantAll(t, phase, out, "Pause pending")
		}
		if phase == "executing" {
			wantAll(t, phase, out, "Latest command "+gpuID)
		}
	}
	body := `{"rentals":[` + settledSessionView() + `]}`
	out, err := runGPU(t, "session", rentalViewResponse(t, "", body), "machines", "sessions", "list")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "summary", out, gpuID, rentalViewSession, "paused", "resumable", "0,1 €")
	if strings.Contains(out, "Review a new quote") {
		t.Fatal("list must stay compact", out)
	}
}

func TestGPUSessionWaitRecoversAutomaticRetries(t *testing.T) {
	for _, warning := range []string{"transfer_failed", "storage_full"} {
		t.Run(warning, func(t *testing.T) {
			t.Parallel()
			interrupted := strings.Replace(rentalViewBase, `"idle"`, `"correction_needed","warning":"`+warning+`","command":"private-code"`, 1)
			args := []string{"machines", "sessions", "wait", gpuID, "--until", "settled", "--timeout", "15s"}
			if warning == "storage_full" {
				args = append(args, "--wait-for-space", "--json")
			}
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				body := settledSessionView()
				if calls.Add(1) == 1 {
					body = interrupted
				}
				rentalViewResponse(t, "/"+gpuID, body)(w, r)
			}, args...)
			if err != nil || calls.Load() != 2 || !strings.Contains(out, "paused") || strings.Contains(out, "private-code") {
				t.Fatal(out, err, calls.Load())
			}
			if warning == "transfer_failed" && !strings.Contains(out, warning) || warning == "storage_full" && strings.Contains(out, warning) {
				t.Fatal(out)
			}
		})
	}
}
