package cli

import (
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/browser"
)

// What somebody (or an agent) without any skill installed has to find in the
// CLI's own help to get access without asking for it twice.

const installGuide = "https://nan.builders/docs/cli-install"

func TestRootHelpLeadsToAccess(t *testing.T) {
	home := fakeHome(t, "")
	before := snapshot(t, home)
	code, out := execute(t, "--help")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{
		"nan auth status --json", "nan auth login", "nan setup --tool codex --dry-run",
		"v0.2.17", "nan --version", "nan config --help", installGuide,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nan --help does not mention %q", want)
		}
	}
	// Checking comes before signing in.
	if strings.Index(out, "nan auth status --json") > strings.Index(out, "nan auth login") {
		t.Error("nan --help offers signing in before checking the session")
	}
	if strings.ContainsRune(out, 0x2014) {
		t.Error("nan --help has an em-dash")
	}
	assertUntouched(t, before, home)
}

// Help is for reading: no page opens, nothing is asked of the platform.
func TestAccessHelpHasNoSideEffects(t *testing.T) {
	home := fakeHome(t, acctSess)
	p := newAccountPlatform(t, 200, acctMine)
	before := snapshot(t, home)
	opened := false
	swap(t, &browser.Open, func(string) error { opened = true; return nil })
	for _, args := range [][]string{
		{"--help"},
		{"auth", "--help"},
		{"auth", "login", "--help"},
		{"auth", "status", "--help"},
		{"setup", "--help"},
		{"config", "--help"},
		{"config", "set", "account", "--help"},
	} {
		if code, msg := execute(t, args...); code != 0 {
			t.Errorf("%v: exit %d, %s", args, code, msg)
		}
	}
	if opened || p.requests() != "" {
		t.Errorf("help opened a browser (%v) or made requests (%q)", opened, p.requests())
	}
	assertUntouched(t, before, home)
}

func TestLoginHelpSaysToCheckFirst(t *testing.T) {
	for _, want := range []string{"nan auth status --json", "active", "unverified", installGuide} {
		if !strings.Contains(loginCmd.Long, want) {
			t.Errorf("nan auth login --help does not mention %q", want)
		}
	}
}

func TestConfigHelpSaysWhatAPinDoesNotCover(t *testing.T) {
	_, out := execute(t, "config", "--help")
	for _, want := range []string{"nan config inspect account", "platform token", "API key", "session", "sign out"} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Errorf("nan config --help does not mention %q", want)
		}
	}
}

// A missing key is saved by the member in their own terminal, and nothing on
// the machine changes meanwhile.
func TestMissingKeySaysHowToSaveItSafely(t *testing.T) {
	for name, args := range map[string][]string{
		"preview": {"setup", "--tool", "codex", "--dry-run"},
		"tool":    {"setup", "--tool", "codex"},
		"all":     {"setup", "--all"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newToolEnv(t, `{"token":"session"}`, 200, twoModels)
			before := snapshot(t, env.home)
			code, msg := execute(t, args...)
			if code == 0 {
				t.Fatal("exit 0 without a key")
			}
			for _, want := range []string{"https://cloud.nan.builders", "nan auth login --api-token", "chat", "--key -"} {
				if !strings.Contains(msg, want) {
					t.Errorf("message does not mention %q: %q", want, msg)
				}
			}
			assertUntouched(t, before, env.home)
		})
	}
	got := setupStatus(statusInputs{})
	if !strings.Contains(got.Reason, "nan auth login --api-token") || !strings.Contains(got.Reason, "chat") {
		t.Errorf("auth status does not say how to save a key: %q", got.Reason)
	}
}

// Offline is not signed out.
func TestUnverifiedSessionDoesNotAskToSignIn(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: statusOnlySession, status: 0, asJSON: true})
	got := decodeStatus(t, r.out).Operations["dashboard"]
	if strings.Contains(got.Reason, "nan auth login") || !strings.Contains(got.Reason, "no need to sign in again") {
		t.Errorf("reason = %q", got.Reason)
	}
	if err := apiExit(api.ErrUnreachable, credential{kind: credSession}); strings.Contains(err.Error(), "auth login") {
		t.Errorf("a network failure asks to sign in: %v", err)
	}
}

func TestREADMECoversAccessWithoutASkill(t *testing.T) {
	readme := readREADME(t)
	for _, want := range []string{
		"v0.2.17", installGuide, "nan config --help", "nan config set account", "nan config get account",
		"nan config inspect account", "nan config unset account", "~/.config/nan/config.json",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README does not mention %q", want)
		}
	}
}
