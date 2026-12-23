package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

// --- nan config, and what an account pin blocks ---
//
// Every test runs in a synthetic home against a platform of its own: the
// account IDs, the session and the tokens are made up.

const (
	acctMine  = "11111111-aaaa-4aaa-8aaa-111111111111"
	acctOther = "22222222-bbbb-4bbb-8bbb-222222222222"
	acctSess  = `{"token":"sess-account","apiKey":"` + testKey + `"}`
)

type accountPlatform struct {
	mu   sync.Mutex
	seen []string
}

func (p *accountPlatform) requests() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.seen, ",")
}

// newAccountPlatform answers /api/auth/me with status and an account of id
// (none when empty), and every other request with an empty success.
func newAccountPlatform(t *testing.T, status int, id string) *accountPlatform {
	t.Helper()
	p := &accountPlatform{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.URL.Path)
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/auth/me" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		me := map[string]any{"email": "someone@example.invalid", "features": map[string]bool{"write_api": true}}
		if id != "" {
			me["userUUID"] = id
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(me)
	}))
	t.Cleanup(srv.Close)
	swap(t, &apiBaseURL, srv.URL)
	swap(t, &runsBaseURL, srv.URL)
	return p
}

func settingsPath(home string) string { return filepath.Join(home, ".config", "nan", "config.json") }

func pinAccount(t *testing.T, home, id string) {
	t.Helper()
	writeFile(t, settingsPath(home), `{"account":"`+id+`"}`)
}

func TestConfigSetAccount(t *testing.T) {
	home := fakeHome(t, acctSess)
	p := newAccountPlatform(t, 200, acctMine)
	code, msg, out := runCaptured(t, "config", "set", "account", acctMine)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if got := p.requests(); got != "GET /api/auth/me" {
		t.Errorf("requests: %s", got)
	}
	// What the pin does not cover is said where it is set.
	if low := strings.ToLower(out); !strings.Contains(low, "platform token") || !strings.Contains(low, "api key") {
		t.Errorf("nothing about the credentials it does not cover: %q", out)
	}
	assertNoLeak(t, out+msg, "sess-account", testKey, "example.invalid")

	_, _, out = runCaptured(t, "config", "get", "account")
	if strings.TrimSpace(out) != acctMine {
		t.Errorf("config get account = %q", out)
	}
	if got := p.requests(); got != "GET /api/auth/me" {
		t.Errorf("config get account asked the platform: %s", got)
	}

	// It is this profile's, not the session's.
	if code, msg := execute(t, "auth", "logout", "--keep-tools"); code != 0 {
		t.Fatalf("logout: %d %s", code, msg)
	}
	if _, _, out = runCaptured(t, "config", "get", "account"); strings.TrimSpace(out) != acctMine {
		t.Errorf("signing out dropped the pin: %q", out)
	}
	if code, msg := execute(t, "config", "unset", "account"); code != 0 {
		t.Fatalf("unset: %d %s", code, msg)
	}
	if b, _ := os.ReadFile(settingsPath(home)); strings.Contains(string(b), acctMine) {
		t.Errorf("still pinned: %s", b)
	}
}

func TestConfigSetAccountWritesNothingUnverified(t *testing.T) {
	for name, tc := range map[string]struct {
		session string
		status  int
		live    string
		arg     string
		want    string
	}{
		"another account":  {acctSess, 200, acctOther, acctMine, "nan config inspect account"},
		"no identity":      {acctSess, 200, "", acctMine, "account ID"},
		"platform trouble": {acctSess, 503, "", acctMine, "try again"},
		"expired":          {acctSess, 401, "", acctMine, "nan auth login"},
		"signed out":       {"", 200, acctMine, acctMine, "nan auth login"},
		"only a token":     {`{"token":"","platformToken":"` + testPAT + `"}`, 200, acctMine, acctMine, "session"},
		"not an ID":        {acctSess, 200, acctMine, "someone@example.invalid", "account ID"},
	} {
		t.Run(name, func(t *testing.T) {
			home := fakeHome(t, tc.session)
			newAccountPlatform(t, tc.status, tc.live)
			before := snapshot(t, home)
			code, msg, out := runCaptured(t, "config", "set", "account", tc.arg)
			if code == 0 || !strings.Contains(msg, tc.want) {
				t.Errorf("exit %d, %q: want a failure that mentions %q", code, msg, tc.want)
			}
			assertUntouched(t, before, home)
			assertNoLeak(t, msg+out, acctOther, "example.invalid", testKey, testPAT, "sess-account")
		})
	}
}

