package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/session"
)

const gpuJobCapabilitiesResponse = `{"version":1,"managed":{"available":true,"kinds":["train","finetune","simulation","abliterate","quantize","tensor"],"spot":true,"on_demand":true},"python":{"available":false,"reason":"isolation_unavailable"},"docker":{"available":false,"reason":"isolation_unavailable"}}`

func runGPUJobCapabilities(t *testing.T, token string, handler http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	return runGPU(t, token, handler, append([]string{"jobs"}, args...)...)
}

func TestGPUJobCapabilitiesReportsModesAndOfflineTools(t *testing.T) {
	var calls int
	serve := func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/capabilities" || len(body) != 0 {
			t.Errorf("unexpected request %s %s %q", r.Method, r.URL.RequestURI(), body)
		}
		if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("wrong GPU credentials")
		}
		dirty := strings.Replace(gpuJobCapabilitiesResponse, `"available":true`, `"available":true,"inventory":99,"model_eligible":true,"private":"private-secret"`, 1)
		dirty = strings.Replace(dirty, `"version":1`, `"version":1,"provider":"private-secret"`, 1)
		_, _ = io.WriteString(w, dirty)
	}

	human, err := runGPUJobCapabilities(t, "session", serve, "capabilities")
	if err != nil || strings.Contains(human, "private") {
		t.Fatalf("human output %q, err %v", human, err)
	}
	for _, want := range []string{
		"Managed jobs", "train, finetune, simulation, abliterate, quantize, tensor",
		"spot", "on-demand", "isolation_unavailable", "job isolation is unavailable",
		"check-tensor", "prepare-python", "prepare-hf", "check-image DIRECTORY --digest sha256:HEX",
		"does not guarantee live inventory, budget or model eligibility",
		"nothing was uploaded, reserved or launched",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("human output lacks %q: %q", want, human)
		}
	}

	out, err := runGPUJobCapabilities(t, "session", serve, "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, gpuJobCapabilitiesResponse) || strings.Contains(out, "private") || calls != 2 {
		t.Fatalf("json output %q, err %v, calls %d", out, err, calls)
	}
}

func TestGPUJobCapabilitiesUnavailable(t *testing.T) {
	const want = `{"version":1,"managed":{"available":false,"kinds":[],"spot":false,"on_demand":false},"python":{"available":false,"reason":"isolation_unavailable"},"docker":{"available":false,"reason":"isolation_unavailable"}}`
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/capabilities" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		_, _ = io.WriteString(w, want)
	}

	human, err := runGPUJobCapabilities(t, "session", serve, "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		"Managed jobs", "unavailable", "no managed job modes", "isolation_unavailable",
		"check-tensor", "prepare-python", "prepare-hf", "check-image DIRECTORY --digest sha256:HEX",
	} {
		if !strings.Contains(strings.ToLower(human), strings.ToLower(text)) {
			t.Errorf("human output lacks %q: %q", text, human)
		}
	}
	if strings.Contains(human, "train, finetune") {
		t.Errorf("unavailable modes were presented as available: %q", human)
	}

	out, err := runGPUJobCapabilities(t, "session", serve, "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, want) {
		t.Fatalf("json output %q, err %v", out, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatal(err)
	}
	kinds, ok := decoded["managed"].(map[string]any)["kinds"].([]any)
	if !ok || len(kinds) != 0 || strings.Contains(out, `"kinds": null`) {
		t.Errorf("unavailable kinds must be an empty array: %q", out)
	}
}

