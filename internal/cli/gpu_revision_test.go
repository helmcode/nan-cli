package cli

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const inferenceCommit = "c93e56b88723044caa5fb44d752795e41f7a0cc8"

func TestGPUInferenceRevision(t *testing.T) {
	const model = "Qwen/Qwen4-35B-A3B"
	const selection = `"model":"` + model + `","revision":"` + inferenceCommit + `","inference_engine":"vllm"`
	const info = `{` + selection + `}`
	const offer = `{` + selection + `,"id":"` + gpuID + `","max_cost_micros":123}`
	const status = `{"currency":"eur","deployments":[{` + selection + `,"status":"ready","endpoint_id":"` + gpuID + `"}]}`
	for _, tc := range []struct {
		args, body, reply string
	}{
		{"check " + model + " --engine vllm --revision " + inferenceCommit, info, info},
		{"quote " + model + " --revision " + inferenceCommit + " --engine vllm --context-length 4096 --max-sequences 4 --minutes 30", `{` + selection + `,"minutes":30,"billing_mode":"allocation","currency":"eur","context_length":4096,"max_sequences":4}`, `{"currency":"eur","quotes":[` + offer + `]}`},
		{"check " + model + " --revision " + inferenceCommit + " --lora-job " + gpuID, `{"model":"` + model + `","revision":"` + inferenceCommit + `","lora":"job:` + gpuID + `"}`, `{` + selection + `,"lora":{"model":"_nan--jobs/` + gpuID + `","revision":"` + pairAdapterRevision + `"}}`},
		{"check " + model, `{"model":"` + model + `"}`, info},
		{"status", "", status},
		{"status", "", strings.Replace(status, `"status":`, `"startup_phase":null,"status":`, 1)},
	} {
		t.Run(tc.args, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || (tc.body != "" && !sameGPUJSON(string(body), tc.body)) || (tc.body == "" && len(body) != 0) {
					t.Errorf("wrong request %s: %v", body, err)
				}
				_, _ = io.WriteString(w, tc.reply)
			}
			args := strings.Fields(tc.args)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil || !strings.Contains(out, "revision "+inferenceCommit) {
				t.Fatalf("revision missing in %q: %v", out, err)
			}
			if strings.Contains(tc.args, "--lora-job") && !strings.Contains(out, "LoRA revision "+pairAdapterRevision) {
				t.Fatalf("missing adapter revision: %s", out)
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("JSON %q, err %v", out, err)
			}
		})
	}
}

func TestGPUInferenceRejectsInvalidRevisionLocally(t *testing.T) {
	reject := func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }
	for _, args := range []string{"check owner/model", "quote owner/model --minutes 30"} {
		for _, revision := range []string{"", "main", inferenceCommit[:39], inferenceCommit + "f", strings.ToUpper(inferenceCommit), " " + inferenceCommit, inferenceCommit + "\n", strings.Repeat("x", 40), strings.Repeat("a", 64)} {
			out, err := runGPU(t, "session", reject, append(strings.Fields(args), "--revision="+revision, "--json")...)
			if err == nil || gpuFailure(err).Code != "invalid_arguments" || out != "" {
				t.Errorf("%s accepted bad revision %q: %s %v", args, revision, out, err)
			}
		}
	}
}

func TestGPUInferenceRequiresRevisionConfirmation(t *testing.T) {
	const match = `{"model":"owner/model","inference_engine":"vllm","revision":"` + inferenceCommit + `","id":"` + gpuID + `","max_cost_micros":123}`
	for _, bad := range []string{
		strings.Replace(match, `"revision"`, `"missing"`, 1),
		strings.Replace(match, inferenceCommit, pairAdapterRevision, 1),
		strings.Replace(match, inferenceCommit, strings.ToUpper(inferenceCommit), 1),
		strings.Replace(match, `"`+inferenceCommit+`"`, "null", 1),
		strings.Replace(match, `"inference_engine":"vllm",`, "", 1),
		strings.Replace(match, "owner/model", "owner/other", 1),
		strings.Replace(match, `"revision":"`+inferenceCommit+`"`, `"lora":{"revision":"`+inferenceCommit+`"}`, 1),
	} {
		for _, cmd := range []string{"check owner/model", "quote owner/model --minutes 30"} {
			reply := bad
			if strings.HasPrefix(cmd, "quote") {
				reply = `{"currency":"eur","quotes":[` + match + "," + bad + `]}`
			}
			for _, mode := range []string{"", " --json"} {
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }, strings.Fields(cmd+" --revision "+inferenceCommit+mode)...)
				if err == nil || gpuFailure(err).Code != "revision_mismatch" || out != "" {
					t.Errorf("failed to reject %s for %s: %q, %v", bad, cmd, out, err)
				}
			}
		}
	}
}

func TestGPUInferenceRevisionRefusal(t *testing.T) {
	for _, tc := range []struct {
		cmd, code string
		status    int
	}{
		{"check owner/model", "invalid_revision", 400},
		{"quote owner/model --minutes 30", "revision_mismatch", 422},
	} {
		human, diag := gpuRefusal(t, tc.cmd+" --revision "+inferenceCommit, tc.status, `{"error":"`+tc.code+`","message":"private"}`)
		wantAll(t, "revision error", diag, tc.code)
		wantAll(t, "revision explanation", human, "revision")
	}
}

