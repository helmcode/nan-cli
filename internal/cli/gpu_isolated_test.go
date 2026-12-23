package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

const gpuIsolatedQuoteJSON = `{"quote_id":"` + gpuID + `","runtime":"python","sha256":"` + gpuIsolatedBundleSHA + `","gpu":"L4","region":"Europe","hourly_micros":450000,"max_micros":342000,"expires_at":"2026-12-01T10:00:00Z","timeout_seconds":70}`

const gpuIsolatedBundleSHA = "3a6e2a9c1c4d1c8a0f2f2f5a6b7c8d9e0f1a2b3c4d5e6f708192a3b4c5d6e7f8"

const gpuIsolatedJobJSON = `{"id":"` + gpuID + `","quote_id":"` + gpuID + `","runtime":"python","sha256":"` + gpuIsolatedBundleSHA + `","status":"queued","failure_code":"","cost_micros":0,"max_micros":342000,"output_ready":false}`

const wantIsolatedPriceDisclosure = "The maximum covers startup (up to 45 min), the 5 min service window and up to 120 s for release. Billing is metered until release is confirmed."

func isolatedBundle(t *testing.T) []byte {
	t.Helper()
	return []byte(`{"version":1,"source":"print(1)\n","input_b64":""}`)
}

func isolatedBundleDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isolatedImageFixture(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX Python")
	}
	if err := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-c", "import sys; sys.exit(sys.version_info < (3, 10))").Run(); err != nil {
		t.Skip("requires Python 3.10+")
	}
	dir := filepath.Join(t.TempDir(), "private-image")
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", "import image_profile_test as i, sys; print(i.fixture(i.Path(sys.argv[1])))", dir)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(raw))
}

func isolatedPacket(key string) []byte {
	digest, _ := hex.DecodeString(strings.TrimPrefix(key, "sha256:"))
	path := []byte("app/job")
	body := []byte("#!/bin/sh\ntouch executed\n")
	var packet bytes.Buffer
	packet.WriteString("nan-app-v1\x00")
	packet.Write(digest)
	_ = binary.Write(&packet, binary.BigEndian, uint16(1))
	_ = binary.Write(&packet, binary.BigEndian, uint16(len(path)))
	_ = binary.Write(&packet, binary.BigEndian, uint32(len(body)))
	packet.Write(path)
	packet.Write(body)
	return packet.Bytes()
}

func TestGPUIsolatedQuotePython(t *testing.T) {
	dir := t.TempDir()
	bundle := isolatedBundle(t)
	path := filepath.Join(dir, "private-bundle.json")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(bundle)
	response := strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, digest)
	request := map[string]string{
		"runtime":    "python",
		"bundle_b64": base64.StdEncoding.EncodeToString(bundle),
		"sha256":     digest,
	}
	serve := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/gpu/jobs/isolated/quote" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("wrong GPU credentials")
		}
		var got map[string]string
		if json.Unmarshal(body, &got) != nil || len(got) != 3 || got["runtime"] != request["runtime"] || got["bundle_b64"] != request["bundle_b64"] || got["sha256"] != request["sha256"] {
			t.Errorf("unexpected quote body %s", body)
		}
		_, _ = io.WriteString(w, `{"extra":"private-secret",`+response[1:])
	}
	human, err := runGPU(t, "session", serve, "jobs", "isolated", "quote", "--python", path)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "isolated quote", human, gpuID, "python", "L4", "Europe", "0,45 €", "0,342 €", "2026-12-01T10:00:00Z", "70",
		"Maximum (EUR micros)", "342000", "nan gpu jobs isolated start "+gpuID+" --max-micros 342000",
		"non-sensitive", "inferred", "sanitization", "disposable VM", "45", "120", "no network or SSH", wantIsolatedPriceDisclosure)
	if strings.Contains(human, "private-secret") || strings.Contains(human, dir) {
		t.Fatalf("human output leaked private data: %q", human)
	}
	out, err := runGPU(t, "session", serve, "jobs", "isolated", "quote", "--python", path, "--json")
	if err != nil || !sameGPUJSON(out, response) || strings.Contains(out, "private-secret") {
		t.Fatalf("json output %q, err %v", out, err)
	}
}