func TestConfigSetAccountOfflineDoesNotAskToSignIn(t *testing.T) {
	home := fakeHome(t, acctSess)
	swap(t, &apiBaseURL, "http://127.0.0.1:1")
	before := snapshot(t, home)
	code, msg := execute(t, "config", "set", "account", acctMine)
	if code == 0 || !strings.Contains(msg, "could not reach nan.builders") || strings.Contains(msg, "auth login") {
		t.Errorf("exit %d, %q", code, msg)
	}
	assertUntouched(t, before, home)
}

func TestConfigInspectAccount(t *testing.T) {
	for name, tc := range map[string]struct{ pin, want string }{
		"not pinned":      {"", "not_pinned"},
		"pinned":          {acctMine, "match"},
		"pinned to other": {acctOther, "mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			home := fakeHome(t, acctSess)
			newAccountPlatform(t, 200, acctMine)
			if tc.pin != "" {
				pinAccount(t, home, tc.pin)
			}
			before := snapshot(t, home)
			code, msg, out := runCaptured(t, "config", "inspect", "account")
			if code != 0 || !strings.Contains(out, acctMine) {
				t.Fatalf("exit %d, %q, %q: want the verified ID", code, msg, out)
			}
			_, _, out = runCaptured(t, "config", "inspect", "account", "--json")
			var got map[string]string
			if err := json.Unmarshal([]byte(out), &got); err != nil || got["account"] != acctMine || got["pin"] != tc.want || len(got) != 2 {
				t.Errorf("JSON = %q (%v), want pin %q", out, err, tc.want)
			}
			assertNoLeak(t, out, "example.invalid", "sess-account", testKey)
			assertUntouched(t, before, home)
		})
	}
}

func TestConfigGetAccountNotPinned(t *testing.T) {
	fakeHome(t, "")
	code, _, out := runCaptured(t, "config", "get", "account")
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Errorf("exit %d, stdout %q: want nothing on stdout", code, out)
	}
	if _, _, out = runCaptured(t, "config", "get", "account", "--json"); strings.TrimSpace(out) != "{\n  \"account\": \"\"\n}" {
		t.Errorf("JSON = %q", out)
	}
}

// A mistyped setting must not print help and exit 0: whoever typed it would
// believe the account is pinned.
func TestConfigRefusesUnknownSettings(t *testing.T) {
	fakeHome(t, acctSess)
	for _, args := range [][]string{
		{"config", "set", "acount", acctMine},
		{"config", "get", "acount"},
		{"config", "pin", acctMine},
		{"config", "set", "account"},
	} {
		if code, msg := execute(t, args...); code == 0 {
			t.Errorf("%v exited 0: %s", args, msg)
		}
	}
	// An agent can ask whether this version has it.
	for _, args := range [][]string{{"config", "--help"}, {"config"}, {"config", "set"}} {
		if code, msg := execute(t, args...); code != 0 || !strings.Contains(msg, "account") {
			t.Errorf("%v: exit %d, %q", args, code, msg)
		}
	}
}

// sessionCommands is a command of each kind that sends the session.
var sessionCommands = map[string][]string{
	"me":            {"me"},
	"metrics":       {"metrics", "usage"},
	"gpu read":      {"gpu", "status"},
	"gpu launch":    {"gpu", "launch", gpuID, "--max-eur", "1"},
	"gpu key":       {"gpu", "keys", "ls"},
	"runs":          {"runs", "ls"},
	"cancel a run":  {"runs", "cancel", testRunID},
	"follow a run":  {"runs", "logs", testRunID, "-f"},
	"secrets":       {"secrets", "ls"},
	"automations":   {"automations", "ls"},
	"approvals":     {"approvals", "ls"},
	"notifications": {"notifications", "ls"},
}

