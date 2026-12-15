package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The batch goes to /api/cli/telemetry as JSON, with the session cookie and
// nothing else the platform would have to trust.
func TestSendCLITelemetryPostsTheBatchWithTheSession(t *testing.T) {
	var method, path, cookie, ctype string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		cookie, ctype = r.Header.Get("Cookie"), r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":1,"duplicates":0,"dropped":0}`))
	}))
	defer srv.Close()

	err := New("session-token", WithBaseURL(srv.URL)).
		SendCLITelemetry(context.Background(), map[string]any{"install_id": "x", "events": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/api/cli/telemetry" {
		t.Errorf("sent %s %s, want POST /api/cli/telemetry", method, path)
	}
	if !strings.Contains(cookie, "nan_session=session-token") {
		t.Errorf("cookie %q does not carry the session", cookie)
	}
	if ctype != "application/json" {
		t.Errorf("Content-Type %q", ctype)
	}
	if body["install_id"] != "x" {
		t.Errorf("body arrived as %v", body)
	}
}

// A 400 is a batch the platform will never take: the caller has to see the
// status to drop it rather than send it forever.
func TestSendCLITelemetryReturnsTheRefusalStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_telemetry","detail":"events[0].name"}`))
	}))
	defer srv.Close()

	err := New("t", WithBaseURL(srv.URL)).SendCLITelemetry(context.Background(), map[string]any{})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want *Error with status 400", err)
	}
}

// Only 202 is the platform taking the batch. A redirect is not followed, so
// the batch never reached the endpoint, and a 200 or 204 is not its answer:
// all of them come back as *Error, which keeps the events queued.
func TestSendCLITelemetryTakesOnly202AsAccepted(t *testing.T) {
	for _, status := range []int{
		http.StatusOK, http.StatusNoContent,
		http.StatusMovedPermanently, http.StatusFound,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if status >= 300 {
				w.Header().Set("Location", "https://example.com/elsewhere")
			}
			w.WriteHeader(status)
		}))
		err := New("t", WithBaseURL(srv.URL)).SendCLITelemetry(context.Background(), map[string]any{})
		srv.Close()
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != status {
			t.Errorf("status %d: err = %v, want *Error with that status", status, err)
		}
	}
}
