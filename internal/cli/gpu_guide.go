package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

const (
	engineGuideDocs = "https://nan.builders/docs/dedicated-gpu#inference-engines"
	engineGuideHint = "Compare inference engines with nan gpu engines"
)

// An offline guide cannot verify a checkpoint or promise capacity. A nil
// limit means the model, selected runtime and available hardware decide.
type gpuEngineEntry struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Weights     []string `json:"weights"`
	Quantized   string   `json:"quantized_weights"`
	Images      string   `json:"images"`
	LoRA        string   `json:"lora"`
	Concurrency string   `json:"concurrency"`
	MaxGPUs     *int     `json:"max_gpus"`
	Settings    []string `json:"settings"`
	Consent     string   `json:"consent"`
	Example     []string `json:"example"`
	summary     string
}

type gpuEngineGuide struct {
	Version       int               `json:"schema_version"`
	Default       string            `json:"default"`
	Engines       []gpuEngineEntry  `json:"engines"`
	Access        []string          `json:"access"`
	RemoteCode    bool              `json:"remote_code"`
	ApprovalFlags map[string]string `json:"approval_flags"`
	Docs          string            `json:"docs"`
}

func inferenceGuide() gpuEngineGuide {
	const model = "Qwen/Qwen2.5-Coder-7B-Instruct"
	check := func(args ...string) []string {
		return append(append([]string{"nan", "gpu", "check"}, args...), "--json")
	}
	one, sixteen := 1, 16
	return gpuEngineGuide{
		Version: 1, Default: "auto", Access: []string{"public", "private", "gated"}, RemoteCode: false, Docs: engineGuideDocs,
		ApprovalFlags: map[string]string{
			"restricted":       "--accept-restricted",
			"requires_consent": "--accept-unverified",
		},
		Engines: []gpuEngineEntry{
			{
				ID: "auto", Kind: "policy", Weights: []string{"safetensors", "gguf"}, Quantized: "selected_engine",
				Images: "selected_engine", LoRA: "selected_engine", Concurrency: "selected_engine", Consent: "quote",
				Settings: []string{"context_length"}, Example: check(model),
				summary: "Default policy. NaN selects an engine for the weights.\n  Check inference_engine on the quote for the final choice.",
			}, {
				ID: "vllm", Kind: "runtime", Weights: []string{"safetensors"}, Quantized: "conditional",
				Images: "conditional", LoRA: "conditional", Concurrency: "configurable", Consent: "quote",
				Settings: []string{"context_length", "max_sequences", "text_only", "lora"}, Example: check(model, "--engine", "vllm"),
				summary: "vLLM serves safetensors, including supported quantizations.\n  Compatible models support images, LoRA and concurrent requests.\n  Set --max-sequences on quotes. GPU count depends on the model and offer.",
			}, {
				ID: "llama_cpp", Kind: "runtime", Weights: []string{"gguf"}, Quantized: "gguf",
				Images: "unsupported", LoRA: "unsupported", Concurrency: "single", MaxGPUs: &sixteen, Consent: "always",
				Settings: []string{"context_length", "quantization"}, Example: check(model+"-GGUF:Q4_K_M", "--engine", "llama_cpp"),
				summary: "GGUF with llama.cpp. Select MODEL:FORMAT or --quantization FORMAT.\n  Text only, one sequence, no LoRA. Up to 16 GPUs by layer.",
			}, {
				ID: "transformers", Kind: "runtime", Weights: []string{"safetensors"}, Quantized: "unsupported",
				Images: "unsupported", LoRA: "unsupported", Concurrency: "single", MaxGPUs: &one, Consent: "always",
				Settings: []string{"context_length"}, Example: check(model, "--engine", "transformers"),
				summary: "Experimental for unquantized safetensors, including a single\n  complete model in a subfolder. Text only, one sequence, no LoRA. 1 GPU.",
			},
		},
	}
}

func (g gpuCommands) engines() *cobra.Command {
	return &cobra.Command{
		Use: "engines", Short: "Compare dedicated inference engines offline, without signing in",
		Long:        "Compare inference engines, settings and consent requirements offline.\nUse nan gpu check MODEL for a live compatibility check.\n" + engineGuideDocs,
		Example:     "  nan gpu engines\n  nan gpu engines --json",
		Annotations: map[string]string{"local-only": "true"},
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return gpuInvalid("use nan gpu engines without a model argument")
			}
			return nil
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			p := g().p
			guide := inferenceGuide()
			if p.JSONMode() {
				return p.JSON(guide)
			}
			p.Line("Dedicated inference · offline guide · no sign-in or GPU spend")
			for _, e := range guide.Engines {
				p.Blank()
				p.Line(e.ID + "  " + e.summary)
				p.Note("%s", strings.Join(e.Example, " "))
			}
			p.Blank()
			p.Line("Use --engine on check and quote. Set --context-length on a quote.")
			p.Line("Managed inference never runs remote code from Hugging Face repositories.")
			p.Line("Public models need no HF token. Connect read access for private or gated")
			p.Line("weights and accept any required terms on Hugging Face first.")
			p.Blank()
			p.Line("Review the quote and get approval before spending. Startup is billable.")
			p.Line("Use --accept-unverified when required, always for llama_cpp and transformers.")
			p.Line("Restricted weights also require --accept-restricted to share with the host.")
			p.Line(guide.Docs)
			return nil
		},
	}
}

// Keep the diagnostic, including its JSON message, unchanged for agents.
func engineGuidance(err error) error {
	if err != nil {
		switch gpuFailure(err).Code {
		case "engine_incompatible", "engine_config_incompatible", "engine_mismatch", "quantization_unavailable", "unsupported_model", "unsupported_weights":
			return fmt.Errorf("%w\n%s", err, engineGuideHint)
		}
	}
	return err
}
