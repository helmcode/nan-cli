package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/helmcode/nan-cli/internal/session"
	"github.com/helmcode/nan-cli/internal/telemetry"
)

// canary marks every value a member could type or a server could answer
// with. None of it may reach a telemetry body.
const canary = "canary"

// Real commands, real error paths, hostile arguments: URLs, paths, keys,
// emails and prompts go in, and the telemetry the platform receives carries
// command names, exit codes, durations and error kinds, nothing else.
func TestNoArgumentReachesTelemetry(t *testing.T) {
	sent := signedInWithAFakePlatform(t)

	for _, args := range [][]string{
		{"me"},
		{"me", "--bogus=https://canary.example/x"},
		{"runs", "show", "6f1c2a9b-0000-4000-8000-00000000ca1a"},
		{"secrets", "show", "CANARY_TOKEN"},
		{"runs", "show", "https://canary.example/runs/1"},
		{"runs", "logs", "/Users/canary/secret.txt"},
		{"secrets", "show", "sk-canary0123456789"},
		{"approvals", "show", "canary@example.com"},
		{"canary-command", "summarise the canary prompt"},
		{"--version"},
	} {
		run(args)
	}
	if err := telemetry.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	all := sent()
	if !strings.Contains(all, `"command_run"`) || !strings.Contains(all, `"error_shown"`) {
		t.Fatalf("the commands were not reported: %s", all)
	}
	for _, name := range []string{
		`"command":"me"`, `"command":"runs show"`, `"command":"unknown"`, `"command":"root"`,
		`"kind":"api"`, `"kind":"usage"`,
	} {
		if !strings.Contains(all, name) {
			t.Errorf("no %s in %s", name, all)
		}
	}
	if strings.Contains(strings.ToLower(all), canary) {
		t.Errorf("a canary reached the wire: %s", all)
	}
}

// signedInWithAFakePlatform gives the test its own HOME with a session in it
// and points the CLI at a fake platform. Every call fails with a message
// full of canaries, which the CLI prints and telemetry must not repeat,
// except telemetry batches, which are taken. sent returns their bodies.
func signedInWithAFakePlatform(t *testing.T) (sent func() string) {
	t.Helper()
	// The send that Start runs in the background can outlive a command, so
	// HOME is removed best effort rather than by t.TempDir, which fails the
	// test on a file written after it ends.
	home, err := os.MkdirTemp("", "nan-telemetry-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("NAN_TELEMETRY", "")
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("NAN_NO_UPDATE_CHECK", "1")
	t.Setenv("NAN_NO_BROWSER", "1")
	t.Setenv("NAN_TOKEN", "")
	t.Setenv("NAN_API_KEY", "")

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/cli/telemetry" {
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":1,"duplicates":0,"dropped":0}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"canary message for canary@example.com at /Users/canary"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("NAN_API_URL", srv.URL)
	t.Setenv("NAN_INFERENCE_URL", srv.URL)
	t.Setenv("NAN_APP_URL", srv.URL)

	if err := session.Save(&session.Session{Token: "session-token-canary"}); err != nil {
		t.Fatal(err)
	}
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(bodies, "\n")
	}
}

// The shell runs the hidden completion commands on every TAB once the
// member installed `nan completion <shell>`. They are not the member
// running the CLI, so they record, queue and send nothing.
func TestShellCompletionIsNotReported(t *testing.T) {
	sent := signedInWithAFakePlatform(t)
	for _, args := range [][]string{
		{"__complete", "ru"},
		{"__completeNoDesc", "runs", ""},
	} {
		if code := run(args); code != 0 {
			t.Errorf("%v exited %d", args, code)
		}
	}
	if err := telemetry.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"telemetry-queue.json", "install_id"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("completion wrote %s: %v", name, err)
		}
	}
	if got := sent(); got != "" {
		t.Errorf("completion sent %s", got)
	}
}