func TestGPUIsolatedQuoteDocker(t *testing.T) {
	dir, key := isolatedImageFixture(t)
	packet := isolatedPacket(key)
	digest := isolatedBundleDigest(packet)
	response := strings.ReplaceAll(strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, digest), `"runtime":"python"`, `"runtime":"docker"`)
	serve := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/gpu/jobs/isolated/quote" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		var got map[string]string
		if json.Unmarshal(body, &got) != nil || len(got) != 3 || got["runtime"] != "docker" || got["bundle_b64"] != base64.StdEncoding.EncodeToString(packet) || got["sha256"] != digest {
			t.Errorf("unexpected quote body %s", body)
		}
		_, _ = io.WriteString(w, response)
	}
	out, err := runGPU(t, "session", serve, "jobs", "isolated", "quote", "--image", dir, "--digest", key, "--json")
	if err != nil || !sameGPUJSON(out, response) || strings.Contains(out, dir) {
		t.Fatalf("json output %q, err %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "executed")); !os.IsNotExist(err) {
		t.Fatal("image was executed")
	}
}

func TestGPUIsolatedQuoteValidation(t *testing.T) {
	dir := t.TempDir()
	bundle := isolatedBundle(t)
	valid := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(valid, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "link.json")
	if err := os.Symlink(valid, symlink); err != nil {
		t.Skip(err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte(`{"version":1,"source":`), 0o600); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(dir, "extra.json")
	if err := os.WriteFile(extra, []byte(`{"version":1,"source":"print(1)","input_b64":"","extra":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	badVersion := filepath.Join(dir, "version.json")
	if err := os.WriteFile(badVersion, []byte(`{"version":2,"source":"print(1)","input_b64":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	badInput := filepath.Join(dir, "input.json")
	if err := os.WriteFile(badInput, []byte(`{"version":1,"source":"print(1)","input_b64":"***"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	oversize := filepath.Join(dir, "oversize.json")
	if err := os.WriteFile(oversize, bytes.Repeat([]byte("a"), 2<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	reject := func(_ http.ResponseWriter, _ *http.Request) { t.Error("unexpected request") }
	out, err := runGPU(t, "", reject, "jobs", "isolated", "quote", "--python", valid, "--json")
	if out != "" || err == nil || !strings.Contains(err.Error(), "auth login") {
		t.Fatalf("missing session: %q %v", out, err)
	}
	for _, args := range [][]string{
		{"jobs", "isolated", "quote"},
		{"jobs", "isolated", "quote", "extra"},
		{"jobs", "isolated", "quote", "--python", valid, "--image", dir},
		{"jobs", "isolated", "quote", "--python", valid, "--digest", "sha256:" + strings.Repeat("a", 64)},
		{"jobs", "isolated", "quote", "--image", dir},
		{"jobs", "isolated", "quote", "--image", dir, "--digest", "sha256:ABC"},
		{"jobs", "isolated", "quote", "--python", filepath.Join(dir, "missing.json")},
		{"jobs", "isolated", "quote", "--python", symlink},
		{"jobs", "isolated", "quote", "--python", dir},
		{"jobs", "isolated", "quote", "--python", empty},
		{"jobs", "isolated", "quote", "--python", badJSON},
		{"jobs", "isolated", "quote", "--python", extra},
		{"jobs", "isolated", "quote", "--python", badVersion},
		{"jobs", "isolated", "quote", "--python", badInput},
		{"jobs", "isolated", "quote", "--python", oversize},
		{"jobs", "isolated", "quote", "--python", "--json"},
		{"jobs", "isolated", "quote", "--image", dir, "--digest", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, err := runGPU(t, "session", reject, args...)
			if err == nil || out != "" {
				t.Fatalf("accepted invalid quote: %q %v", out, err)
			}
			if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "print(1)") {
				t.Errorf("error leaked private data: %v", err)
			}
		})
	}
}

func TestGPUIsolatedQuoteImageRejections(t *testing.T) {
	dir, key := isolatedImageFixture(t)
	badDir := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(filepath.Join(badDir, "blobs", "sha256"), 0o700); err != nil {
		t.Fatal(err)
	}
	reject := func(_ http.ResponseWriter, _ *http.Request) { t.Error("unexpected request") }
	out, err := runGPU(t, "session", reject, "jobs", "isolated", "quote", "--image", badDir, "--digest", key, "--json")
	if out != "" || err == nil || gpuFailure(err).Code == "" {
		t.Fatalf("invalid image accepted: %q %v", out, err)
	}
	if _, err := runGPU(t, "session", reject, "jobs", "isolated", "quote", "--image", dir, "--digest", "sha256:"+strings.Repeat("0", 64), "--json"); err == nil {
		t.Fatal("unmatched manifest accepted")
	}
}

func TestGPUIsolatedQuoteResponseValidation(t *testing.T) {
	dir := t.TempDir()
	bundle := isolatedBundle(t)
	path := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(bundle)
	base := strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, digest)
	for _, tc := range []struct{ name, body string }{
		{"bad quote id", strings.Replace(base, gpuID, "canary", 1)},
		{"zero quote id", strings.Replace(base, gpuID, "00000000-0000-0000-0000-000000000000", 1)},
		{"wrong runtime", strings.Replace(base, `"runtime":"python"`, `"runtime":"shell"`, 1)},
		{"wrong digest", strings.Replace(base, digest, strings.Repeat("0", 64), 1)},
		{"upper digest", strings.Replace(base, digest, strings.ToUpper(digest), 1)},
		{"bad expiry", strings.Replace(base, "2026-12-01T10:00:00Z", "tomorrow", 1)},
		{"wrong timeout", strings.Replace(base, `"timeout_seconds":70`, `"timeout_seconds":71`, 1)},
		{"zero hourly", strings.Replace(base, `"hourly_micros":450000`, `"hourly_micros":0`, 1)},
		{"negative max", strings.Replace(base, `"max_micros":342000`, `"max_micros":-1`, 1)},
		{"missing gpu", strings.Replace(base, `"gpu":"L4",`, ``, 1)},
		{"malformed", `{"quote_id":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}, "jobs", "isolated", "quote", "--python", path, "--json")
			if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" {
				t.Fatalf("accepted bad quote response: %q %v (%+v)", out, err, gpuFailure(err))
			}
		})
	}
}

func TestGPUIsolatedStartStopGet(t *testing.T) {
	job := strings.ReplaceAll(gpuIsolatedJobJSON, gpuIsolatedJobSHA(), isolatedBundleDigest(isolatedBundle(t)))
	// Start with explicit max micros.
	var calls atomic.Int32
	serveStart := func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/gpu/jobs/isolated/start" || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected start request %s %s", r.Method, r.URL.RequestURI())
		}
		if !sameGPUJSON(string(body), `{"quote_id":"`+gpuID+`","max_micros":500000}`) {
			t.Errorf("unexpected start body %s", body)
		}
		if call == 2 {
			_, _ = io.WriteString(w, strings.Replace(job, `"status":"queued"`, `"status":"provisioning"`, 1))
			return
		}
		_, _ = io.WriteString(w, job)
	}
	human, err := runGPU(t, "session", serveStart, "jobs", "isolated", "start", gpuID, "--max-micros", "500000")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "isolated start", human, gpuID, "queued", "python", "output false")
	out, err := runGPU(t, "session", serveStart, "jobs", "isolated", "start", gpuID, "--max-micros", "500000", "--json")
	if err != nil || !sameGPUJSON(out, strings.Replace(job, `"status":"queued"`, `"status":"provisioning"`, 1)) || calls.Load() != 2 {
		t.Fatalf("start json %q, err %v, calls %d", out, err, calls.Load())
	}

	reject := func(_ http.ResponseWriter, _ *http.Request) { t.Error("unexpected request") }
	for _, args := range [][]string{
		{"jobs", "isolated", "start", gpuID},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "0"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "-1"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "1.5"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "abc"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "999999999999999999999999999999"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "--json"},
		{"jobs", "isolated", "start", "canary", "--max-micros", "1"},
		{"jobs", "isolated", "start", "00000000-0000-0000-0000-000000000000", "--max-micros", "1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, err := runGPU(t, "session", reject, args...)
			if err == nil || out != "" {
				t.Fatalf("accepted invalid start: %q %v", out, err)
			}
		})
	}

	// Start response must bind the quote.
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(job, `"quote_id":"`+gpuID+`"`, `"quote_id":"11111111-1111-4111-8111-111111111111"`, 1))
	}, "jobs", "isolated", "start", gpuID, "--max-micros", "500000", "--json")
	if out != "" || err == nil || gpuFailure(err).Code != "start_outcome_unknown" ||
		!strings.Contains(err.Error(), "Check nan gpu jobs isolated list before retrying or requesting a new quote") {
		t.Fatalf("mismatched start response accepted: %q %v", out, err)
	}

	// Stop has no body and returns the single job.
	serveStop := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/gpu/jobs/isolated/"+gpuID+"/stop" || len(body) != 0 {
			t.Errorf("unexpected stop request %s %s %q", r.Method, r.URL.RequestURI(), body)
		}
		_, _ = io.WriteString(w, strings.Replace(job, `"status":"queued"`, `"status":"stopping"`, 1))
	}
	out, err = runGPU(t, "session", serveStop, "jobs", "isolated", "stop", gpuID, "--json")
	if err != nil || !sameGPUJSON(out, strings.Replace(job, `"status":"queued"`, `"status":"stopping"`, 1)) {
		t.Fatalf("stop json %q, err %v", out, err)
	}
	if _, err := runGPU(t, "session", serveStop, "jobs", "isolated", "stop", "canary"); err == nil {
		t.Fatal("invalid stop id accepted")
	}
	human, err = runGPU(t, "session", serveStop, "jobs", "isolated", "stop", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "stop release note", strings.ToLower(human), "stopped", "failed", "release is verified", "billing has ended")
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(job, gpuID, "11111111-1111-4111-8111-111111111111", 1))
	}, "jobs", "isolated", "stop", gpuID, "--json")
	if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" {
		t.Fatalf("mismatched stop response accepted: %q %v", out, err)
	}

	// Get returns the single job.
	serveGet := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/isolated/"+gpuID {
			t.Errorf("unexpected get request %s %s", r.Method, r.URL.RequestURI())
		}
		_, _ = io.WriteString(w, job)
	}
	out, err = runGPU(t, "session", serveGet, "jobs", "isolated", "get", gpuID, "--json")
	if err != nil || !sameGPUJSON(out, job) {
		t.Fatalf("get json %q, err %v", out, err)
	}
	if _, err := runGPU(t, "session", serveGet, "jobs", "isolated", "get", "canary"); err == nil {
		t.Fatal("invalid get id accepted")
	}
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(job, gpuID, "11111111-1111-4111-8111-111111111111", 1))
	}, "jobs", "isolated", "get", gpuID, "--json")
	if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" {
		t.Fatalf("mismatched get response accepted: %q %v", out, err)
	}
}

