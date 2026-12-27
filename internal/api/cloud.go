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
	"time"
)

// Provisioning can take two minutes. Keep the normal timeout for reads,
// and preserve redirects policy and context cancellation on writes.
func (c *Client) cloudHTTP(method string) *http.Client {
	if method == http.MethodGet {
		return c.http
	}
	h := *c.http
	h.Timeout = 150 * time.Second
	return &h
}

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
	resp, err := c.cloudHTTP(method).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if method != http.MethodGet {
			return fmt.Errorf("%w, check the resource before repeating the request", ErrUnreachable)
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
		want := http.StatusNoContent
		if method == http.MethodPost {
			want = http.StatusAccepted
		}
		if resp.StatusCode != want || len(data) != 0 {
			return errors.New("unexpected acknowledgement, check the resource before retrying")
		}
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
	"currency_migration_required": "review your billing currency in the portal",
	"hostname_unavailable":        "this public address is taken or too long, choose a different name",
	"hostname_not_published":      "public address setup failed, check the resource before retrying",
	"public_database_unavailable": "public database access is unavailable in this Space, use private access",
	"space_cluster_unsupported":   "this action is not available for this Space yet, contact support",

	"free_exists":                 "your free workspace is already in use",
	"entitlement_required":        "check your plan or available slots in the portal",
	"no_free_slot":                "no workspace slot available, check your slots in the portal",
	"slot_capacity_race":          "slot availability changed, preview the request again",
	"no_capacity":                 "no workspace capacity available, try again later",
	"slot_check_unavailable":      "could not check workspace availability, try again later",
	"restore_in_progress":         "wait for the restore to finish",
	"software_update_in_progress": "wait for the software update to finish",
	"free Basic already claimed":  "you already claimed your free Basic Space",
	"size_change_in_progress":     "a size change is already in progress, check the Space before retrying",
	"space_moving":                "this Space is moving, check the current status and billing before retrying",
	"space_not_active":            "this Space must be active",
	"space_tier_mismatch":         "reactivate this Space on its current tier before resizing",

	"your new size is billed but not applied yet; it will be applied automatically": "your new size is already billed and will be applied automatically",

	"you already have a Space with that slug": "you already have a Space with that slug",
	"quota_exceeded":  "quota exceeded, check the available resources",
	"tier_restricted": "your plan does not include this action",
	"rate_limited":    "too many requests, try again later",
}
