package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

const (
	gpuID   = "7c20d5b9-4add-4716-834b-eaab7f39a908"
	gpuView = `{"id":"` + gpuID + `","model":"test/model","status":"ready","endpoint_id":"` + gpuID + `","cost_micros":123456}`
	gpuJob  = `{"id":"` + gpuID + `","job":{"kind":"train"},"job_state":"running","step":3,"total":10,"has_checkpoint":true,"artifact_bytes":0}`
)

func runGPU(t *testing.T, token string, handler http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	a := &app{session: &session.Session{Token: token, APIKey: "other"}, client: api.New(token, api.WithBaseURL(srv.URL)), p: &Printer{out: &out, errOut: &out, width: 100}}
	cmd := newGPUCmd(func() *app { return a })
	cmd.PersistentFlags().BoolVar(&a.p.asJSON, "json", false, "")
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestGPUCommands(t *testing.T) {
	for _, tc := range []struct {
		name, args, request, body, response string
		want                                []string
	}{
		{"account", "status", "GET /api/gpu", "", `{"currency":"eur","active_jobs":2,"balance_micros":3500000,"available_micros":1000000,"deployments":[` + gpuView + `]}`, []string{"2 active jobs", "3,5 €", "1 €", "ready", "dedicated/" + gpuID, "0,123456 €"}},
		{"model", "check https://huggingface.co/test/model --lora test/adapter --text-only", "POST /api/gpu/model-info", `{"model":"test/model","lora":"test/adapter","text_only":true}`, `{"model":"test/model","lora":{"model":"test/adapter"},"supported_context_length":4096,"restricted":true,"requires_consent":true,"compatibility_reasons":["architecture"]}`, []string{"4096", "restricted", "architecture"}},
		{"quote", "quote test/model --minutes 15 --region Europe --spot --context-length 4096 --max-sequences 8", "POST /api/gpu/quotes?regions=2", `{"model":"test/model","minutes":15,"region":"Europe","spot":true,"billing_mode":"allocation","currency":"eur","context_length":4096,"max_sequences":8}`, `{"currency":"eur","quotes":[{"id":"` + gpuID + `","gpu":"A100","gpu_count":1,"spot":true,"minutes":15,"max_cost_micros":567001,"hourly_micros":1000000,"expires_at":"2026-12-01T10:00:00Z","startup_seconds":900,"release_seconds":120,"restricted":true,"requires_consent":true}]}`, []string{gpuID, "A100", "0,567001 €", "900", "120", "2026-12-01T10:00:00Z", "--accept-unverified", "--accept-restricted"}},
		{"launch", "launch " + gpuID + " --max-eur 1.000001 --accept-unverified --accept-restricted", "POST /api/gpu/deployments", `{"quote_id":"` + gpuID + `","billing_mode":"allocation","max_micros":1000001,"accept_unverified":true,"accept_restricted":true}`, `{"deployment":` + gpuView + `}`, []string{"test/model", "ready", gpuID}},
		{"stop", "stop " + gpuID, "POST /api/gpu/deployments/" + gpuID + "/stop", "", `{"ok":true}`, []string{"stop"}},
		{"keys", "keys ls", "GET /api/gpu/keys", "", `{"keys":[{"id":"` + gpuID + `","name":"runner","api_key":"sensitive"}],"legacy_keys":[],"limit":5}`, []string{"runner", gpuID}},
		{"revoke", "keys revoke " + gpuID, "DELETE /api/gpu/keys/" + gpuID, "", `{"ok":true}`, []string{"revoked"}},
		{"legacy", "keys revoke " + gpuID + " --endpoint " + gpuID, "DELETE /api/gpu/deployments/" + gpuID + "/keys/" + gpuID, "", `{"ok":true}`, []string{"revoked"}},
		{"partial jobs", "jobs ls", "GET /api/gpu/jobs", "", `{"unavailable_jobs":2,"jobs":[` + gpuJob + `]}`, []string{"2 jobs unavailable", "billing", gpuID}},
		{"list jobs", "jobs ls", "GET /api/gpu/jobs", "", `{"jobs":[` + gpuJob + `]}`, []string{"running", "3/10", gpuID, "train", "checkpoint"}},
		{"show job", "jobs show " + gpuID, "GET /api/gpu/jobs/" + gpuID, "", `{"job":` + gpuJob + `}`, []string{"running", "3/10", gpuID}},
		{"stop job", "jobs stop " + gpuID, "POST /api/gpu/deployments/" + gpuID + "/stop", "", `{"ok":true}`, []string{"stop", "nan gpu jobs show " + gpuID}},
		{"launch job", "jobs launch " + gpuID + " --max-eur 0.75", "POST /api/gpu/jobs", `{"quote_id":"` + gpuID + `","billing_mode":"allocation","max_micros":750000}`, `{"deployment":` + gpuJob + `}`, []string{"running", gpuID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
					t.Error("wrong GPU credentials")
				}
				if got := r.Method + " " + r.URL.RequestURI(); got != tc.request {
					t.Errorf("request %q, want %q", got, tc.request)
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if tc.body != "" {
					if !sameGPUJSON(string(b), tc.body) || r.Header.Get("Content-Type") != "application/json" {
						t.Errorf("body %s, want %s", b, tc.body)
					}
				} else if len(b) != 0 {
					t.Errorf("unexpected body %s", b)
				}
				_, _ = io.WriteString(w, tc.response)
			}
			args := strings.Fields(tc.args)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, tc.want...)
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			want := strings.ReplaceAll(tc.response, `,"api_key":"sensitive"`, "")
			if err != nil || !sameGPUJSON(out, want) || calls.Load() != 2 {
				t.Errorf("JSON %q, err %v, calls %d", out, err, calls.Load())
			}
		})
	}
}

