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
	"time"

	"github.com/helmcode/nan-cli/internal/cli"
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
	// Registered after the Setenv calls, so it runs before they are undone:
	// no background send touches the real HOME or the real platform.
	t.Cleanup(telemetry.Drain)

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/cli/telemetry" {
			// Slow enough that a process which did not wait would exit first.
			time.Sleep(150 * time.Millisecond)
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

// Signing in is the one command whose telemetry the process waits for: the
// batch with cli_start has reached the platform by the time run returns,
// without any test hook running the send in line.
func TestSignInIsReportedBeforeRunReturns(t *testing.T) {
	sent := signedOutWithAFakePlatform(t)
	stdin(t, "session-token-canary\n")

	if code := run([]string{"auth", "login", "--token", "-"}); code != 0 {
		t.Fatalf("auth login exited %d", code)
	}
	all := sent()
	if !strings.Contains(all, `"name":"cli_start"`) {
		t.Fatalf("cli_start had not arrived when run returned: %q", all)
	}
}

// An error with nothing to print was never shown to the member, so it is
// not an error_shown; one that was printed is.
func TestSilentErrorsAreNotReported(t *testing.T) {
	sent := signedInWithAFakePlatform(t)
	rec := telemetry.Start(context.Background(), time.Now())
	reportError(rec, &cli.ExitError{Code: 75}, 75)
	rec.Finish()
	if err := telemetry.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if all := sent(); strings.Contains(all, `"error_shown"`) {
		t.Errorf("a silent error was reported: %s", all)
	}

	rec = telemetry.Start(context.Background(), time.Now())
	reportError(rec, &cli.ExitError{Code: 64, Err: io.EOF}, 64)
	rec.Finish()
	if err := telemetry.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if all := sent(); !strings.Contains(all, `"error_shown"`) {
		t.Errorf("a shown error was not reported: %s", all)
	}
}

// signedOutWithAFakePlatform is signedInWithAFakePlatform without the
// session: the test signs in itself.
func signedOutWithAFakePlatform(t *testing.T) (sent func() string) {
	t.Helper()
	sent = signedInWithAFakePlatform(t)
	if err := session.Delete(); err != nil {
		t.Fatal(err)
	}
	return sent
}

// stdin replaces os.Stdin with a pipe holding s.
func stdin(t *testing.T, s string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(s); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; _ = r.Close() })
}

