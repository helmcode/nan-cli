package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type Space struct {
	SpaceRef
	AllowPersistence          bool    `json:"allowPersistence"`
	InferenceDiscountAttached bool    `json:"inferenceDiscountAttached"`
	CancelAtPeriodEnd         bool    `json:"cancelAtPeriodEnd"`
	GraceUntil                *string `json:"graceUntil"`
	CreatedAt                 string  `json:"createdAt"`
}

type SpaceTier struct {
	ID           string `json:"id"`
	DisplayName  string `json:"displayName"`
	CPULimit     string `json:"cpuLimit"`
	MemoryLimit  string `json:"memoryLimit"`
	Storage      string `json:"storage"`
	MaxPods      int    `json:"maxPods"`
	MaxIngresses int    `json:"maxIngresses"`
	PrettyPrice  string `json:"prettyPrice"`
	Purchasable  bool   `json:"purchasable"`
}

type SpaceUsage struct {
	CPUUsed      string  `json:"cpuUsed"`
	CPUHard      string  `json:"cpuHard"`
	MemoryUsed   string  `json:"memoryUsed"`
	MemoryHard   string  `json:"memoryHard"`
	StorageUsed  string  `json:"storageUsed"`
	StorageHard  string  `json:"storageHard"`
	PVCsUsed     int64   `json:"pvcsUsed"`
	PVCsHard     int64   `json:"pvcsHard"`
	PodsUsed     int64   `json:"podsUsed"`
	PodsHard     int64   `json:"podsHard"`
	AppsLive     int64   `json:"appsLive"`
	PercentMaxOf float64 `json:"percentMaxOf"`
}

type SpaceCheckout struct {
	SpaceID     int64  `json:"spaceId"`
	CheckoutURL string `json:"checkoutUrl"`
}

var monthlySpacePrice = regexp.MustCompile(`^[€$][1-9][0-9]{0,5}([.,][0-9]{1,2})?/mo$`)

func (c *Client) SpaceCatalog(ctx context.Context) ([]SpaceTier, error) {
	var tiers []SpaceTier
	if err := c.CloudJSON(ctx, http.MethodGet, "/api/spaces/catalog", nil, &tiers); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(tiers))
	for i, tier := range tiers {
		if tier.ID == "" || seen[tier.ID] {
			return nil, errors.New("invalid or duplicate tier in Space catalog")
		}
		seen[tier.ID] = true
		// Never invite a purchase or resize on an unreadable monthly rate.
		if !monthlySpacePrice.MatchString(tier.PrettyPrice) {
			tiers[i].PrettyPrice = ""
			tiers[i].Purchasable = false
		}
	}
	return tiers, nil
}

func (c *Client) Space(ctx context.Context, ref SpaceRef) (Space, error) {
	var detail Space
	if err := c.CloudJSON(ctx, http.MethodGet, fmt.Sprintf("/api/spaces/%d", ref.ID), nil, &detail); err != nil {
		return Space{}, err
	}
	if detail.ID != ref.ID || detail.Slug != ref.Slug || detail.Tier == "" || detail.Status == "" {
		return Space{}, errors.New("unexpected Space details, check nan spaces ls")
	}
	return detail, nil
}

func (c *Client) SpaceUsage(ctx context.Context, id int64) (SpaceUsage, error) {
	var u SpaceUsage
	if err := c.CloudJSON(ctx, http.MethodGet, fmt.Sprintf("/api/spaces/%d/usage", id), nil, &u); err != nil {
		return SpaceUsage{}, err
	}
	if u.CPUUsed == "" || u.CPUHard == "" || u.MemoryUsed == "" || u.MemoryHard == "" || u.StorageUsed == "" || u.StorageHard == "" {
		return SpaceUsage{}, errors.New("incomplete Space usage, check the Space status with nan spaces ls")
	}
	return u, nil
}

func (c *Client) ClaimFreeSpace(ctx context.Context, slug string) (Space, error) {
	var result Space
	if err := c.CloudJSON(ctx, http.MethodPost, "/api/spaces/free", map[string]string{"slug": slug}, &result); err != nil {
		return Space{}, err
	}
	if result.ID <= 0 || result.Slug != slug || result.Tier != "basic" || result.Status == "" {
		return Space{}, errors.New("could not verify the free Space")
	}
	return result, nil
}

func (c *Client) CheckoutSpace(ctx context.Context, slug, tier string, reactivateID int64) (SpaceCheckout, error) {
	var checkout SpaceCheckout
	body := map[string]string{"slug": slug, "tier": tier}
	if err := c.CloudJSON(ctx, http.MethodPost, "/api/spaces/checkout", body, &checkout); err != nil {
		return SpaceCheckout{}, err
	}
	if checkout.SpaceID <= 0 || (reactivateID != 0 && checkout.SpaceID != reactivateID) || !validSpaceCheckout(checkout.CheckoutURL) {
		return SpaceCheckout{}, errors.New("could not verify Stripe checkout")
	}
	return checkout, nil
}

var stripeSpacePath = regexp.MustCompile(`^/(c/)?pay/cs_[a-zA-Z0-9_]+$`)

func validSpaceCheckout(raw string) bool {
	if len(raw) > 8192 || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x21 || r > 0x7e || r == '\\' }) {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == "checkout.stripe.com" && u.User == nil && stripeSpacePath.MatchString(u.EscapedPath())
}

func (c *Client) ResizeSpace(ctx context.Context, id int64, tier string) error {
	return c.CloudJSON(ctx, http.MethodPatch, fmt.Sprintf("/api/spaces/%d/tier", id), map[string]string{"tier": tier}, nil)
}

func (c *Client) DeleteSpace(ctx context.Context, id int64) error {
	return c.CloudJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/spaces/%d", id), nil, nil)
}
