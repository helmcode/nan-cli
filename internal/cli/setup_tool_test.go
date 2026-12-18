package cli

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// --- nan setup --tool ---
//
// Every test runs in a synthetic home with three tools installed: Codex (a
// binary on PATH), and Pi and OpenCode, each already holding a config the
// targeted run must leave byte for byte as it was. The cluster's /v1/models
// counts its calls, and a platform model list stands ready to answer, so a
// run that falls back to it is caught.

const (
	piSentinel       = `{"sentinel":"pi"}`
	openCodeSentinel = `{"sentinel":"opencode"}`
)

type toolEnv struct {
	home         string
	clusterHits  *int32
	platformHits *int32
}

// newToolEnv installs the three tools, saves sessionJSON (none when empty),
// and answers /v1/models with status and body.
func newToolEnv(t *testing.T, sessionJSON string, status int, body string) toolEnv {
	t.Helper()
	home := fakeHome(t, sessionJSON)

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	writeFile(t, filepath.Join(home, ".pi", "agent", "models.json"), piSentinel)
	writeFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), openCodeSentinel)

	var cluster, platform int32
	clusterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			atomic.AddInt32(&cluster, 1)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(clusterSrv.Close)
	t.Setenv("NAN_INFERENCE_URL", clusterSrv.URL+"/v1")

	platformSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&platform, 1)
		_, _ = w.Write([]byte(`{"models":[{"name":"platform-only"}]}`))
	}))
	t.Cleanup(platformSrv.Close)
	swap(t, &apiBaseURL, platformSrv.URL)

	return toolEnv{home: home, clusterHits: &cluster, platformHits: &platform}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// snapshot is every file under home and its content.
func snapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(home, path)
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// changed lists the files that differ between two snapshots.
func changed(before, after map[string]string) []string {
	var out []string
	for p, v := range after {
		if old, ok := before[p]; !ok || old != v {
			out = append(out, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			out = append(out, p)
		}
	}
	return out
}

func assertUntouched(t *testing.T, before map[string]string, home string) {
	t.Helper()
	if diff := changed(before, snapshot(t, home)); len(diff) > 0 {
		t.Errorf("files changed: %v", diff)
	}
}

func assertNoLeak(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("output leaks %q: %q", s, text)
		}
	}
}

func runCaptured(t *testing.T, args ...string) (code int, msg, stdout string) {
	t.Helper()
	stdout = captureStdout(t, func() { code, msg = execute(t, args...) })
	return code, msg, stdout
}

const twoModels = `{"data":[{"id":"glm5.3-flash"},{"id":"deepseek-v4-flash"}]}`

func savedWith(key, extra string) string {
	return `{"token":"session","apiKey":"` + key + `"` + extra + `}`
}

func TestSetupToolWritesOnlyThatTool(t *testing.T) {
	for _, name := range []string{"Codex", "codex", "CODEX", "  codex  "} {
		t.Run(name, func(t *testing.T) {
			env := newToolEnv(t, savedWith(testKey, `,"enabledTools":{"Pi":true,"OpenCode":false}`), 200, twoModels)
			before := snapshot(t, env.home)

			code, msg, stdout := runCaptured(t, "setup", "--tool", name)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			diff := changed(before, snapshot(t, env.home))
			for _, p := range diff {
				if !strings.HasPrefix(p, ".codex") && p != filepath.Join(".config", "nan", "session.json") {
					t.Errorf("a file outside Codex changed: %s", p)
				}
			}
			if _, err := os.Stat(filepath.Join(env.home, ".codex", "config.toml")); err != nil {
				t.Errorf("Codex was not configured: %v", err)
			}
			if n := atomic.LoadInt32(env.clusterHits); n != 1 {
				t.Errorf("/v1/models called %d times, want 1", n)
			}
			if n := atomic.LoadInt32(env.platformHits); n != 0 {
				t.Errorf("the platform list was read %d times: the key's list is the only one", n)
			}
			sess, _ := readSession(t, env.home)
			if sess["apiKey"] != testKey {
				t.Errorf("the saved key changed: %v", sess["apiKey"])
			}
			enabled, _ := sess["enabledTools"].(map[string]any)
			if enabled["Pi"] != true || enabled["OpenCode"] != false {
				t.Errorf("the other tools' selection changed: %v", enabled)
			}
			if v, ok := enabled["Codex"]; ok && v != true {
				t.Errorf("Codex is left unticked: %v", enabled)
			}
			assertNoLeak(t, msg+stdout, testKey)
		})
	}
}

