package pulse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/flow"
)

func pinned(string) api.AccountPin {
	return func() (string, error) { return "pinned-account", nil }
}

// The platform here answers /api/auth/me with 404: an account nobody can
// name. The load asks once, sends nothing else with the session, and still
// shows what the key alone can.
func TestLoadStopsAtTheAccountPin(t *testing.T) {
	p := sandbox(t)
	c := api.New("t", api.WithAccountPin(pinned("")))
	for _, key := range []string{"sk-good", ""} {
		s := load(context.Background(), c, key, false)
		var blocked *api.AccountError
		if !errors.As(s.err, &blocked) || s.expired {
			t.Errorf("key %q: err = %v, expired = %v", key, s.err, s.expired)
		}
		if s.me != nil || s.usage != nil {
			t.Error("account data was loaded")
		}
		if key != "" && len(s.models) == 0 {
			t.Error("the pin took away the models the key lists")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	me := 0
	for _, r := range p.seen {
		switch r {
		case "GET /api/auth/me":
			me++
		case "GET /v1/models":
		default:
			t.Errorf("sent %s", r)
		}
	}
	if me != 2 {
		t.Errorf("the account was asked for %d times in two loads, want 2", me)
	}
}

func TestHomeSaysTheAccountPinBlockedIt(t *testing.T) {
	m, _ := demoModel(t, 100, 30)
	m.snap.err = &api.AccountError{Err: api.ErrAccountMismatch}
	m.sigs = m.signals()
	home := screen(m)
	if !strings.Contains(home, "pinned") || strings.Contains(home, "Part of this did not load") {
		t.Errorf("Home does not say the pin blocked the session:\n%s", home)
	}
}

// Signing in from the dashboard, as anybody, does not lose the pin.
func TestSignInFromTheDashboardKeepsThePin(t *testing.T) {
	m, _ := demoModel(t, 100, 30)
	m.client = api.New("t", api.WithAccountPin(pinned("")))
	m.signIn = flow.NewSignIn()
	m.signIn.Token = "another-session"
	next, _ := m.afterSignIn()
	c := next.(model).client
	if c.Token() != "another-session" {
		t.Fatalf("client token = %q", c.Token())
	}
	var blocked *api.AccountError
	if err := c.CheckAccount(context.Background()); !errors.As(err, &blocked) {
		t.Errorf("the pin was lost with the sign-in: %v", err)
	}
}
