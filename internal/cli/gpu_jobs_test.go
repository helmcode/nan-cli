package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGPUJobQuote(t *testing.T) {
	for _, tc := range []struct{ name, args, model, job string }{
		{"simulation", "simulation --diffusion 0.000001 --seed 0 --steps 10", "", `{"kind":"simulation","diffusion":1e-6,"seed":0,"steps":10}`},
		{"quantize", "quantize test/model", `"model":"test/model",`, `{"kind":"quantize"}`},
		{"int8", "quantize test/model --quantization INT8", `"model":"test/model",`, `{"kind":"quantize","quantization":"int8"}`},
		{"nvfp4", "quantize test/model --quantization NVFP4", `"model":"test/model",`, `{"kind":"quantize","quantization":"nvfp4"}`},
		{"gguf-q4_k_m", "quantize test/model --quantization GGUF-Q4_K_M", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q4_k_m"}`},
		{"gguf-q5_k_m", "quantize test/model --quantization GGUF-Q5_K_M", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q5_k_m"}`},
		{"gguf-q6_k", "quantize test/model --quantization GGUF-Q6_K", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q6_k"}`},
		{"gguf-q8_0", "quantize test/model --quantization GGUF-Q8_0", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q8_0"}`},
		{"gguf-q4_0", "quantize test/model --quantization GGUF-Q4_0", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q4_0"}`},
		{"gguf-q5_0", "quantize test/model --quantization GGUF-Q5_0", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q5_0"}`},
		{"gguf-q3_k_m", "quantize test/model --quantization GGUF-Q3_K_M", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q3_k_m"}`},
		{"gguf-q2_k", "quantize test/model --quantization GGUF-Q2_K", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q2_k"}`},
		{"gguf-q4_k_s", "quantize test/model --quantization GGUF-Q4_K_S", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q4_k_s"}`},
		{"gguf-q5_k_s", "quantize test/model --quantization GGUF-Q5_K_S", `"model":"test/model",`, `{"kind":"quantize","quantization":"gguf-q5_k_s"}`},
		{"paired adapter", "abliterate test/model --adapter --data-id " + gpuID, `"model":"test/model",`, `{"kind":"abliterate","adapter":true,"data_id":"` + gpuID + `"}`},
		{"QLoRA", "finetune test/model --base-precision nf4 --data-id " + gpuID, `"model":"test/model",`, `{"kind":"finetune","base_precision":"nf4","data_id":"` + gpuID + `"}`},
		{"fp8", "quantize test/model --quantization fp8", `"model":"test/model",`, `{"kind":"quantize","quantization":"fp8"}`},
		{"awq", "quantize test/model --quantization AWQ --data-id " + gpuID, `"model":"test/model",`, `{"kind":"quantize","quantization":"awq","data_id":"` + gpuID + `"}`},
		{"gptq", "quantize test/model --quantization GPTQ --data-id " + gpuID, `"model":"test/model",`, `{"kind":"quantize","quantization":"gptq","data_id":"` + gpuID + `"}`},
		{"training", "train test/model --steps 10 --sequence-length 512 --learning-rate 0.001 --data-id " + gpuID, `"model":"test/model",`, `{"kind":"train","steps":10,"sequence_length":512,"learning_rate":0.001,"data_id":"` + gpuID + `"}`},
		{"fine tuning", "finetune test/model --rank 8 --data-id " + gpuID, `"model":"test/model",`, `{"kind":"finetune","rank":8,"data_id":"` + gpuID + `"}`},
		{"pairs", "abliterate test/model --sequence-length 768 --data-id " + gpuID, `"model":"test/model",`, `{"kind":"abliterate","sequence_length":768,"data_id":"` + gpuID + `"}`},
		{"resume", "train --resume-from " + gpuID, "", `{"kind":"train","resume_from":"` + gpuID + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := `{` + tc.model + `"currency":"eur","billing_mode":"allocation","minutes":5,"spot":true,"job":` + tc.job + `}`
			args := append([]string{"jobs", "quote", "--minutes", "5", "--spot"}, strings.Fields(tc.args)...)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/jobs/quotes?regions=2" || !sameGPUJSON(string(body), want) {
					t.Errorf("job quote %s, want %s", body, want)
				}
				reply := tc.job
				if tc.name == "resume" {
					reply = reply[:len(reply)-1] + `,"resume_file":"` + checkpointFile + `","resume_step":27,"resume_fingerprint":"` + checkpointHash + `"}`
				}
				_, _ = io.WriteString(w, `{"currency":"eur","quotes":[{"id":"`+gpuID+`","max_cost_micros":342000,"job":`+reply+`}]}`)
			}, args...)
			if err != nil || !strings.Contains(out, "0,342 €") {
				t.Errorf("quote %q, err %v", out, err)
			}
		})
	}
}

func TestGPUUpload(t *testing.T) {
	var pairs strings.Builder
	for i := range 128 {
		_, _ = fmt.Fprintf(&pairs, `{"positive":"a%d","negative":"b%d"}`+"\n", i, i)
	}
	for _, tc := range []struct {
		name, data string
		ok         bool
	}{
		{"training", `{"text":"private"}` + "\n", true},
		{"pairs", pairs.String(), true},
		{"empty", "", false},
		{"oversize", strings.Repeat("x", 8<<20+1), false},
		{"wrong schema", `{"secret":"private"}`, false},
		{"missing pair", `{"positive":"aa","negative":"bb"}`, false},
		{"duplicate pairs", pairs.String() + pairs.String(), false},
		{"blank line", `{"text":"private"}` + "\n\n", false},
		{"overlong line", `{"text":"` + strings.Repeat("a", 65536) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "private.jsonl")
			if err := os.WriteFile(file, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if !tc.ok || r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/data" || r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("Authorization") != "Bearer session" || string(body) != tc.data {
					t.Error("wrong upload")
				}
				w.WriteHeader(201)
				_, _ = io.WriteString(w, `{"id":"`+gpuID+`"}`)
			}, "jobs", "upload", file, "--json")
			if (err == nil) != tc.ok || tc.ok && !strings.Contains(out, gpuID) || strings.Contains(out+fmt.Sprint(err), "private") {
				t.Errorf("upload %q, err %v", out, err)
			}
		})
	}
}

func TestGPUArtifact(t *testing.T) {
	const part = 8 << 20
	block := bytes.Repeat([]byte{1}, part)
	for _, mode := range []string{"ok", "short", "oversize", "unavailable", "wrong type", "redirect", "existing", "running"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "archive.tar")
			if mode == "existing" {
				if err := os.WriteFile(dest, []byte("original"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			serve := func(w http.ResponseWriter, r *http.Request) {
				if mode == "existing" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer session" {
					t.Error("unexpected request")
				}
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID:
					size := part + 3
					if mode == "unavailable" {
						size = 0
					}
					state := "done"
					if mode == "running" {
						state = "running"
					}
					_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job_state":"%s","artifact_bytes":%d}}`, gpuID, state, size)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
					if mode == "redirect" {
						http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
						return
					}
					if mode == "wrong type" {
						w.Header().Set("Content-Type", "text/html")
					} else {
						w.Header().Set("Content-Type", "application/octet-stream")
					}
					_, _ = w.Write(block)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=1":
					w.Header().Set("Content-Type", "application/octet-stream")
					switch mode {
					case "short":
						_, _ = io.WriteString(w, "ab")
					case "oversize":
						_, _ = io.WriteString(w, "abcd")
					default:
						_, _ = io.WriteString(w, "abc")
					}
				default:
					t.Errorf("unexpected artifact route %s", r.URL.RequestURI())
				}
			}
			out, err := runGPU(t, "session", serve, "jobs", "download", gpuID, "--out", dest, "--json")
			b, readErr := os.ReadFile(dest)
			switch mode {
			case "ok":
				if err != nil || readErr != nil || len(b) != part+3 || !bytes.Equal(b[:part], block) || string(b[part:]) != "abc" || !strings.Contains(out, "8388611") {
					t.Errorf("invalid artifact %q, error %v", out, err)
				}
			case "existing":
				if err == nil || string(b) != "original" {
					t.Error("overwrote the destination")
				}
			default:
				files, _ := os.ReadDir(dir)
				if err == nil || out != "" || !os.IsNotExist(readErr) || len(files) != 0 {
					t.Errorf("download left partial file or reported success: %v, %v", files, err)
				}
			}
		})
	}
}

