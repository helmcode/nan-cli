package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

type MarketplaceResources struct {
	CPU     string `json:"cpu"`
	Memory  string `json:"memory"`
	Storage string `json:"storage"`
}

type MarketplaceEntry struct {
	Kind           string               `json:"kind"`
	DisplayName    string               `json:"displayName"`
	DefaultVersion string               `json:"defaultVersion"`
	Protocol       string               `json:"protocol"`
	SupportsPublic bool                 `json:"supportsPublic"`
	Defaults       MarketplaceResources `json:"defaults"`
	Bounds         struct {
		Min MarketplaceResources `json:"min"`
		Max MarketplaceResources `json:"max"`
	} `json:"bounds"`
}

type MarketplaceInstall struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	MarketplaceResources
	ExposePublic bool `json:"expose_public"`
}

// MarketplaceService omits connection details and secret names.
type MarketplaceService struct {
	ID           int64  `json:"id"`
	SpaceID      int64  `json:"spaceId"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Version      string `json:"version"`
	ExposePublic *bool  `json:"exposePublic"`
	CPURequest   string `json:"cpuRequest"`
	MemRequest   string `json:"memRequest"`
	StorageSize  string `json:"storageSize"`
}

func (s MarketplaceService) valid(spaceID int64) bool {
	return s.ID > 0 && s.SpaceID == spaceID && s.Name != "" && s.Kind != "" && s.Status != "" && s.ExposePublic != nil
}

func (c *Client) MarketplaceCatalog(ctx context.Context, spaceID int64) ([]MarketplaceEntry, error) {
	path := "/api/marketplace/catalog"
	if spaceID > 0 {
		path += "?space_id=" + strconv.FormatInt(spaceID, 10)
	}
	var items []MarketplaceEntry
	if err := c.CloudJSON(ctx, http.MethodGet, path, nil, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func marketplacePath(spaceID int64) string {
	return fmt.Sprintf("/api/spaces/%d/marketplace", spaceID)
}

func (c *Client) MarketplaceInstalled(ctx context.Context, spaceID int64) ([]MarketplaceService, error) {
	var items []MarketplaceService
	if err := c.CloudJSON(ctx, http.MethodGet, marketplacePath(spaceID), nil, &items); err != nil {
		return nil, err
	}
	for _, s := range items {
		if !s.valid(spaceID) {
			return nil, errors.New("unexpected service in the Marketplace list")
		}
	}
	return items, nil
}

func (c *Client) InstallMarketplaceService(ctx context.Context, spaceID int64, request MarketplaceInstall) (MarketplaceService, error) {
	var s MarketplaceService
	if err := c.CloudJSON(ctx, http.MethodPost, marketplacePath(spaceID), request, &s); err != nil {
		return MarketplaceService{}, err
	}
	if !s.valid(spaceID) || s.Kind != request.Kind || s.Name != request.Name ||
		*s.ExposePublic != request.ExposePublic || s.CPURequest != request.CPU ||
		s.MemRequest != request.Memory || s.StorageSize != request.Storage ||
		(s.Status != "running" && s.Status != "pending" && s.Status != "starting") {
		return MarketplaceService{}, errors.New("the Marketplace response did not confirm the requested service, resources and access")
	}
	return s, nil
}
