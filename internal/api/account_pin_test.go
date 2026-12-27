package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	pinnedID = "11111111-aaaa-4aaa-8aaa-111111111111"
	otherID  = "22222222-bbbb-4bbb-8bbb-222222222222"
	pinToken = "pin-session-token"
)

// pinServer answers /api/auth/me with me, and everything else with {}.
type pinServer struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	me     string
	reqs   []*http.Request
}

func newPinServer(t *testing.T, status int, me string) *pinServer {
	t.Helper()
	s := &pinServer{status: status, me: me}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Clone(context.Background()))
		status, me := s.status, s.me
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/auth/me" {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, me)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *pinServer) answer(status int, me string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.me = status, me
}

func (s *pinServer) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.reqs...)
}

func (s *pinServer) assertPaths(t *testing.T, want ...string) {
	t.Helper()
	requests := s.requests()
	got := make([]string, 0, len(requests))
	for _, r := range requests {
		got = append(got, r.Method+" "+r.URL.Path)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func pinTo(id string) AccountPin { return func() (string, error) { return id, nil } }

func meWith(id string) string { return `{"userUUID":"` + id + `","email":"someone@example.invalid"}` }

// guardedCalls is one request through each way a session leaves this package.
func guardedCalls(url string, pin AccountPin) map[string]func(context.Context) error {
	c := New(pinToken, WithBaseURL(url), WithAccountPin(pin))
	r := NewRunsClient(pinToken, "").WithBaseURL(url).WithAccountPin(pin)
	return map[string]func(context.Context) error{
		"cookie": func(ctx context.Context) error { _, err := c.Usage(ctx); return err },
		"gpu": func(ctx context.Context) error {
			return c.GPU(ctx, http.MethodPost, "/jobs", map[string]int{"a": 1}, nil)
		},
		"runs": func(ctx context.Context) error {
			_, _, err := r.CreateRun(ctx, CreateRunRequest{}, "key")
			return err
		},
		"stream": func(ctx context.Context) error {
			_, err := r.Follow(ctx, "run", 0, func(Frame) {})
			return err
		},
	}
}

func TestPinnedAccountBlocksBeforeTheRequest(t *testing.T) {
	damaged := func() (string, error) { return "", errors.New("damaged") }
	for name, tc := range map[string]struct {
		status int
		me     string
		pin    AccountPin
		want   error
	}{
		"another account":    {200, meWith(otherID), pinTo(pinnedID), ErrAccountMismatch},
		"no identity":        {200, `{"email":"someone@example.invalid"}`, pinTo(pinnedID), ErrAccountUnverified},
		"empty identity":     {200, `{"userUUID":""}`, pinTo(pinnedID), ErrAccountUnverified},
		"identity not text":  {200, `{"userUUID":7}`, pinTo(pinnedID), ErrAccountUnverified},
		"not JSON":           {200, `<html>`, pinTo(pinnedID), ErrAccountUnverified},
		"redirect":           {302, ``, pinTo(pinnedID), ErrAccountUnverified},
		"server error":       {503, `{"error":"upstream secret detail"}`, pinTo(pinnedID), ErrAccountUnverified},
		"expired":            {401, `{}`, pinTo(pinnedID), ErrSessionExpired},
		"unreadable setting": {200, meWith(pinnedID), damaged, ErrAccountPin},
	} {
		for _, call := range []string{"cookie", "gpu", "runs", "stream"} {
			t.Run(name+"/"+call, func(t *testing.T) {
				srv := newPinServer(t, tc.status, tc.me)
				err := guardedCalls(srv.URL, tc.pin)[call](t.Context())
				var blocked *AccountError
				if !errors.As(err, &blocked) || !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want an AccountError for %v", err, tc.want)
				}
				if errors.Is(tc.want, ErrAccountPin) {
					srv.assertPaths(t)
				} else {
					srv.assertPaths(t, "GET /api/auth/me")
				}
				for _, leak := range []string{pinnedID, otherID, pinToken, "example.invalid", "upstream"} {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("the error carries %q: %v", leak, err)
					}
				}
				// The check's own refusal is not the platform's answer to the
				// operation, which callers read codes and statuses from.
				var a *Error
				var b *APIError
				if errors.As(err, &a) || errors.As(err, &b) {
					t.Errorf("a failed check passes for an answer to the request: %v", err)
				}
			})
		}
	}
}

