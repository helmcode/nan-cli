package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveSpace(t *testing.T) {
	for _, tc := range []struct {
		ref  string
		list string
		want int64
		skip bool
	}{
		{"build", `[{"id":42,"slug":"build","status":"active","tier":"basic"}]`, 42, false},
		{"42", `[{"id":42,"slug":"build"}]`, 42, false},
		{"build", `[{"id":42,"slug":"build"},{"id":3,"slug":"build"}]`, 0, false},
		{"build", `[{"id":42,"slug":"build"},{"id":42,"slug":"other"}]`, 0, false},
		{"build", `[{"id":0,"slug":"build"}]`, 0, false},
		{"build", `[{"id":42,"slug":"building"}]`, 0, false},
		{"42", `[{"id":42,"slug":"../bad"}]`, 0, false},
		{"0", "", 0, true},
		{"01", "", 0, true},
		{"BUILd", "", 0, true},
		{"bad/path", "", 0, true},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.skip || r.Method != "GET" || r.URL.Path != "/api/spaces" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.list)
			}))
			defer server.Close()
			s, err := New("test-session", WithBaseURL(server.URL)).ResolveSpace(t.Context(), tc.ref)
			if (err == nil) != (tc.want != 0) || s.ID != tc.want {
				t.Errorf("%+v => %v", s, err)
			}
		})
	}
}