func gpuIsolatedJobSHA() string { return gpuIsolatedBundleSHA }

func TestGPUIsolatedStartUnknownOutcome(t *testing.T) {
	job := gpuIsolatedJobJSON
	for _, tc := range []struct {
		name, response string
	}{
		{"truncated 200", `{`},
		{"bad shape", strings.Replace(job, `"status":"queued"`, `"status":"running"`, 1)},
		{"quote mismatch", strings.Replace(job, `"quote_id":"`+gpuID+`"`, `"quote_id":"11111111-1111-4111-8111-111111111111"`, 1)},
		{"max above approved", strings.Replace(job, `"max_micros":342000`, `"max_micros":900000`, 1)},
		{"cost above max", strings.Replace(job, `"cost_micros":0`, `"cost_micros":400000`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.response)
			}, "jobs", "isolated", "start", gpuID, "--max-micros", "500000", "--json")
			if out != "" || err == nil || calls.Load() != 1 {
				t.Fatalf("unexpected start outcome %q %v calls %d", out, err, calls.Load())
			}
			wantAll(t, tc.name, err.Error()+gpuFailure(err).Code,
				"start_outcome_unknown", "nan gpu jobs isolated list", "before retrying or requesting a new quote")
		})
	}
}

func TestGPUIsolatedQuoteMaxSizeBundle(t *testing.T) {
	dir := t.TempDir()
	bundle := append(append([]byte{}, isolatedBundle(t)...), bytes.Repeat([]byte(" "), gpuIsolatedBundleLimit-len(isolatedBundle(t)))...)
	if len(bundle) != gpuIsolatedBundleLimit {
		t.Fatalf("bundle size %d", len(bundle))
	}
	path := filepath.Join(dir, "max.json")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(bundle)
	response := strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, digest)
	serve := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(body) <= gpuIsolatedBundleLimit || len(body) >= 4<<20 {
			t.Errorf("unexpected quote request size %d", len(body))
		}
		var got map[string]string
		if json.Unmarshal(body, &got) != nil || got["runtime"] != "python" || got["sha256"] != digest || len(got["bundle_b64"]) != base64.StdEncoding.EncodedLen(len(bundle)) {
			t.Errorf("unexpected quote body size %d", len(body))
		}
		_, _ = io.WriteString(w, response)
	}
	out, err := runGPU(t, "session", serve, "jobs", "isolated", "quote", "--python", path, "--json")
	if err != nil || !sameGPUJSON(out, response) {
		t.Fatalf("max size bundle rejected: %q %v", out, err)
	}
}

