package tools

import (
	"encoding/json"
	"os"
	"path/filepath"

	catalog "github.com/helmcode/nan-cli/internal/models"
)

// Pi takes a provider two ways: a models.json, which is data, or an extension
// that calls pi.registerProvider, which is code. Both are current in 0.85.1.
// This used to write the extension - a TypeScript file Pi loads and runs - and
// now writes the data, which is what nan.builders/docs/pi publishes: Pi
// validates models.json against its own schema and names the field that is
// wrong, nothing this CLI writes has to execute on a member's machine, and the
// two ways of setting Pi up stop being two things to keep in step.
func writePiConfig(cfgPath, apiKey string, cat []catalog.Model) error {
	// Unlike the extension file, models.json is shared: other providers live in
	// it and none of them are ours to touch.
	cfg, err := readJSONConfig(cfgPath)
	if err != nil {
		return err
	}

	providers, _ := cfg["providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}

	// What this entry said before: the member's file, and what the member
	// may have changed in it, is the starting point for each model.
	before := map[string]map[string]any{}
	if old, ok := providers["nan"].(map[string]any); ok {
		if list, ok := old["models"].([]any); ok {
			for _, item := range list {
				if e, ok := item.(map[string]any); ok {
					if id, _ := e["id"].(string); id != "" {
						before[id] = e
					}
				}
			}
		}
	}

	models := make([]map[string]any, 0, len(cat))
	for _, m := range cat {
		models = append(models, piEntry(m, before[m.ID]))
	}

	providers["nan"] = map[string]any{
		"name":    "NaN",
		"baseUrl": "https://api.nan.builders/v1",
		"apiKey":  apiKey,
		"api":     "openai-completions",
		"compat":  map[string]any{"supportsDeveloperRole": true},
		"models":  models,
	}
	cfg["providers"] = providers

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := writeConfigFile(cfgPath, data); err != nil {
		return err
	}
	return writePiDefaults(piSettingsPath(cfgPath), cat)
}

// Pi reads the provider it calls from a second file, and until this existed
// the CLI wrote only the first one. nan.builders/docs/pi marks this step "not
// optional" for a reason: with models.json alone Pi goes on calling its
// factory provider, and what the member sees is a 401 that names neither file.
func writePiDefaults(settingsPath string, cat []catalog.Model) error {
	settings, err := readJSONConfig(settingsPath)
	if err != nil {
		return err
	}

	// A member who already picked a default picked it, and ours is one more
	// provider they can switch to from inside Pi. This only fills the gap that
	// leaves a fresh install calling nothing.
	//
	// One exception: when the default is ours and names a model the member can
	// no longer call, it is moved to one they can - Pi would start and fail on
	// the first message.
	if provider, chosen := settings["defaultProvider"]; chosen {
		if provider != "nan" {
			return nil
		}
		current, _ := settings["defaultModel"].(string)
		pick := catalog.Pick(cat, current, catalog.Coding)
		if current == pick {
			return nil
		}
		settings["defaultModel"] = pick
	} else {
		settings["defaultProvider"] = "nan"
		settings["defaultModel"] = catalog.Pick(cat, catalog.Coding)
	}

	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(settingsPath, out)
}

// settings.json sits next to models.json in Pi's agent directory.
func piSettingsPath(cfgPath string) string {
	return filepath.Join(filepath.Dir(cfgPath), "settings.json")
}

// piEntry is one model as Pi's models.json spells it, built on the entry the
// file already has for it. Every value already there stays, other settings
// included: a value nobody reported is left out rather than guessed, and one
// the file has is never lowered or replaced because the list says nothing.
// What the list reports goes in where the entry has nothing. Three things
// are recognisably this CLI's and are brought up to date: a name that is just
// the id, an input the list says the model also accepts, and a window or
// answer budget an earlier version wrote.
func piEntry(m catalog.Model, prev map[string]any) map[string]any {
	entry := make(map[string]any, len(prev)+6)
	for k, v := range prev {
		entry[k] = v
	}
	entry["id"] = m.ID

	if name, _ := entry["name"].(string); name == "" || name == m.ID {
		entry["name"] = m.Name
	}
	entry["input"] = piInputsWith(entry["input"], m)

	if !fillFigure(entry, "contextWindow", m.Context) {
		updateWrittenFigure(entry, "contextWindow", m.Context, func(v int) bool { return catalog.WrittenContext(m.ID, v) })
	}
	if !fillFigure(entry, "maxTokens", m.Output) {
		updateWrittenFigure(entry, "maxTokens", m.Output, func(v int) bool { return catalog.WrittenOutput(m.ID, v) })
	}
	if _, present := entry["reasoning"]; !present && m.Reasoning != nil {
		entry["reasoning"] = *m.Reasoning
	}
	return entry
}

// piInputsWith is what the entry already accepts plus what the list says the
// model accepts, in Pi's order. Nothing is taken away: a model the list does
// not describe keeps the image input the file gave it.
func piInputsWith(prev any, m catalog.Model) []string {
	has := map[string]bool{}
	if list, ok := prev.([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				has[s] = true
			}
		}
	}
	for _, in := range piInputs(m) {
		has[in] = true
	}
	out := []string{catalog.InputText}
	if has[catalog.InputImage] {
		out = append(out, catalog.InputImage)
	}
	return out
}

// Pi's schema takes "text" and "image" and nothing else, so a model that also
// accepts audio goes in without it: a third value fails validation, and Pi
// then refuses the whole file with every other provider in it.
func piInputs(m catalog.Model) []string {
	out := make([]string, 0, len(m.Inputs))
	for _, in := range m.Inputs {
		if in == catalog.InputText || in == catalog.InputImage {
			out = append(out, in)
		}
	}
	return out
}

// Deleting the file is no longer an option: models.json is where every Pi
// provider lives, and the extension it replaced was a file of ours alone.
func removePiConfig(cfgPath string) error {
	data, err := os.ReadFile(cfgPath) //nolint:gosec // G304: a config file at a path this program chose
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg map[string]any
	if json.Unmarshal(data, &cfg) != nil {
		return nil //nolint:nilerr // a file that cannot be read has nothing of ours in it
	}
	providers, _ := cfg["providers"].(map[string]any)
	if _, ours := providers["nan"]; !ours {
		return nil
	}
	delete(providers, "nan")

	// A default pointing at a provider that is no longer in models.json is
	// worse than no default: Pi starts and fails on the first message.
	if err := removePiDefaults(piSettingsPath(cfgPath)); err != nil {
		return err
	}

	// A models.json with nothing left in it is not a config Pi needs to read.
	if len(providers) == 0 && len(cfg) == 1 {
		return os.Remove(cfgPath)
	}
	cfg["providers"] = providers
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(cfgPath, out)
}

// Only the default we wrote, and only while it still points at us: anything
// the member set themselves is theirs.
func removePiDefaults(settingsPath string) error {
	data, err := os.ReadFile(settingsPath) //nolint:gosec // G304: a config file at a path this program chose
	if err != nil {
		return nil //nolint:nilerr // a file that cannot be read has nothing of ours in it
	}
	var settings map[string]any
	if json.Unmarshal(data, &settings) != nil {
		return nil //nolint:nilerr // a file that cannot be read has nothing of ours in it
	}
	if settings["defaultProvider"] != "nan" {
		return nil
	}
	delete(settings, "defaultProvider")
	delete(settings, "defaultModel")

	// The file existed only to hold our default, so it goes with it.
	if len(settings) == 0 {
		return os.Remove(settingsPath)
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(settingsPath, out)
}
