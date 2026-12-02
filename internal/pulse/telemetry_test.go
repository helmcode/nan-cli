package pulse

import (
	"context"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

// Signing in from inside the dashboard reports the sign-in once the session
// is on disk, without waiting for the dashboard to close.
func TestASignInFromTheDashboardIsReported(t *testing.T) {
	sandbox(t)
	var reported []string
	old := reportSignIn
	reportSignIn = func(context.Context, time.Time) {
		s, err := session.Load()
		if err != nil {
			t.Error(err)
			return
		}
		reported = append(reported, s.Token)
	}
	t.Cleanup(func() { reportSignIn = old })

	m := newModel(context.Background(), api.New(""), &session.Session{})
	m.signIn.Token = "new-session"
	m.afterSignIn()
	if len(reported) != 1 || reported[0] != "new-session" {
		t.Errorf("reported %v, want the new session once", reported)
	}
}
