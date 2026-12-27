package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
)

// SpaceRef contains only the fields needed to identify a Space and its
// availability. The API also returns owner and billing information.
type SpaceRef struct {
	ID     int64  `json:"id"`
	Slug   string `json:"slug"`
	Tier   string `json:"tier"`
	Status string `json:"status"`
}

var spaceSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`)

func ValidSpaceSlug(slug string) bool { return spaceSlug.MatchString(slug) }

func (c *Client) ListSpaces(ctx context.Context) ([]SpaceRef, error) {
	var list []SpaceRef
	if err := c.CloudJSON(ctx, http.MethodGet, "/api/spaces", nil, &list); err != nil {
		return nil, err
	}
	ids := make(map[int64]bool, len(list))
	for _, space := range list {
		if space.ID <= 0 || ids[space.ID] || !ValidSpaceSlug(space.Slug) {
			return nil, errors.New("invalid or duplicate Space in the API response")
		}
		ids[space.ID] = true
	}
	return list, nil
}

// ResolveSpace always takes the numeric ID from the member's list, never
// from an unchecked command argument. A slug must match exactly once.
func (c *Client) ResolveSpace(ctx context.Context, ref string) (SpaceRef, error) {
	if !ValidSpaceSlug(ref) {
		id, err := strconv.ParseInt(ref, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != ref {
			return SpaceRef{}, errors.New("provide a Space slug or positive numeric ID")
		}
	}
	list, err := c.ListSpaces(ctx)
	if err != nil {
		return SpaceRef{}, err
	}
	var found SpaceRef
	for _, space := range list {
		if space.Slug != ref && strconv.FormatInt(space.ID, 10) != ref {
			continue
		}
		if found.ID != 0 {
			return SpaceRef{}, errors.New("ambiguous Space name, use the numeric ID")
		}
		found = space
	}
	if found.ID == 0 {
		return SpaceRef{}, errors.New("space not found, check its slug or numeric ID and your signed-in account")
	}
	return found, nil
}
