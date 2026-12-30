package api

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSessionSnapshotRemovalHints(t *testing.T) {
	for code, hint := range map[string]string{
		"session_not_settled": "settle",
		"snapshot_changed":    "new confirmation",
		"not_found":           "sessions snapshots",
	} {
		status := http.StatusConflict
		if code == "not_found" {
			status = http.StatusNotFound
		}
		resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"error":"` + code + `","message":"private details"}`))}
		err := gpuError(resp, http.MethodDelete, "/machines/session-snapshots/id/version")
		var e *Error
		if !errors.As(err, &e) || e.GPUCode != code || !strings.Contains(e.Message, hint) || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: expected safe hint %q, got %v", code, hint, err)
		}
	}
}