func TestPinBlocksSessionCommandsBeforeTheyAct(t *testing.T) {
	for name, args := range sessionCommands {
		for what, live := range map[string]string{"another account": acctOther, "no identity": ""} {
			t.Run(name+"/"+what, func(t *testing.T) {
				home := fakeHome(t, acctSess)
				p := newAccountPlatform(t, 200, live)
				pinAccount(t, home, acctMine)
				before := snapshot(t, home)
				// The tests share one root, and cobra keeps the context a
				// command had: launch leaves its own cancelled behind.
				cmd, _, err := rootCmd.Find(args)
				if err != nil {
					t.Fatal(err)
				}
				cmd.SetContext(context.Background())
				t.Cleanup(func() { cmd.SetContext(context.Background()) })
				code, msg, out := runCaptured(t, args...)
				if code == 0 || !strings.Contains(msg, "pinned") {
					t.Fatalf("exit %d, %q: want it blocked by the pin", code, msg)
				}
				// The README says so: these two have no table of exit codes.
				if (name == "me" || name == "metrics") && code != 1 {
					t.Errorf("exit %d, want 1", code)
				}
				for _, req := range strings.Split(p.requests(), ",") {
					if req != "GET /api/auth/me" {
						t.Errorf("sent %q; the command said %q", req, msg)
					}
				}
				if strings.Contains(msg, "unknown") || strings.Contains(msg, "billing") {
					t.Errorf("a request never sent reads as an unknown outcome: %q", msg)
				}
				assertNoLeak(t, msg+out, acctMine, acctOther, "sess-account", "example.invalid")
				assertUntouched(t, before, home)
			})
		}
	}
}

func TestPinLetsTheRightAccountThrough(t *testing.T) {
	home := fakeHome(t, acctSess)
	p := newAccountPlatform(t, 200, acctMine)
	pinAccount(t, home, acctMine)
	if code, msg, _ := runCaptured(t, "metrics", "usage"); code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if got := p.requests(); !strings.HasPrefix(got, "GET /api/auth/me,") || strings.Count(got, ",") != 1 {
		t.Errorf("requests: %s", got)
	}
}

// A write proceeds when its feature flags cannot be read; not when the
// account cannot.
func TestPinnedWriteStopsWhenTheAccountCannotBeChecked(t *testing.T) {
	home := fakeHome(t, acctSess)
	p := newAccountPlatform(t, 503, "")
	pinAccount(t, home, acctMine)
	swap(t, &writeStdin, io.Reader(strings.NewReader("value-for-the-test\n")))
	swap(t, &writeStdinTTY, func() bool { return false })
	code, msg := execute(t, "secrets", "set", "SOME_NAME", "--value-stdin")
	if code != exitUnavailable || strings.Contains(msg, "auth login") {
		t.Errorf("exit %d, %q", code, msg)
	}
	if got := p.requests(); got != "GET /api/auth/me" {
		t.Errorf("requests: %s, want one check and nothing else", got)
	}
}

func TestPinExitCodesAndKinds(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code int
		kind string
		gpu  string
	}{
		"mismatch":   {&api.AccountError{Err: api.ErrAccountMismatch}, exitAuth, "auth", "account_mismatch"},
		"unverified": {&api.AccountError{Err: api.ErrAccountUnverified}, exitUnavailable, "unavailable", "account_unverified"},
		"damaged":    {&api.AccountError{Err: api.ErrAccountPin}, exitConfig, "config", "account_pin_unreadable"},
		"offline":    {&api.AccountError{Err: api.ErrUnreachable}, exitUnavailable, "unreachable", "account_unverified"},
		"expired":    {&api.AccountError{Err: api.ErrSessionExpired}, exitAuth, "session_expired", "session_expired"},
	} {
		t.Run(name, func(t *testing.T) {
			exit := apiExit(tc.err, credential{kind: credSession})
			if exit.Code != tc.code {
				t.Errorf("exit code %d, want %d", exit.Code, tc.code)
			}
			if got := ErrorKind(tc.err, 1); got != tc.kind {
				t.Errorf("kind of the bare error = %q, want %q", got, tc.kind)
			}
			if gpuOutcomeUnknown(tc.err) {
				t.Error("nothing was sent, and the GPU outcome is called unknown")
			}
			d := gpuFailure(tc.err)
			if d.Code != tc.gpu {
				t.Errorf("GPU code %q, want %q", d.Code, tc.gpu)
			}
			if errors.Is(tc.err, api.ErrUnreachable) && strings.Contains(exit.Error()+d.Message, "auth login") {
				t.Errorf("offline asks for another sign-in: %q / %q", exit.Error(), d.Message)
			}
			if lostAnswer(tc.err) {
				t.Error("a create that was never sent would be retried as a lost answer")
			}
		})
	}
}

