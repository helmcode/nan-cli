package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGPUPrefixCaching(t *testing.T) {
	for _, enabled := range []string{"true", "false"} {
		engine := `{"enable_prefix_caching":` + enabled + `,"max_model_len":4096,"max_num_seqs":8}`
		offer := `{"currency":"eur","quotes":[{"model":"test/model","inference_engine":"vllm","id":"` + gpuID + `","max_cost_micros":1,"engine_config":` + engine + `}]}`
		args := "quote test/model --minutes 5 --enable-prefix-caching=" + enabled + " --context-length 4096 --max-sequences 8"
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if !sameGPUJSON(string(b), `{"model":"test/model","minutes":5,"currency":"eur","billing_mode":"allocation","engine_config":`+engine+`}`) {
				t.Errorf("wrong request %s", b)
			}
			_, _ = io.WriteString(w, offer)
		}, strings.Fields(args+" --json")...)
		if err != nil || !sameGPUJSON(out, offer) {
			t.Fatalf("unexpected offer %s %v", out, err)
		}
		for _, invalid := range []string{strings.Replace(offer, engine, "{}", 1), strings.Replace(offer, enabled, fmt.Sprint(enabled == "false"), 1), strings.Replace(offer, "vllm", "transformers", 1)} {
			_, diag := gpuRefusal(t, args, 200, invalid)
			wantAll(t, "mismatch", diag, "engine_mismatch")
		}
	}
}

func TestGPUQuantizeJobLoRA(t *testing.T) {
	const job = `{"kind":"quantize","lora_job":"` + gpuID + `","quantization":"gguf-q4_k_m"}`
	const input = `"model":"test/model","job":` + job
	const meta = `"restricted":true,"revision":"` + pairBaseRevision + `","lora":{"model":"_nan--jobs/` + gpuID + `","revision":"` + pairAdapterRevision + `"},`
	const check = `{"eligible":true,"min_vram_gb":24,"requires_dataset":false,` + meta + input + `}`
	const offer = `{"currency":"eur","quotes":[{"id":"` + gpuID + `","max_cost_micros":1,"restricted":true,"revision":"` + pairBaseRevision + `","lora":{"model":"_nan--jobs/` + gpuID + `","revision":"` + pairAdapterRevision + `"},` + input + `}]}`
	for _, tc := range []struct{ command, request, reply string }{
		{"check", "{" + input + "}", check},
		{"quote", "{" + input + `,"minutes":5,"billing_mode":"allocation","currency":"eur"}`, offer},
	} {
		args := "jobs " + tc.command + " quantize test/model --quantization gguf-q4_k_m --lora-job " + strings.ToUpper(gpuID)
		if tc.command == "quote" {
			args += " --minutes 5"
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if !sameGPUJSON(string(b), tc.request) {
				t.Errorf("unexpected request %s", b)
			}
			_, _ = io.WriteString(w, tc.reply)
		}, strings.Fields(args+" --json")...)
		if err != nil || !sameGPUJSON(out, tc.reply) {
			t.Fatalf("unexpected output %s %v", out, err)
		}
		for _, invalid := range []string{strings.Replace(tc.reply, `"restricted":true`, `"restricted":false`, 1), strings.Replace(tc.reply, `"lora_job":"`+gpuID+`",`, "", 1), strings.Replace(tc.reply, "gguf-q4_k_m", "int8", 1), strings.Replace(tc.reply, pairAdapterRevision, "bad", 1), strings.Replace(tc.reply, "_nan--jobs/"+gpuID, "_nan--jobs/"+cmpVariant, 1)} {
			if invalid == tc.reply {
				continue
			}
			gpuRefusal(t, args, 200, invalid)
		}
	}
}

func TestGPUCommunityRejectsBeforeNetwork(t *testing.T) {
	for _, args := range []string{
		"quote test/model --minutes 5 --engine transformers --enable-prefix-caching",
		"quote test/model:Q4_K_M --minutes 5 --enable-prefix-caching",
		"jobs quote quantize test/model --lora-job " + gpuID + " --minutes 5",
		"jobs quote quantize test/model --quantization gguf-q4_k_m --lora-job bad --minutes 5",
		"jobs check quantize test/model --lora-job " + gpuID + " --quantization int8",
		"jobs check finetune test/model --lora-job " + gpuID,
		"jobs check quantize test/model --lora-job 00000000-0000-0000-0000-000000000000 --quantization gguf-q4_k_m",
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected request") }, strings.Fields(args)...)
		if err == nil || out != "" {
			t.Errorf("should reject %q", args)
		}
	}
}

