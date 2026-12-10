package api

import (
	"context"
	"encoding/json"
	"strconv"
)

// Me is what this CLI shows of the signed-in member, and all it reads of
// /api/auth/me. The platform's answer also carries fields it uses for itself,
// which are not the member's business and not this CLI's to print, so they
// are never decoded: a field the platform adds tomorrow stays out until
// somebody chooses it.
type Me struct {
	Email string `json:"email"`
	// Tier is the plan: free, inference and so on.
	Tier string `json:"tier"`
	// GraceUntil is set only while a membership that ended keeps its apps
	// and data, RFC 3339.
	GraceUntil string `json:"graceUntil,omitempty"`
	// State is where the membership stands: subscribed, free, grace, churned...
	State string `json:"state,omitempty"`
	// Profile is what the member told the community about themselves.
	Profile *MeProfile `json:"profile,omitempty"`
}

// MeProfile is the member's own description of themselves.
type MeProfile struct {
	FullName     string `json:"fullName,omitempty"`
	JobRole      string `json:"jobRole,omitempty"`
	JobRoleOther string `json:"jobRoleOther,omitempty"`
}

// Me fetches the signed-in member.
func (c *Client) Me(ctx context.Context) (*Me, error) {
	var out Me
	if err := c.get(ctx, "/api/auth/me", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Count is a token count off the wire. The platform sends numbers, and a
// field that arrives as something else reads as zero rather than failing
// the whole answer: one odd figure should not blank the Usage area.
type Count float64

// UnmarshalJSON takes a number, a numeric string, or anything else as zero.
func (n *Count) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err == nil {
		*n = Count(f)
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			*n = Count(f)
			return nil
		}
	}
	*n = 0
	return nil
}

// ModelUsage is what one model took in a period.
type ModelUsage struct {
	Model        string `json:"model"`
	InputTokens  Count  `json:"inputTokens"`
	OutputTokens Count  `json:"outputTokens"`
}

// Total is input and output together.
func (m ModelUsage) Total() float64 { return float64(m.InputTokens + m.OutputTokens) }

// Period is one window of usage: its total, and the models behind it in the
// order the platform sends them.
type Period struct {
	TotalTokens Count        `json:"totalTokens"`
	ByModel     []ModelUsage `json:"byModel"`
}

// Sum is input and output summed over the models, which is what a price is
// applied to; TotalTokens is the platform's own figure for the headline.
func (p Period) Sum() (in, out float64) {
	for _, m := range p.ByModel {
		in += float64(m.InputTokens)
		out += float64(m.OutputTokens)
	}
	return in, out
}

// Usage is the member's spend over the three windows the platform keeps.
type Usage struct {
	Last24h Period `json:"last24h"`
	Last30d Period `json:"last30d"`
	AllTime Period `json:"allTime"`
	// Daily is the last thirty days, one entry per day and model that had
	// any traffic: a day with none is absent, not zero.
	Daily []DayUsage `json:"timeSeries"`
}

// DayUsage is what one model took on one day, the date as YYYY-MM-DD (UTC).
type DayUsage struct {
	Date         string `json:"date"`
	Model        string `json:"model"`
	InputTokens  Count  `json:"inputTokens"`
	OutputTokens Count  `json:"outputTokens"`
}

// Usage fetches the member's usage.
func (c *Client) Usage(ctx context.Context) (*Usage, error) {
	var out Usage
	if err := c.get(ctx, "/api/metrics/usage", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// KeyStatus is what the platform will say about a member's API key. Note
// what is not in it: the key. The secret is handed over once, when it is
// created, and never again, so Setup cannot fetch a key on a member's
// behalf, only tell them whether they have one and where it lives.
type KeyStatus struct {
	Exists bool   `json:"exists"`
	Alias  string `json:"keyAlias"`
	Name   string `json:"keyName"`
	Region string `json:"region"`
	Synced bool   `json:"secretSynced"`
}

// KeyStatus fetches it.
func (c *Client) KeyStatus(ctx context.Context) (*KeyStatus, error) {
	var out KeyStatus
	if err := c.get(ctx, "/api/keys", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AgentModel is one model and what the platform says about it. The platform's
// own list (/api/agents/models) names it in `name`; the inference API's list
// (/v1/models, read by ListModels) names it in `id`, which ListModels puts here.
//
// Every field after Name is optional: an older platform does not send them,
// and one that does may not know a given model. A nil pointer, an empty
// string or an empty list is "not reported", never a zero or a false.
type AgentModel struct {
	Name string `json:"name"`
	// What the model is for: chat, embedding, rerank, audio_speech,
	// audio_transcription, image_generation, video_generation.
	Mode string `json:"mode"`
	// The model's name, for a picker.
	DisplayName string `json:"display_name,omitempty"`
	// The context window, prompt and answer together.
	ContextWindow *int `json:"context_window,omitempty"`
	// The answer budget to plan one turn with; keep it free in the window.
	MaxOutputTokens *int `json:"max_output_tokens,omitempty"`
	// Accepts images.
	SupportsVision *bool `json:"supports_vision,omitempty"`
	// Accepts audio.
	SupportsAudioInput *bool `json:"supports_audio_input,omitempty"`
	// Calls tools.
	SupportsFunctionCalling *bool `json:"supports_function_calling,omitempty"`
	// The fields from here to the end are decoded to mirror the API's
	// description of a model; no writer uses them yet.
	// Several tool calls in one turn.
	SupportsParallelFunctionCalling *bool `json:"supports_parallel_function_calling,omitempty"`
	// Honours a forced tool.
	SupportsToolChoice *bool `json:"supports_tool_choice,omitempty"`
	// Returns JSON that follows a schema.
	SupportsResponseSchema *bool `json:"supports_response_schema,omitempty"`
	// Returns a JSON object.
	SupportsJSONObject *bool `json:"supports_json_object,omitempty"`
	// Accepts system messages after the first turn.
	SupportsMidConversationSystem *bool `json:"supports_mid_conversation_system,omitempty"`
	// Reasons before answering.
	SupportsReasoning *bool `json:"supports_reasoning,omitempty"`
	// The reasoning_effort values accepted: none, minimal, low, medium, high,
	// xhigh, max.
	ReasoningEffortLevels []string `json:"reasoning_effort_levels,omitempty"`
	// Whether `none` turns reasoning off.
	SupportsNoneReasoningEffort *bool `json:"supports_none_reasoning_effort,omitempty"`
	// Whether max_tokens counts reasoning (`total`) or only the visible
	// answer (`visible_answer`).
	MaxTokensSemantics string `json:"max_tokens_semantics,omitempty"`
}

// AgentModels fetches the platform's list of the models NaN serves, each with
// what the platform knows about it. It describes models; it does not say
// which ones this member can call - the key's own /models does. It answers
// either `{"models": [...]}` or the bare array, and both are read.
func (c *Client) AgentModels(ctx context.Context) ([]AgentModel, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/agents/models", &raw); err != nil {
		return nil, err
	}
	var wrapped struct {
		Models []AgentModel `json:"models"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Models != nil {
		return wrapped.Models, nil
	}
	var bare []AgentModel
	if err := json.Unmarshal(raw, &bare); err == nil {
		return bare, nil
	}
	return nil, nil
}