func sameGPUJSON(a, b string) bool {
	var left, right any
	return json.Unmarshal([]byte(a), &left) == nil && json.Unmarshal([]byte(b), &right) == nil && reflect.DeepEqual(left, right)
}

func TestGPURefusesUnsafeRequestsLocally(t *testing.T) {
	reject := func(w http.ResponseWriter, _ *http.Request) { t.Error("unexpected request"); w.WriteHeader(500) }
	t.Setenv("NAN_TOKEN", "nan_pat_test")
	if _, err := runGPU(t, "", reject, "status"); err == nil || !strings.Contains(err.Error(), "auth login") {
		t.Fatalf("missing session: %v", err)
	}
	for _, args := range []string{
		"keys create demo", "keys create default", "keys revoke " + gpuID + " --endpoint x",
		"quote test/model --minutes 5 --context-length -1", "keys revoke ../x", "stop 00000000-0000-0000-0000-000000000000",
		"check https://example.com/a/b", "check test/model --lora invalid", "quote test/model", "quote test/model --minutes 0", "quote test/model --minutes 121",
		"launch " + gpuID, "launch ../x --max-eur 2", "launch " + gpuID + " --max-eur 0.0000001", "launch " + gpuID + " --max-eur 1e5", "launch " + gpuID + " --max-eur 9223372036854.775808", "launch " + gpuID + " --max-eur -1",
		"jobs launch " + gpuID + " --max-eur 0", "jobs show ..", "jobs download " + gpuID,
		"jobs quote train test/model --minutes 5 --data-id " + gpuID + " --sequence-length 31",
		"jobs quote train test/model --minutes 5 --data-id " + gpuID + " --learning-rate NaN",
		"jobs quote finetune test/model --minutes 5 --data-id " + gpuID + " --rank 17",
		"jobs quote simulation --minutes 5 --data-id " + gpuID,
		"jobs quote simulation --minutes 5 --seed -1",
		"jobs quote quantize test/model --minutes 5 --steps 10",
		"jobs quote quantize invalid --minutes 5",
		"jobs quote quantize test/model --minutes 5 --quantization awq",
		"jobs quote quantize test/model --minutes 5 --quantization gptq",
		"jobs quote quantize test/model --minutes 5 --quantization nvfp4 --data-id " + gpuID,
		"jobs quote train test/model --minutes 5 --base-precision nf4 --data-id " + gpuID,
		"jobs quote finetune test/model --minutes 5 --base-precision int4 --data-id " + gpuID,
		"jobs quote quantize test/model --minutes 5 --quantization unknown",
		"jobs quote quantize test/model --minutes 5 --quantization gguf",
		"jobs quote quantize test/model --minutes 5 --adapter",
		"jobs quote simulation --minutes 5 --quantization int8",
		"jobs quote train --minutes 5 --resume-from " + gpuID + " --quantization nvfp4",
		"jobs quote abliterate --minutes 5 --resume-from " + gpuID + " --adapter",
		"jobs quote train test/model --minutes 5", "jobs quote abliterate test/model --minutes 5", "jobs quote untrusted test/model --minutes 5", "jobs quote simulation test/model --minutes 5",
		"jobs quote train --minutes 5 --resume-from " + gpuID + " --steps 10", "jobs quote quantize test/model --minutes 5 --steps 0", "jobs quote simulation --minutes 5 --diffusion NaN",
	} {
		t.Run(args, func(t *testing.T) {
			if _, err := runGPU(t, "session", reject, strings.Fields(args)...); err == nil {
				t.Fatal("expected validation failure")
			}
		})
	}
}

