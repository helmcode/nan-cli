package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// InferenceBaseURL is the API a member points their tools at, and the only
// place that knows which ids their key can actually name in a request.
const InferenceBaseURL = "https://api.nan.builders/v1"

// InferenceURL is InferenceBaseURL, or the override for a local stand-in.
func InferenceURL() string {
	return resolveEndpoint(envInferenceURL, InferenceBaseURL)
}

// ErrKeyRefused is the inference API turning a key down.
var ErrKeyRefused = errors.New("the API key in Setup is not valid")

// ListModels returns GET /v1/models: the models this key can call, in the
// API's order, each with what the API says about it (Name holds the `id`).
// It is the list the docs call definitive, and also how a pasted key is
// checked: an answer here is the cluster accepting it. A model the API does
// not describe comes back with only its Name.
func ListModels(ctx context.Context, apiKey string) ([]AgentModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, InferenceURL()+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())

	resp, err := (&http.Client{Timeout: requestTimeout, CheckRedirect: noRedirects}).Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrKeyRefused
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("the inference API sent something this version cannot read: %w", err)
	}
	out := make([]AgentModel, 0, len(parsed.Data))
	for _, entry := range parsed.Data {
		out = append(out, decodeListedModel(entry))
	}
	return out, nil
}

// decodeListedModel reads one /v1/models entry. A description this version
// cannot read costs the description, never the model: the id still counts.
func decodeListedModel(raw json.RawMessage) AgentModel {
	var full struct {
		ID string `json:"id"`
		AgentModel
	}
	if json.Unmarshal(raw, &full) == nil {
		full.Name = full.ID
		return full.AgentModel
	}
	var bare struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &bare)
	return AgentModel{Name: bare.ID}
}
