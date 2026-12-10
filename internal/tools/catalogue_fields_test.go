package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	catalog "github.com/helmcode/nan-cli/internal/models"
)

// loadFromKeyList is what Setup configures from when the key's own list
// answers with body.
func loadFromKeyList(t *testing.T, body string) []catalog.Model {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("NAN_INFERENCE_URL", srv.URL+"/v1")
	cat, err := catalog.Load(context.Background(), api.New(""), testKey)
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

const describedKeyList = `{"object":"list","data":[{"id":"m-1","object":"model","created":1,"owned_by":"nan",
	"mode":"chat","display_name":"Model One","context_window":500000,"max_output_tokens":16000,
	"supports_vision":true,"supports_audio_input":true,"supports_reasoning":true,
	"supports_function_calling":true,"reasoning_effort_levels":["low","high"]}]}`

const bareKeyList = `{"object":"list","data":[{"id":"m-1","object":"model","created":1,"owned_by":"nan","mode":"chat"}]}`

func codexEntries(t *testing.T, cat []catalog.Model) map[string]map[string]any {
	t.Helper()
	data, err := codexCatalog(cat)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, e := range parsed.Models {
		out[e["slug"].(string)] = e
	}
	return out
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// Image and video generators answer on the same list with their own mode.
// Any mode other than chat keeps a model out of every coding tool; a model
// the list gives no mode for stays a chat model.
func TestNoWriterConfiguresAModelWhoseModeIsNotChat(t *testing.T) {
	cat := loadFromKeyList(t, `{"object":"list","data":[
		{"id":"m-1","object":"model"},
		{"id":"m-2","object":"model","mode":"chat"},
		{"id":"img-1","object":"model","mode":"image_generation"},
		{"id":"vid-1","object":"model","mode":"video_generation"}]}`)
	want := []string{"m-1", "m-2"}

	pi := tempConfig(t, "models.json")
	if err := writePiConfig(pi, testKey, cat); err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(piModelsByID(t, pi)); !reflect.DeepEqual(got, want) {
		t.Errorf("pi: %v, want %v", got, want)
	}

	oc := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(oc, testKey, cat); err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(modelsOf(t, readJSON(t, oc), "provider", "nan", "models")); !reflect.DeepEqual(got, want) {
		t.Errorf("opencode: %v, want %v", got, want)
	}

	fa := tempConfig(t, "settings.json")
	if err := writeFactoryConfig(fa, testKey, cat); err != nil {
		t.Fatal(err)
	}
	models, _ := factoryModels(t, fa)
	got := make([]string, 0, len(models))
	for _, m := range models {
		got = append(got, m["model"].(string))
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("factory: %v, want %v", got, want)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// One model with every field known: each writer writes each field it has a
// place for, from the key's list.
func TestEveryWriterWritesWhatTheKeysListDescribes(t *testing.T) {
	cat := loadFromKeyList(t, describedKeyList)

	pi := tempConfig(t, "models.json")
	if err := writePiConfig(pi, testKey, cat); err != nil {
		t.Fatal(err)
	}
	e := piModelsByID(t, pi)["m-1"]
	if e["name"] != "Model One" || e["contextWindow"] != float64(500_000) || e["maxTokens"] != float64(16_000) || e["reasoning"] != true {
		t.Errorf("pi: %v", e)
	}
	// Pi refuses the whole file over a third input, so audio never goes in.
	if got := strs(e["input"]); !reflect.DeepEqual(got, []string{"text", "image"}) {
		t.Errorf("pi input: %v", got)
	}

	oc := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(oc, testKey, cat); err != nil {
		t.Fatal(err)
	}
	o := modelsOf(t, readJSON(t, oc), "provider", "nan", "models", "m-1")
	limit := modelsOf(t, o, "limit")
	if o["name"] != "Model One" || limit["context"] != float64(500_000) || limit["output"] != float64(16_000) {
		t.Errorf("opencode: %v", o)
	}
	if o["reasoning"] != true || o["tool_call"] != true {
		t.Errorf("opencode reasoning/tool_call: %v", o)
	}
	if got := strs(modelsOf(t, o, "modalities")["input"]); !reflect.DeepEqual(got, []string{"text", "image", "audio"}) {
		t.Errorf("opencode input: %v", got)
	}

	c := codexEntries(t, cat)["m-1"]
	if c["display_name"] != "Model One" || c["context_window"] != float64(500_000) || c["max_context_window"] != float64(500_000) {
		t.Errorf("codex: %v", c)
	}
	if got := strs(c["input_modalities"]); !reflect.DeepEqual(got, []string{"text", "image"}) {
		t.Errorf("codex input: %v", got)
	}
	// Left as a model without metadata gets it until a Codex request with the
	// levels filled in has been checked against the API.
	if levels, ok := c["supported_reasoning_levels"].([]any); !ok || len(levels) != 0 {
		t.Errorf("codex reasoning levels: %v", c["supported_reasoning_levels"])
	}

	fa := tempConfig(t, "settings.json")
	if err := writeFactoryConfig(fa, testKey, cat); err != nil {
		t.Fatal(err)
	}
	models, _ := factoryModels(t, fa)
	if len(models) != 1 || models[0]["displayName"] != "Model One (NaN)" || models[0]["noImageSupport"] != false {
		t.Errorf("factory: %v", models)
	}
}

// The same model with nothing known: no writer invents a value for it.
func TestEveryWriterLeavesOutWhatTheKeysListDoesNotSay(t *testing.T) {
	cat := loadFromKeyList(t, bareKeyList)

	pi := tempConfig(t, "models.json")
	if err := writePiConfig(pi, testKey, cat); err != nil {
		t.Fatal(err)
	}
	e := piModelsByID(t, pi)["m-1"]
	for _, key := range []string{"contextWindow", "maxTokens", "reasoning"} {
		if _, has := e[key]; has {
			t.Errorf("pi: %s was invented: %v", key, e)
		}
	}
	if e["name"] != "m-1" || !reflect.DeepEqual(strs(e["input"]), []string{"text"}) {
		t.Errorf("pi: %v", e)
	}

	oc := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(oc, testKey, cat); err != nil {
		t.Fatal(err)
	}
	o := modelsOf(t, readJSON(t, oc), "provider", "nan", "models", "m-1")
	for _, key := range []string{"limit", "reasoning", "tool_call"} {
		if _, has := o[key]; has {
			t.Errorf("opencode: %s was invented: %v", key, o)
		}
	}
	if got := strs(modelsOf(t, o, "modalities")["input"]); !reflect.DeepEqual(got, []string{"text"}) {
		t.Errorf("opencode input: %v", got)
	}

	if _, has := codexEntries(t, cat)["m-1"]; has {
		t.Error("codex: a model with no window went into the catalogue")
	}

	fa := tempConfig(t, "settings.json")
	if err := writeFactoryConfig(fa, testKey, cat); err != nil {
		t.Fatal(err)
	}
	if models, _ := factoryModels(t, fa); len(models) != 1 || models[0]["noImageSupport"] != true {
		t.Errorf("factory: %v", models)
	}
}

// OpenCode's schema requires both figures in a `limit`: half of one is a
// config it refuses, so none is written.
func TestOpenCodeWritesNoHalfLimit(t *testing.T) {
	path := tempConfig(t, "opencode.json")
	cat := catalogueOf(
		api.AgentModel{Name: "ctx-only", ContextWindow: intp(500_000)},
		api.AgentModel{Name: "out-only", MaxOutputTokens: intp(16_000)},
	)
	if err := writeOpencodeConfig(path, testKey, cat); err != nil {
		t.Fatal(err)
	}
	models := modelsOf(t, readJSON(t, path), "provider", "nan", "models")
	for _, id := range []string{"ctx-only", "out-only"} {
		if _, has := models[id].(map[string]any)["limit"]; has {
			t.Errorf("%s: half a limit was written: %v", id, models[id])
		}
	}
}

// A `false` the list reports is a value, not an unknown: it is written.
func TestReportedFalseIsWritten(t *testing.T) {
	cat := catalogueOf(api.AgentModel{Name: "m-1", SupportsReasoning: boolp(false), SupportsFunctionCalling: boolp(false)})

	pi := tempConfig(t, "models.json")
	if err := writePiConfig(pi, testKey, cat); err != nil {
		t.Fatal(err)
	}
	if e := piModelsByID(t, pi)["m-1"]; e["reasoning"] != false {
		t.Errorf("pi: %v", e)
	}
	oc := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(oc, testKey, cat); err != nil {
		t.Fatal(err)
	}
	if o := modelsOf(t, readJSON(t, oc), "provider", "nan", "models", "m-1"); o["reasoning"] != false || o["tool_call"] != false {
		t.Errorf("opencode: %v", o)
	}
}

// An entry an earlier version wrote, before these fields existed, gets them
// filled in; one the member set is left as it is.
func TestOpenCodeFillsReasoningAndToolCallOnAnEntryWithout(t *testing.T) {
	path := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(path, testKey, catalogueOf(api.AgentModel{Name: "m-1"}, api.AgentModel{Name: "m-2"})); err != nil {
		t.Fatal(err)
	}
	cfg := readJSON(t, path)
	modelsOf(t, cfg, "provider", "nan", "models", "m-2")["reasoning"] = false
	data, _ := json.Marshal(cfg)
	if err := writeConfigFile(path, data); err != nil {
		t.Fatal(err)
	}
	cat := catalogueOf(
		api.AgentModel{Name: "m-1", SupportsReasoning: boolp(true), SupportsFunctionCalling: boolp(true)},
		api.AgentModel{Name: "m-2", SupportsReasoning: boolp(true)},
	)
	if err := writeOpencodeConfig(path, testKey, cat); err != nil {
		t.Fatal(err)
	}
	models := modelsOf(t, readJSON(t, path), "provider", "nan", "models")
	if m := models["m-1"].(map[string]any); m["reasoning"] != true || m["tool_call"] != true {
		t.Errorf("m-1 not filled in: %v", m)
	}
	if m := models["m-2"].(map[string]any); m["reasoning"] != false {
		t.Errorf("m-2: the member's value was overwritten: %v", m)
	}
}

// An existing OpenCode config holding figures an earlier version wrote
// (qwen3.8-flash at 262,144 / 32,768) and ones the member set (gemma4 at
// 100,000 / 20,000), set up again from a list that reports only part of the
// figures: each written figure moves once its own is reported, and a limit
// holding only a context (m-1) gets the output once it is reported.
func TestOpenCodeExistingConfigWithPartialFigures(t *testing.T) {
	const existing = `{
	  "provider": {
	    "nan": {
	      "npm": "@ai-sdk/openai-compatible",
	      "options": { "baseURL": "https://api.nan.builders/v1", "apiKey": "sk-old" },
	      "models": {
	        "qwen3.8-flash": { "name": "Qwen 3.8 Flash", "limit": { "context": 262144, "output": 32768 } },
	        "gemma4": { "name": "Gemma 4", "limit": { "context": 100000, "output": 20000 } },
	        "m-1": { "name": "Model One", "limit": { "context": 300000 } }
	      }
	    }
	  }
	}`
	for name, c := range map[string]struct {
		window, output       *int
		wantQwen, wantOutput int
	}{
		"context only": {intp(1_048_576), nil, 1_048_576, 32_768},
		"output only":  {nil, intp(16_000), 262_144, 16_000},
		"nothing":      {nil, nil, 262_144, 32_768},
	} {
		t.Run(name, func(t *testing.T) {
			path := tempConfig(t, "opencode.json")
			if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}
			cat := catalogueOf(
				api.AgentModel{Name: "qwen3.8-flash", ContextWindow: c.window, MaxOutputTokens: c.output},
				api.AgentModel{Name: "gemma4", ContextWindow: c.window, MaxOutputTokens: c.output},
				api.AgentModel{Name: "m-1", ContextWindow: c.window, MaxOutputTokens: c.output},
			)
			if err := writeOpencodeConfig(path, testKey, cat); err != nil {
				t.Fatal(err)
			}
			models := modelsOf(t, readJSON(t, path), "provider", "nan", "models")
			qwen := modelsOf(t, models["qwen3.8-flash"].(map[string]any), "limit")
			if qwen["context"] != float64(c.wantQwen) || qwen["output"] != float64(c.wantOutput) {
				t.Errorf("qwen3.8-flash limit %v, want %d / %d", qwen, c.wantQwen, c.wantOutput)
			}
			gemma := modelsOf(t, models["gemma4"].(map[string]any), "limit")
			if gemma["context"] != float64(100_000) || gemma["output"] != float64(20_000) {
				t.Errorf("gemma4 limit %v: the member's figures were changed", gemma)
			}
			// Half a limit is completed with the figure it lacks, never
			// with one replacing the figure it has.
			half := modelsOf(t, models["m-1"].(map[string]any), "limit")
			wantHalf := map[string]any{"context": float64(300_000)}
			if c.output != nil {
				wantHalf["output"] = float64(*c.output)
			}
			if !reflect.DeepEqual(half, wantHalf) {
				t.Errorf("m-1 limit %v, want %v", half, wantHalf)
			}
		})
	}
}

// Figures an earlier version wrote are this CLI's: once the list reports the
// model's figure, they are brought up to it, in OpenCode and in Pi alike. That
// covers both kinds an earlier version wrote for gemma4: 262,144 / 65,536 and
// 262,144 / 262,144. A figure in neither, set by the member, stays, and so
// does a written one the list does not report.
func TestWrittenFiguresAreBroughtUpToTheReportedOnes(t *testing.T) {
	reported := api.AgentModel{Name: "gemma4", ContextWindow: intp(200_000), MaxOutputTokens: intp(32_768)}
	for name, c := range map[string]struct {
		model                   api.AgentModel
		context, output         int
		wantContext, wantOutput int
	}{
		"an output of 262,144 moves":         {reported, 262_144, 262_144, 200_000, 32_768},
		"an output of 65,536 moves":          {reported, 262_144, 65_536, 200_000, 32_768},
		"a member-set figure stays":          {reported, 100_000, 20_000, 100_000, 20_000},
		"a figure in neither list stays":     {reported, 262_144, 131_072, 200_000, 131_072},
		"an unreported figure stays":         {api.AgentModel{Name: "gemma4"}, 262_144, 262_144, 262_144, 262_144},
		"another model's figure is not ours": {api.AgentModel{Name: "m-1", ContextWindow: intp(1), MaxOutputTokens: intp(1)}, 262_144, 262_144, 262_144, 262_144},
	} {
		t.Run(name, func(t *testing.T) {
			id := c.model.Name
			cat := catalogueOf(c.model)

			opencode := tempConfig(t, "opencode.json")
			if err := os.WriteFile(opencode, []byte(fmt.Sprintf(`{"provider":{"nan":{"options":{"baseURL":"https://api.nan.builders/v1","apiKey":"sk-old"},"models":{%q:{"name":"X","limit":{"context":%d,"output":%d}}}}}}`, id, c.context, c.output)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeOpencodeConfig(opencode, testKey, cat); err != nil {
				t.Fatal(err)
			}
			limit := modelsOf(t, modelsOf(t, readJSON(t, opencode), "provider", "nan", "models")[id].(map[string]any), "limit")
			if limit["context"] != float64(c.wantContext) || limit["output"] != float64(c.wantOutput) {
				t.Errorf("opencode limit %v, want %d / %d", limit, c.wantContext, c.wantOutput)
			}

			pi := tempConfig(t, "models.json")
			if err := os.WriteFile(pi, []byte(fmt.Sprintf(`{"providers":{"nan":{"baseUrl":"https://api.nan.builders/v1","models":[{"id":%q,"name":"X","input":["text"],"contextWindow":%d,"maxTokens":%d}]}}}`, id, c.context, c.output)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writePiConfig(pi, testKey, cat); err != nil {
				t.Fatal(err)
			}
			entry := piModelsByID(t, pi)[id]
			if entry["contextWindow"] != float64(c.wantContext) || entry["maxTokens"] != float64(c.wantOutput) {
				t.Errorf("pi entry %v, want %d / %d", entry, c.wantContext, c.wantOutput)
			}
		})
	}
}

// A Pi file the member has edited keeps what they set: a value is never
// lowered or replaced because the list says nothing about it, nor overwritten
// by one the list reports. Only what is recognisably this CLI's moves: a
// name that is just the id, an input the model also accepts, and a window an
// earlier version wrote wrong.
func TestPiKeepsWhatTheMembersFileHas(t *testing.T) {
	const existing = `{"providers":{"nan":{"baseUrl":"https://api.nan.builders/v1","models":[
	  {"id":"m-1","name":"My Model","input":["text","image"],"contextWindow":100000,"maxTokens":2000,"reasoning":false,"cost":{"input":0}},
	  {"id":"m-2","name":"m-2","input":["text"]},
	  {"id":"qwen3.8-flash","name":"Qwen 3.8 Flash","input":["text","image"],"contextWindow":262144}
	]}}}`
	for name, list := range map[string][]api.AgentModel{
		"the list says nothing": {
			{Name: "m-1"}, {Name: "m-2"}, {Name: "qwen3.8-flash"},
		},
		"the list says everything": {
			{Name: "m-1", DisplayName: "Model One", ContextWindow: intp(500_000), MaxOutputTokens: intp(16_000), SupportsVision: boolp(false), SupportsReasoning: boolp(true)},
			{Name: "m-2", DisplayName: "Model Two", ContextWindow: intp(8_192), SupportsVision: boolp(true), SupportsReasoning: boolp(true)},
			{Name: "qwen3.8-flash", ContextWindow: intp(1_048_576)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := tempConfig(t, "models.json")
			if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writePiConfig(path, testKey, catalogueOf(list...)); err != nil {
				t.Fatal(err)
			}
			got := piModelsByID(t, path)
			m1 := got["m-1"]
			if m1["name"] != "My Model" || m1["contextWindow"] != float64(100_000) || m1["maxTokens"] != float64(2_000) || m1["reasoning"] != false {
				t.Errorf("m-1: a value the member set was changed: %v", m1)
			}
			if !reflect.DeepEqual(strs(m1["input"]), []string{"text", "image"}) {
				t.Errorf("m-1: the image input was taken away: %v", m1["input"])
			}
			if _, kept := m1["cost"]; !kept {
				t.Errorf("m-1: a setting of the member's own was dropped: %v", m1)
			}

			m2, qwen := got["m-2"], got["qwen3.8-flash"]
			if name == "the list says nothing" {
				if m2["name"] != "m-2" || !reflect.DeepEqual(strs(m2["input"]), []string{"text"}) {
					t.Errorf("m-2: %v", m2)
				}
				for _, key := range []string{"contextWindow", "maxTokens", "reasoning"} {
					if _, has := m2[key]; has {
						t.Errorf("m-2: %s was invented: %v", key, m2)
					}
				}
				if qwen["contextWindow"] != float64(262_144) {
					t.Errorf("qwen3.8-flash: a window was guessed: %v", qwen)
				}
				return
			}
			if m2["name"] != "Model Two" || m2["contextWindow"] != float64(8_192) || m2["reasoning"] != true {
				t.Errorf("m-2: what the list reports did not fill the gaps: %v", m2)
			}
			if !reflect.DeepEqual(strs(m2["input"]), []string{"text", "image"}) {
				t.Errorf("m-2: the image input the list reports was not added: %v", m2["input"])
			}
			if qwen["contextWindow"] != float64(1_048_576) {
				t.Errorf("qwen3.8-flash: the window an earlier version wrote wrong stayed: %v", qwen)
			}
		})
	}
}

// Set up from a partial list, an existing config keeps every model the key's
// list returns, described or not.
func TestPartialListKeepsEveryConfiguredModel(t *testing.T) {
	path := tempConfig(t, "opencode.json")
	if err := writeOpencodeConfig(path, testKey, catalogueOf(api.AgentModel{Name: "full"}, api.AgentModel{Name: "partial"}, api.AgentModel{Name: "bare"})); err != nil {
		t.Fatal(err)
	}
	cat := loadFromKeyList(t, `{"data":[
		{"id":"full","mode":"chat","context_window":8192,"max_output_tokens":1024},
		{"id":"partial","context_window":8192},
		{"id":"bare"}]}`)
	if err := writeOpencodeConfig(path, testKey, cat); err != nil {
		t.Fatal(err)
	}
	models := modelsOf(t, readJSON(t, path), "provider", "nan", "models")
	for _, id := range []string{"full", "partial", "bare"} {
		if _, kept := models[id]; !kept {
			t.Errorf("%s was removed from the config: %v", id, models)
		}
	}
}
