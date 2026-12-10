package models

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"unicode"

	"github.com/helmcode/nan-cli/internal/api"
)

// What Setup configures the tools with.
//
// WHICH models, and what each one is, is the key's to say: the inference
// API's own /models answers with what that key's team can call, the same
// check the call itself passes, and describes each model next to its id.
// GET /api/agents/models lists the chat models NaN serves with the same
// description; it only fills in what the key's list leaves out of a model's
// description, and is the list itself when the key's list cannot be read.

// ErrNoModels is a platform and a key that between them named no model to
// configure. Nothing is written then: a config with no models in it, or with
// the models of an earlier day, is worse than the one the member has.
var ErrNoModels = errors.New("no model to configure")

// An id ends up in TOML strings, JSON keys and Codex profile file names, so
// anything that is not a plain model id is skipped rather than escaped.
var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// FromAPI turns a model list into what the writers take. It keeps the list's
// order and skips ids that are unsafe to write, duplicates, and anything that
// is not a chat model. Only a mode that names something else (embedding,
// speech, images) keeps a model out: an entry with no mode is taken as a chat
// model, so a model is never dropped for what its entry does not say.
func FromAPI(list []api.AgentModel) []Model {
	out := make([]Model, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, a := range list {
		if !validID.MatchString(a.Name) || seen[a.Name] || !chatMode(a.Mode) {
			continue
		}
		seen[a.Name] = true
		m := Describe(a)
		m.Kind = Chat
		out = append(out, m)
	}
	return out
}

// Describe is one entry of a model list as this CLI reads it. A figure the
// entry does not report is left at zero, which the writers read as "unknown"
// and leave out of the config rather than guess: a guessed window written
// short makes a tool compact early; one written long fills the conversation
// until the model refuses it.
func Describe(a api.AgentModel) Model {
	m := Model{ID: a.Name, Kind: KindOf(a.Mode), Name: a.Name, Inputs: []string{InputText}}
	if displayable(a.DisplayName) {
		m.Name = a.DisplayName
	}
	if a.ContextWindow != nil && *a.ContextWindow > 0 {
		m.Context = *a.ContextWindow
	}
	if a.MaxOutputTokens != nil && *a.MaxOutputTokens > 0 {
		m.Output = *a.MaxOutputTokens
	}
	if a.SupportsVision != nil && *a.SupportsVision {
		m.Inputs = append(m.Inputs, InputImage)
	}
	if a.SupportsAudioInput != nil && *a.SupportsAudioInput {
		m.Inputs = append(m.Inputs, InputAudio)
	}
	m.Reasoning = copyBool(a.SupportsReasoning)
	m.ToolCall = copyBool(a.SupportsFunctionCalling)
	return m
}

func copyBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// A display name ends up in pickers and in the dashboard, so one that is
// empty, overlong or carries anything but printable text is not used: the
// id names the model instead.
func displayable(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// Any mode other than chat (embedding, speech, image or video generation)
// has no place in a coding agent's picker. No mode at all is taken as chat.
func chatMode(mode string) bool {
	return mode == "" || mode == "chat"
}

// Pick is the model a tool is left pointing at: the first of preferred (what
// the tool already has, then what it was meant to start with) that the member
// can call, otherwise the quickstart's default, then the coding model, then
// the first listed. Never an id outside the list.
func Pick(list []Model, preferred ...string) string {
	has := func(id string) bool {
		for _, m := range list {
			if m.ID == id {
				return true
			}
		}
		return false
	}
	for _, id := range append(append([]string(nil), preferred...), Default, Coding) {
		if id != "" && has(id) {
			return id
		}
	}
	if len(list) > 0 {
		return list[0].ID
	}
	return ""
}

// Load is the list Setup configures from: the models the key can call, as the
// inference API's own /models says and describes them. Only when the key's
// list cannot be read is the platform's list used as is, so a machine with a
// flaky route to the cluster still sets up. A key that lists nothing gets
// nothing written. When neither answers it fails and nothing should be
// written.
func Load(ctx context.Context, c *api.Client, key string) ([]Model, error) {
	var (
		platform    []api.AgentModel
		platformErr error
	)
	if c != nil && c.Token() != "" {
		platform, platformErr = c.AgentModels(ctx)
	}
	keyList, keyErr := api.ListModels(ctx, key)
	if keyErr == nil {
		if m := FromAPI(describe(keyList, platform)); len(m) > 0 {
			return m, nil
		}
		return nil, ErrNoModels
	}
	if platformErr == nil {
		if m := FromAPI(platform); len(m) > 0 {
			return m, nil
		}
	}
	if platformErr != nil {
		return nil, fmt.Errorf("the platform said: %w; the cluster said: %w", platformErr, keyErr)
	}
	return nil, keyErr
}

// describe is the key's list, in the key's order, and never less: every id
// it returns stays, however little it says about it. What it says about a
// model wins; the platform's list, when it names the same id, only fills in
// what the key's list left out. An id is kept out of the tools only by a mode
// that says it is not a chat model (see FromAPI), never for lack of one.
func describe(keyList, platform []api.AgentModel) []api.AgentModel {
	byName := make(map[string]api.AgentModel, len(platform))
	for _, a := range platform {
		if _, ok := byName[a.Name]; !ok {
			byName[a.Name] = a
		}
	}
	out := make([]api.AgentModel, 0, len(keyList))
	for _, a := range keyList {
		if p, ok := byName[a.Name]; ok {
			a = filled(a, p)
		}
		out = append(out, a)
	}
	return out
}

// filled is a with each field it does not report taken from b. A figure of
// zero or less is not a report.
func filled(a, b api.AgentModel) api.AgentModel {
	str := func(v *string, w string) {
		if *v == "" {
			*v = w
		}
	}
	num := func(v **int, w *int) {
		if *v == nil || **v <= 0 {
			*v = w
		}
	}
	flag := func(v **bool, w *bool) {
		if *v == nil {
			*v = w
		}
	}
	str(&a.Mode, b.Mode)
	str(&a.DisplayName, b.DisplayName)
	str(&a.MaxTokensSemantics, b.MaxTokensSemantics)
	num(&a.ContextWindow, b.ContextWindow)
	num(&a.MaxOutputTokens, b.MaxOutputTokens)
	flag(&a.SupportsVision, b.SupportsVision)
	flag(&a.SupportsAudioInput, b.SupportsAudioInput)
	flag(&a.SupportsFunctionCalling, b.SupportsFunctionCalling)
	flag(&a.SupportsParallelFunctionCalling, b.SupportsParallelFunctionCalling)
	flag(&a.SupportsToolChoice, b.SupportsToolChoice)
	flag(&a.SupportsResponseSchema, b.SupportsResponseSchema)
	flag(&a.SupportsJSONObject, b.SupportsJSONObject)
	flag(&a.SupportsMidConversationSystem, b.SupportsMidConversationSystem)
	flag(&a.SupportsReasoning, b.SupportsReasoning)
	flag(&a.SupportsNoneReasoningEffort, b.SupportsNoneReasoningEffort)
	if len(a.ReasoningEffortLevels) == 0 {
		a.ReasoningEffortLevels = b.ReasoningEffortLevels
	}
	return a
}
