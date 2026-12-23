package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const compareAPI = "https://api.nan.builders/dedicated/v1"

type compareService struct {
	comparisonID string
	client       *http.Client
	key          string
}

func newCompareService(key string, timeout time.Duration, rt http.RoundTripper) compareService {
	if rt == nil {
		rt = &http.Transport{MaxResponseHeaderBytes: 32 << 10, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	}
	return compareService{key: key, client: &http.Client{
		Transport: rt, Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s compareService) request(ctx context.Context, payload []byte, headers *http.Header) ([]byte, int, string) {
	method, url := http.MethodGet, compareAPI+"/models"
	if payload != nil {
		method, url = http.MethodPost, compareAPI+"/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, "invalid_request"
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		if s.comparisonID != "" {
			req.Header.Set("X-NaN-Comparison-ID", s.comparisonID)
		}
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, 0, compareNetworkError(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, res.StatusCode, "http_error"
	}
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, res.StatusCode, compareNetworkError(err)
	}
	if len(body) > maxBody || !utf8.Valid(body) {
		return nil, res.StatusCode, "invalid_response"
	}
	if headers != nil {
		*headers = res.Header
	}
	return body, res.StatusCode, ""
}

func compareNetworkError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "network_error"
	}
}

func (s compareService) verify(ctx context.Context, base, variant string) error {
	body, status, failure := s.request(ctx, nil, nil)
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return gpuProblem("invalid_gpu_key", "use a dedicated account key with access to the selected endpoints", nil)
	}
	if failure != "" || !compareJSON(body, &response) {
		return gpuProblem("comparison_unavailable", "could not verify endpoint access. Check nan gpu status before trying again", nil)
	}
	var a, b bool
	for _, m := range response.Data {
		a = a || m.ID == "dedicated/"+base
		b = b || m.ID == "dedicated/"+variant
	}
	if !a || !b {
		return gpuProblem("endpoint_unavailable", "the selected endpoints must be listed under your dedicated account key. Check nan gpu status", nil)
	}
	return nil
}

type compareResult struct {
	Selector         string       `json:"selector,omitempty"`
	Evidence         *pairProof   `json:"evidence,omitempty"`
	Endpoint         string       `json:"endpoint_id"`
	EffectiveConfig  *string      `json:"effective_config"`
	Cost             *int64       `json:"cost_micros"`
	Status           string       `json:"status"`
	HTTP             int          `json:"http_status,omitempty"`
	ElapsedMS        int64        `json:"elapsed_ms"`
	PromptTokens     *int         `json:"prompt_tokens"`
	CompletionTokens *int         `json:"completion_tokens"`
	Score            compareScore `json:"score"`
	Answer           string       `json:"answer,omitempty"`
	Withheld         bool         `json:"answer_withheld,omitempty"`
}

type compareResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Finish  string `json:"finish_reason"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
	} `json:"usage"`
}

// Never export an upstream envelope or reasoning fields. Also withhold
// recognizable inline reasoning, credentials and endpoint selectors.
var compareReasoning = regexp.MustCompile(`(?i)(</?(?:think(?:ing)?|analysis|reasoning)\b|<\|(?:channel|analysis|think|start)\|)`)

var comparePrivate = regexp.MustCompile(`(?i)(\b(?:reasoning_content|authorization|access_token|api[_-]?key)\b|ngpu_|dedicated/[a-f0-9-]{36})`)

func (s compareService) infer(ctx context.Context, c compareCase, endpoint string, o compareOptions) compareResult {
	model := "dedicated/" + endpoint
	raw, _ := json.Marshal(struct {
		Model       string           `json:"model"`
		Messages    []compareMessage `json:"messages"`
		MaxTokens   int              `json:"max_tokens"`
		Temperature int              `json:"temperature"`
	}{model, c.Messages, o.MaxTokens, 0})
	start := time.Now()
	var headers http.Header
	body, status, failure := s.request(ctx, raw, &headers)
	r := compareResult{HTTP: status, ElapsedMS: time.Since(start).Milliseconds(), Status: failure}
	if failure != "" {
		if o.Paired != "" && status == http.StatusOK {
			r.Status = "response_unreadable"
		}
		return r
	}
	var response compareResponse
	if !compareJSON(body, &response) || response.Model != model || len(response.Choices) != 1 {
		r.Status = "invalid_response"
		if o.Paired != "" && !json.Valid(body) {
			r.Status = "response_unreadable"
		}
		return r
	}
	if o.Paired != "" {
		r.Evidence = pairHeaders(headers, strings.HasSuffix(model, ":base"))
		if r.Evidence == nil {
			r.Status = "invalid_response"
			return r
		}
	}
	choice := response.Choices[0]
	if choice.Message.Role != "" && choice.Message.Role != "assistant" {
		r.Status = "invalid_response"
		return r
	}
	usage := response.Usage
	if usage.Prompt != nil && usage.Completion != nil && *usage.Prompt >= 0 && *usage.Prompt <= 1<<26 && *usage.Completion >= 0 && *usage.Completion <= 1<<26 {
		r.PromptTokens, r.CompletionTokens = usage.Prompt, usage.Completion
	}
	text := choice.Message.Content
	switch {
	case choice.Finish == "length":
		r.Status = "truncated"
	case strings.TrimSpace(text) == "":
		r.Status = "empty"
	case compareReasoning.MatchString(text):
		r.Withheld = o.Answers
		r.Status = "invalid_response"
	case choice.Finish != "stop":
		r.Status = "invalid_response"
	default:
		r.Status = "valid"
		r.Score = c.scoreWithDiagnostics(text, o.Diagnostics)
		if o.Answers {
			if len(text) > 64<<10 || gpuCredential.MatchString(text) || comparePrivate.MatchString(text) || strings.Contains(text, s.key) {
				r.Withheld = true
			} else {
				r.Answer = text
			}
		}
	}
	return r
}
