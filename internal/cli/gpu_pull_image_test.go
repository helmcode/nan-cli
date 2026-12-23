package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runImagePull(t *testing.T, rt cmpTransport, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	a := &app{p: &Printer{out: &output, errOut: &output, asJSON: true}}
	cmd := gpuCommands(func() *app { return a }).pullImage(rt)
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(t.Context())
	return output.String(), err
}

func TestGPUImagePullRegistered(t *testing.T) {
	c, _, err := newGPUCmd(nil).Find([]string{"jobs", "pull-image"})
	if err != nil || c.Name() != "pull-image" || !LocalOnly(c) {
		t.Fatal("no NaN auth, telemetry or update calls permitted")
	}
	for _, term := range []string{"--auth-file", "--out", "sha256:", "app-v1", "8 MiB", "0600", "Docker Hub", "GHCR"} {
		if !strings.Contains(c.Long, term) {
			t.Errorf("missing help for %s", term)
		}
	}
}

func TestGPUImagePullRejectBeforeNetwork(t *testing.T) {
	rt := cmpTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected network"); return nil, nil })
	dig := "sha256:" + strings.Repeat("a", 64)
	ref := "ghcr.io/acme/app@" + dig
	parent := t.TempDir()
	out := filepath.Join(parent, "private-output")
	for _, bad := range []string{
		"ghcr.io/acme/app:latest", "ghcr.io/acme/app:latest@" + dig, "ghcr.io/acme/app@sha256:a",
		"https://" + ref, "foo." + ref, "ghcr.io./acme/app@" + dig, "ghcr.io:443/acme/app@" + dig,
		"ghcr.io/../app@" + dig, "ghcr.io/acme/%2fapp@" + dig, "ghcr.io/acme//app@" + dig,
		"ghcr.io/acme/app?tag=987@" + dig, "private-key@" + ref, "127.0.0.1/acme/app@" + dig,
		"localhost/acme/app@" + dig, "ghcr.io/acme/app@" + strings.ToUpper(dig), "example.com/acme/app@" + dig,
	} {
		got, err := runImagePull(t, rt, bad, "--out", out)
		if err == nil || strings.Contains(got+err.Error(), "private-") {
			t.Fatal("invalid reference accepted or leaked")
		}
	}
	if _, err := runImagePull(t, rt, ref); err == nil {
		t.Fatal("missing out")
	}
	if _, err := runImagePull(t, rt, ref, "--out", parent); err == nil {
		t.Fatal("existing directory")
	}
	auth := filepath.Join(parent, "private-config")
	for _, bad := range []string{
		"{}", "{", "{\"auths\":{\"ghcr.io\":{\"auth\":\"private-token\"}}}",
		imageAuth("docker.io"), strings.Replace(imageAuth("ghcr.io"), "{", "{\"credsStore\":\"private-token\",", 1),
		strings.Replace(imageAuth("ghcr.io"), "{", "{\"auths\":{},", 1),
	} {
		if err := os.WriteFile(auth, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := runImagePull(t, rt, ref, "--out", out, "--auth-file", auth)
		if err == nil || strings.Contains(result+err.Error(), "private-") {
			t.Fatal("invalid auth accepted or leaked")
		}
	}
	if err := os.WriteFile(auth, []byte(imageAuth("ghcr.io")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(auth, auth+".link"); err != nil {
		t.Skip("requires symlinks")
	}
	if _, err := runImagePull(t, rt, ref, "--out", out, "--auth-file", auth+".link"); err == nil {
		t.Fatal("linked auth")
	}
	if err := os.Chmod(auth, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runImagePull(t, rt, ref, "--out", out, "--auth-file", auth); err == nil {
		t.Fatal("insecure auth")
	}
}

func imageAuth(host string) string {
	return fmt.Sprintf("{\"auths\":{\"%s\":{\"auth\":%q}}}", host, base64.StdEncoding.EncodeToString([]byte("private-user:private-password")))
}

func testImage(t *testing.T, opts string) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" || testing.Short() {
		t.Skip("POSIX image verification")
	}
	if err := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-c", "import sys; sys.exit(sys.version_info < (3,10))").Run(); err != nil {
		t.Skip("requires Python 3.10+")
	}
	src := filepath.Join(t.TempDir(), "src")
	data, err := exec.CommandContext(t.Context(), "python3", "-B", "-c", "import image_profile_test as i, sys; print(i.fixture(i.Path(sys.argv[1]),"+opts+"))", src).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data)), src
}