// Any failure to verify the key - not only a refusal - stops the run before
// a byte is written, without falling back to the platform's list, without
// saving the key, and without the remote's own words.
func TestSetupToolStopsOnAnyVerificationFailure(t *testing.T) {
	for name, c := range map[string]struct {
		status      int
		body        string
		unreachable bool
		want        string
	}{
		"refused":     {status: 401, want: "refused"},
		"server 503":  {status: 503, body: "upstream exploded at 10.0.0.7", want: "nothing was written"},
		"bad data":    {status: 200, body: "<html>maintenance</html>", want: "nothing was written"},
		"no models":   {status: 200, body: `{"data":[]}`, want: "no models"},
		"unsafe ids":  {status: 200, body: `{"data":[{"id":"../etc"}]}`, want: "no models"},
		"unreachable": {unreachable: true, want: "nothing was written"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newToolEnv(t, `{"token":"session"}`, c.status, c.body)
			if c.unreachable {
				t.Setenv("NAN_INFERENCE_URL", "http://127.0.0.1:1/v1")
			}
			before := snapshot(t, env.home)

			withStdin(t, "sk-brand-new\n")
			code, msg, stdout := runCaptured(t, "setup", "--key", "-", "--tool", "codex")
			if code == 0 {
				t.Fatalf("exit 0: %s", msg)
			}
			if !strings.Contains(msg, c.want) {
				t.Errorf("message %q lacks %q", msg, c.want)
			}
			assertUntouched(t, before, env.home)
			if n := atomic.LoadInt32(env.platformHits); n != 0 {
				t.Errorf("fell back to the platform list (%d calls)", n)
			}
			for _, raw := range []string{"HTTP 503", "10.0.0.7", "dial tcp", "connection refused", "html", "cannot read"} {
				if strings.Contains(msg+stdout, raw) {
					t.Errorf("a raw remote error reached the member: %q", msg)
				}
			}
			assertNoLeak(t, msg+stdout, "sk-brand-new")
		})
	}
}

// An explicit --key that carries nothing is a mistake, never a cue to use
// the saved key.
func TestSetupToolRefusesAnExplicitEmptyKey(t *testing.T) {
	for name, args := range map[string][]string{
		"empty":  {"setup", "--tool", "codex", "--key", ""},
		"blank":  {"setup", "--tool", "codex", "--key", "   "},
		"stdin":  {"setup", "--tool", "codex", "--key", "-"},
		"dryrun": {"setup", "--tool", "codex", "--key", "", "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newToolEnv(t, savedWith(testKey, ""), 200, twoModels)
			before := snapshot(t, env.home)
			withStdin(t, "\n")
			code, msg := execute(t, args...)
			if code == 0 {
				t.Fatalf("exit 0: the saved key was used for an empty --key: %s", msg)
			}
			if n := atomic.LoadInt32(env.clusterHits); n != 0 {
				t.Errorf("the cluster was called %d times with no key", n)
			}
			assertUntouched(t, before, env.home)
			assertNoLeak(t, msg, testKey)
		})
	}
}

func TestSetupToolStopsWithoutAKey(t *testing.T) {
	env := newToolEnv(t, `{"token":"session"}`, 200, twoModels)
	before := snapshot(t, env.home)
	code, msg := execute(t, "setup", "--tool", "Codex")
	if code == 0 || !strings.Contains(strings.ToLower(msg), "key") {
		t.Fatalf("exit %d, %q: want a missing-key failure", code, msg)
	}
	if n := atomic.LoadInt32(env.clusterHits); n != 0 {
		t.Errorf("the cluster was called %d times with no key", n)
	}
	assertUntouched(t, before, env.home)
}

// The saved key is shared by every configured tool: a targeted run with a
// different one would split them, so it is refused, not silently swapped.
func TestSetupToolRefusesAKeyThatDiffersFromTheSavedOne(t *testing.T) {
	env := newToolEnv(t, savedWith(testKey, `,"enabledTools":{"Pi":true}`), 200, twoModels)
	before := snapshot(t, env.home)
	withStdin(t, "sk-another-key\n")
	code, msg := execute(t, "setup", "--key", "-", "--tool", "codex")
	if code == 0 {
		t.Fatalf("exit 0: a different key replaced the shared one: %s", msg)
	}
	if !strings.Contains(msg, "--all") {
		t.Errorf("message should point at --all: %q", msg)
	}
	assertUntouched(t, before, env.home)
	assertNoLeak(t, msg, testKey, "sk-another-key")
}

func TestSetupToolAcceptsTheSavedKeyPassedAgain(t *testing.T) {
	env := newToolEnv(t, savedWith(testKey, ""), 200, twoModels)
	withStdin(t, testKey+"\n")
	if code, msg := execute(t, "setup", "--key", "-", "--tool", "codex"); code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if _, err := os.Stat(filepath.Join(env.home, ".codex", "config.toml")); err != nil {
		t.Errorf("Codex was not configured: %v", err)
	}
}

