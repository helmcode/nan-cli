package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGPUJobCheck(t *testing.T) {
	for _, tc := range []struct {
		name, args, request, response, label string
		dataset                              bool
	}{
		{"train", "train test/model --sequence-length 768", `{"kind":"train","sequence_length":768}`, `{"kind":"train","sequence_length":768}`, "train", true},
		{"QLoRA", "finetune test/model --base-precision NF4", `{"kind":"finetune","base_precision":"nf4"}`, `{"kind":"finetune","base_precision":"nf4","sequence_length":512,"steps":100,"learning_rate":0.00005,"rank":8,"seed":0,"diffusion":1}`, "finetune QLoRA (NF4)", true},
		{"paired", "abliterate test/model --adapter", `{"kind":"abliterate","adapter":true}`, `{"kind":"abliterate","adapter":true}`, "abliterate LoRA", true},
		{"default int8", "quantize test/model", `{"kind":"quantize"}`, `{"kind":"quantize","quantization":"int8"}`, "quantize int8", false},
		{"GGUF", "quantize https://huggingface.co/test/model --quantization GGUF-Q4_K_M", `{"kind":"quantize","quantization":"gguf-q4_k_m"}`, `{"kind":"quantize","quantization":"gguf-q4_k_m"}`, "quantize gguf-q4_k_m", false},
		{"calibration", "quantize test/model --quantization AWQ", `{"kind":"quantize","quantization":"awq"}`, `{"kind":"quantize","quantization":"awq"}`, "quantize awq", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			want := fmt.Sprintf(`{"eligible":true,"model":"test/model","job":%s,"min_vram_gb":24,"requires_dataset":%t,"restricted":true}`, tc.response, tc.dataset)
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/jobs/check" || r.Header.Get("Authorization") != "Bearer session" || !sameGPUJSON(string(body), `{"model":"test/model","job":`+tc.request+`}`) {
					t.Errorf("unexpected request %s %s %s", r.Method, r.URL, body)
				}
				dirty := strings.Replace(want, `"job":{`, `"provider":"private","price":34,"token":"private","job":{"data_id":"private","resume_from":"private","credential":"private",`, 1)
				_, _ = io.WriteString(w, dirty)
			}
			args := append([]string{"jobs", "check"}, strings.Fields(tc.args)...)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("output %q, err %v", out, err)
			}
			wantAll(t, tc.name, out, tc.label, "test/model", "24 GB", "Dataset required", "Restricted", "does not guarantee")
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, want) || calls.Load() != 2 {
				t.Errorf("output %q, err %v, requests %d", out, err, calls.Load())
			}
		})
	}
}

func TestGPUJobCheckRejectsBeforeNetwork(t *testing.T) {
	for _, args := range []string{
		"simulation test/model", "train", "invalid test/model", "train test/model extra", "train ../repo",
		"finetune test/model --base-precision int4", "quantize test/model --adapter", "train test/model --quantization int8",
		"quantize test/model --quantization invalid", "abliterate test/model --sequence-length 4096",
		"train test/model --sequence-length 0", "train test/model --minutes 5", "train test/model --spot",
		"train test/model --resume-from " + gpuID, "train test/model --data-id " + gpuID, "train test/model --max-eur 1",
	} {
		t.Run(args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, append([]string{"jobs", "check"}, strings.Fields(args)...)...)
			if err == nil || out != "" {
				t.Errorf("output %q, err %v", out, err)
			}
		})
	}
}

func TestGPUJobCheckRejectsUnsafeResponse(t *testing.T) {
	const valid = `{"eligible":true,"model":"test/model","job":{"kind":"train"},"min_vram_gb":24,"requires_dataset":true,"restricted":false}`
	for _, tc := range []struct{ name, from, to string }{
		{"wrong model", "test/model", "private/model"},
		{"other kind", "train", "private"},
		{"unexpected format", `"kind":"train"`, `"kind":"train","quantization":"private"`},
		{"missing restriction", `,"restricted":false`, ""},
		{"invalid memory", "24", "0"},
		{"not eligible", `"eligible":true`, `"eligible":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, strings.Replace(valid, tc.from, tc.to, 1))
			}, "jobs", "check", "train", "test/model", "--json")
			if err == nil || out != "" || strings.Contains(fmt.Sprint(err), "private") {
				t.Errorf("output %q, err %v", out, err)
			}
		})
	}
}

func TestGPUJobCheckAPIError(t *testing.T) {
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"architecture_unsupported","message":"private/model","token":"private"}`)
	}, "jobs", "check", "train", "test/model", "--json")
	if err == nil || out != "" || strings.Contains(err.Error(), "private") || gpuFailure(err).Code != "architecture_unsupported" {
		t.Errorf("output %q, err %v", out, err)
	}
}
