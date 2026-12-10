package models

import "slices"

// Values earlier versions of this CLI wrote into the tools' configs, kept only
// so a config they wrote can be recognised and corrected. None of them is a
// figure to configure a model with: those come from the platform.

// Written is every context window and answer budget, in tokens, an earlier
// version wrote for one model.
type Written struct {
	Contexts []int
	Outputs  []int
}

// LegacyFigures are the figures earlier versions of this CLI wrote for each
// model. A config value equal to one of them for that model was written by
// this CLI, not by the member, so it is brought up to date once the platform
// reports the model's figure. Never add a model here to describe it: this
// lists what was written, not what to write.
var LegacyFigures = map[string]Written{
	"gemma4":            {Contexts: []int{262_144}, Outputs: []int{65_536, 262_144}},
	"qwen3.6":           {Contexts: []int{262_144}, Outputs: []int{65_536, 262_144}},
	"qwen4-35b-a3b":     {Contexts: []int{262_144}, Outputs: []int{65_536}},
	"deepseek-v4-flash": {Contexts: []int{1_048_575, 1_048_576}, Outputs: []int{32_768, 393_216}},
	"qwen3.8-flash":     {Contexts: []int{262_144, 1_048_576}, Outputs: []int{32_768, 131_072}},
	"mimo-v2.6-flash":   {Contexts: []int{1_048_576, 1_050_000}, Outputs: []int{32_768, 131_072}},
	"glm5.2":            {Contexts: []int{1_048_576}},
	"glm5.3":            {Contexts: []int{1_048_576}, Outputs: []int{32_768, 131_072}},
	"glm5.3-flash":      {Contexts: []int{1_048_576}, Outputs: []int{32_768, 131_072}},
	"kimi-k3.1-pro":     {Contexts: []int{1_048_576}, Outputs: []int{1_048_576}},
	"qwen3.8-max":       {Contexts: []int{1_000_000}, Outputs: []int{131_072}},
	"qwen4-max":         {Contexts: []int{1_000_000}, Outputs: []int{131_000}},
	"deepseek-v4-pro":   {Contexts: []int{1_048_576}, Outputs: []int{393_216}},
	"hy4":               {Contexts: []int{1_000_000}, Outputs: []int{64_000}},
	"hy4-flash":         {Contexts: []int{1_000_000}, Outputs: []int{64_000}},
}

// LegacyCodingContext is the model_context_window earlier versions wrote,
// unmarked, at the root of Codex's config.toml for the Coding model. Removal
// and repair still recognise it by that value.
const LegacyCodingContext = 1_048_576

// WrittenContext reports whether window is a context window an earlier
// version of this CLI wrote for the model.
func WrittenContext(id string, window int) bool {
	return slices.Contains(LegacyFigures[id].Contexts, window)
}

// WrittenOutput reports whether budget is an answer budget an earlier
// version of this CLI wrote for the model.
func WrittenOutput(id string, budget int) bool {
	return slices.Contains(LegacyFigures[id].Outputs, budget)
}
