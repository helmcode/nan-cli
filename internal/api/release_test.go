package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLatestReleaseMetadata(t *testing.T) {
	old := releasesURL
	t.Cleanup(func() { releasesURL = old })
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"stable", `{"tag_name":"v1.2.3","assets":[{"name":"a","digest":"sha256:abc","browser_download_url":"https://untrusted.invalid"}]}`, true},
		{"draft", `{"tag_name":"v1.2.3","draft":true}`, false},
		{"preview", `{"tag_name":"v1.2.3","prerelease":true}`, false},
		{"bare", `{"tag_name":"1.2.3"}`, false},
		{"trailing", `{"tag_name":"v1.2.3"}{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("release query sent credentials")
				}
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			releasesURL = server.URL
			release, err := LatestRelease(t.Context())
			if !tc.valid {
				if err == nil {
					t.Error("invalid metadata accepted")
				}
				return
			}
			if err != nil || release.Version != "1.2.3" || len(release.Assets) != 1 || release.Assets[0].Name != "a" || release.Assets[0].Digest != "sha256:abc" {
				t.Fatalf("metadata: %+v %v", release, err)
			}
		})
	}
}

func TestReleaseRateLimit(t *testing.T) {
	old := releasesURL
	t.Cleanup(func() { releasesURL = old })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "1797536121")
		http.Error(w, "do not echo this response", http.StatusForbidden)
	}))
	defer server.Close()
	releasesURL = server.URL
	_, err := LatestRelease(t.Context())
	if err == nil || err.Error() != "GitHub release checks are rate limited. Retry after 2026-12-17 19:35:21 UTC" {
		t.Fatalf("rate limit: %v", err)
	}
}
