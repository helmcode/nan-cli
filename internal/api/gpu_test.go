package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

type gpuDeadlineProbe struct {
	remaining time.Duration
}

func (p *gpuDeadlineProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	deadline, _ := req.Context().Deadline()
	p.remaining = time.Until(deadline)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

func TestGPUMachinePartUploadTimeout(t *testing.T) {
	client := New("session")
	probe := &gpuDeadlineProbe{}
	client.http.Transport = probe
	const project = "/machines/projects/7c20d5b9-4add-4716-834b-eaab7f39a908"
	const part = project + "/parts/13"
	for _, tc := range []struct {
		method, path string
		want         time.Duration
	}{
		{http.MethodPut, part, 55 * time.Second},
		{http.MethodGet, part, requestTimeout},
		{http.MethodPost, project + "/finish", requestTimeout},
		{http.MethodPut, "/jobs/datasets/123/parts/0", requestTimeout},
		{http.MethodPut, project + "/parts/13/other", requestTimeout},
	} {
		var out struct{}
		if err := client.GPU(t.Context(), tc.method, tc.path, []byte("part"), &out); err != nil {
			t.Fatal(err)
		}
		if probe.remaining > tc.want || probe.remaining < tc.want-time.Second {
			t.Errorf("%s %s timeout = %s, want %s", tc.method, tc.path, probe.remaining, tc.want)
		}
	}
}
