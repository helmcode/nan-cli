package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Release is the newest published version of this CLI.
type Release struct {
	Assets      []ReleaseAsset
	Version     string
	PublishedAt string
	NotesURL    string
}

// ReleaseAsset identifies an archive. The updater builds its own download
// URL from the known repository instead of trusting arbitrary response URLs.
type ReleaseAsset struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// releasesURL is GitHub's answer for the repository's latest release. The
// repository is public, so this needs no credential, and it is the same
// place the installers download from: a version said to exist here is one
// they can install.
var releasesURL = "https://api.github.com/repos/helmcode/nan-cli/releases/latest"

// LatestRelease asks which version is the newest. It is used both by
// the passive notice and by explicit updates, without NaN credentials.
func LatestRelease(ctx context.Context) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgent())

	resp, err := (&http.Client{Timeout: requestTimeout, CheckRedirect: noRedirects}).Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset, e := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); e == nil && reset > 0 && reset <= 253402300799 {
			return nil, fmt.Errorf("GitHub release checks are rate limited. Retry after %s", time.Unix(reset, 0).UTC().Format("2006-01-02 15:04:05 MST"))
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var wire struct {
		Assets      []ReleaseAsset `json:"assets"`
		Draft       bool           `json:"draft"`
		Prerelease  bool           `json:"prerelease"`
		TagName     string         `json:"tag_name"`
		PublishedAt string         `json:"published_at"`
		HTMLURL     string         `json:"html_url"`
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, fmt.Errorf("GitHub release metadata is too large")
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	if wire.Draft || wire.Prerelease || !strings.HasPrefix(wire.TagName, "v") {
		return nil, fmt.Errorf("expected a stable nan release")
	}
	return &Release{
		Assets:      wire.Assets,
		Version:     strings.TrimPrefix(wire.TagName, "v"),
		PublishedAt: wire.PublishedAt,
		NotesURL:    wire.HTMLURL,
	}, nil
}