func TestGPUJobFailureCode(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job":{"kind":"train"},"job_state":"failed","failure_code":"invalid_dataset"}}`, gpuID)
	}, "jobs", "show", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "failed job", out, "failed", "invalid_dataset", "at least two tokens")
}

func TestGPUJobObservations(t *testing.T) {
	for _, tc := range []struct{ state, want string }{
		{"loading", "Preparing runtime files"},
		{"running", "2/10"},
		{"failed", "Last startup activity"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			handler := func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job":{"kind":"train"},"job_state":"%s","step":2,"total":10,"artifact_parts":0,"startup_events":[{"at":"2026-12-01T10:00:00Z","code":"image_download"},{"at":"2026-12-01T10:00:02Z","code":"image_extract"},{"at":"2026-12-01T10:00:03Z","code":"internal_host_999","log":"private text"}]}}`, gpuID, tc.state)
			}
			out, err := runGPU(t, "session", handler, "jobs", "show", gpuID)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal_host") || strings.Contains(out, "private text") || (tc.state == "running" && strings.Contains(out, "Last startup activity")) {
				t.Errorf("%q %v", out, err)
			}
			out, err = runGPU(t, "session", handler, "jobs", "show", gpuID, "--json")
			if err != nil || !strings.Contains(out, "image_extract") || !strings.Contains(out, "artifact_parts") || strings.Contains(out, "internal_host") || strings.Contains(out, "private text") {
				t.Errorf("%q %v", out, err)
			}
		})
	}
}