func TestGPUPrivateKey(t *testing.T) {
	for _, mode := range []string{"text", "json", "refused", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			secret := "ngpu_" + strings.Repeat("a", 64)
			args := []string{"keys", "create", "runner", "--out", path}
			if mode == "json" {
				args = append(args, "--json")
			}
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/api/gpu/keys" || !sameGPUJSON(string(body), `{"name":"runner"}`) {
					t.Error("wrong create request")
				}
				if mode == "refused" {
					w.WriteHeader(400)
					_, _ = fmt.Fprintf(w, `{"error":"%s"}`, secret)
					return
				}
				if mode == "invalid" {
					_, _ = io.WriteString(w, `{"api_key":"invalid"}`)
					return
				}
				w.WriteHeader(201)
				_, _ = fmt.Fprintf(w, `{"id":"%s","api_key":"%s"}`, gpuID, secret)
			}
			out, err := runGPU(t, "session", serve, args...)
			if strings.Contains(out+fmt.Sprint(err), secret) {
				t.Fatal("secret leaked")
			}
			if mode == "refused" || mode == "invalid" {
				if _, statErr := os.Stat(path); err == nil || !os.IsNotExist(statErr) {
					t.Fatal("failed key left a file")
				}
				return
			}
			if err != nil || !strings.Contains(out, gpuID) {
				t.Fatalf("output %q, error %v", out, err)
			}
			if mode == "json" && !json.Valid([]byte(out)) {
				t.Fatal("invalid JSON")
			}
			info, err := os.Stat(path)
			if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Fatal("not a private file")
			}
			_, err = runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("issued a key for occupied path") }, args...)
			b, readErr := os.ReadFile(path)
			if err == nil || readErr != nil || strings.TrimSpace(string(b)) != secret {
				t.Error("key missing or overwritten")
			}
		})
	}
}

func TestGPUHelpUsesLogin(t *testing.T) {
	help := newGPUCmd(nil).Long
	if !strings.Contains(help, "nan auth login") || !strings.Contains(help, "nan gpu status") ||
		strings.Contains(help, "CLI access") || strings.Contains(help, "Approve this session") {
		t.Errorf("unexpected GPU access guidance %q", help)
	}
}