func TestGPUJobCapabilitiesRejectsInvalidResponses(t *testing.T) {
	const base = gpuJobCapabilitiesResponse
	for _, tc := range []struct {
		name, response, code string
	}{
		{"wrong version", strings.Replace(base, `"version":1`, `"version":2`, 1), "invalid_response"},
		{"missing version", strings.Replace(base, `"version":1,`, ``, 1), "invalid_response"},
		{"missing managed", `{"version":1,"python":{"available":false,"reason":"isolation_unavailable"},"docker":{"available":false,"reason":"isolation_unavailable"}}`, "invalid_response"},
		{"null kinds", strings.Replace(base, `"kinds":["train","finetune","simulation","abliterate","quantize","tensor"]`, `"kinds":null`, 1), "invalid_response"},
		{"unknown kind", strings.Replace(base, `"train"`, `"private"`, 1), "invalid_response"},
		{"duplicate kind", strings.Replace(base, `"finetune"`, `"train"`, 1), "invalid_response"},
		{"empty kinds while available", strings.Replace(base, `"kinds":["train","finetune","simulation","abliterate","quantize","tensor"]`, `"kinds":[]`, 1), "invalid_response"},
		{"kinds while unavailable", strings.Replace(base, `"available":true,"kinds":["train","finetune","simulation","abliterate","quantize","tensor"]`, `"available":false,"kinds":["train"]`, 1), "invalid_response"},
		{"spot while unavailable", strings.Replace(base, `"available":true,"kinds":["train","finetune","simulation","abliterate","quantize","tensor"],"spot":true`, `"available":false,"kinds":[],"spot":true`, 1), "invalid_response"},
		{"unknown python reason", strings.Replace(base, `"python":{"available":false,"reason":"isolation_unavailable"}`, `"python":{"available":false,"reason":"private_reason"}`, 1), "invalid_response"},
		{"missing docker reason", strings.Replace(base, `"docker":{"available":false,"reason":"isolation_unavailable"}`, `"docker":{"available":false}`, 1), "invalid_response"},
		{"missing python", `{"version":1,"managed":{"available":true,"kinds":["train"],"spot":true,"on_demand":true},"docker":{"available":false,"reason":"isolation_unavailable"}}`, "invalid_response"},
		{"wrong type", strings.Replace(base, `"version":1`, `"version":"1`, 1), ""},
		{"malformed", `{"version":1,"private":"private-secret"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			out, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls++
				_, _ = io.WriteString(w, tc.response)
			}, "capabilities", "--json")
			if err == nil || out != "" || calls != 1 || strings.Contains(strings.ToLower(out+err.Error()), "private") {
				t.Fatalf("output %q, err %v, calls %d", out, err, calls)
			}
			if tc.code != "" && gpuFailure(err).Code != tc.code {
				t.Errorf("error code %q, want %q", gpuFailure(err).Code, tc.code)
			}
		})
	}
}

func TestGPUJobCapabilitiesAuthErrorsAndArguments(t *testing.T) {
	reject := func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }
	out, err := runGPUJobCapabilities(t, "", reject, "capabilities", "--json")
	if !errors.Is(err, session.ErrNotLoggedIn) || out != "" {
		t.Fatalf("missing session: output %q, err %v", out, err)
	}
	for _, args := range [][]string{
		{"capabilities", "extra"},
		{"capabilities", "script.sh"},
		{"capabilities", "--upload", "script.sh"},
	} {
		out, err := runGPUJobCapabilities(t, "session", reject, args...)
		if err == nil || out != "" {
			t.Errorf("%v: output %q, err %v", args, out, err)
		}
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"rate", http.StatusConflict, `{"error":"price_changed"}`, "price_changed"},
		{"isolation", http.StatusConflict, `{"error":"isolation_unavailable"}`, "isolation_unavailable"},
		{"input", http.StatusConflict, `{"error":"job_input_changed"}`, "job_input_changed"},
		{"refused", http.StatusForbidden, `{"error":"browser_session_required","message":"private message"}`, "browser_session_required"},
		{"unknown", http.StatusServiceUnavailable, `{"error":"private_code","message":"private message"}`, "gpu_request_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/gpu/jobs/capabilities" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}, "capabilities", "--json")
			if err == nil || out != "" || strings.Contains(err.Error(), "private") || gpuFailure(err).Code != tc.code {
				t.Fatalf("output %q, err %v", out, err)
			}
		})
	}
}

func TestGPUJobCapabilitiesDoesNotAuthorizeUnknownRuntime(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(gpuJobCapabilitiesResponse, `"available":false,"reason":"isolation_unavailable"`, `"available":true`, 1),
		strings.Replace(gpuJobCapabilitiesResponse, `"spot":true,"on_demand":true`, `"spot":false,"on_demand":false`, 1),
	} {
		out, err := runGPUJobCapabilities(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, bad) }, "capabilities", "--json")
		if err == nil || out != "" {
			t.Fatal("unverified availability")
		}
	}
}