func TestGPUIsolatedOutputMaxSize(t *testing.T) {
	result := bytes.Repeat([]byte("a"), gpuIsolatedOutputLimit)
	sum := sha256.Sum256(result)
	response := fmt.Sprintf(`{"output_b64":%q,"sha256":%q}`, base64.StdEncoding.EncodeToString(result), hex.EncodeToString(sum[:]))
	dir := t.TempDir()
	dest := filepath.Join(dir, "max.bin")
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, response)
	}, "jobs", "isolated", "output", gpuID, "--out", dest, "--json")
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := os.ReadFile(dest)
	if readErr != nil || !bytes.Equal(got, result) {
		t.Fatalf("saved output size %d, err %v", len(got), readErr)
	}
	wantAll(t, "max output", out, fmt.Sprintf(`"output_bytes": %d`, len(result)), hex.EncodeToString(sum[:]))
}

func TestGPUIsolatedFailureHints(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"isolation_unavailable", "VM failed validation"},
		{"startup_timeout", "45 minute startup"},
		{"execution_failed", "program failed during execution"},
		{"vm_unreachable", "became unreachable"},
		{"capacity_busy", "try again later"},
		{"balance", "insufficient GPU balance"},
		{"insufficient_balance", "insufficient GPU balance"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			job := strings.Replace(strings.Replace(gpuIsolatedJobJSON, `"status":"queued"`, `"status":"failed"`, 1), `"failure_code":""`, `"failure_code":"`+tc.code+`"`, 1)
			human, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, job)
			}, "jobs", "isolated", "get", gpuID)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.code, strings.ToLower(human), tc.code, strings.ToLower(tc.want))
		})
	}
	for _, args := range [][]string{
		{"jobs", "isolated", "list", "--json"},
		{"jobs", "isolated", "start", gpuID, "--max-micros", "500000", "--json"},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"isolation_unavailable"}`)
		}, args...)
		if out != "" || err == nil || gpuFailure(err).Code != "isolation_unavailable" ||
			!strings.Contains(gpuFailure(err).Message, "check nan gpu jobs capabilities") ||
			strings.Contains(err.Error(), "VM failed validation") {
			t.Fatalf("wrong isolation HTTP error for %v: %q %v (%+v)", args, out, err, gpuFailure(err))
		}
	}
}

func TestGPUIsolatedQuoteExpiredWarning(t *testing.T) {
	dir := t.TempDir()
	bundle := isolatedBundle(t)
	path := filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(bundle)
	base := strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, digest)
	for _, tc := range []struct {
		name, expires string
		expired       bool
	}{
		{"past", "2000-01-01T00:00:00Z", true},
		{"future", "2099-01-01T00:00:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(base, "2026-12-01T10:00:00Z", tc.expires, 1)
			human, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}, "jobs", "isolated", "quote", "--python", path)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.ToLower(human), "expired"); got != tc.expired {
				t.Fatalf("expired warning %t, want %t: %q", got, tc.expired, human)
			}
		})
	}
}

func TestGPUIsolatedList(t *testing.T) {
	job := gpuIsolatedJobJSON
	body := `{"jobs":[` + job + `]}`
	serve := func(w http.ResponseWriter, r *http.Request) {
		requestBody, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/isolated" || len(requestBody) != 0 {
			t.Errorf("unexpected list request %s %s %q", r.Method, r.URL.RequestURI(), requestBody)
		}
		_, _ = io.WriteString(w, `{"extra":"private",`+body[1:])
	}
	human, err := runGPU(t, "session", serve, "jobs", "isolated", "list")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "isolated list", human, gpuID, "queued", "python", "output false")
	if strings.Contains(human, "private") {
		t.Fatalf("human output leaked extra field: %q", human)
	}
	out, err := runGPU(t, "session", serve, "jobs", "isolated", "list", "--json")
	if err != nil || !sameGPUJSON(out, body) || strings.Contains(out, "private") {
		t.Fatalf("list json %q, err %v", out, err)
	}
	empty, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jobs":[]}`)
	}, "jobs", "isolated", "list")
	if err != nil || !strings.Contains(strings.ToLower(empty), "no ") {
		t.Fatalf("empty list %q, err %v", empty, err)
	}
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jobs":null}`)
	}, "jobs", "isolated", "list", "--json")
	if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" {
		t.Fatalf("null jobs accepted: %q %v", out, err)
	}
}

