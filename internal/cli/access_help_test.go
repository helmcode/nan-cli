package cli

import (
	"regexp"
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
		"nan auth status --json", "nan auth status --help", "nan auth login",
		"nan metrics usage --json", "nan metrics usage --help", "nan setup --tool codex --dry-run",
		"nan config --help", "terminal agent", "API key", "unverified", installGuide,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nan --help does not mention %q", want)
		}
	}
	// Checking comes before signing in.
	if strings.Index(out, "nan auth status --json") > strings.Index(out, "nan auth login") {
		t.Error("nan --help offers signing in before checking the session")
	}
	// Reading usage needs only a session: the setup preview comes after it,
	// as an option and not as a step.
	if strings.Index(out, "nan metrics usage --json") > strings.Index(out, "nan setup --tool codex --dry-run") ||
		strings.Contains(out, "3. nan setup") || !strings.Contains(out, "Optional") {
		t.Error("nan --help presents the setup preview as a step of getting access")
	}
	// The help describes the installed version, not older ones.
	if tip := regexp.MustCompile(`v\d+\.\d+`).FindString(out); tip != "" {
		t.Errorf("nan --help has a version tip: %s", tip)
	}
	if strings.ContainsRune(out, 0x2014) {
		t.Error("nan --help has an em-dash")
	}
	assertUntouched(t, before, home)
}

// The commands the help offers exist, with the flags it shows.
func TestAccessHelpExamplesAreReal(t *testing.T) {
	fakeHome(t, "")
	for _, tc := range []struct{ help, example, path string }{
		{"--help", "nan auth status --json", "nan auth status"},
		{"--help", "nan auth status --help", "nan auth status"},
		{"--help", "nan auth login", "nan auth login"},
		{"--help", "nan metrics usage --json", "nan metrics usage"},
		{"--help", "nan metrics usage --help", "nan metrics usage"},
		{"--help", "nan config --help", "nan config"},
		{"--help", "nan setup --tool codex --dry-run", "nan setup"},
		{"metrics --help", "nan metrics usage --json", "nan metrics usage"},
		{"metrics usage --help", "nan metrics usage --json", "nan metrics usage"},
		{"setup --help", "nan setup --tool codex --dry-run", "nan setup"},
	} {
		if _, out := execute(t, strings.Fields(tc.help)...); !strings.Contains(out, tc.example) {
			t.Errorf("nan %s does not show %q", tc.help, tc.example)
		}
		words := strings.Fields(tc.example)[1:]
		cmd, _, err := rootCmd.Find(words)
		if err != nil || cmd.CommandPath() != tc.path {
			t.Errorf("%q is not %q (error: %v)", tc.example, tc.path, err)
			continue
		}
		cmd.InitDefaultHelpFlag()
		for _, w := range words {
			name, isFlag := strings.CutPrefix(w, "--")
			if isFlag && cmd.Flags().Lookup(name) == nil && cmd.InheritedFlags().Lookup(name) == nil {
				t.Errorf("%q: %s has no --%s", tc.example, tc.path, name)
			}
		}
	}
}

func TestMetricsUsageHelpSaysWhatItReturnsAndUses(t *testing.T) {
	fakeHome(t, "")
	_, out := execute(t, "metrics", "usage", "--help")
	for _, want := range []string{
		"last24h", "last30d", "allTime", "timeSeries", "JSON",
		"nan auth login", "nan auth status --json", "platform token", "API key",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nan metrics usage --help does not mention %q", want)
		}
	}
}

func TestSetupHelpSaysWhatEachFlagReaches(t *testing.T) {
	fakeHome(t, "")
	_, out := execute(t, "setup", "--help")
	for _, want := range []string{
		"inference API key", "With --tool NAME", "With --all", "every supported tool installed",
		"nan metrics usage", installGuide,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nan setup --help does not mention %q", want)
		}
	}
}

// Help is for reading: no page opens, nothing is asked of the platform.
func TestAccessHelpHasNoSideEffects(t *testing.T) {
	for name, saved := range map[string]string{"empty profile": "", "signed in": acctSess} {
		t.Run(name, func(t *testing.T) {
			home := fakeHome(t, saved)
			p := newAccountPlatform(t, 200, acctMine)
			before := snapshot(t, home)
			opened := false
			swap(t, &browser.Open, func(string) error { opened = true; return nil })
			for _, args := range [][]string{
				{"--help"},
				{"auth", "--help"},
				{"auth", "login", "--help"},
				{"auth", "status", "--help"},
				{"metrics", "--help"},
				{"metrics", "usage", "--help"},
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
		})
	}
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