// What does not use the session works the same with any pin.
func TestPinLeavesTheRestAlone(t *testing.T) {
	t.Run("platform token", func(t *testing.T) {
		home := fakeHome(t, acctSess)
		p := newAccountPlatform(t, 200, acctOther)
		pinAccount(t, home, acctMine)
		t.Setenv(tokenEnvVar, testPAT)
		if code, msg := execute(t, "runs", "ls"); code != 0 {
			t.Fatalf("exit %d: %s", code, msg)
		}
		if got := p.requests(); strings.Contains(got, "/api/auth/me") {
			t.Errorf("a token was checked against the pin: %s", got)
		}
	})
	t.Run("logout", func(t *testing.T) {
		home := fakeHome(t, acctSess)
		p := newAccountPlatform(t, 200, acctOther)
		pinAccount(t, home, acctMine)
		if code, msg := execute(t, "auth", "logout", "--keep-tools"); code != 0 {
			t.Fatalf("exit %d: %s", code, msg)
		}
		if got := p.requests(); got != "POST /api/auth/logout" {
			t.Errorf("requests: %s", got)
		}
	})
	t.Run("setup dry run", func(t *testing.T) {
		env := newToolEnv(t, acctSess, 200, twoModels)
		pinAccount(t, env.home, acctMine)
		before := snapshot(t, env.home)
		if code, msg := execute(t, "setup", "--tool", "codex", "--dry-run", "--json"); code != 0 {
			t.Fatalf("exit %d: %s", code, msg)
		}
		if *env.platformHits != 0 {
			t.Error("the preview asked the platform about the account")
		}
		assertUntouched(t, before, env.home)
	})
	t.Run("local GPU command", func(t *testing.T) {
		home := fakeHome(t, acctSess)
		p := newAccountPlatform(t, 200, acctOther)
		pinAccount(t, home, acctMine)
		script := filepath.Join(t.TempDir(), "main.py")
		writeFile(t, script, "print(1)\n")
		out := filepath.Join(t.TempDir(), "job.json")
		if code, msg := execute(t, "gpu", "jobs", "prepare-python", script, "--out", out, "--json"); code != 0 {
			t.Fatalf("exit %d: %s", code, msg)
		}
		if got := p.requests(); got != "" {
			t.Errorf("requests: %s", got)
		}
	})
}

// auth status keeps its one request and its silence about who is signed in,
// and says that a pinned session would be refused.
func TestAuthStatusWithAPin(t *testing.T) {
	for name, tc := range map[string]struct {
		live, settings, status string
	}{
		"match":       {acctMine, `{"account":"` + acctMine + `"}`, statusAvailable},
		"mismatch":    {acctOther, `{"account":"` + acctMine + `"}`, statusUnavailable},
		"no identity": {"", `{"account":"` + acctMine + `"}`, statusUnavailable},
		"damaged":     {acctMine, `{`, statusUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			home := fakeHome(t, acctSess)
			p := newAccountPlatform(t, 200, tc.live)
			writeFile(t, settingsPath(home), tc.settings)
			code, msg, out := runCaptured(t, "auth", "status", "--json")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			got := decodeStatus(t, out)
			if !got.SignedIn || got.Session != sessionActive {
				t.Errorf("the session is active whatever the pin says: %+v", got)
			}
			for _, op := range []string{"dashboard", "runs", "byok_runs", "write_api"} {
				assertStatusOp(t, got, op, tc.status, srcSession)
			}
			assertStatusOp(t, got, "setup", statusServerDecides, srcSavedInference)
			if n := p.requests(); n != "GET /api/auth/me" {
				t.Errorf("requests: %s", n)
			}
			assertNoLeak(t, out, acctMine, acctOther, "example.invalid", testKey, "sess-account")
		})
	}
}
