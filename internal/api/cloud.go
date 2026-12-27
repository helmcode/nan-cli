package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
)

// CloudJSON uses the signed-in session only. Resource commands project replies
// onto their public fields before rendering them, including in JSON mode.
func (c *Client) CloudJSON(ctx context.Context, method, endpoint string, body, out any) error {
	route, _, _ := strings.Cut(endpoint, "?")
	if !strings.HasPrefix(route, "/api/") || strings.ContainsAny(route, "%\\#") || path.Clean(route) != route {
		return errors.New("invalid cloud API path")
	}
	if c.token == "" {
		return fmt.Errorf("%w - run nan auth login", ErrSessionExpired)
	}
	if err := c.CheckAccount(ctx); err != nil {
		return err
	}
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+endpoint, payload)
	if err != nil {
		return errors.New("invalid cloud request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w - run nan auth login", ErrSessionExpired)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return errors.New("incomplete or oversized response from nan.builders")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return cloudRefusal(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) || json.Unmarshal(data, out) != nil {
		return errors.New("unexpected response from nan.builders")
	}
	return nil
}

// An error may echo a credential or a value from the request. Translate
// recognized codes and never print the response body or redirect target.
func cloudRefusal(status int, data []byte) error {
	var wire struct {
		Error string
		Code  string
	}
	if json.Unmarshal(data, &wire) == nil {
		for _, code := range []string{wire.Code, wire.Error} {
			if hint := cloudHints[code]; hint != "" {
				return &Error{Status: status, Message: fmt.Sprintf("%s (HTTP %d)", hint, status)}
			}
		}
	}
	hint := map[int]string{
		400: "invalid request, check the arguments and resource settings",
		402: "check your subscription and available capacity in the portal",
		403: "access denied, check your account permissions and plan",
		404: "resource not found or unavailable to this account",
		409: "resource conflict, check the current status before retrying",
		422: "invalid resource settings, check the command help",
		429: "too many requests, try again later",
	}[status]
	if hint == "" {
		hint = "cloud request failed"
	}
	return &Error{Status: status, Message: fmt.Sprintf("%s (HTTP %d)", hint, status)}
}

var cloudHints = map[string]string{
	"quota_exceeded":  "quota exceeded, check the available resources",
	"tier_restricted": "your plan does not include this action",
	"rate_limited":    "too many requests, try again later",
}
