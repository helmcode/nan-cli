package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

type workspaceOptions struct {
	dry, yes bool
}

func (o *workspaceOptions) bind(c *cobra.Command) {
	c.Flags().BoolVar(&o.dry, "dry-run", false, "Preview the target without changing it")
	c.Flags().BoolVar(&o.yes, "yes", false, "Confirm the action without prompting")
}

func newWorkspacesCmd(get func() *app) *cobra.Command {
	group := &cobra.Command{
		Use:   "workspaces",
		Short: "Manage remote workspaces and connect over SSH",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 0 {
				return usageErrorf("choose a subcommand from nan workspaces --help")
			}
			return cmd.Help()
		},
		Long: `Manage your workspaces with the session from nan auth login.
Only ls and show can use a token. Other commands always use your signed-in
session, even when NAN_TOKEN is set. Use an exact name or workspace UUID.
Preview changes with --dry-run. Scripts must pass --yes to confirm changes.`,
		Example: `  nan workspaces ls
  nan workspaces show dev
  nan workspaces ssh dev
  nan workspaces exec dev -- "git status"`,
	}
	group.AddCommand(workspaceList(get), workspaceCreate(get))
	for _, action := range []struct{ name, short string }{
		{"show", "Show a workspace and its resources"},
		{"restart", "Restart a workspace, interrupting running processes"},
		{"rm", "Permanently delete a workspace, including data and backups"},
		{"logs", "Follow live system logs until interrupted (JSON Lines with --json)"},
	} {
		var opts workspaceOptions
		var read workspaceRead
		c := &cobra.Command{
			Use: action.name + " NAME|UUID", Short: action.short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				a := get()
				if cmd.Name() == "show" && read.selected(cmd) {
					list, err := read.list(cmd.Context())
					if err != nil {
						return err
					}
					ws, err := api.FindWorkspace(list, args[0])
					if err != nil {
						return err
					}
					return printWorkspace(a.p, ws)
				}
				if err := cloudSession(a); err != nil {
					return err
				}
				ctx := cmd.Context()
				ws, err := a.client.ResolveWorkspace(ctx, args[0], cmd.Name() == "show")
				if err != nil {
					return err
				}
				switch cmd.Name() {
				case "show":
					return printWorkspace(a.p, ws)
				case "logs":
					return cloudLogs(ctx, a, "/api/workspaces/"+ws.ID+"/logs")
				default:
					return changeWorkspace(ctx, a, cmd.Name(), opts, ws)
				}
			},
		}
		if action.name == "restart" || action.name == "rm" {
			opts.bind(c)
		}
		if action.name == "show" {
			read.bind(c)
		}
		if action.name == "rm" {
			c.Long = "Permanently remove the workspace, its data and backups, cancel runs and disable automations. Check paid slots separately in the portal."
		}
		group.AddCommand(c)
	}
	group.AddCommand(workspaceConnect(get, false), workspaceConnect(get, true))
	return guardCloudFlags(group)
}

type workspaceRead struct {
	useToken bool
	file     string
}

func (o *workspaceRead) bind(c *cobra.Command) {
	c.Flags().BoolVar(&o.useToken, "use-token", false, "Read NAN_TOKEN instead of the session (workspaces:read)")
	c.Flags().StringVar(&o.file, "token-file", "", tokenFileUsage)
	c.MarkFlagsMutuallyExclusive("use-token", "token-file")
}

func (o workspaceRead) selected(cmd *cobra.Command) bool {
	return o.useToken || cmd.Flags().Changed("token-file")
}

// The listing contains all fields shown by these two read-only commands.
// Never pass an explicit key to the session client or fall back on refusal.
func (o workspaceRead) list(ctx context.Context) ([]api.Workspace, error) {
	var tok string
	if o.useToken {
		tok = strings.TrimSpace(os.Getenv(tokenEnvVar))
		if !validTokenShape(tok) {
			return nil, usageErrorf("set NAN_TOKEN to a platform token with workspaces:read or a member API key")
		}
	} else {
		var err error
		tok, err = readTokenFile(o.file)
		if err != nil {
			return nil, err
		}
	}
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := newRunsClient("", tok).ListWorkspaces(limited)
	if err != nil || list == nil {
		return nil, errors.New("cannot list workspaces, check the connection and workspaces:read permission")
	}
	return list, api.ValidateWorkspaces(list)
}

func workspaceList(get func() *app) *cobra.Command {
	var read workspaceRead
	c := &cobra.Command{
		Use: "ls", Short: "List your workspaces and their UUIDs", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := get()
			ctx := cmd.Context()
			var list []api.Workspace
			var err error
			if read.selected(cmd) {
				list, err = read.list(ctx)
			} else {
				if err := cloudSession(a); err != nil {
					return err
				}
				list, err = a.client.Workspaces(ctx)
			}
			if err != nil {
				return err
			}
			if a.p.JSONMode() {
				return a.p.JSON(list)
			}
			if len(list) == 0 {
				a.p.Line("No workspaces yet. See nan workspaces create --help.")
				return nil
			}
			for _, ws := range list {
				a.p.Line(fmt.Sprintf("%-20s %-13s %-8s %s", ws.Name, runs.SanitizeLine(ws.Status), runs.SanitizeLine(ws.Tier), ws.ID))
			}
			return nil
		},
	}
	read.bind(c)
	return c
}

func printWorkspace(p *Printer, ws api.Workspace) error {
	if p.JSONMode() {
		return p.JSON(ws)
	}
	p.Line(fmt.Sprintf("%s  %s  %s", ws.Name, runs.SanitizeLine(ws.Status), ws.ID))
	p.Line(fmt.Sprintf("%s  %d vCPU  %d MiB memory  %d GiB disk", runs.SanitizeLine(ws.Tier), ws.VCPUs, ws.MemoryMiB, ws.DiskGiB))
	if len(ws.Agents) > 0 {
		p.Line("Agents: " + runs.SanitizeLine(strings.Join(ws.Agents, ", ")))
	}
	if ws.Reason != "" {
		p.Line("State: " + runs.SanitizeLine(ws.Reason))
	}
	if ws.GraceUntil != "" {
		p.Line("Grace period ends: " + runs.SanitizeLine(ws.GraceUntil))
	}
	return nil
}

func changeWorkspace(ctx context.Context, a *app, action string, o workspaceOptions, ws api.Workspace) error {
	message := "Restart workspace " + ws.Name + " (" + ws.ID + ") and interrupt its processes"
	result := "restarting"
	if action == "rm" {
		message = "Permanently delete " + ws.Name + " (" + ws.ID + "), including its data and backups, cancel its runs and disable its automations"
		result = "deleted"
	}
	if !o.dry {
		if err := cloudConfirm(a, o.yes, message+"?"); err != nil {
			return err
		}
		var err error
		if action == "rm" {
			err = a.client.DeleteWorkspace(ctx, ws)
		} else {
			err = a.client.RestartWorkspace(ctx, ws)
		}
		if err != nil {
			return err
		}
	}
	if a.p.JSONMode() {
		return a.p.JSON(map[string]any{"action": action, "workspace_uuid": ws.ID, "name": ws.Name, "dry_run": o.dry, "impact": message})
	}
	if o.dry {
		a.p.Line("Preview: " + message + ". No changes made.")
	} else {
		a.p.Line(ws.Name + ": " + result)
	}
	return nil
}