func TestGPUInferenceStopIfIdle(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, code string
	}{
		{"idle", 200, `{"ok":true}`, ""},
		{"busy", 409, `{"error":"requests_pending","message":"private"}`, "requests_pending"},
		{"old server", 404, `{"error":"not_found"}`, "not_found"},
		{"malformed", 200, `{"ok":false}`, "gpu_request_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/deployments/"+gpuID+"/stop-if-idle" || len(b) != 0 {
					t.Errorf("wrong stop request: %s %s %s", r.Method, r.URL, b)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}, "stop", gpuID, "--if-idle", "--json")
			if calls.Load() != 1 {
				t.Fatalf("calls=%d, err=%v", calls.Load(), err)
			}
			if tc.code == "" {
				if err != nil || !sameGPUJSON(out, tc.body) {
					t.Fatalf("stop %q: %v", out, err)
				}
				return
			}
			if err == nil || out != "" || gpuFailure(err).Code != tc.code || strings.Contains(err.Error(), "private") {
				t.Fatalf("expected %s, got %q: %v", tc.code, out, err)
			}
			if tc.code == "requests_pending" {
				wantAll(t, "busy", gpuFailure(err).Message, "billing", "active")
			}
		})
	}
	if _, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, "jobs", "stop", gpuID, "--if-idle"); err == nil {
		t.Error("batch job accepted --if-idle")
	}
}

func TestGPUInferenceCapabilities(t *testing.T) {
	digest := strings.Repeat("a", 64)
	loaded := strings.Repeat("b", 64)
	const base = `"model":"owner/model","inference_engine":"vllm"`
	profile := `"inference_capabilities":{"engine_version":"0.13.4","tokenizer_revision":"` + inferenceCommit + `","chat_template_sha256":"` + digest + `","loaded_chat_template_sha256":"` + loaded + `","reasoning_default":"high","reasoning_control":"template_verified","json_schema":"supported_unverified","runtime_source":"profile"}`
	for _, tc := range []struct {
		cmd, reply string
	}{
		{"check owner/model", `{` + base + "," + profile + `}`},
		{"quote owner/model --minutes 30", `{"currency":"eur","quotes":[{"id":"` + gpuID + `","max_cost_micros":123,` + base + "," + profile + `}]}`},
		{"status", `{"currency":"eur","deployments":[{"status":"ready",` + base + "," + profile + `}]}`},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			serve := func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, strings.Replace(tc.reply, `"engine_version"`, `"model":"private","api_key":"private","engine_version"`, 1))
			}
			args := strings.Fields(tc.cmd)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("profile %q: %v", out, err)
			}
			wantAll(t, "profile", out, "Inference profile (configured by the API)", "0.13.4", inferenceCommit,
				"Chat template file SHA-256  "+digest, "Loaded template text SHA-256  "+loaded,
				"high", "template_verified", "supported_unverified")
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("bad profile %q: %v", out, err)
			}
		})
	}
	const check = `{"model":"owner/model"`
	const field = `,"inference_capabilities":`
	for _, tc := range []struct{ sent, want string }{
		{`{"chat_template_sha256":"` + digest + `"}`, "same"},
		{`{"chat_template_sha256":"private","loaded_chat_template_sha256":"` + loaded + `","other":"private"}`, `{"loaded_chat_template_sha256":"` + loaded + `"}`},
		{`{"chat_template_sha256":"` + digest + `","loaded_chat_template_sha256":"` + strings.ToUpper(loaded) + `"}`, `{"chat_template_sha256":"` + digest + `"}`},
		{`{"loaded_chat_template_sha256":"` + loaded[:63] + `"}`, ""},
		{`{"loaded_chat_template_sha256":"` + loaded + `0"}`, ""},
		{`{"loaded_chat_template_sha256":"` + loaded[:63] + `g"}`, ""},
		{`{"loaded_chat_template_sha256":["` + loaded + `"]}`, ""},
		{`{"reasoning_control":"supported_unverified"}`, "same"},
		{`{"engine_version":"sha256:` + digest + `","reasoning_default":"unknown","json_schema":"unsupported","reasoning_control":"unsupported"}`, "same"},
		{`{"engine_version":"1.0.private","reasoning_default":"private","tokenizer_revision":"main","chat_template_sha256":"private","json_schema":"private","runtime_source":"private","reasoning_control":{"model":"private"}}`, ""},
		{`{"engine_version":42,"reasoning_default":["private"],"tokenizer_revision":"` + digest + `","runtime_source":"profile"}`, `{"runtime_source":"profile"}`},
		{`"private"`, ""},
		{`null`, ""},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, check+field+tc.sent+`}`) }, "check", "owner/model", "--json")
		want := check
		if tc.want == "same" {
			want += field + tc.sent
		} else if tc.want != "" {
			want += field + tc.want
		}
		if err != nil || !sameGPUJSON(out, want+`}`) {
			t.Fatalf("untrusted profile %q: %v", out, err)
		}
	}
}

func TestGPUInferenceMetadataScope(t *testing.T) {
	const profile = `"inference_capabilities":{"reasoning_default":"high"}`
	for _, tc := range []struct{ args, sent, want string }{
		{"jobs ls", `{"jobs":[{` + profile + "," + gpuJob[1:] + `]}`, `{"jobs":[` + gpuJob + `]}`},
		{"status", `{"currency":"eur","deployments":[{"model":"test/model","revision":"private","lora":{"model":"test/adapter",` + profile + `}}]}`, `{"currency":"eur","deployments":[{"model":"test/model","lora":{"model":"test/adapter"}}]}`},
		{"check test/model", `{"model":"test/model","revision":{"model":"private"}}`, `{"model":"test/model"}`},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.sent) }, strings.Fields(tc.args+" --json")...)
		if err != nil || !sameGPUJSON(out, tc.want) {
			t.Errorf("%s unexpected %q: %v", tc.args, out, err)
		}
	}
}