func TestGPUErrorGuidance(t *testing.T) {
	for _, tc := range []struct {
		status     int
		code, hint string
	}{
		{401, "invalid_session", "auth login"},
		{403, "gpu_cli_approval_required", "try again later"},
		{403, "gpu_cli_revoked", "nan auth login to start a new session"},
		{403, "browser_session_required", "auth login"},
		{403, "email_verification_required", "https://cloud.nan.builders/gpu"},
		{409, "quote_expired", "quote"},
		{402, "insufficient_balance", "balance"},
		{307, "", "307"},
		{422, "unknown_private_message", "nan gpu status"},
		{409, "spend_limit_required", "--max-eur"},
		{409, "compatibility_consent_required", "--accept-unverified"},
		{409, "hf_consent_required", "--accept-restricted"},
		{422, "hf_gated", "Hugging Face"},
		{422, "hf_invalid_token", "read access"},
		{422, "hf_access_required", "read access"},
		{503, "hf_unavailable", "try again later"},
		{409, "no_capacity", "region"},
		{404, "not_found", "not found"},
		{400, "invalid_checkpoint", "checkpoint"},
		{409, "quote_type_mismatch", "jobs launch"},
		{400, "invalid_job_inputs", "dataset"},
		{400, "invalid_dataset", "For abliteration only"},
		{422, "architecture_unsupported", "tokenizer"},
		{422, "training_checkpoint_too_large", "finetune"},
		{422, "job_model_too_large", "128 GiB"},
		{503, "job_storage_unavailable", "storage"},
		{409, "job_storage_unavailable", "128 GiB"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/destination")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"error":"%s","message":"sensitive","session_code":"00000012ABCD"}`, tc.code)
			}, "status", "--json")
			if err == nil || out != "" || !strings.Contains(err.Error(), tc.hint) {
				t.Errorf("output %q, error %v", out, err)
				return
			}
			for _, forbidden := range []string{"sensitive", "00000012ABCD", "CLI access", "approve this CLI", "24 hours"} {
				if strings.Contains(err.Error(), forbidden) {
					t.Errorf("unexpected guidance %q in %v", forbidden, err)
				}
			}
		})
	}
}

func TestGPUAtomicFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target")
	err := gpuSave(path, func(f *os.File) error {
		if _, err := f.WriteString("private"); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("existing"), 0o600)
	})
	if b, readErr := os.ReadFile(path); err == nil || readErr != nil || string(b) != "existing" {
		t.Error("clobbered racing file")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 {
		t.Error("temporary file left behind")
	}
}

func TestGPUDeniesUnsafeQuote(t *testing.T) {
	for _, quote := range []string{
		`{"id":"` + gpuID + `","max_cost_micros":1,"unlimited":true}`,
		`{"id":"` + gpuID + `","max_cost_micros":1,"recovery":"spot"}`,
		`{"id":"` + gpuID + `","max_cost_micros":0}`,
		`{"id":"secret","max_cost_micros":1}`,
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"currency":"eur","quotes":[%s]}`, quote)
		}, "quote", "test/model", "--minutes", "15", "--json")
		if out != "" || err == nil {
			t.Errorf("accepted quote %s, error %v", out, err)
		}
	}
}

func TestGPUFiltersUnexpectedCredentials(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"account", `{"currency":"eur","deployments":[],"api_key":"sensitive"}`},
		{"Hugging Face", `{"currency":"eur","deployments":[],"token":"hf_secret"}`},
		{"session", `{"currency":"eur","deployments":[],"session":"nan_pat_sensitive"}`},
		{"nested bearer", `{"currency":"eur","deployments":[{"engine_config":{"password":"sensitive"}}]}`},
		{"injected credential", `{"currency":"eur","deployments":[{"status":"error: Bearer sensitive"}]}`},
		{"injected key", `{"currency":"eur","deployments":[{"failure":"ngpu_sensitive"}]}`},
		{"injected PAT", `{"currency":"eur","deployments":[{"failure":"nan_pat_sensitive"}]}`},
		{"escaped key", `{"currency":"eur","deployments":[{"compatibility_reasons":["sk-\u0073ensitive"]}]}`},
		{"injected cookie", `{"currency":"eur","deployments":[{"failure":"nan_session=sensitive"}]}`},
		{"injected JWT", `{"currency":"eur","deployments":[{"failure":"eyJhbGciOiJIUzI1NiJ9.eyJjbGFpbSI6MX0.sensitive"}]}`},
		{"nested secret", `{"currency":"eur","deployments":[{"api_key":"sensitive"}]}`},
		{"job ticket", `{"currency":"eur","deployments":[{"job_ticket":"sensitive"}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, test.body) }, "status", "--json")
			if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "sensitive") || strings.Contains(out, "hf_secret") {
				t.Fatal("unsafe or unavailable GPU response")
			}
		})
	}
}

