package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/coder/websocket"
)

var logPath = regexp.MustCompile(`^/api/(workspaces/[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}|apps/[1-9][0-9]*(/builds/[1-9][0-9]*)?)/logs$`)

// CloudLogs follows a single stream. Reconnecting silently would replay
// earlier messages. The session client's timeout covers the handshake only.
func (c *Client) CloudLogs(ctx context.Context, route string, emit func(string) error) error {
	if !logPath.MatchString(route) {
		return errors.New("invalid log path")
	}
	if c.token == "" {
		return fmt.Errorf("%w - run nan auth login", ErrSessionExpired)
	}
	if err := c.CheckAccount(ctx); err != nil {
		return err
	}
	conn, resp, err := websocket.Dial(ctx, c.baseURL+route, &websocket.DialOptions{
		HTTPClient: c.http, HTTPHeader: http.Header{"Authorization": {"Bearer " + c.token}, "User-Agent": {userAgent()}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if resp != nil {
			if resp.StatusCode == http.StatusUnauthorized {
				return fmt.Errorf("%w - run nan auth login", ErrSessionExpired)
			}
			return fmt.Errorf("could not open logs (HTTP %d), check the resource status", resp.StatusCode)
		}
		return errors.New("could not connect to the log stream")
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return errors.New("log stream interrupted, check the resource status")
		}
		if kind != websocket.MessageText {
			return errors.New("unexpected binary log message")
		}
		if err := emit(string(data)); err != nil {
			return err
		}
	}
}