func TestGPUJobStartupNoInventedProgress(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job":{"kind":"train"},"job_state":"loading","startup_events":[{"code":"runtime_started","at":"not a timestamp"}]}}`, gpuID)
	}, "jobs", "show", gpuID)
	if err != nil || strings.Contains(out, "0/0") || strings.Contains(out, "Last startup activity") || strings.Contains(out, "timestamp") {
		t.Errorf("%q %v", out, err)
	}
}

func TestGPUJobObservationTime(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job":{"kind":"train"},"job_state":"loading","startup_events":[{"code":"runtime_started","at":"2026-12-01T10:00:02+01:00"},{"code":"loading","at":"2026-12-01T10:00:03+01:00"}]}}`, gpuID)
	}, "jobs", "show", gpuID)
	if err != nil || !strings.Contains(out, "09:00:02 UTC") || !strings.Contains(out, "Runtime started") {
		t.Errorf("%q %v", out, err)
	}
}

func TestGPUJobDataGuidance(t *testing.T) {
	for _, kind := range []string{"train", "finetune", "abliterate"} {
		handler := func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","job":{"kind":"%s"},"job_state":"failed","failure_code":"invalid_dataset"}}`, gpuID, kind)
		}
		out, err := runGPU(t, "session", handler, "jobs", "show", gpuID)
		want := "at least two tokens"
		if kind == "abliterate" {
			want = "--sequence-length. Remove every occurrence of <|"
		}
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%q %v", out, err)
		}
		out, err = runGPU(t, "session", handler, "jobs", "show", gpuID, "--json")
		if err != nil || strings.Contains(out, want) || !strings.Contains(out, "invalid_dataset") {
			t.Errorf("%q %v", out, err)
		}
	}
}

func TestGPUJobQuoteSpecificGuidance(t *testing.T) {
	for _, tc := range []struct{ kind, code, want, avoid string }{
		{"train", "architecture_unsupported", "config.json", "abliteration"},
		{"finetune", "architecture_unsupported", "config.json", "abliteration"},
		{"abliterate", "architecture_unsupported", "untied embeddings", "LoRA"},
		{"finetune", "unsupported_weights", "shard layout", "abliteration"},
	} {
		t.Run(tc.kind+"_"+tc.code, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = fmt.Fprintf(w, `{"error":"%s","message":"canary"}`, tc.code)
			}, "jobs", "quote", tc.kind, "test/model", "--data-id", gpuID, "--minutes", "5")
			if out != "" || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.avoid) || strings.Contains(err.Error(), "canary") {
				t.Fatalf("output %q, err %v", out, err)
			}
		})
	}
}

