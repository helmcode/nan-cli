package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGPUEngineSelection(t *testing.T) {
	const info = `{"model":"test/model","inference_engine":"llama_cpp","quantization":"Q4_K_M","quantizations":["Q4_K_M","private","Q4_K_M","F16"],"validation_status":"verified","requires_consent":true,"compatibility_reasons":["gguf_estimate"]}`
	for _, tc := range []struct {
		args, body, reply string
		want              []string
	}{
		{"check https://huggingface.co/test/model:q4_k_m", `{"model":"test/model","quantization":"Q4_K_M"}`, info, []string{"llama_cpp", "Q4_K_M", "F16", "previously generated", "--accept-unverified"}},
		{"check test/model --engine auto --json", `{"model":"test/model"}`, info, []string{`"inference_engine"`, `"quantizations"`, `"validation_status"`, "verified", "F16"}},
		{"check test/model --engine transformers", `{"model":"test/model","inference_engine":"transformers"}`, `{"model":"test/model","inference_engine":"transformers","validation_status":"experimental"}`, []string{"transformers", "experimental"}},
		{"quote test/model --minutes 5 --engine llama_cpp --quantization q4_k_m --context-length 8192", `{"model":"test/model","minutes":5,"currency":"eur","billing_mode":"allocation","inference_engine":"llama_cpp","quantization":"Q4_K_M","context_length":8192}`, `{"currency":"eur","quotes":[{"model":"test/model","id":"` + gpuID + `","max_cost_micros":123123,"inference_engine":"llama_cpp","quantization":"Q4_K_M","requires_consent":true}]}`, []string{"llama_cpp", "Q4_K_M", "--accept-unverified"}},
		{"status", "", `{"currency":"eur","deployments":[{"model":"test/model","id":"` + gpuID + `","inference_engine":"llama_cpp","quantization":"Q4_K_M"}]}`, []string{"llama_cpp", "Q4_K_M"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != tc.body && !sameGPUJSON(string(b), tc.body) {
					t.Errorf("sent %s, expected %s", b, tc.body)
				}
				_, _ = io.WriteString(w, tc.reply)
			}, strings.Fields(tc.args)...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("output %s error %v", out, err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in %s", w, out)
				}
			}
		})
	}
}

func TestGPUEngineRefusals(t *testing.T) {
	for _, args := range []string{"check test/model:", "check test/model:Q4_K_M --quantization Q5_K_M", "check test/model:Q4_K_M --lora test/adapter", "check test/model:Q4_K_M --engine vllm", "check test/model --engine other", "quote test/model --engine transformers --minutes 5 --max-sequences 2", "check test/model --quantization ../private"} {
		_, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
		if err == nil || gpuFailure(err).Code != "invalid_arguments" {
			t.Errorf("expected argument error for %s got %v", args, err)
		}
	}
	for _, code := range []string{"quantization_unavailable", "engine_incompatible", "engine_config_incompatible"} {
		human, d := gpuRefusal(t, "quote test/model --minutes 5", 422, `{"error":"`+code+`","quantizations":["Q4_K_M",42,"Q4_K_M","private","Q8_0"],"message":"private"}`)
		if !strings.Contains(d, code) || !strings.Contains(human, "--") {
			t.Errorf("unexpected %s %s", human, d)
		}
		if code == "quantization_unavailable" && !strings.Contains(d, `"quantizations":["Q4_K_M","Q8_0"]`) {
			t.Errorf("missing options %s", d)
		}
	}
}

func TestGPUEngineMatchesReply(t *testing.T) {
	for _, tc := range []struct {
		args, reply string
		ok          bool
	}{
		{"check test/model:MXFP4", `{"model":"test/model","inference_engine":"llama_cpp","quantization":"MXFP4"}`, true},
		{"check test/model --quantization nvfp4", `{"model":"test/model","inference_engine":"llama_cpp","quantization":"NVFP4"}`, true},
		{"check test/model --engine vllm", `{"model":"test/model","inference_engine":"transformers"}`, false},
		{"check test/model:Q4_K_M", `{"model":"test/model","inference_engine":"llama_cpp","quantization":"Q8_0"}`, false},
		{"quote test/model:Q4_K_M --minutes 5 --json", `{"currency":"eur","quotes":[{"model":"test/model","id":"` + gpuID + `","max_cost_micros":123123,"inference_engine":"vllm"}]}`, false},
		{"quote test/model --engine transformers --minutes 5 --json", `{"currency":"eur","quotes":[{"model":"test/model","id":"` + gpuID + `","max_cost_micros":123123,"inference_engine":"private"}]}`, false},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args)...)
		if (err == nil) != tc.ok || (!tc.ok && out != "") {
			t.Errorf("%s unexpected %s, %v", tc.args, out, err)
		}
	}
}

func TestGPUEngineAdapterHint(t *testing.T) {
	for _, tc := range []struct {
		base, adapter string
		ok            bool
	}{
		{"org/base", "org/adapter", true},
		{"org/adapter", "org/adapter", false},
		{"org/base", "other/adapter", false},
		{"org/../private", "org/adapter", false},
		{"org/hf_012345678901234567890", "org/adapter", false},
	} {
		for _, args := range []string{"check org/adapter", "quote org/adapter --minutes 5"} {
			human, diag := gpuRefusal(t, args, 422, `{"error":"unsupported_weights","model_issue":"adapter_only","suggested_base_model":"`+tc.base+`","suggested_lora":"`+tc.adapter+`"}`)
			if strings.Contains(human, "nan gpu check org/base --lora org/adapter") != tc.ok || strings.Contains(diag, `"suggested_base_model"`) != tc.ok || strings.Contains(diag, `"suggested_lora"`) != tc.ok || strings.Contains(diag, "012345678901234567890") {
				t.Errorf("unexpected hint %s %s", human, diag)
			}
		}
	}
}