func TestGPUIsolatedJobResponseValidation(t *testing.T) {
	base := gpuIsolatedJobJSON
	for _, tc := range []struct{ name, body string }{
		{"bad id", strings.Replace(base, gpuID, "canary", 1)},
		{"bad quote id", strings.Replace(base, `"quote_id":"`+gpuID+`"`, `"quote_id":"canary"`, 1)},
		{"bad runtime", strings.Replace(base, `"runtime":"python"`, `"runtime":"shell"`, 1)},
		{"bad sha", strings.Replace(base, gpuIsolatedBundleSHA, strings.Repeat("A", 64), 1)},
		{"bad status", strings.Replace(base, `"status":"queued"`, `"status":"running"`, 1)},
		{"bad failure", strings.Replace(base, `"failure_code":""`, `"failure_code":"Bearer private"`, 1)},
		{"negative cost", strings.Replace(base, `"cost_micros":0`, `"cost_micros":-1`, 1)},
		{"zero max", strings.Replace(base, `"max_micros":342000`, `"max_micros":0`, 1)},
		{"malformed", `{"id":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}, "jobs", "isolated", "get", gpuID, "--json")
			if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" || strings.Contains(out+err.Error(), "private") {
				t.Fatalf("accepted bad job response: %q %v", out, err)
			}
		})
	}
}

func TestGPUIsolatedOutput(t *testing.T) {
	result := []byte("PRIVATE_OUTPUT_MARKER\x00\x01\xff")
	sum := sha256.Sum256(result)
	response := fmt.Sprintf(`{"output_b64":%q,"sha256":%q,"extra":"private-secret"}`, base64.StdEncoding.EncodeToString(result), hex.EncodeToString(sum[:]))
	serve := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/isolated/"+gpuID+"/output" || len(body) != 0 {
			t.Errorf("unexpected output request %s %s %q", r.Method, r.URL.RequestURI(), body)
		}
		if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("wrong GPU credentials")
		}
		_, _ = io.WriteString(w, response)
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "private-output.bin")
	out, err := runGPU(t, "session", serve, "jobs", "isolated", "output", gpuID, "--out", dest, "--json")
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := os.ReadFile(dest)
	if readErr != nil || !bytes.Equal(got, result) {
		t.Fatalf("saved output %q, err %v", got, readErr)
	}
	if strings.Contains(out, "PRIVATE_OUTPUT_MARKER") || strings.Contains(out, base64.StdEncoding.EncodeToString(result)) || strings.Contains(out, "private-secret") || strings.Contains(out, dest) {
		t.Fatalf("json output leaked untrusted data: %q", out)
	}
	var saved struct {
		ID          string `json:"id"`
		OutputBytes int    `json:"output_bytes"`
		SHA256      string `json:"sha256"`
	}
	if json.Unmarshal([]byte(out), &saved) != nil || saved.ID != gpuID || saved.OutputBytes != len(result) || saved.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected saved metadata: %q", out)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(dest)
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("output mode %v, err %v", info, statErr)
		}
	}

	// Human output never renders the result.
	humanDest := filepath.Join(dir, "human.bin")
	human, err := runGPU(t, "session", serve, "jobs", "isolated", "output", gpuID, "--out", humanDest)
	if err != nil || strings.Contains(human, "PRIVATE_OUTPUT_MARKER") || strings.Contains(human, base64.StdEncoding.EncodeToString(result)) || strings.Contains(human, humanDest) {
		t.Fatalf("human output %q, err %v", human, err)
	}

	// Existing destination is untouched and no request is sent.
	var calls atomic.Int32
	existing := filepath.Join(dir, "existing.bin")
	if err := os.WriteFile(existing, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runGPU(t, "session", func(http.ResponseWriter, *http.Request) { calls.Add(1) }, "jobs", "isolated", "output", gpuID, "--out", existing, "--json")
	if out != "" || err == nil || calls.Load() != 0 {
		t.Fatalf("existing destination accepted: %q %v calls %d", out, err, calls.Load())
	}
	if b, _ := os.ReadFile(existing); string(b) != "original" {
		t.Fatal("existing output overwritten")
	}
	for _, args := range [][]string{
		{"jobs", "isolated", "output", gpuID},
		{"jobs", "isolated", "output", gpuID, "--out", ""},
		{"jobs", "isolated", "output", gpuID, "--out", "-"},
		{"jobs", "isolated", "output", "canary", "--out", filepath.Join(dir, "x")},
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, args...)
		if out != "" || err == nil {
			t.Fatalf("%v accepted: %q %v", args, out, err)
		}
	}
}

func TestGPUIsolatedOutputRejectsInvalidResponses(t *testing.T) {
	result := []byte("output")
	sum := sha256.Sum256(result)
	valid := fmt.Sprintf(`{"output_b64":%q,"sha256":%q}`, base64.StdEncoding.EncodeToString(result), hex.EncodeToString(sum[:]))
	large := bytes.Repeat([]byte("a"), 1<<20+1)
	largeSum := sha256.Sum256(large)
	for _, tc := range []struct{ name, body, code string }{
		{"bad base64", `{"output_b64":"***","sha256":"` + hex.EncodeToString(sum[:]) + `"}`, "invalid_response"},
		{"bad sha", strings.Replace(valid, hex.EncodeToString(sum[:]), strings.Repeat("0", 64), 1), "invalid_response"},
		{"upper sha", strings.Replace(valid, hex.EncodeToString(sum[:]), strings.ToUpper(hex.EncodeToString(sum[:])), 1), "invalid_response"},
		{"oversize", fmt.Sprintf(`{"output_b64":%q,"sha256":%q}`, base64.StdEncoding.EncodeToString(large), hex.EncodeToString(largeSum[:])), "invalid_response"},
		{"not canonical", strings.Replace(valid, base64.StdEncoding.EncodeToString(result), base64.StdEncoding.EncodeToString(result)+"\n", 1), "invalid_response"},
		{"not ready", `{"error":"output_not_ready"}`, "output_not_ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out.bin")
			status := http.StatusOK
			if tc.name == "not ready" {
				status = http.StatusConflict
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, tc.body)
			}, "jobs", "isolated", "output", gpuID, "--out", dest, "--json")
			if out != "" || err == nil || gpuFailure(err).Code != tc.code {
				t.Fatalf("bad output accepted: %q %v (%+v)", out, err, gpuFailure(err))
			}
			if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
				t.Fatal("failed output left a file")
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatalf("failed output left temporary files: %v", entries)
			}
		})
	}
}

func TestGPUIsolatedHelpAndErrors(t *testing.T) {
	cmd := newGPUCmd(func() *app { return nil })
	for _, path := range [][]string{
		{"jobs", "isolated"},
		{"jobs", "isolated", "quote"},
		{"jobs", "isolated", "start"},
		{"jobs", "isolated", "list"},
		{"jobs", "isolated", "get"},
		{"jobs", "isolated", "stop"},
		{"jobs", "isolated", "output"},
	} {
		found, _, err := cmd.Find(path)
		if err != nil || found == nil || found.Name() != path[len(path)-1] {
			t.Fatalf("command %v not registered: %v", path, err)
		}
		text := strings.ToLower(found.Short + "\n" + found.Long)
		if strings.Contains(found.Long, "\u2014") {
			t.Errorf("%v help contains an em-dash", path)
		}
		if found.Name() == "quote" && (!strings.Contains(text, "python") || !strings.Contains(text, "docker") || !strings.Contains(text, "70")) {
			t.Errorf("quote help lacks essentials: %q", text)
		}
		if found.Name() == "isolated" && !strings.Contains(found.Long, wantIsolatedPriceDisclosure) {
			t.Errorf("isolated help lacks price disclosure: %q", found.Long)
		}
		if found.Name() == "quote" && (!strings.Contains(found.Long, "PyTorch") || !strings.Contains(found.Long, "CUDA")) {
			t.Errorf("quote help lacks Python runtime libraries: %q", found.Long)
		}
		if found.Name() == "get" || found.Name() == "stop" {
			wantAll(t, found.Name()+" help", strings.ToLower(found.Long), "stopped", "failed", "release is verified", "billing has ended")
		}
		if found.Name() == "start" && (!strings.Contains(text, "explicit") || !strings.Contains(text, "micros")) {
			t.Errorf("start help lacks essentials: %q", text)
		}
		if found.Name() == "quote" || found.Name() == "start" {
			help := found.Short + "\n" + found.Long + "\n" + found.Example
			wantAll(t, strings.Join(path, " "), help,
				"non-sensitive", "inferred", "cleanup", "sanitization", "erasure",
				"disposable VM", "no network or SSH", "45 min", "5 min", "120 s", "70",
				wantIsolatedPriceDisclosure, "Billing is metered until release is confirmed")
			if strings.Contains(strings.ToLower(help), "five minute") || strings.Contains(help, "separate from") || !strings.Contains(help, "APPROVED_MICROS") {
				t.Errorf("help lacks terms or placeholder: %q", help)
			}
			if strings.Contains(help, "342000") {
				t.Errorf("help contains a literal approved cap: %q", help)
			}
		}
		if found.Name() == "output" {
			wantAll(t, "output help", found.Long, "output_ready:true", "stdout", "trailing newline")
			if !strings.Contains(found.Example, "result.untrusted") {
				t.Errorf("output help does not advertise an untrusted name: %q", found.Example)
			}
		}
	}
	// Capabilities accepts an enabled runtime and keeps legacy disabled reasons.
	const enabled = `{"version":1,"managed":{"available":true,"kinds":["train"],"spot":true,"on_demand":true},"python":{"available":true,"reason":""},"docker":{"available":false,"reason":"isolation_unavailable"}}`
	out, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, enabled)
	}, "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, enabled) {
		t.Fatalf("enabled capabilities rejected: %q %v", out, err)
	}
	human, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, enabled)
	}, "capabilities")
	if err != nil || !strings.Contains(human, "available") || !strings.Contains(human, "isolation_unavailable") {
		t.Fatalf("enabled capabilities human output %q, err %v", human, err)
	}
	for _, bad := range []string{
		strings.Replace(enabled, `"python":{"available":true,"reason":""}`, `"python":{"available":true,"reason":"isolation_unavailable"}`, 1),
		strings.Replace(enabled, `"docker":{"available":false,"reason":"isolation_unavailable"}`, `"docker":{"available":false,"reason":""}`, 1),
		strings.Replace(enabled, `"python":{"available":true,"reason":""}`, `"python":{"available":true}`, 1),
	} {
		out, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, bad)
		}, "capabilities", "--json")
		if out != "" || err == nil || gpuFailure(err).Code != "invalid_response" {
			t.Fatalf("invalid capabilities accepted: %q %v", out, err)
		}
	}
}

func TestGPUIsolatedDockerPacketLimit(t *testing.T) {
	const framing = len(gpuIsolatedPacketMagic) + sha256.Size + 2 + 2 + 4 + len("app/job")
	for _, size := range []int{8 << 20, 8<<20 + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			key, dir := testImage(t, fmt.Sprintf("payload_size=%d", size-framing))
			serve := func(w http.ResponseWriter, r *http.Request) {
				if size > 8<<20 {
					t.Error("oversized packet transmitted")
					return
				}
				var quote gpuIsolatedQuoteRequest
				if r.ContentLength <= 10<<20 || r.ContentLength >= 11<<20 || json.NewDecoder(r.Body).Decode(&quote) != nil {
					t.Error("unexpected request size or encoding")
					return
				}
				raw, err := base64.StdEncoding.DecodeString(quote.BundleB64)
				if err != nil || len(raw) != size || quote.Runtime != "docker" || quote.SHA256 != isolatedBundleDigest(raw) {
					t.Error("corrupt packet")
					return
				}
				_, _ = io.WriteString(w, strings.ReplaceAll(strings.ReplaceAll(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, quote.SHA256), "python", "docker"))
			}
			_, err := runGPU(t, "session", serve, "jobs", "isolated", "quote", "--image", dir, "--digest", key, "--json")
			if size == 8<<20 && err != nil || size > 8<<20 && (err == nil || !strings.Contains(err.Error(), "8 MiB")) {
				t.Fatalf("invalid Docker limit: %v", err)
			}
		})
	}
}
