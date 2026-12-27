package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// AppSettings describes the fields shared by a new app and its saved configuration.
type AppSettings struct {
	SpaceID        int64  `json:"spaceId"`
	Name           string `json:"name"`
	RepoFullName   string `json:"repoFullName"`
	Branch         string `json:"branch"`
	DockerfilePath string `json:"dockerfilePath"`
	BuildContext   string `json:"buildContext"`
	InstallationID int64  `json:"installationId,omitempty"`
	ContainerPort  int    `json:"containerPort"`
	Replicas       int    `json:"replicas"`
	AutoDeploy     bool   `json:"autoDeploy"`
	Persistent     bool   `json:"persistent"`
	PersistSize    string `json:"persistSize,omitempty"`
	Exposed        bool   `json:"exposed"`
}

type App struct {
	AppSettings
	ID        int64  `json:"id"`
	Status    string `json:"status"`
	CPU       string `json:"cpuLimit,omitempty"`
	Memory    string `json:"memLimit,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
}

type AppBuild struct {
	ID         int64  `json:"id"`
	AppID      int64  `json:"appId"`
	CommitSHA  string `json:"commitSha"`
	Status     string `json:"status"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

type AppCreate struct {
	AppSettings
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

var (
	appNamePattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	appHostLabel   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`)
)

func ValidAppName(s string) bool { return appNamePattern.MatchString(s) }

func (app App) matchesSpace(spaceID int64) bool {
	return app.ID > 0 && app.SpaceID > 0 && ValidAppName(app.Name) && (spaceID == 0 || app.SpaceID == spaceID)
}

func (app App) Path() string {
	return fmt.Sprintf("/api/apps/%d", app.ID)
}

func (c *Client) ListApps(ctx context.Context, spaceID int64) ([]App, error) {
	path := "/api/apps"
	if spaceID != 0 {
		path = fmt.Sprintf("/api/spaces/%d/apps", spaceID)
	}
	var apps []App
	if err := c.CloudJSON(ctx, http.MethodGet, path, nil, &apps); err != nil {
		return nil, err
	}
	seen := make(map[int64]bool, len(apps))
	for _, app := range apps {
		if seen[app.ID] || !app.matchesSpace(spaceID) {
			return nil, errors.New("duplicate ID or unexpected app in list")
		}
		seen[app.ID] = true
	}
	return apps, nil
}

func (c *Client) ResolveApp(ctx context.Context, ref string, spaceID int64) (App, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == ref {
		var app App
		if err := c.CloudJSON(ctx, http.MethodGet, "/api/apps/"+ref, nil, &app); err != nil {
			return App{}, err
		}
		if app.ID != id || !app.matchesSpace(spaceID) {
			return App{}, errors.New("the app does not match the requested ID or Space")
		}
		return app, nil
	}
	if !ValidAppName(ref) {
		return App{}, errors.New("use an exact app name or a positive ID from nan apps ls")
	}
	list, err := c.ListApps(ctx, spaceID)
	if err != nil {
		return App{}, err
	}
	var found App
	for _, app := range list {
		if app.Name == ref {
			if found.ID != 0 {
				return App{}, errors.New("more than one app has that name, specify --space or use an ID from nan apps ls")
			}
			found = app
		}
	}
	if found.ID == 0 {
		return App{}, errors.New("app not found, check the name and Space with nan apps ls")
	}
	return found, nil
}

// AppAddress uses the Space's stable public suffix. Never print an address
// supplied by the app itself or claim that a pending deployment is reachable.
func (c *Client) AppAddress(ctx context.Context, app App) (string, error) {
	if !app.Exposed {
		return "", nil
	}
	var space struct {
		ID        int64  `json:"id"`
		Slug      string `json:"slug"`
		Namespace string `json:"namespace"`
	}
	if err := c.CloudJSON(ctx, http.MethodGet, fmt.Sprintf("/api/spaces/%d", app.SpaceID), nil, &space); err != nil {
		return "", err
	}
	suffix, ok := strings.CutPrefix(space.Namespace, "space-")
	owner, hasSlug := strings.CutSuffix(suffix, "-"+space.Slug)
	owner = strings.Trim(owner, "-")
	label := app.Name + "-" + owner + "-" + space.Slug
	if space.ID != app.SpaceID || !ok || !hasSlug || owner == "" || !ValidSpaceSlug(space.Slug) || !appHostLabel.MatchString(label) {
		return "", errors.New("could not verify the app address for this Space")
	}
	return "https://" + label + ".apps.nan.builders", nil
}

func (c *Client) AppInstallation(ctx context.Context, repo string, requested int64) (int64, error) {
	var list []struct {
		ID      int64  `json:"installation_id"`
		Account string `json:"account_login"`
	}
	if err := c.CloudJSON(ctx, http.MethodGet, "/api/github/installations", nil, &list); err != nil {
		return 0, err
	}
	owner, _, _ := strings.Cut(repo, "/")
	var match int64
	for _, item := range list {
		if item.ID > 0 && strings.EqualFold(owner, item.Account) && (requested == 0 || requested == item.ID) {
			if match != 0 {
				return 0, errors.New("multiple GitHub installations for the repository owner, specify --installation-id")
			}
			match = item.ID
		}
	}
	if match == 0 {
		return 0, errors.New("no linked GitHub installation for this repository owner, connect GitHub in the NaN portal and check --repo")
	}
	return match, nil
}

// CheckAutoDeploy requires the exact repository name and branch used on push.
// Being able to fetch a Dockerfile by tag or case-insensitive name is insufficient.
func (c *Client) CheckAutoDeploy(ctx context.Context, request AppCreate) error {
	root := fmt.Sprintf("/api/github/installations/%d/repos", request.InstallationID)
	type repo struct {
		Name string `json:"full_name"`
	}
	var repos []repo
	if err := c.CloudJSON(ctx, http.MethodGet, root, nil, &repos); err != nil {
		return fmt.Errorf("check repository access for --auto-deploy: %w", err)
	}
	if !slices.Contains(repos, repo{request.RepoFullName}) {
		return errors.New("could not verify --repo among the first 100 repositories, match the exact GitHub spelling or omit --auto-deploy")
	}
	type ref struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	var refs []ref
	if err := c.CloudJSON(ctx, http.MethodGet, root+"/"+request.RepoFullName+"/refs", nil, &refs); err != nil {
		return fmt.Errorf("check branch access for --auto-deploy: %w", err)
	}
	if !slices.Contains(refs, ref{"branch", request.Branch}) {
		return errors.New("could not verify --branch among the first 100 branches, choose an exact branch name or omit --auto-deploy")
	}
	return nil
}

func (c *Client) CreateApp(ctx context.Context, request AppCreate) (App, error) {
	// A missing field must never count as confirmation of a private worker.
	var reply struct {
		App
		Exposure *bool `json:"exposed"`
	}
	if err := c.CloudJSON(ctx, http.MethodPost, "/api/apps", request, &reply); err != nil {
		return App{}, fmt.Errorf("check nan apps ls before retrying creation: %w", err)
	}
	app := reply.App
	if !app.matchesSpace(request.SpaceID) || app.Name != request.Name || app.Status == "" {
		return App{}, errors.New("unexpected app after creation, check nan apps ls before retrying")
	}
	if reply.Exposure == nil || *reply.Exposure != request.Exposed {
		return App{}, errors.New("could not confirm app visibility, the app may be public. Check nan apps ls and nan apps show before retrying")
	}
	app.Exposed = *reply.Exposure
	return app, nil
}
