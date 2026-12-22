package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGPUVariantSearchUnavailable(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":"variant_search_unavailable","message":"private"}`)
	}))
	defer s.Close()
	err := New("session", WithBaseURL(s.URL)).GPU(t.Context(), http.MethodPost, "/variants", map[string]string{"model": "org/model"}, nil)
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.GPUCode != "variant_search_unavailable" ||
		!strings.Contains(err.Error(), "public") || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected variant search error %v", err)
	}
}