func TestGPUAccountFormatting(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"currency":"eur","available_micros":-120,"deployments":[{"status":"starting","model":"test/\u001b[31mmodel","startup_phase":"loading","expires_at":"2026-12-01T10:00:00Z"}]}`)
	}, "status")
	if err != nil || strings.Contains(out, "\x1b") {
		t.Fatalf("status %q err %v", out, err)
	}
	wantAll(t, "status", out, "-0,00012 €", "loading", "2026-12-01T10:00:00Z", "test/model")
}

func TestGPUOversizedArtifact(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/gpu/jobs/"+gpuID {
			t.Error("requested oversized download")
		}
		_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job_state":"done","artifact_bytes":68719476737}}`, gpuID)
	}, "jobs", "download", gpuID, "--out", filepath.Join(t.TempDir(), "file"))
	if out != "" || err == nil {
		t.Error("oversized artifact accepted")
	}
}

func TestGPUNoFalseSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, args, body string
		status           int
	}{
		{"invalid JSON", "status", "response", 200},
		{"missing status", "status", "{}", 200},
		{"wrong currency", "status", `{"currency":"usd","deployments":[]}`, 200},
		{"unconfirmed stop", "stop " + gpuID, `{"ok":false}`, 200},
		{"not owned", "stop " + gpuID, `{"error":"not_found"}`, 404},
		{"unknown key", "keys ls", `{"error":"not_found"}`, 404},
		{"malformed launch", "launch " + gpuID + " --max-eur 1", `{"deployment":{"id":"invalid"}}`, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}, strings.Fields(tc.args)...)
			if out != "" || err == nil {
				t.Errorf("false success %q, err %v", out, err)
			}
		})
	}
}

func TestGPUPublicJSON(t *testing.T) {
	t.Setenv("NAN_TOKEN", "nan_pat_not_the_session")
	for _, tc := range []struct{ name, args, body string }{
		{"engine", "status", `{"currency":"eur","active_jobs":0,"balance_micros":100,"available_micros":90,"deployments":[{"id":"` + gpuID + `","model":"hf_internal/test-tokenizer","failure":"hf_access_lost","engine_config":{"max_num_batched_tokens":8192,"seed":7,"enable_prefix_caching":true,"kv_cache_dtype":"fp8","max_model_len":4096,"gpu_memory_utilization":0.92},"startup_events":[{"at":"2026-12-01T10:00:00Z","code":"weights_loading"}]}]}`},
		{"recipe", "check hf-internal-testing/tiny-random-llama", `{"model":"hf-internal-testing/tiny-random-llama","request_id":"0123","recipe":{"url":"https://recipes.vllm.ai/HuggingFace/model","engine_config":{"max_num_batched_tokens":8192}},"successful_engine_config":{"max_num_seqs":8},"lora":{"model":"owner/secret","revision":"abcdef","rank":8},"supports_images":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer session" {
					t.Error("wrong credential")
				}
				_, _ = io.WriteString(w, tc.body)
			}, append(strings.Fields(tc.args), "--json")...)
			if err != nil || !sameGPUJSON(out, tc.body) {
				t.Errorf("valid metadata lost: %q, err %v", out, err)
			}
		})
	}
}

func TestGPUKeyFormatFailureGuidesRevocation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key")
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		_, _ = fmt.Fprintf(w, `{"id":"%s","api_key":"bad-value"}`, gpuID)
	}, "keys", "create", "runner", "--out", file, "--json")
	if out != "" || err == nil || !strings.Contains(err.Error(), "nan gpu keys revoke "+gpuID) || strings.Contains(err.Error(), "bad-value") {
		t.Fatal("missing recovery guidance or exposed secret")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("invalid key was published")
	}
}

func TestGPUKeysFilterCredentialsInMetadata(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"keys":[{"id":"%s","name":"nan_pat_sensitive"}],"legacy_keys":[],"limit":5}`, gpuID)
	}, "keys", "ls", "--json")
	if err != nil || !strings.Contains(out, gpuID) || strings.Contains(out, "sensitive") {
		t.Fatal("unsafe or unavailable key metadata")
	}
}