func TestGPUManagedJobConsent(t *testing.T) {
	for _, cmd := range []string{diagnosticLaunch, "launch " + gpuID + " --max-eur 1"} {
		human, diag := gpuRefusal(t, cmd, 409, `{"error":"lora_job_consent_required","message":"private-model"}`)
		wantAll(t, "consent", human, "NaN", "--accept-restricted")
		wantAll(t, "diagnosis", diag, "lora_job_consent_required", "NaN", "--accept-restricted")
		if strings.Contains(diag+human, "private-model") {
			t.Fatal("unreviewed details")
		}
	}
}

func TestGPUFailureMessage(t *testing.T) {
	for _, tc := range []struct{ failure, reason, hint string }{
		{"baseline_truncated", "", "input"}, {"price_changed", "capacity_unavailable", "capacity"},
	} {
		body := fmt.Sprintf(`{"job":{"id":"%s","job":{"kind":"abliterate"},"job_state":"failed","failure":"%s","failure_reason":"%s","failure_message":"sensitive"}}`, gpuID, tc.failure, tc.reason)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "jobs", "show", gpuID, "--json")
		var reply struct{ Job map[string]any }
		if err != nil || json.Unmarshal([]byte(out), &reply) != nil || strings.Contains(out, "sensitive") || strings.Contains(out, "Increase --sequence-length") {
			t.Fatalf("unexpected advice %s %v", out, err)
		}
		msg, _ := reply.Job["failure_message"].(string)
		if !strings.Contains(msg, tc.hint) || reply.Job["failure"] != tc.failure {
			t.Errorf("wrong hint %s", out)
		}
	}
}

func TestGPUEvaluationBudget(t *testing.T) {
	for _, tc := range []struct{ command, reply string }{
		{"jobs check abliterate test/model --adapter", `{"eligible":true,"model":"test/model","min_vram_gb":24,"requires_dataset":true,"restricted":false,"job":{"kind":"abliterate","adapter":true,"evaluation_max_tokens":256}}`},
		{"jobs quote abliterate test/model --data-id " + gpuID + " --minutes 5", `{"currency":"eur","quotes":[{"id":"` + gpuID + `","max_cost_micros":1,"job":{"kind":"abliterate","evaluation_max_tokens":96}}]}`},
		{diagnosticShow, `{"job":{"id":"` + gpuID + `","job":{"kind":"abliterate","evaluation_max_tokens":96}}}`},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.command+" --json")...)
		if err != nil || !sameGPUJSON(out, tc.reply) {
			t.Errorf("missing evaluation budget %v %s", err, out)
		}
	}
}

func TestGPUEvaluationMode(t *testing.T) {
	const check = `{"eligible":true,"model":"test/model","min_vram_gb":24,"requires_dataset":true,"restricted":false,"job":%s}`
	const quote = `{"currency":"eur","quotes":[{"id":"` + gpuID + `","max_cost_micros":1,"job":%s}]}`
	for _, cmd := range []struct{ name, args, reply string }{
		{"check", "jobs check abliterate test/model", check},
		{"quote", "jobs quote abliterate test/model --data-id " + gpuID + " --minutes 5", quote},
	} {
		for _, mode := range []struct{ name, flag, adapter, other, wrongLimit string }{
			{"adapter", " --adapter", `,"adapter":true`, "", "96"},
			{"full", "", "", `,"adapter":true`, "256"},
		} {
			args := cmd.args + mode.flag + " --json"
			spec := `{"kind":"abliterate"` + mode.adapter
			name := cmd.name + "/" + mode.name
			t.Run(name+"/legacy", func(t *testing.T) {
				reply := fmt.Sprintf(cmd.reply, spec+"}")
				out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, reply)
				}, strings.Fields(args)...)
				if err != nil || !sameGPUJSON(out, reply) {
					t.Fatalf("unexpected legacy response %s %v", out, err)
				}
			})
			for reason, job := range map[string]string{
				"switched":    `{"kind":"abliterate"` + mode.other + "}",
				"wrong-limit": spec + `,"evaluation_max_tokens":` + mode.wrongLimit + "}",
				"zero":        spec + `,"evaluation_max_tokens":0}`,
				"null":        spec + `,"evaluation_max_tokens":null}`,
				"missing-job": "null",
			} {
				t.Run(name+"/"+reason, func(t *testing.T) {
					gpuRefusal(t, args, 200, fmt.Sprintf(cmd.reply, job))
				})
			}
		}
	}
}