func TestPinnedAccountIsCheckedWithTheSameSession(t *testing.T) {
	srv := newPinServer(t, 200, meWith(pinnedID))
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(pinTo(pinnedID)))
	for range 2 {
		if _, err := c.Usage(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	reqs := srv.requests()
	// One check per session, not per request.
	if len(reqs) != 3 || reqs[0].URL.Path != "/api/auth/me" || reqs[1].URL.Path == "/api/auth/me" || reqs[2].URL.Path == "/api/auth/me" {
		t.Fatalf("got %d requests, want one check and two operations", len(reqs))
	}
	for _, r := range reqs {
		if ck, err := r.Cookie(SessionCookie); err != nil || ck.Value != pinToken {
			t.Errorf("%s was not sent with the session: %v", r.URL.Path, err)
		}
	}
}

// The pin can change while a dashboard or a followed run is open.
func TestPinIsReadOnEveryRequest(t *testing.T) {
	srv := newPinServer(t, 200, meWith(pinnedID))
	pin := ""
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(func() (string, error) { return pin, nil }))
	if _, err := c.Usage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := srv.requests(); len(got) != 1 {
		t.Errorf("an unpinned profile made %d requests, want 1", len(got))
	}
	pin = otherID
	if _, err := c.Usage(t.Context()); !errors.Is(err, ErrAccountMismatch) {
		t.Errorf("a pin set later was not seen: %v", err)
	}
}

func TestPinCheckOffline(t *testing.T) {
	for name, call := range guardedCalls("http://127.0.0.1:1", pinTo(pinnedID)) {
		t.Run(name, func(t *testing.T) {
			err := call(t.Context())
			var blocked *AccountError
			if !errors.As(err, &blocked) || !errors.Is(err, ErrUnreachable) || errors.Is(err, ErrSessionExpired) {
				t.Fatalf("got %v", err)
			}
			if strings.Contains(err.Error(), "auth login") {
				t.Errorf("a network failure asks for another sign-in: %v", err)
			}
		})
	}
}

func TestFailedPinCheckIsNotRemembered(t *testing.T) {
	srv := newPinServer(t, 503, `{}`)
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(pinTo(pinnedID)))
	if _, err := c.Usage(t.Context()); err == nil {
		t.Fatal("not blocked")
	}
	srv.answer(200, meWith(pinnedID))
	if _, err := c.Usage(t.Context()); err != nil {
		t.Errorf("still blocked after the platform came back: %v", err)
	}
}

// Tokens and keys are other credentials: the pin says nothing about them.
func TestPinLeavesOtherCredentialsAlone(t *testing.T) {
	srv := newPinServer(t, 200, meWith(otherID))
	r := NewRunsClient("", "nan_pat_test").WithBaseURL(srv.URL).WithAccountPin(pinTo(pinnedID))
	if _, _, err := r.CreateRun(t.Context(), CreateRunRequest{}, "key"); err != nil {
		t.Fatal(err)
	}
	srv.assertPaths(t, "POST /v1/runs")
}

func TestPinNeverStopsSignOut(t *testing.T) {
	srv := newPinServer(t, 200, meWith(otherID))
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(pinTo(pinnedID)))
	if err := c.Logout(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.assertPaths(t, "POST /api/auth/logout")
}

// A sign-in inside the dashboard builds its client from the previous one.
func TestWithTokenKeepsThePinAndChecksAgain(t *testing.T) {
	srv := newPinServer(t, 200, meWith(pinnedID))
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(pinTo(pinnedID)))
	if _, err := c.Usage(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.answer(200, meWith(otherID))
	next := c.WithToken("another-session")
	if next.Token() != "another-session" || c.Token() != pinToken {
		t.Fatal("WithToken changed the wrong client")
	}
	if _, err := next.Usage(t.Context()); !errors.Is(err, ErrAccountMismatch) {
		t.Errorf("the new session inherited the old one's check: %v", err)
	}
}

// Reading the account is how a wrong pin is found out: it is never blocked.
func TestAccountID(t *testing.T) {
	srv := newPinServer(t, 200, meWith(pinnedID))
	c := New(pinToken, WithBaseURL(srv.URL), WithAccountPin(pinTo(otherID)))
	if id, err := c.AccountID(t.Context()); err != nil || id != pinnedID {
		t.Fatalf("AccountID = %q, %v", id, err)
	}
	srv.answer(200, `{"userUUID":"a\u001b[31mb"}`)
	if id, err := c.AccountID(t.Context()); !errors.Is(err, ErrAccountUnverified) || id != "" {
		t.Errorf("an ID with control characters was accepted: %q, %v", id, err)
	}
}
