package tools

import (
	"encoding/json"
	"os"

	catalog "github.com/helmcode/nan-cli/internal/models"
)

// opencodeEntry is one served model as OpenCode's config spells it.
//
// `limit` is not decoration: without it opencode falls back to its own guess
// at the window and compacts a 1M-token session as if it were a small one. An
// unknown key (this used to be written as `contextWindow`) raises nothing
// anyone sees, which is why nan.builders/docs/opencode spells the field out
// and why this writes it. OpenCode's schema requires both `context` and
// `output` in a `limit`, so it is written only when both are known. A value
// nobody reported is left out rather than written as a guess, `reasoning`
// and `tool_call` included.
func opencodeEntry(m catalog.Model) map[string]any {
	entry := map[string]any{
		"name": m.Name,
		"modalities": map[string]any{
			"input":  m.Inputs,
			"output": []string{"text"},
		},
	}
	if m.Context > 0 && m.Output > 0 {
		entry["limit"] = map[string]any{"context": m.Context, "output": m.Output}
	}
	if m.Reasoning != nil {
		entry["reasoning"] = *m.Reasoning
	}
	if m.ToolCall != nil {
		entry["tool_call"] = *m.ToolCall
	}
	return entry
}

func writeOpencodeConfig(cfgPath, apiKey string, cat []catalog.Model) error {
	cfg, err := readJSONConfig(cfgPath)
	if err != nil {
		return err
	}

	providers, _ := cfg["provider"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}

	nanModels := map[string]map[string]any{}
	byID := map[string]catalog.Model{}
	for _, m := range cat {
		nanModels[m.ID] = opencodeEntry(m)
		byID[m.ID] = m
	}

	if nan, ok := providers["nan"].(map[string]any); ok {
		if opts, ok := nan["options"].(map[string]any); ok {
			if base, _ := opts["baseURL"].(string); isNaNBase(base) {
				// Already configured: bring the models in line with what the
				// platform serves this member now.
				existing, _ := nan["models"].(map[string]any)
				if existing == nil {
					existing = map[string]any{}
				}
				changed := false
				// An entry the platform no longer lists - retired, or one
				// this member cannot call - answers with a 401/402 that
				// reads like a broken key, so it goes.
				for id := range existing {
					if _, served := nanModels[id]; !served {
						delete(existing, id)
						changed = true
					}
				}
				for id, m := range nanModels {
					found, ok := existing[id].(map[string]any)
					if !ok {
						existing[id] = m
						changed = true
						continue
					}
					// An entry written by an older version of this CLI has no
					// `limit` at all. Filling it in is the only way those
					// configs ever stop compacting early; anything the member
					// set themselves is left exactly as it is.
					for _, field := range []string{"limit", "modalities", "reasoning", "tool_call"} {
						if _, present := found[field]; !present {
							if v, ok := m[field]; ok {
								found[field] = v
								changed = true
							}
						}
					}
					// A figure an earlier version of this CLI wrote is brought
					// up to the one the platform reports, each on its own; a
					// figure the platform does not report, and any value the
					// member set, stay as they are.
					if limit, ok := found["limit"].(map[string]any); ok {
						// A limit holding one figure is completed with the
						// other once it is reported: OpenCode needs both.
						if fillFigure(limit, "context", byID[id].Context) {
							changed = true
						}
						if fillFigure(limit, "output", byID[id].Output) {
							changed = true
						}
						if updateWrittenFigure(limit, "context", byID[id].Context, func(v int) bool { return catalog.WrittenContext(id, v) }) {
							changed = true
						}
						if updateWrittenFigure(limit, "output", byID[id].Output, func(v int) bool { return catalog.WrittenOutput(id, v) }) {
							changed = true
						}
					}
				}
				if !changed {
					return nil
				}
				nan["models"] = existing
				providers["nan"] = nan
				cfg["provider"] = providers
				data, err := json.MarshalIndent(cfg, "", "  ")
				if err != nil {
					return err
				}
				return writeConfigFile(cfgPath, data)
			}
		}
	}

	if _, ok := cfg["$schema"]; !ok {
		cfg["$schema"] = "https://opencode.ai/config.json"
	}
	providers["nan"] = map[string]any{
		"npm":  "@ai-sdk/openai-compatible",
		"name": "NaN",
		"options": map[string]any{
			"baseURL": "https://api.nan.builders/v1",
			"apiKey":  apiKey,
		},
		"models": nanModels,
	}
	cfg["provider"] = providers

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(cfgPath, data)
}

func removeOpencodeConfig(cfgPath string) error {
	data, err := os.ReadFile(cfgPath) //nolint:gosec // G304: a config file at a path this program chose
	if err != nil {
		return nil //nolint:nilerr // a file that cannot be read has nothing of ours in it
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	providers, _ := cfg["provider"].(map[string]any)
	if providers == nil {
		return nil
	}
	if _, ok := providers["nan"]; !ok {
		return nil // nothing to remove
	}
	delete(providers, "nan")
	cfg["provider"] = providers
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(cfgPath, out)
}

// The sign-in questions, drawn where the tab content would be.
// The guided setup: the banner, the four steps with the one you are on marked,
// and whatever that step needs underneath.
//
// It replaced a sign-in screen that showed "Step 1 of 2" and then handed you
// back to the panel to find the other two yourself. Four numbered lines cost
// almost nothing and answer "how much is left", which is the question someone
// halfway through a setup is actually holding.

// updateWrittenFigure replaces obj[key] with known when known is reported
// (above 0), differs, and the value there is one written reports as this
// CLI's own. It says whether it changed anything.
func updateWrittenFigure(obj map[string]any, key string, known int, written func(int) bool) bool {
	v, ok := obj[key].(float64)
	if !ok || known <= 0 || v != float64(int(v)) || int(v) == known || !written(int(v)) {
		return false
	}
	obj[key] = known
	return true
}

// fillFigure sets obj[key] to known when the key is missing and known is
// reported (above 0). It says whether it changed anything.
func fillFigure(obj map[string]any, key string, known int) bool {
	if _, present := obj[key]; present || known <= 0 {
		return false
	}
	obj[key] = known
	return true
}