func TestGPUUnexpectedLaunchOutcome(t *testing.T) {
	for _, cmd := range []struct{ launch, check string }{
		{"launch", "nan gpu status"},
		{"jobs launch", "nan gpu jobs ls"},
	} {
		for _, tc := range []struct{ name, response string }{
			{"decode", "{"},
			{"shape", `{"deployment":{"id":"wrong"}}`},
			{"network", ""},
		} {
			t.Run(cmd.launch+"/"+tc.name, func(t *testing.T) {
				var calls atomic.Int32
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					if tc.response == "" {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(201)
					_, _ = io.WriteString(w, tc.response)
				}, strings.Fields(cmd.launch+" "+gpuID+" --max-eur 1 --json")...)
				if err == nil || out != "" || calls.Load() != 1 {
					t.Fatalf("unexpected launch outcome %q %v calls %d", out, err, calls.Load())
				}
				wantAll(t, "outcome unknown", err.Error(), "billing may have started", cmd.check, "before retrying", "new quote")
			})
		}
	}
}

func TestGPUAdditionalMetadata(t *testing.T) {
	for _, tc := range []struct{ name, command, body, want string }{
		{"new launch field", "launch " + gpuID + " --max-eur 1", `{"deployment":{"id":"` + gpuID + `","new_field":"private"}}`, gpuID},
		{"new job field", "jobs launch " + gpuID + " --max-eur 1", `{"deployment":{"id":"` + gpuID + `","new_field":"private"}}`, gpuID},
		{"model", "check acme/sk-classifier-v2", `{"model":"acme/sk-classifier-v2","lora":"acme/ngpu_adapter"}`, "acme/sk-classifier-v2"},
		{"legacy key", "keys ls", `{"legacy_keys":[{"id":"` + gpuID + `","name":"runner","model":"acme/ngpu_adapter"}]}`, "acme/ngpu_adapter"},
		{"error message", "status", `{"currency":"eur","deployments":[{"status":"failed","failure":"invalid bearer token private"}]}`, "failed"},
		{"text", "status", `{"currency":"eur","deployments":[{"status":"failed","failure":"private row"}]}`, "failed"},
		{"secret in model", "status", `{"currency":"eur","deployments":[{"status":"failed","model":"acme/ngpu_` + strings.Repeat("a", 64) + `"}]}`, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}, strings.Fields(tc.command+" --json")...)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "private") || strings.Contains(out, strings.Repeat("a", 64)) {
				t.Fatalf("unexpected GPU metadata %q %v", out, err)
			}
		})
	}
}

func TestGPUNoOffers(t *testing.T) {
	for _, cmd := range []string{"quote test/model", "jobs quote simulation"} {
		t.Run(cmd, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"currency":"eur","quotes":[]}`)
			}, strings.Fields(cmd+" --minutes 5 --json")...)
			if out != "" || err == nil || !strings.Contains(err.Error(), "no offers") || !strings.Contains(err.Error(), "region") {
				t.Errorf("missing quote guidance %q %v", out, err)
			}
		})
	}
}

func TestGPURootCommandPrefersSession(t *testing.T) {
	fakeHome(t, `{"token":"root-session"}`)
	t.Setenv("NAN_TOKEN", testPAT)
	t.Setenv("NAN_NO_UPDATE_CHECK", "1")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer root-session" || r.URL.Path != "/api/gpu" {
			t.Error("unexpected authorization or route")
		}
		_, _ = io.WriteString(w, `{"currency":"eur","deployments":[]}`)
	}))
	defer srv.Close()
	t.Setenv("NAN_API_URL", srv.URL)
	resetCommandFlags(rootCmd)
	defer resetCommandFlags(rootCmd)
	rootCmd.SetArgs([]string{"gpu", "status", "--json"})
	if err := rootCmd.Execute(); err != nil || calls.Load() != 1 {
		t.Errorf("wrong session wiring, calls %d err %v", calls.Load(), err)
	}
}

func TestGPUDataGuidance(t *testing.T) {
	for _, tc := range []struct{ name, data, want string }{
		{"BOM", "\xef\xbb\xbf{}", "BOM"},
		{"invalid keys", `{"text":"private","extra":"private"}`, "use text or positive and negative"},
		{"overlong line", strings.Repeat("a", 65536) + "\n", "including the newline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateGPUData([]byte(tc.data))
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") {
				t.Errorf("missing schema guidance %v", err)
			}
		})
	}
}

func TestGPUSpanishAmounts(t *testing.T) {
	for amount, want := range map[int64]string{0: "0 €", 4500000: "4,5 €", 1234560000: "1.234,56 €", -1: "-0,000001 €", -9223372036854775808: "-9.223.372.036.854,775808 €"} {
		if got := gpuEUR(amount); got != want {
			t.Errorf("%d: got %q want %q", amount, got, want)
		}
	}
}

func TestGPUInferenceStartupActivity(t *testing.T) {
	for _, tc := range []struct{ status, code, want string }{
		{"starting", "distributed_init", "Connecting GPU workers"},
		{"failed", "rank_assigned", "GPU worker assigned"},
		{"ready", "rank_assigned", ""},
		{"starting", "unknown_private", ""},
	} {
		t.Run(tc.status+"_"+tc.code, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"currency":"eur","deployments":[{"status":"%s","endpoint_id":"%s","startup_events":[{"at":"2026-12-01T10:00:02+01:00","code":"%s","log":"private text"},{"at":"2026-12-01T10:00:03Z","code":"unknown_private"},{"at":"bad","code":"warmup"}]}]}`, tc.status, gpuID, tc.code)
			}, "status")
			if err != nil || !strings.Contains(out, "dedicated/"+gpuID) || strings.Contains(out, "private") || strings.Contains(out, "Warming up") {
				t.Fatalf("status %q, err %v", out, err)
			}
			if tc.want == "" {
				if strings.Contains(out, "Last startup activity") {
					t.Fatalf("unexpected activity %q", out)
				}
			} else if !strings.Contains(out, "2026-12-01 09:00:02 UTC") || !strings.Contains(out, tc.want) {
				t.Fatalf("missing public activity %q", out)
			}
		})
	}
}