func TestGPUEngineReview(t *testing.T) {
	const basic = `"model":"Test/Model","id":"` + gpuID + `","max_cost_micros":123123`
	const llama = `{` + basic + `,"inference_engine":"llama_cpp","engine_config":{"max_model_len":8192,"max_num_seqs":1},"quantization":"UD-Q4_K_M","validation_status":"verified","requires_consent":true,"compatibility_reasons":["gguf_estimate"]}`
	const noAdapter = `{` + basic + `,"inference_engine":"vllm","lora":null}`
	const transformer = `{` + basic + `,"inference_engine":"transformers","context_length":2048}`
	offers := func(items ...string) string { return `{"currency":"eur","quotes":[` + strings.Join(items, ",") + `]}` }
	for _, tc := range []struct {
		args, reply, code string
		want              []string
	}{
		{"check test/model", noAdapter, "", []string{"Test/Model"}},
		{"quote test/model:ud-q4_k_m --minutes 5", offers(llama), "", []string{"UD-Q4_K_M", "8192 tokens", "text only", "one sequence", "still required", "--accept-unverified", "gguf_estimate"}},
		{"quote test/model --minutes 5", offers(transformer), "", []string{"2048 tokens", "text only", "one sequence"}},
		{"quote test/model --minutes 5", offers(llama, transformer), "engine_mismatch", nil},
		{"quote test/model --minutes 5 --json", offers(llama, strings.Replace(llama, "UD-Q4_K_M", "Q8_0", 1)), "engine_mismatch", nil},
		{"check test/model", `{"model":"test/model","inference_engine":"llama_cpp","requires_consent":true,"validation_status":"verified"}`, "", []string{"still required", "Review the compatibility risks", "--accept-unverified"}},
		{"check test/model --json", noAdapter, "", []string{`"lora"`, "null", "vllm"}},
		{"quote test/model --minutes 5", offers(noAdapter), "", []string{"vllm", gpuID}},
		{"check test/model --lora test/adapter", noAdapter, "engine_mismatch", nil},
		{"quote test/model --lora test/adapter --minutes 5", offers(noAdapter), "engine_mismatch", nil},
		{"check test/model --json", `{"model":"test/model","inference_engine":null,"lora":null}`, "unrecognized_engine", nil},
		{"quote test/model --minutes 5 --json", offers(`{` + basic + `,"inference_engine":null,"lora":null}`), "unrecognized_engine", nil},
		{"check test/model --engine auto --json", `{"model":"test/model","inference_engine":"private"}`, "unrecognized_engine", []string{"update"}},
		{"quote test/model --minutes 5", offers(`{` + basic + `,"inference_engine":"private"}`), "unrecognized_engine", []string{"update"}},
		{"check test/model --lora test/adapter", `{"model":"Test/Model","inference_engine":"vllm","lora":{"model":"Test/Adapter"}}`, "", []string{"Test/Model"}},
		{"check test/model --lora test/adapter", `{"model":"test/model","inference_engine":"vllm"}`, "engine_mismatch", nil},
		{"quote test/model --lora test/adapter --minutes 5", offers(`{` + basic + `,"inference_engine":"vllm","lora":{"model":"other/adapter"}}`), "engine_mismatch", nil},
		{"check test/model --lora test/adapter", `{"model":"test/model","inference_engine":"transformers","lora":{"model":"test/adapter"}}`, "engine_mismatch", nil},
		{"check test/model", `{"model":"test/model","inference_engine":"llama_cpp","supports_images":true}`, "engine_mismatch", nil},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args)...)
			if tc.code != "" {
				if err == nil || out != "" || gpuFailure(err).Code != tc.code {
					t.Fatalf("expected %s, got %q and %v", tc.code, out, err)
				}
				out = gpuFailure(err).Message
			} else if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "private") || strings.Contains(out, "Unverified model") {
				t.Errorf("unexpected output %s", out)
			}
			wantAll(t, "engine", out, tc.want...)
		})
	}
}

func TestGPUEngineReviewHints(t *testing.T) {
	human, _ := gpuRefusal(t, "check org/adapter --text-only", 422, `{"error":"unsupported_model","model_issue":"adapter_only","suggested_base_model":"org/base","suggested_lora":"Org/Adapter"}`)
	wantAll(t, "adapter", human, "nan gpu check org/base --lora Org/Adapter --engine vllm --text-only")
	human, _ = gpuRefusal(t, "check org/model", 422, `{"error":"unsupported_weights","model_issue":"gguf_only"}`)
	wantAll(t, "GGUF", human, "--engine auto", "llama_cpp", "--quantization")
	human, diagnostic := gpuRefusal(t, "check org/model", 422, `{"error":"quantization_unavailable","quantizations":[`+strings.Repeat(`"Q4_K_123456789012345678901234567",`, 127)+`"UD-Q8_0"]}`)
	wantAll(t, "formats", diagnostic, "quantization_unavailable", "UD-Q8_0")
	wantAll(t, "formats", human, "UD-Q8_0")
}
