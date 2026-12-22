package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestGPUEngineGuideOffline(t *testing.T) {
	root := newGPUCmd(nil)
	cmd, _, err := root.Find([]string{"engines"})
	if err != nil || !LocalOnly(cmd) {
		t.Fatal("the guide must skip auth, updates and telemetry")
	}
	noNetwork := func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected network request")
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}
	human, err := runGPU(t, "", noNetwork, "engines")
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"auto", "vllm", "llama_cpp", "transformers", "safetensors", "GGUF", "LoRA", "images", "16 GPUs", "1 GPU", "--max-sequences", "--context-length", "--accept-unverified", "--accept-restricted", "private", "gated", "remote code", "nan gpu check", "https://nan.builders/docs/dedicated-gpu#inference-engines"} {
		if !strings.Contains(human, needle) {
			t.Errorf("missing %q in %s", needle, human)
		}
	}
	raw, err := runGPU(t, "", noNetwork, "engines", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var guide struct {
		Version       int `json:"schema_version"`
		Default, Docs string
		Remote        *bool             `json:"remote_code"`
		ApprovalFlags map[string]string `json:"approval_flags"`
		Access        []string
		Engines       []struct {
			ID, Kind, Images, LoRA, Concurrency, Consent string
			Quantized                                    string `json:"quantized_weights"`
			Weights, Settings, Example                   []string
			MaxGPUs                                      json.RawMessage `json:"max_gpus"`
		}
	}
	if err := json.Unmarshal([]byte(raw), &guide); err != nil || guide.Version != 1 || guide.Default != "auto" || guide.Remote == nil || *guide.Remote || guide.Docs != "https://nan.builders/docs/dedicated-gpu#inference-engines" || !slices.Equal(guide.Access, []string{"public", "private", "gated"}) || len(guide.Engines) != 4 {
		t.Fatal(raw, err)
	}
	if flags := guide.ApprovalFlags; len(flags) != 2 || flags["restricted"] != "--accept-restricted" || flags["requires_consent"] != "--accept-unverified" {
		t.Errorf("missing independent approvals: %v", flags)
	}
	for i, want := range []struct {
		id, kind, features, concurrency, maxGPUs, consent, quantized string
		weights                                                      []string
	}{
		{"auto", "policy", "selected_engine", "selected_engine", "null", "quote", "selected_engine", []string{"safetensors", "gguf"}},
		{"vllm", "runtime", "conditional", "configurable", "null", "quote", "conditional", []string{"safetensors"}},
		{"llama_cpp", "runtime", "unsupported", "single", "16", "always", "gguf", []string{"gguf"}},
		{"transformers", "runtime", "unsupported", "single", "1", "always", "unsupported", []string{"safetensors"}},
	} {
		got := guide.Engines[i]
		if got.ID != want.id || got.Quantized != want.quantized || got.Kind != want.kind || got.Images != want.features || got.LoRA != want.features || got.Concurrency != want.concurrency || string(got.MaxGPUs) != want.maxGPUs || got.Consent != want.consent || !slices.Equal(got.Weights, want.weights) || !slices.Contains(got.Settings, "context_length") {
			t.Errorf("unexpected entry for %s: %+v", want.id, got)
		}
		if len(got.Example) < 4 || !slices.Equal(got.Example[:3], []string{"nan", "gpu", "check"}) || !slices.Contains(got.Example, "--json") {
			t.Errorf("unsafe example %v", got.Example)
		}
	}
	if out, err := runGPU(t, "", noNetwork, "engines", "SENSITIVE", "--json"); err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" || strings.Contains(err.Error(), "SENSITIVE") {
		t.Fatalf("unexpected argument behavior %q, %v", out, err)
	}
}

func TestGPUEngineGuideDiscovery(t *testing.T) {
	for _, name := range []string{"check", "quote"} {
		cmd, _, err := newGPUCmd(nil).Find([]string{name})
		if err != nil || !strings.Contains(cmd.Long, "nan gpu engines") {
			t.Errorf("missing guide in %s help", name)
		}
	}
	for _, args := range []string{"check test/model", "quote test/model --minutes 5"} {
		human, diag := gpuRefusal(t, args, 422, `{"error":"engine_incompatible"}`)
		if !strings.Contains(human, "nan gpu engines") || strings.Contains(diag, "nan gpu engines") {
			t.Errorf("human-only hint missing for %s: %s %s", args, human, diag)
		}
		const info = `{"model":"test/model","inference_engine":"transformers","validation_status":"experimental"}`
		reply := info
		if strings.HasPrefix(args, "quote") {
			reply = `{"currency":"eur","quotes":[{"model":"test/model","inference_engine":"transformers","id":"` + gpuID + `","max_cost_micros":123123}]}`
		}
		handler := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }
		out, err := runGPU(t, "session", handler, strings.Fields(args)...)
		if err != nil || strings.Count(out, "nan gpu engines") != 1 {
			t.Errorf("%s: %s %v", args, out, err)
		}
		raw, err := runGPU(t, "session", handler, strings.Fields(args+" --json")...)
		if err != nil || !sameGPUJSON(raw, reply) {
			t.Errorf("changed JSON for %s: %s %v", args, raw, err)
		}
	}
}

func TestGPUEngineGuideCheckExamples(t *testing.T) {
	for _, entry := range inferenceGuide().Engines {
		t.Run(entry.ID, func(t *testing.T) {
			want := entry.ID
			if want == "auto" {
				want = ""
			}
			format := ""
			if entry.ID == "llama_cpp" {
				format = "Q4_K_M"
			}
			handler := func(w http.ResponseWriter, r *http.Request) {
				var req gpuQuote
				if r.Method != http.MethodPost || r.URL.Path != "/api/gpu/model-info" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Engine != want || req.Quantization != format || req.Model == "" {
					t.Errorf("unexpected model check: %s %s %+v", r.Method, r.URL.Path, req)
				}
				if req.Engine == "" {
					req.Engine = "vllm"
				}
				_ = json.NewEncoder(w).Encode(req)
			}
			if len(entry.Example) < 4 || !slices.Equal(entry.Example[:3], []string{"nan", "gpu", "check"}) {
				t.Fatalf("invalid check example: %v", entry.Example)
			}
			out, err := runGPU(t, "session", handler, entry.Example[2:]...)
			if err != nil || !json.Valid([]byte(out)) {
				t.Fatalf("%v: %s %v", entry.Example, out, err)
			}
		})
	}
}

func TestGPUEngineGuideLocalError(t *testing.T) {
	for _, name := range []string{"check", "quote"} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
			t.Error("invalid engine reached the API")
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}, name, "test/model", "--engine", "sensitive_value", "--json")
		if out != "" || err == nil || !strings.Contains(err.Error(), "nan gpu engines") {
			t.Fatalf("missing hint for %s: %q, %v", name, out, err)
		}
		raw, marshalErr := json.Marshal(gpuFailure(err))
		if marshalErr != nil || !sameGPUJSON(string(raw), `{"error":"invalid_arguments","message":"choose --engine auto, vllm, llama_cpp or transformers"}`) {
			t.Fatalf("changed local JSON for %s: %s %v", name, raw, marshalErr)
		}
	}
}
