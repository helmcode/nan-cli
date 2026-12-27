package telemetry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

// A batch goes with the session, so the account pin covers it like any other
// request: when the session is not the pinned account's, or nobody can say
// whose it is, nothing is sent and the events stay queued.
func TestFlushRespectsTheAccountPin(t *testing.T) {
	const mine, other = "account-mine", "account-other"
	for _, tc := range []struct {
		name     string
		config   string // config.json, "" for none
		meStatus int
		meBody   string
		checks   int   // requests to /api/auth/me
		blocked  error // nil when the batch goes
	}{
		{"unpinned", "", http.StatusServiceUnavailable, `{}`, 0, nil},
		{"same account", `{"account":"` + mine + `"}`, http.StatusOK, `{"userUUID":"` + mine + `"}`, 1, nil},
		{"another account", `{"account":"` + mine + `"}`, http.StatusOK, `{"userUUID":"` + other + `"}`, 1, api.ErrAccountMismatch},
		{"verification down", `{"account":"` + mine + `"}`, http.StatusServiceUnavailable, `{}`, 1, api.ErrAccountUnverified},
		// The batch would be dropped if its own request got this status.
		{"verification refused", `{"account":"` + mine + `"}`, http.StatusBadRequest, `{}`, 1, api.ErrAccountUnverified},
		{"answer without an account", `{"account":"` + mine + `"}`, http.StatusOK, `{}`, 1, api.ErrAccountUnverified},
		{"session expired", `{"account":"` + mine + `"}`, http.StatusUnauthorized, `{}`, 1, api.ErrSessionExpired},
		{"unreadable pin", `{"account":`, http.StatusOK, `{"userUUID":"` + mine + `"}`, 0, api.ErrAccountPin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setup(t, true, http.StatusAccepted)
			checks := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/auth/me" {
					p.ServeHTTP(w, r)
					return
				}
				p.mu.Lock()
				checks++
				p.mu.Unlock()
				w.WriteHeader(tc.meStatus)
				_, _ = w.Write([]byte(tc.meBody))
			}))
			defer srv.Close()
			t.Setenv("NAN_API_URL", srv.URL)
			if tc.config != "" {
				if err := os.WriteFile(session.ConfigPath(), []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", TS: timestamp(time.Now()), Props: map[string]any{}}}); err != nil {
				t.Fatal(err)
			}

			err := Flush(context.Background())

			sent, kept := 1, 0
			if tc.blocked != nil {
				sent, kept = 0, 1
			}
			if n := len(p.sent()); n != sent {
				t.Errorf("sent %d batches, want %d", n, sent)
			}
			if n := len(queued(t)); n != kept {
				t.Errorf("%d events queued, want %d", n, kept)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if checks != tc.checks {
				t.Errorf("asked for the account %d times, want %d", checks, tc.checks)
			}
			if !errors.Is(err, tc.blocked) {
				t.Fatalf("Flush() = %v, want %v", err, tc.blocked)
			}
			if err != nil {
				for _, private := range []string{mine, other, "session-token"} {
					if strings.Contains(err.Error(), private) {
						t.Errorf("the error names %q", private)
					}
				}
			}
		})
	}
}