func TestGPUJobUploadProgress(t *testing.T) {
	const maxUpload = "68719476736"
	for _, tc := range []struct {
		name, status, state, upload, artifact, parts string
		valid                                        bool
	}{
		{"ready", "ready", "running", "123456", "0", "", true},
		{"starting", "starting", "running", "1024", "0", "", true},
		{"max", "ready", "running", maxUpload, "0", "", true},
		{"no artifact field", "ready", "running", "1024", "", "", true},
		{"zero", "ready", "running", "0", "0", "", false},
		{"negative", "ready", "running", "-1", "0", "", false},
		{"oversize", "ready", "running", "68719476737", "0", "", false},
		{"float", "ready", "running", "1.5", "0", "", false},
		{"string", "ready", "running", `"123"`, "0", "", false},
		{"rental running", "running", "running", "1024", "0", "", false},
		{"rental provisioning", "provisioning", "running", "1024", "0", "", false},
		{"rental stopped", "stopped", "running", "1024", "0", "", false},
		{"missing rental", "", "running", "1024", "0", "", false},
		{"loading", "ready", "loading", "1024", "0", "", false},
		{"done", "ready", "done", "1024", "0", "", false},
		{"failed", "ready", "failed", "1024", "0", "", false},
		{"completed artifact", "ready", "running", "1024", "1024", "", false},
		{"completed parts", "ready", "running", "1024", "0", "1", false},
		{"negative artifact", "ready", "running", "1024", "-1", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statusField := ""
			if tc.status != "" {
				statusField = fmt.Sprintf(`"status":%q,`, tc.status)
			}
			artifactField := ""
			if tc.artifact != "" {
				artifactField = fmt.Sprintf(`"artifact_bytes":%s,`, tc.artifact)
			}
			partsField := ""
			if tc.parts != "" {
				partsField = fmt.Sprintf(`"artifact_parts":%s,`, tc.parts)
			}
			body := fmt.Sprintf(`{"job":{"id":"%s","job":{"kind":"quantize"},"job_state":%q,%s"step":1,"total":1,"has_checkpoint":true,%s%s"upload_bytes":%s}}`,
				gpuID, tc.state, statusField, artifactField, partsField, tc.upload)
			handler := func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}
			out, err := runGPU(t, "session", handler, "jobs", "show", gpuID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				wantAll(t, tc.name, out, "uploading "+tc.upload+" bytes", "checkpoint true")
				if strings.Contains(out, "1/1") || strings.Contains(out, "artifact 0 bytes") || strings.Contains(out, "artifact 1024 bytes") {
					t.Errorf("upload output kept obsolete progress %q", out)
				}
			} else if strings.Contains(out, "uploading") {
				t.Errorf("invalid upload progress rendered %q", out)
			}
			out, err = runGPU(t, "session", handler, "jobs", "show", gpuID, "--json")
			if err != nil || !json.Valid([]byte(out)) || !strings.Contains(out, gpuID) {
				t.Fatalf("JSON %q, err %v", out, err)
			}
			if tc.valid != strings.Contains(out, `"upload_bytes": `+tc.upload) {
				t.Errorf("JSON upload visibility %q, valid %t", out, tc.valid)
			}
			if !tc.valid && strings.Contains(out, `"upload_bytes"`) {
				t.Errorf("invalid upload metadata published %q", out)
			}
		})
	}

	validBody := `{"jobs":[{"id":"` + gpuID + `","job":{"kind":"train"},"status":"ready","job_state":"running","step":1,"total":1,"has_checkpoint":true,"artifact_bytes":0,"upload_bytes":4096}]}`
	for _, args := range [][]string{{"jobs", "ls"}, {"jobs", "ls", "--json"}} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, validBody)
		}, args...)
		if err != nil {
			t.Fatal(err)
		}
		if args[len(args)-1] == "--json" {
			if !strings.Contains(out, `"upload_bytes": 4096`) {
				t.Errorf("list JSON lost upload progress %q", out)
			}
		} else if !strings.Contains(out, "uploading 4096 bytes") || strings.Contains(out, "1/1") || strings.Contains(out, "artifact 0 bytes") {
			t.Errorf("list human progress %q", out)
		}
	}

	oldBody := `{"job":` + gpuJob + `}`
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, oldBody)
	}, "jobs", "show", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "3/10") || !strings.Contains(out, "checkpoint true") || !strings.Contains(out, "artifact 0 bytes") || strings.Contains(out, "uploading") {
		t.Errorf("old server human progress changed %q", out)
	}
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, oldBody)
	}, "jobs", "show", gpuID, "--json")
	if err != nil || !sameGPUJSON(out, oldBody) {
		t.Errorf("old server JSON changed %q, err %v", out, err)
	}
}

