package tools

import (
	"slices"

	"github.com/helmcode/nan-cli/internal/api"
	catalog "github.com/helmcode/nan-cli/internal/models"
)

func boolp(v bool) *bool { return &v }

// described is a chat model as the key's list describes it, every field known.
func described(id, name string, window, output int, vision, audio bool) api.AgentModel {
	return api.AgentModel{
		Name: id, Mode: "chat", DisplayName: name,
		ContextWindow: &window, MaxOutputTokens: &output,
		SupportsVision: boolp(vision), SupportsAudioInput: boolp(audio),
		SupportsReasoning: boolp(true), SupportsFunctionCalling: boolp(true),
	}
}

// testList is a key's list that serves seven chat models and describes each
// one. The figures are test data: the writers take whatever the list says.
func testList() []api.AgentModel {
	return []api.AgentModel{
		described("deepseek-v4-flash", "DeepSeek V4 Flash", 1_048_575, 32_768, true, false),
		described("glm5.3-flash", "GLM 5.3 Flash", 1_048_576, 32_768, true, false),
		described("qwen3.8-flash", "Qwen 3.8 Flash", 1_048_576, 32_768, true, false),
		described("mimo-v2.6-flash", "Xiaomi MiMo V2.6 Flash", 1_048_576, 32_768, true, true),
		described("gemma4", "Gemma 4", 262_144, 65_536, true, false),
		described("qwen3.6", "Qwen 3.6", 262_144, 65_536, true, false),
		described("glm5.3", "GLM 5.3", 1_048_576, 32_768, false, false),
	}
}

// testCatalogue is what Setup builds from testList.
func testCatalogue() []catalog.Model { return catalog.FromAPI(testList()) }

// testCat is testCatalogue built once, for lookups that do not change it.
var testCat = testCatalogue()

// testGet is one model of testCatalogue.
func testGet(id string) (catalog.Model, bool) {
	i := slices.IndexFunc(testCat, func(m catalog.Model) bool { return m.ID == id })
	if i < 0 {
		return catalog.Model{}, false
	}
	return testCat[i], true
}

// catalogueOf is a list naming exactly these models.
func catalogueOf(list ...api.AgentModel) []catalog.Model { return catalog.FromAPI(list) }
