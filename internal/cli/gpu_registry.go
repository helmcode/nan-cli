package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Both the issuer and public storage hosts are fixed per registry. No server
// challenge, registry config, or manifest can choose a credential destination.
type imageRegistry struct {
	host, issuer, service string
	storage               []string
}

var imageRegistries = map[string]imageRegistry{
	"docker.io": {
		host: "registry-1.docker.io", issuer: "https://auth.docker.io/token", service: "registry.docker.io",
		storage: []string{"production.cloudflare.docker.com", "production.cloudfront.docker.com", "docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com"},
	},
	"ghcr.io": {
		host: "ghcr.io", issuer: "https://ghcr.io/token", service: "ghcr.io",
		storage: []string{"pkg-containers.githubusercontent.com"},
	},
	"quay.io": {
		host: "quay.io", issuer: "https://quay.io/v2/auth", service: "quay.io",
		storage: []string{"cdn.quay.io", "cdn01.quay.io", "cdn02.quay.io", "cdn03.quay.io", "cdn04.quay.io", "cdn05.quay.io", "cdn06.quay.io"},
	},
}

var registryReserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicRegistryIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range registryReserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func registryTransport() *http.Transport {
	// Check the actual IP of every socket before connect, not a preliminary DNS lookup.
	// No proxy environment, cookie jar, automatic redirects or decompression.
	dialer := &net.Dialer{Timeout: 12 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(address)
		if err != nil || addr.Port() != 443 || !publicRegistryIP(addr.Addr()) {
			return errors.New("unsupported registry address")
		}
		return nil
	}}
	return &http.Transport{
		DialContext: dialer.DialContext, TLSHandshakeTimeout: 12 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		DisableCompression: true, DisableKeepAlives: true,
	}
}

func imageRegistryAuth(path, host string) (string, error) {
	bad := gpuInvalid("use a 0600 Docker auth file containing one auths entry for the selected registry, without helpers")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return "", bad
	}
	data, err := readGPURegularFile(path, 32<<10)
	if err != nil {
		return "", bad
	}
	// Recheck identity after reading to reject path replacement and mode changes.
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, after) || after.Mode().Perm() != 0o600 {
		return "", bad
	}
	var raw map[string]map[string]map[string]string
	if !compareJSON(data, &raw) || len(raw) != 1 || len(raw["auths"]) != 1 {
		return "", bad
	}
	entry := raw["auths"][host]
	if host == "docker.io" && entry == nil {
		entry = raw["auths"]["https://index.docker.io/v1/"]
	}
	encoded := entry["auth"]
	credentials, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(entry) != 1 || len(credentials) > 4096 || base64.StdEncoding.EncodeToString(credentials) != encoded {
		return "", bad
	}
	user, secret, ok := strings.Cut(string(credentials), ":")
	if !ok || user == "" || secret == "" || strings.IndexFunc(string(credentials), func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", bad
	}
	return "Basic " + encoded, nil
}

type registrySession struct {
	imageRegistry
	rt     http.RoundTripper
	repo   string
	bearer string
}

var pullToken = regexp.MustCompile("^[A-Za-z0-9._~+/-]+=*$")

func (s *registrySession) authorize(ctx context.Context, basic string) error {
	q := url.Values{"service": {s.service}, "scope": {"repository:" + s.repo + ":pull"}}
	data, err := s.fetch(ctx, s.issuer+"?"+q.Encode(), basic, "application/json", 64<<10, false)
	if err != nil {
		return err
	}
	var reply map[string]any
	if !compareJSON(data, &reply) {
		return registryFailure()
	}
	token, _ := reply["token"].(string)
	if token == "" {
		token, _ = reply["access_token"].(string)
	}
	if len(token) > 16<<10 || !pullToken.MatchString(token) {
		return registryFailure()
	}
	s.bearer = "Bearer " + token
	return nil
}

func registryTransportError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return gpuProblem("image_timeout", "the registry download timed out. Check the connection and retry", nil)
	case errors.Is(err, context.Canceled):
		return gpuProblem("image_canceled", "registry download canceled", nil)
	}
	return registryFailure()
}

func registryFailure() error {
	return gpuProblem("image_download_failed", "could not verify the registry download. Check the registry, digest and CLI version", nil)
}

func (s *registrySession) fetch(ctx context.Context, target, auth, accept string, limit int64, blob bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, registryFailure()
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Accept", accept)
	// Direct RoundTrip does not follow Location or attach a Referer. Never
	// return transport diagnostics, which may contain a private signed URL.
	resp, err := s.rt.RoundTrip(req)
	if err != nil {
		return nil, registryTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		if resp.ContentLength > limit || resp.Header.Get("Content-Encoding") != "" {
			return nil, registryFailure()
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return nil, registryTransportError(err)
		}
		if int64(len(data)) > limit {
			return nil, registryFailure()
		}
		return data, nil
	case http.StatusTemporaryRedirect, http.StatusFound, http.StatusSeeOther, http.StatusPermanentRedirect:
		if !blob || len(resp.Header.Values("Location")) != 1 {
			return nil, registryFailure()
		}
		u, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || !slices.Contains(s.storage, u.Host) {
			return nil, registryFailure()
		}
		return s.fetch(ctx, u.String(), "", accept, limit, false)
	case http.StatusTooManyRequests:
		return nil, gpuProblem("image_rate_limited", "registry pull limit reached. Please retry later or use an authorized --auth-file", nil)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, gpuProblem("image_access_required", "check the repository, digest and pull permissions. Private images require --auth-file", nil)
	default:
		return nil, registryFailure()
	}
}
