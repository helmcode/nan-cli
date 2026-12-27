package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCloudSessionAndAccountPin(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/api/auth/me" {
			_, _ = io.WriteString(w, `{"userUUID":"abc12480-5c0d-455f-b468-c4d7b6f53064"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-session" || r.Header.Get("Cookie") != "" || r.Header.Get("Content-Type") != "application/json" || r.Method != "POST" || r.URL.Path != "/api/spaces/free" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"slug":"dev"}` {
			t.Errorf("unexpected body %s", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":42}`)
	}))
	defer srv.Close()
	id := "abc12480-5c0d-455f-b468-c4d7b6f53065"
	client := New("test-session", WithBaseURL(srv.URL), WithAccountPin(func() (string, error) { return id, nil }))
	var result struct{ ID int }
	send := func(c *Client) error {
		return c.CloudJSON(t.Context(), http.MethodPost, "/api/spaces/free", map[string]string{"slug": "dev"}, &result)
	}
	if err := send(client.WithToken("")); !errors.Is(err, ErrSessionExpired) || calls != 0 {
		t.Fatalf("missing login: %v, %d", err, calls)
	}
	if err := send(client); !errors.Is(err, ErrAccountMismatch) || calls != 1 {
		t.Fatalf("pin: %v, %d", err, calls)
	}
	id = "abc12480-5c0d-455f-b468-c4d7b6f53064"
	if err := send(client); err != nil || result.ID != 42 || calls != 2 {
		t.Fatalf("send: %v, %d, %d", err, result.ID, calls)
	}
}

func TestCloudResponses(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body       string
		noBody, ok bool
	}{
		{200, `{"id":1}`, false, true},
		{204, "", true, true},
		{204, "", false, false},
		{302, `{"id":1}`, true, false},
		{400, `{"error":"private-value"}`, false, false},
		{401, "", false, false},
		{500, "private-value", false, false},
		{200, "null", false, false},
		{200, "{}", false, true},
		{200, "{} {}", false, false},
		{200, "{}" + strings.Repeat(" ", maxResponseBytes), false, false},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			var out any = new(map[string]int)
			if tc.noBody {
				out = nil
			}
			err := New("test-session", WithBaseURL(server.URL)).CloudJSON(t.Context(), "GET", "/api/spaces", nil, out)
			if (err == nil) != tc.ok || requests != 1 || strings.Contains(fmt.Sprint(err), "private-value") {
				t.Fatalf("got %v, %d calls", err, requests)
			}
			if tc.status == 401 && !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("session: %v", err)
			}
		})
	}
}

func TestCloudRejectsUnsafeTargetsBeforeSending(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	for _, path := range []string{"https://example.org", "//example.org", "/api/../auth", "/api/spaces/%2F..", "/api/spaces/./dev", "/api/spaces/../auth", "/api/x#foo", "/api//x", "/api/x\\y"} {
		if err := New("test", WithBaseURL(srv.URL)).CloudJSON(context.Background(), "GET", path, nil, nil); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestCloudMutationAcknowledgments(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
		ok     bool
	}{
		{"DELETE", 204, true}, {"DELETE", 200, false}, {"POST", 202, true}, {"POST", 204, false}, {"PATCH", 202, false}, {"PUT", 204, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
		err := New("test-session", WithBaseURL(server.URL)).CloudJSON(t.Context(), tc.method, "/api/example/21", nil, nil)
		server.Close()
		if (err == nil) != tc.ok {
			t.Errorf("%s %d => %v", tc.method, tc.status, err)
		}
	}
}

func TestCloudActionableRefusals(t *testing.T) {
	for _, code := range []string{"currency_migration_required", "hostname_unavailable", "hostname_not_published", "public_database_unavailable", "quota_exceeded", "size_change_in_progress", "space_tier_mismatch", "no_free_slot", "free_exists", "space_moving", "free Basic already claimed", "space_not_active"} {
		err := cloudRefusal(409, []byte(`{"error":"`+code+`","message":"untrusted"}`))
		if strings.Contains(err.Error(), "untrusted") || strings.Contains(err.Error(), "resource conflict") {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestCloudMutationBudget(t *testing.T) {
	c := New("test-session")
	if c.cloudHTTP(http.MethodGet) != c.http || c.cloudHTTP(http.MethodPost).Timeout <= 2*time.Minute || c.http.Timeout != requestTimeout {
		t.Fatal("allow enough time for provisioning without changing the read timeout")
	}
}