func TestGPUInferenceStartupJSON(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"currency":"eur","deployments":[{"effective_enforce_eager":true,"startup_events":[{"at":"2026-12-01T10:00:00Z","code":"distributed_init","log":"private text"},{"at":"2026-12-01T11:00:02+01:00","code":"rank_assigned"},{"at":"2026-12-01T10:00:05Z","code":"private"}]},{"effective_enforce_eager":false},{"effective_enforce_eager":"private"},{"effective_enforce_eager":{"code":"private"}},{"effective_enforce_eager":0},{"effective_enforce_eager":null}]}`)
	}, "status", "--json")
	want := `{"currency":"eur","deployments":[{"effective_enforce_eager":true,"startup_events":[{"at":"2026-12-01T10:00:00Z","code":"distributed_init"},{"at":"2026-12-01T10:00:02Z","code":"rank_assigned"}]},{"effective_enforce_eager":false},{},{},{},{}]}`
	if err != nil || !sameGPUJSON(out, want) {
		t.Fatalf("unexpected public metadata %q, err %v", out, err)
	}
}

func TestGPUInferenceEagerLabel(t *testing.T) {
	for _, tc := range []struct{ name, args, list, extra, want string }{
		{"enabled", "status", "deployments", `,"effective_enforce_eager":true`, "Eager execution on"},
		{"disabled", "status", "deployments", `,"effective_enforce_eager":false`, "Eager execution off"},
		{"missing", "status", "deployments", `,"engine_config":{"enforce_eager":true}`, ""},
		{"invalid", "status", "deployments", `,"effective_enforce_eager":"private"`, ""},
		{"quote", "quote test/model --minutes 5", "quotes", `,"effective_enforce_eager":false`, "Eager execution off"},
		{"job", "jobs ls", "jobs", `,"job":{"kind":"train"},"effective_enforce_eager":true`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"currency":"eur","%s":[{"id":"%s","max_cost_micros":50000,"model":"test/model","status":"starting"%s}]}`, tc.list, gpuID, tc.extra)
			}, strings.Fields(tc.args)...)
			if err != nil || strings.Contains(out, "private") || !strings.Contains(out, tc.want) || strings.Count(out, "Eager execution") != strings.Count(tc.want, "Eager execution") {
				t.Fatalf("unexpected execution label %q, err %v", out, err)
			}
		})
	}
}
