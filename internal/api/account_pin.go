package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/helmcode/nan-cli/internal/session"
)

// The account pin: a member can say which account this profile is for, and
// then no request leaves with a session of another one. The check is made
// here, where the session is put on a request, so that no command can forget
// it. It asks /api/auth/me with the very session the request would carry.
//
// It says nothing about platform tokens and API keys. Those are credentials
// of their own, and a session does not prove whose they are.

// AccountPin reads the pinned account ID, "" when there is none. An error is
// a pin that cannot be read, which blocks: it must not pass for no pin.
type AccountPin func() (string, error)

var (
	// ErrAccountMismatch is a session of another account than the pinned one.
	ErrAccountMismatch = errors.New("this session is not the account pinned for this profile")
	// ErrAccountUnverified is nan.builders not saying whose session it is.
	ErrAccountUnverified = errors.New("nan.builders did not confirm the account ID of this session")
	// ErrAccountPin is a pin that is set and cannot be read.
	ErrAccountPin = errors.New("the account pinned for this profile could not be read")
)

// AccountError is a request that was not sent because of the account pin.
// Err is one of the errors above, or why the check could not be made
// (ErrSessionExpired, ErrUnreachable, a cancelled context). Neither account
// is named, nor anything the platform answered.
type AccountError struct{ Err error }

func (e *AccountError) Unwrap() error { return e.Err }

func (e *AccountError) Error() string {
	const checking = "nothing was sent: an account is pinned for this profile, and "
	switch {
	case errors.Is(e.Err, ErrAccountMismatch):
		return "nothing was sent: this session is not the account pinned for this profile. " +
			"Sign in with the pinned account (nan auth login), or review the pin: nan config --help"
	case errors.Is(e.Err, ErrAccountPin):
		return "nothing was sent: the account pinned for this profile could not be read. " +
			"Check " + session.ConfigPath()
	case errors.Is(e.Err, ErrSessionExpired):
		return checking + "your session has expired"
	case errors.Is(e.Err, ErrUnreachable):
		return checking + ErrUnreachable.Error() + " to check it. Your session is kept: try again when online"
	case errors.Is(e.Err, ErrAccountUnverified):
		return checking + "nan.builders did not confirm the account ID of this session. Your session is kept: try again later"
	}
	return checking + "the check did not finish: " + e.Err.Error()
}

// accountGuard checks one session against the pin. The zero value, with no
// pin, lets everything through.
type accountGuard struct {
	pin AccountPin

	mu       sync.Mutex
	verified string // the session's account, once nan.builders has said it
}

// check is nil when the request may go. The pin is read every time, because
// it can change while a dashboard or a followed run is open; the account of
// a session cannot, so it is asked for once.
func (g *accountGuard) check(ctx context.Context, h *http.Client, baseURL, token string) error {
	if g == nil || g.pin == nil || token == "" {
		return nil
	}
	want, err := g.pin()
	if err != nil {
		return &AccountError{ErrAccountPin}
	}
	if want == "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.verified == "" {
		id, err := accountID(ctx, h, baseURL, token)
		if err != nil {
			return &AccountError{err}
		}
		g.verified = id
	}
	if g.verified != want {
		return &AccountError{ErrAccountMismatch}
	}
	return nil
}

// accountID asks whose session token is. Its errors are only the ones
// AccountError documents: never the platform's text, nor an *Error that a
// caller could take for the answer to its own request.
func accountID(ctx context.Context, h *http.Client, baseURL, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/auth/me", nil)
	if err != nil {
		return "", ErrAccountUnverified
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: token}) //nolint:gosec // G124: an outgoing request cookie; the attributes are for the server to set
	resp, err := h.Do(req)
	if err != nil {
		return "", checkFailed(ctx)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return "", ErrSessionExpired
	case resp.StatusCode != http.StatusOK:
		return "", ErrAccountUnverified
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", checkFailed(ctx)
	}
	var me accountIdentity
	if json.Unmarshal(raw, &me) != nil || me.id() == "" {
		return "", ErrAccountUnverified
	}
	return me.id(), nil
}

// checkFailed is why the check got no answer: the caller gave up, or the
// network did.
func checkFailed(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrUnreachable
}

// accountIdentity is the account ID in GET /api/auth/me. Raw, so an answer
// with something else there still decodes for whoever wants the rest.
type accountIdentity struct {
	UserUUID json.RawMessage `json:"userUUID"`
}

// id is the account ID, "" when the answer has none that can be used.
func (a accountIdentity) id() string {
	var id string
	if json.Unmarshal(a.UserUUID, &id) != nil || !session.ValidAccountID(id) {
		return ""
	}
	return id
}

// WithAccountPin blocks every request with a session that is not of the
// pinned account. Signing in and out are not blocked.
func WithAccountPin(pin AccountPin) Option {
	return func(c *Client) { c.guard = &accountGuard{pin: pin} }
}

// WithAccountPin is the same for the runs client.
func (c *RunsClient) WithAccountPin(pin AccountPin) *RunsClient {
	c.guard = &accountGuard{pin: pin}
	return c
}

// WithToken is a client like this one for another session. The pin stays,
// and the new session is checked on its own.
func (c *Client) WithToken(token string) *Client {
	next := *c
	next.token = token
	if c.guard != nil {
		next.guard = &accountGuard{pin: c.guard.pin}
	}
	return &next
}

// CheckAccount makes the pin's check now, for a caller about to make several
// requests at once. With no pin it is nil and asks nothing.
func (c *Client) CheckAccount(ctx context.Context) error {
	return c.guard.check(ctx, c.http, c.baseURL, c.token)
}

// AccountID is the ID of the account the session belongs to, as nan.builders
// says now. The pin never blocks it: it is how a wrong pin is found out.
func (c *Client) AccountID(ctx context.Context) (string, error) {
	return accountID(ctx, c.http, c.baseURL, c.token)
}

// FeaturesAndAccount is Features and the account ID from the same answer,
// "" when it has none. The pin does not block it.
func (c *RunsClient) FeaturesAndAccount(ctx context.Context) (*Features, string, error) {
	var me struct {
		Features Features `json:"features"`
		accountIdentity
	}
	req, err := c.buildRequest(ctx, http.MethodGet, "/api/auth/me", nil)
	if err != nil {
		return nil, "", err
	}
	if _, err := c.do(req, &me); err != nil {
		return nil, "", err
	}
	return &me.Features, me.id(), nil
}
