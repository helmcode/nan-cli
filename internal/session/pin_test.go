package session

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// pinHome is a home folder of the test's own, with body as its settings file
// when there is one.
func pinHome(t *testing.T, body *string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".config", "nan", "config.json")
	if body != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(*body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func assertPin(t *testing.T, want string) {
	t.Helper()
	if id, err := AccountPin(); id != want || err != nil {
		t.Errorf("AccountPin = %q, %v, want %q", id, err, want)
	}
}

func setPin(t *testing.T, id string) {
	t.Helper()
	if err := SetAccountPin(id); err != nil {
		t.Fatal(err)
	}
}

func TestAccountPinRoundTrip(t *testing.T) {
	path := pinHome(t, nil)
	assertPin(t, "")
	setPin(t, "account-1")
	assertPin(t, "account-1")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode %04o, want 0600", info.Mode().Perm())
	}
	setPin(t, "")
	assertPin(t, "")
}

// Removing a pin that is not there leaves nothing behind.
func TestUnsetWithoutPinWritesNothing(t *testing.T) {
	path := pinHome(t, nil)
	setPin(t, "")
	if _, err := os.Stat(path); err == nil {
		t.Error("a settings file was created")
	}
}

// The pin outlives the session: signing out and in as someone else is
// exactly what it is there to catch.
func TestAccountPinSurvivesSignOut(t *testing.T) {
	pinHome(t, nil)
	if err := Save(&Session{Token: "t"}); err != nil {
		t.Fatal(err)
	}
	setPin(t, "account-1")
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Session{Token: "other"}); err != nil {
		t.Fatal(err)
	}
	assertPin(t, "account-1")
}

// A later version may keep more in the file.
func TestAccountPinKeepsOtherSettings(t *testing.T) {
	body := `{"later":{"a":1}}`
	path := pinHome(t, &body)
	assertPin(t, "")
	setPin(t, "account-1")
	setPin(t, "")
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"later"`) || strings.Contains(string(b), "account") {
		t.Errorf("settings are now %s", b)
	}
}

// A damaged pin is an error, never "no pin": it must not unlock anything.
func TestDamagedAccountPinFailsClosed(t *testing.T) {
	for _, body := range []string{``, `{`, `null`, `[]`, `{"account":7}`, `{"account":""}`, `{"account":null}`, `{"account":"a b"}`} {
		t.Run(body, func(t *testing.T) {
			pinHome(t, &body)
			if id, err := AccountPin(); err == nil || id != "" {
				t.Errorf("AccountPin = %q, %v", id, err)
			}
		})
	}
}

func TestValidAccountID(t *testing.T) {
	for id, want := range map[string]bool{
		"11111111-aaaa-4aaa-8aaa-111111111111": true, "u-123": true,
		"": false, "a b": false, "a\n": false, "\x1b[31m": false, "é": false, "-flag": false, strings.Repeat("a", 129): false,
	} {
		if ValidAccountID(id) != want {
			t.Errorf("ValidAccountID(%q) = %v", id, !want)
		}
	}
}