// Previews and targeted setup must not leave telemetry state behind: a
// failed dry run that still creates install_id and telemetry-queue.json is
// a dry run with side effects. Global flags before the command, flags in
// any order and --flag=value spellings all count.
func TestQuiet(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"setup", "--tool", "codex", "--dry-run"}, true},
		{[]string{"setup", "--dry-run", "--tool", "codex"}, true},
		{[]string{"setup", "--tool=codex", "--dry-run=true"}, true},
		{[]string{"--json", "setup", "--tool", "codex"}, true},
		{[]string{"--no-color", "setup", "--key", "-", "--tool", "codex"}, true},
		{[]string{"setup", "--tool", "codex"}, true},
		{[]string{"setup", "--tool="}, true},
		{[]string{"setup", "--dry-run"}, true},
		{[]string{"setup", "--dry-run=1"}, true},
		{[]string{"auth", "status", "--json"}, true},
		{[]string{"--json", "auth", "status"}, true},
		{[]string{"auth", "--json=true", "status"}, true},
		{[]string{"--help"}, true},
		{[]string{"-h"}, true},
		{[]string{"help"}, true},
		{[]string{"help", "auth"}, true},
		{[]string{"auth", "login", "--help"}, true},
		{[]string{"config", "-h"}, true},

		{[]string{"me", "--help=false"}, false},
		{[]string{"run", "explain --help"}, false}, // a prompt, not a flag
		{[]string{"run", "--", "--help"}, false},
		{[]string{"run", "help"}, false},
		{[]string{"setup"}, false},
		{[]string{"setup", "--all"}, false},
		{[]string{"setup", "--key", "-", "--all"}, false},
		{[]string{"setup", "--dry-run=false"}, false},
		{[]string{"setup", "--key", "--tool"}, false}, // --tool is the key's value
		{[]string{"setup", "--", "--tool", "codex"}, false},
		{[]string{"setup", "status", "--tool", "codex"}, false},
		{[]string{"setup", "remove", "--dry-run"}, false},
		{[]string{"auth", "status"}, false},
		{[]string{"auth", "status", "--json=false"}, false},
		{[]string{"auth", "login", "--json"}, false},
		{[]string{"me", "--json"}, false},
		{[]string{"runs", "--token-file", "setup", "--tool", "x"}, false},
		{[]string{"--json", "--dry-run", "me"}, false},
		{nil, false},
	} {
		if got := quiet(tc.args); got != tc.want {
			t.Errorf("quiet(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// End to end through run, signed in with a fake session: the commands that
// preview or target one tool create no telemetry files and send nothing,
// whether they succeed or fail.
func TestPreviewsAndTargetedSetupAreNotReported(t *testing.T) {
	for _, args := range [][]string{
		{"setup", "--tool", "codex", "--dry-run"},
		{"setup", "--tool", "codex", "--dry-run=true"},
		{"--json", "setup", "--dry-run", "--tool=codex"},
		{"setup", "--tool", "codex"},
		{"setup", "--tool", "codex", "--key", "sk-canary0123456789"},
		{"auth", "status", "--json"},
		{"--help"},
		{"config", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			sent := signedInWithAFakePlatform(t)
			run(args)
			if err := telemetry.Flush(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertNoTelemetryFiles(t)
			if got := sent(); got != "" {
				t.Errorf("%v sent %s", args, got)
			}
		})
	}
}

// Unrelated commands, setup's own subcommands included, still report.
//
// Only commands built fresh by each NewRootCmd run here. The package-level
// ones (me, runs, secrets, ...) keep the first context cobra hands them,
// which run cancels on return: running one here would leave it cancelled
// for TestNoArgumentReachesTelemetry, which owns their end-to-end coverage.
// TestQuiet covers `me --json` staying reported.
func TestUnrelatedCommandsStillReport(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "setup", "status"},
		{"setup", "status"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			sent := signedInWithAFakePlatform(t)
			run(args)
			if err := telemetry.Flush(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := sent(); !strings.Contains(got, `"command_run"`) {
				t.Errorf("%v was not reported: %q", args, got)
			}
		})
	}
}

func assertNoTelemetryFiles(t *testing.T) {
	t.Helper()
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"telemetry-queue.json", "install_id"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("wrote %s: %v", name, err)
		}
	}
}

func TestPreparePythonOffline(t *testing.T) {
	sent := signedInWithAFakePlatform(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "main.py")
	if err := os.WriteFile(source, []byte("print(42)"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, args := range [][]string{
		{"gpu", "jobs", "prepare-python", source, "--out", filepath.Join(dir, "job.json"), "--json"},
		{"--json", "gpu", "jobs", "prepare-python", source, "--out", filepath.Join(dir, "next.json")},
		{"gpu", "jobs", "prepare-python", source, "--json"},
	} {
		code := run(args)
		if (code == 0) != (i < 2) {
			t.Fatalf("unexpected status at index %d: %d", i, code)
		}
		telemetry.Drain()
	}
	if sent() != "" {
		t.Fatal("offline job preparation sent telemetry")
	}
}

func TestGPUEnginesOffline(t *testing.T) {
	sent := signedOutWithAFakePlatform(t)
	for _, args := range [][]string{{"gpu", "engines"}, {"gpu", "engines", "--json"}, {"--json", "gpu", "engines"}} {
		if code := run(args); code != 0 {
			t.Fatalf("%v exited %d", args, code)
		}
		telemetry.Drain()
	}
	assertNoTelemetryFiles(t)
	if sent() != "" {
		t.Fatal("offline inference guide sent telemetry")
	}
}

func TestPrepareHFNoTelemetry(t *testing.T) {
	sent := signedOutWithAFakePlatform(t)
	if code := run([]string{"gpu", "jobs", "prepare-hf", "owner/repo", "--file", "file.py", "--revision", "main", "--json"}); code == 0 {
		t.Fatal("unlocked revision accepted")
	}
	telemetry.Drain()
	assertNoTelemetryFiles(t)
	if sent() != "" {
		t.Fatal("preparation sent telemetry")
	}
}