// With no key saved yet, a verified key is kept so the next run has it.
func TestSetupToolSavesAVerifiedKeyWhenNoneIsSaved(t *testing.T) {
	env := newToolEnv(t, `{"token":"session"}`, 200, twoModels)
	withStdin(t, "sk-first\n")
	if code, msg := execute(t, "setup", "--key", "-", "--tool", "codex"); code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if sess, _ := readSession(t, env.home); sess["apiKey"] != "sk-first" {
		t.Errorf("the key was not saved: %v", sess)
	}
}

func TestSetupToolFlagCombinations(t *testing.T) {
	for name, args := range map[string][]string{
		"all and tool": {"setup", "--all", "--tool", "codex"},
		"empty tool":   {"setup", "--tool", ""},
		"blank tool":   {"setup", "--tool", "   "},
		"dry-run only": {"setup", "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newToolEnv(t, savedWith(testKey, ""), 200, twoModels)
			before := snapshot(t, env.home)
			if code, msg := execute(t, args...); code == 0 {
				t.Fatalf("exit 0 for %v: %s", args, msg)
			}
			if n := atomic.LoadInt32(env.clusterHits); n != 0 {
				t.Errorf("the cluster was called for a rejected command")
			}
			assertUntouched(t, before, env.home)
		})
	}
}

func TestSetupToolRefusesUnknownToolWithoutEchoingIt(t *testing.T) {
	env := newToolEnv(t, savedWith(testKey, ""), 200, twoModels)
	before := snapshot(t, env.home)
	code, msg := execute(t, "setup", "--tool", "\x1b[31mevil\x07")
	if code == 0 || !strings.Contains(msg, "not a supported tool") {
		t.Fatalf("exit %d, %q: want an unsupported-tool failure", code, msg)
	}
	if strings.Contains(msg, "\x1b") || strings.Contains(msg, "evil") {
		t.Errorf("the flag value was echoed back: %q", msg)
	}
	if !strings.Contains(msg, "Codex") {
		t.Errorf("message should list the supported tools: %q", msg)
	}
	assertUntouched(t, before, env.home)
}

func TestSetupToolRefusesUninstalledTool(t *testing.T) {
	env := newToolEnv(t, savedWith(testKey, ""), 200, twoModels)
	before := snapshot(t, env.home)
	code, msg := execute(t, "setup", "--tool", "factory ai")
	if code == 0 || !strings.Contains(msg, "not installed") {
		t.Fatalf("exit %d, %q: want a not-installed failure", code, msg)
	}
	assertUntouched(t, before, env.home)
}

// --- nan setup --tool --dry-run ---

func TestSetupToolDryRunValidatesAndWritesNothing(t *testing.T) {
	for _, jsonOut := range []bool{false, true} {
		name := "text"
		if jsonOut {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			// No session at all: a dry run must not create one either.
			env := newToolEnv(t, "", 200, twoModels)
			before := snapshot(t, env.home)
			args := []string{"setup", "--key", "-", "--tool", "codex", "--dry-run"}
			if jsonOut {
				args = append(args, "--json")
			}
			withStdin(t, "sk-dry\n")
			code, msg, stdout := runCaptured(t, args...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			assertUntouched(t, before, env.home)
			if n := atomic.LoadInt32(env.clusterHits); n != 1 {
				t.Errorf("/v1/models called %d times, want 1", n)
			}
			assertNoLeak(t, msg+stdout, "sk-dry")
			if jsonOut {
				var got map[string]any
				if err := json.Unmarshal([]byte(stdout), &got); err != nil {
					t.Fatalf("not JSON: %q", stdout)
				}
				if got["dry_run"] != true || got["tool"] != "Codex" {
					t.Errorf("plan: %v", got)
				}
				if got["models"] != float64(2) {
					t.Errorf("models: %v", got["models"])
				}
				return
			}
			out := msg + stdout
			for _, want := range []string{"Codex", "config.toml", "--dry-run"} {
				if !strings.Contains(out, want) {
					t.Errorf("preview lacks %q: %q", want, out)
				}
			}
		})
	}
}

func TestSetupToolDryRunStillVerifiesTheKey(t *testing.T) {
	env := newToolEnv(t, savedWith(testKey, ""), 503, "")
	before := snapshot(t, env.home)
	code, msg := execute(t, "setup", "--tool", "codex", "--dry-run", "--json")
	if code == 0 {
		t.Fatalf("exit 0: a dry run passed a key that could not be checked: %s", msg)
	}
	assertUntouched(t, before, env.home)
}