func TestGPUImagePullLocalLayout(t *testing.T) {
	for _, tc := range []struct {
		name, opts, registry, issuer, service, cdn string
		private                                    bool
	}{
		{"public Quay", "", "quay.io", "quay.io", "quay.io", "cdn01.quay.io", false},
		{"public OCI", "", "ghcr.io", "ghcr.io", "ghcr.io", "pkg-containers.githubusercontent.com", false},
		{"private Docker", "docker=True", "docker.io", "auth.docker.io", "registry.docker.io", "production.cloudflare.docker.com", true},
		{"private OCI", "compressed=False", "ghcr.io", "ghcr.io", "ghcr.io", "pkg-containers.githubusercontent.com", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, src := testImage(t, tc.opts)
			dir := t.TempDir()
			out := filepath.Join(dir, "private-layout")
			args := []string{tc.registry + "/acme/app@" + digest, "--out", out}
			auth := filepath.Join(dir, "private-config")
			if tc.private {
				if err := os.WriteFile(auth, []byte(imageAuth(tc.registry)), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--auth-file", auth)
			}
			t.Setenv("DOCKER_CONFIG", dir)
			t.Setenv("GITHUB_TOKEN", "private-ignored")
			calls := 0
			rt := func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.Scheme != "https" || r.Header.Get("Referer") != "" || r.Header.Get("Cookie") != "" {
					t.Fatal("unexpected request")
				}
				header := r.Header.Get("Authorization")
				host := tc.registry
				if host == "docker.io" {
					host = "registry-1.docker.io"
				}
				switch {
				case r.URL.Host == tc.issuer && (r.URL.Path == "/token" && tc.registry != "quay.io" || r.URL.Path == "/v2/auth" && tc.registry == "quay.io"):
					user, pass, ok := r.BasicAuth()
					if ok != tc.private || ok && (user != "private-user" || pass != "private-password") || !ok && header != "" {
						t.Error("wrong token credentials")
					}
					if r.URL.Query().Get("scope") != "repository:acme/app:pull" || r.URL.Query().Get("service") != tc.service {
						t.Error("unexpected token scope")
					}
					return cmpHTTP(200, "{\"token\":\"private-bearer\"}"), nil
				case r.URL.Host == host && strings.HasPrefix(r.URL.Path, "/v2/acme/app/"):
					if header != "Bearer private-bearer" {
						t.Error("expected scoped bearer")
					}
					if r.URL.Path == "/v2/acme/app/manifests/"+digest {
						data, err := os.ReadFile(filepath.Join(src, "blobs/sha256", digest[7:]))
						if err != nil {
							t.Fatal(err)
						}
						return cmpHTTP(200, string(data)), nil
					}
					if !strings.HasPrefix(r.URL.Path, "/v2/acme/app/blobs/sha256:") {
						t.Fatal("bad blob request")
					}
					resp := cmpHTTP(307, "")
					resp.Header.Set("Location", "https://"+tc.cdn+"/"+strings.TrimPrefix(filepath.Base(r.URL.Path), "sha256:")+"?sig=private-url")
					return resp, nil
				case r.URL.Host == tc.cdn:
					if header != "" || r.URL.Query().Get("sig") != "private-url" {
						t.Fatal("credential forwarding or signed URL corrupted")
					}
					data, err := os.ReadFile(filepath.Join(src, "blobs/sha256", filepath.Base(r.URL.Path)))
					if err != nil {
						t.Fatal(err)
					}
					return cmpHTTP(200, string(data)), nil
				default:
					t.Fatal("unexpected destination")
					return nil, nil
				}
			}
			got, err := runImagePull(t, rt, args...)
			var report map[string]any
			if err != nil || calls != 6 || json.Unmarshal([]byte(got), &report) != nil || report["digest"] != digest || report["profile"] != "app-v1" || report["uploaded"] != false || report["executed"] != false || report["review_required"] != true || strings.Contains(got, "private-") || strings.Contains(got, "acme") {
				t.Fatalf("invalid receipt %s calls=%d err=%v", got, calls, err)
			}
			if _, err := packGPUImage(t.Context(), out, digest); err != nil {
				t.Fatal(err)
			}
			if err := filepath.Walk(out, func(_ string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				if info.Mode().Perm()&0o077 != 0 || info.Name() == "executed" {
					t.Error("unsafe output")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGPUImagePullRefusesUnsafeTransfers(t *testing.T) {
	digest, src := testImage(t, "")
	manifest, err := os.ReadFile(filepath.Join(src, "blobs/sha256", digest[7:]))
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"token redirect", "auth denied", "manifest redirect", "wrong manifest", "wrong blob", "blob redirect", "blob downgrade", "redirect chain", "userinfo", "corrupt config", "oversized", "unsupported index", "external descriptor"} {
		t.Run(stage, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "private-layout")
			key := digest
			body := string(manifest)
			switch stage {
			case "oversized":
				body = strings.Replace(body, "\"size\": ", "\"size\": 999999999", 1)
			case "unsupported index":
				body = strings.Replace(body, "manifest.v1", "index.v1", 1)
			case "external descriptor":
				body = strings.Replace(body, "\"layers\": [{", "\"layers\": [{\"urls\":[\"https://example.com\"],", 1)
			case "wrong manifest":
				body = "private-data"
			}
			if stage != "wrong manifest" {
				key = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
			}
			rt := func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "ghcr.io" && (stage != "redirect chain" || r.URL.Host != "pkg-containers.githubusercontent.com") {
					t.Fatal("unsafe request")
				}
				resp := cmpHTTP(307, "private-content")
				resp.Header.Set("Location", "https://untrusted.invalid/private-location")
				switch {
				case r.URL.Path == "/token":
					if stage == "token redirect" {
						return resp, nil
					}
					if stage == "auth denied" {
						return cmpHTTP(401, "private-response"), nil
					}
					return cmpHTTP(200, "{\"access_token\":\"private-token\"}"), nil
				case strings.Contains(r.URL.Path, "manifests"):
					if stage == "manifest redirect" {
						return resp, nil
					}
					return cmpHTTP(200, body), nil
				case r.URL.Host == "pkg-containers.githubusercontent.com":
					if r.Header.Get("Authorization") != "" {
						t.Fatal("auth leak")
					}
					return resp, nil
				}
				switch stage {
				case "blob redirect":
					resp.Header.Set("Location", "https://prefix.pkg-containers.githubusercontent.com/private-location")
				case "blob downgrade":
					resp.Header.Set("Location", "http://pkg-containers.githubusercontent.com/private-location")
				case "userinfo":
					resp.Header.Set("Location", "https://abc@pkg-containers.githubusercontent.com/private-location")
				case "redirect chain":
					resp.Header.Set("Location", "https://pkg-containers.githubusercontent.com/private-location")
				case "wrong blob":
					return cmpHTTP(200, "private-corrupt"), nil
				case "corrupt config":
					return nil, fmt.Errorf("private-diagnostic")
				default:
					t.Fatal("rejected manifest led to a blob request")
				}
				return resp, nil
			}
			got, err := runImagePull(t, rt, "ghcr.io/acme/app@"+key, "--out", out)
			if err == nil || strings.Contains(got+err.Error(), "private-") {
				t.Fatal("accepted unsafe transfer or leaked diagnostics")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("left failed output")
			}
		})
	}
}

func TestGPUImagePullRejectsPrivateNetworks(t *testing.T) {
	for _, ip := range []string{"0.0.0.0", "10.0.0.1", "127.0.0.1", "172.16.0.1", "169.254.169.254", "192.0.0.1", "192.168.1.1", "198.18.1.1", "203.0.113.1", "100.64.1.1", "224.0.0.1", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2002::1", "2001:db8::1", "3fff::1"} {
		if publicRegistryIP(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
	}
	for _, ip := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !publicRegistryIP(netip.MustParseAddr(ip)) {
			t.Errorf("rejected %s", ip)
		}
	}
}

func TestGPUImagePullRequiresCompatibleOutput(t *testing.T) {
	for _, opts := range []string{"platform='arm64'", "entry='/other'", "link=True", "payload_size=8<<20", "corrupt=True"} {
		t.Run(opts, func(t *testing.T) {
			key, src := testImage(t, opts)
			out := filepath.Join(t.TempDir(), "layout")
			rt := func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/token" {
					return cmpHTTP(200, "{\"token\":\"valid\"}"), nil
				}
				data, err := os.ReadFile(filepath.Join(src, "blobs/sha256", strings.TrimPrefix(filepath.Base(req.URL.Path), "sha256:")))
				if err != nil {
					t.Fatal(err)
				}
				return cmpHTTP(200, string(data)), nil
			}
			if _, err := runImagePull(t, rt, "ghcr.io/a/b@"+key, "--out", out); err == nil {
				t.Error("accepted incompatible image")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("left invalid output directory")
			}
		})
	}
}

func TestImagePullFeedback(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		status     int
		failure    error
	}{
		{"limit", "retry later", 429, nil},
		{"cancel", "canceled", 0, context.Canceled},
		{"timeout", "timed out", 0, context.DeadlineExceeded},
		{"short", "library/", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := cmpTransport(func(*http.Request) (*http.Response, error) {
				if tc.name == "short" {
					t.Fatal("unexpected download")
				}
				if tc.failure != nil {
					return nil, tc.failure
				}
				return cmpHTTP(tc.status, "private"), nil
			})
			ref := "docker.io/library/example"
			if tc.name == "short" {
				ref = "docker.io/example"
			}
			out, err := runImagePull(t, rt, ref+"@sha256:"+strings.Repeat("a", 64), "--out", filepath.Join(t.TempDir(), "layout"))
			if out != "" || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("feedback: %v", err)
			}
		})
	}
}
