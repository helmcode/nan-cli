package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/helmcode/nan-cli/internal/api"
)

func TestCloudLogs(t *testing.T) {
	for _, tc := range []struct {
		path string
		json bool
		want string
	}{
		{"/api/apps/42/logs", false, "one\ntwo\n"},
		{"/api/apps/42/builds/7/logs", true, "{\"message\":\"one\"}\n{\"message\":\"two\"}\n"},
		{"/api/workspaces/9216722c-4cce-4ac7-a2db-4245ff431713/logs", false, "onetwo"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer test-session" {
					t.Error("wrong route or auth")
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.CloseNow() }()
				for _, line := range []string{"\x1b[31mone\x1b[0m", "two\u202e"} {
					if err := conn.Write(r.Context(), websocket.MessageText, []byte(line)); err != nil {
						t.Error(err)
						return
					}
				}
				_ = conn.Close(websocket.StatusNormalClosure, "finished")
			}))
			defer srv.Close()
			var out bytes.Buffer
			a := &app{client: api.New("test-session", api.WithBaseURL(srv.URL)), p: &Printer{asJSON: tc.json, out: &out}}
			if err := cloudLogs(t.Context(), a, tc.path); err != nil || out.String() != tc.want {
				t.Fatalf("%q: %v", out.String(), err)
			}
		})
	}
}

func TestCloudLogFailure(t *testing.T) {
	const path = "/api/apps/45/logs"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Error("unexpected request")
		}
		http.Redirect(w, r, "/other?private", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := api.New("test-session", api.WithBaseURL(srv.URL))
	for _, route := range []string{path, "/api/apps/../logs", "/api/apps/2/logs?private"} {
		if err := c.CloudLogs(t.Context(), route, func(string) error { return nil }); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("unexpected: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.CloudLogs(ctx, path, func(string) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
}