func TestGPUJobAbliterateBaselineAdvice(t *testing.T) {
	for _, tc := range []struct {
		name, kind, state, body, want, avoid string
	}{
		{"insufficient refusals", "abliterate", "failed", `"failure_code":"baseline_insufficient_refusals"`, "Too few original responses", ""},
		{"truncated", "abliterate", "failed", `"failure_code":"baseline_truncated"`, "generation limit", ""},
		{"failure field", "abliterate", "failed", `"failure":"baseline_insufficient_refusals"`, "refusals", ""},
		{"effective failure code", "abliterate", "failed", `"failure":"baseline_insufficient_refusals","failure_code":"baseline_truncated"`, "generation limit", "Too few original responses"},
		{"train", "train", "failed", `"failure_code":"baseline_insufficient_refusals"`, "", "original responses"},
		{"finetune", "finetune", "failed", `"failure_code":"baseline_truncated"`, "", "generation limit"},
		{"running", "abliterate", "running", `"failure_code":"baseline_insufficient_refusals"`, "", "original responses"},
		{"done", "abliterate", "done", `"failure_code":"baseline_truncated"`, "", "generation limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"job":{"id":"%s","job":{"kind":"%s"},"job_state":"%s",%s}}`, gpuID, tc.kind, tc.state, tc.body)
			handler := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
			out, err := runGPU(t, "session", handler, "jobs", "show", gpuID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				wantAll(t, tc.name, out, tc.want, "No weights were exported")
			}
			if tc.avoid != "" && strings.Contains(out, tc.avoid) {
				t.Errorf("wrong advice %q", out)
			}
			for _, kind := range []string{"train", "finetune"} {
				if tc.kind == kind && (strings.Contains(out, "original responses") || strings.Contains(out, "generation limit") || strings.Contains(out, "No weights were exported")) {
					t.Errorf("abliterate advice leaked to %s %q", kind, out)
				}
			}
			jsonOut, err := runGPU(t, "session", handler, "jobs", "show", gpuID, "--json")
			if err != nil || !sameJobWithAdvice(t, jsonOut, body, "job", tc.want) {
				t.Errorf("JSON changed %q, err %v", jsonOut, err)
			}
		})
	}
}

func TestGPUInsufficientBalanceAdvice(t *testing.T) {
	for _, tc := range []struct{ name, args, body string }{
		{"failed job", "jobs show " + gpuID, fmt.Sprintf(`{"job":{"id":"%s","job":{"kind":"train"},"job_state":"failed","failure_code":"insufficient_balance"}}`, gpuID)},
		{"failed endpoint", "status", fmt.Sprintf(`{"currency":"eur","deployments":[{"id":"%s","status":"failed","failure_code":"insufficient_balance"}]}`, gpuID)},
		{"failure field", "jobs show " + gpuID, fmt.Sprintf(`{"job":{"id":"%s","job":{"kind":"abliterate"},"job_state":"failed","failure":"insufficient_balance"}}`, gpuID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) }
			args := strings.Fields(tc.args)
			out, err := runGPU(t, "session", handler, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, "verified release", "credit", "fresh quote and approval", "No automatic retry")
			jsonOut, err := runGPU(t, "session", handler, append(args, "--json")...)
			if err != nil || !sameGPUJSON(jsonOut, tc.body) {
				t.Errorf("JSON changed %q, err %v", jsonOut, err)
			}
		})
	}
}
