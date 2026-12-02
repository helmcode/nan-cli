package cli

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api/authtest"
	"github.com/helmcode/nan-cli/internal/session"
)

// A sign-in reports itself once the session is on disk, so telemetry sends
// cli_start under it; a sign-in that saves nothing reports nothing.
func TestASignInIsReportedOnceTheSessionIsSaved(t *testing.T) {
	fakeHome(t, "")
	noBrowser(t)
	var reported []string
	swap(t, &reportSignIn, func(context.Context, time.Time) {
		s, err := session.Load()
		if err != nil {
			t.Error(err)
			return
		}
		reported = append(reported, s.Token)
	})

	denied := authtest.New(t)
	denied.Deny()
	_ = deviceLogin(context.Background(), instant(denied), &bytes.Buffer{})
	if len(reported) != 0 {
		t.Fatalf("a denied sign-in was reported: %v", reported)
	}

	p := authtest.New(t)
	p.Approve()
	if err := deviceLogin(context.Background(), instant(p), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(reported) != 1 || reported[0] != authtest.Session {
		t.Errorf("reported %v, want the new session once", reported)
	}
}
