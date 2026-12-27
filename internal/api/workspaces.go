package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

const workspacePath = "/api/workspaces"

var (
	workspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,19}$`)
	workspaceID   = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
)

func ValidWorkspaceName(s string) bool { return workspaceName.MatchString(s) }

func validWorkspaceID(id string) bool {
	return workspaceID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func (ws Workspace) valid() bool {
	return validWorkspaceID(ws.ID) && ValidWorkspaceName(ws.Name) && ws.Status != ""
}

// ValidateWorkspaces rejects invalid identities before constructing paths or
// launching SSH. Never interpret the server's ssh_command as local code.
func ValidateWorkspaces(list []Workspace) error {
	seen := make(map[string]bool, len(list))
	for _, ws := range list {
		if !ws.valid() || seen[ws.ID] {
			return errors.New("invalid or duplicate workspace in the response")
		}
		seen[ws.ID] = true
	}
	return nil
}

func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	var list []Workspace
	if err := c.CloudJSON(ctx, http.MethodGet, workspacePath, nil, &list); err != nil {
		return nil, err
	}
	return list, ValidateWorkspaces(list)
}

// FindWorkspace matches a name or UUID in a validated, account-scoped list.
func FindWorkspace(list []Workspace, ref string) (Workspace, error) {
	var found Workspace
	for _, candidate := range list {
		if candidate.Name != ref && !strings.EqualFold(candidate.ID, ref) {
			continue
		}
		if found.ID != "" {
			return Workspace{}, errors.New("more than one workspace has this name, use the UUID from nan workspaces ls")
		}
		found = candidate
	}
	if found.ID == "" {
		return Workspace{}, errors.New("workspace not found, check nan workspaces ls")
	}
	return found, nil
}

func (c *Client) ResolveWorkspace(ctx context.Context, ref string, detail bool) (Workspace, error) {
	var ws Workspace
	switch {
	case validWorkspaceID(strings.ToLower(ref)):
		ws.ID = strings.ToLower(ref)
	case ValidWorkspaceName(ref):
		list, err := c.Workspaces(ctx)
		if err != nil {
			return Workspace{}, err
		}
		ws, err = FindWorkspace(list, ref)
		if err != nil || !detail {
			return ws, err
		}
	default:
		return Workspace{}, errors.New("provide a workspace name or UUID from nan workspaces ls")
	}
	var got Workspace
	if err := c.CloudJSON(ctx, http.MethodGet, workspacePath+"/"+ws.ID, nil, &got); err != nil {
		return Workspace{}, err
	}
	if !got.valid() || got.ID != ws.ID || (ws.Name != "" && got.Name != ws.Name) {
		return Workspace{}, errors.New("unexpected workspace in the response")
	}
	return got, nil
}

type WorkspaceAllocation struct {
	Tier   string `json:"tier"`
	Source string `json:"source"`
	SlotID *int64 `json:"slot_id"`
}

func (c *Client) WorkspacePreview(ctx context.Context) (WorkspaceAllocation, error) {
	var p WorkspaceAllocation
	if err := c.CloudJSON(ctx, http.MethodGet, workspacePath+"/create-preview", nil, &p); err != nil {
		return p, err
	}
	free := p.Source == "free" && p.SlotID == nil && p.Tier == "free"
	slot := p.Source == "slot" && p.SlotID != nil && *p.SlotID > 0 && p.Tier != "free" && workspaceName.MatchString(p.Tier)
	if !free && !slot {
		return WorkspaceAllocation{}, errors.New("cannot confirm the workspace allocation, check your slots in the portal")
	}
	return p, nil
}

type WorkspaceAgent struct {
	Model       string `json:"model,omitempty"`
	GentleShell bool   `json:"gentle_shell,omitempty"`
}

type CreateWorkspace struct {
	Name      string                    `json:"name"`
	Agents    []string                  `json:"agent_selection"`
	Configs   map[string]WorkspaceAgent `json:"agent_configs"`
	PublicKey string                    `json:"ssh_pubkey"`
}

func (c *Client) CreateWorkspace(ctx context.Context, req CreateWorkspace) (Workspace, error) {
	var ws Workspace
	if err := c.CloudJSON(ctx, http.MethodPost, workspacePath, req, &ws); err != nil {
		return Workspace{}, err
	}
	if !ws.valid() || ws.Name != req.Name {
		return Workspace{}, errors.New("could not confirm creation, check nan workspaces ls before retrying")
	}
	return ws, nil
}

func (c *Client) RestartWorkspace(ctx context.Context, ws Workspace) error {
	if !ws.valid() {
		return errors.New("invalid workspace")
	}
	var reply struct{ Status string }
	if err := c.CloudJSON(ctx, http.MethodPost, workspacePath+"/"+ws.ID+"/restart", nil, &reply); err != nil {
		return err
	}
	if reply.Status != "restarting" {
		return errors.New("could not confirm restart, check nan workspaces ls")
	}
	return nil
}

func (c *Client) DeleteWorkspace(ctx context.Context, ws Workspace) error {
	if !ws.valid() {
		return errors.New("invalid workspace")
	}
	return c.CloudJSON(ctx, http.MethodDelete, workspacePath+"/"+ws.ID, nil, nil)
}
