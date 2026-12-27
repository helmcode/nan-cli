package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/ui"
)

const appDeleteWarning = "Environment variables may survive deletion and be reused by an app with the same name. Remove runtime and build variables with nan apps env rm before deleting."

type appChange struct {
	dryRun, yes bool
}

func (ch *appChange) flags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&ch.dryRun, "dry-run", false, "Resolve the target and preview without changing it")
	cmd.Flags().BoolVar(&ch.yes, "yes", false, "Confirm the change (required with --json or without a terminal)")
}

func appSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return cmd.Help()
	}
	if cmd.Name() == "apps" && args[0] == "domains" {
		return usageErrorf("custom domain assignment is unavailable for apps, use nan apps show APP to see the NaN address")
	}
	return usageErrorf("choose a subcommand from %s --help", cmd.CommandPath())
}

func newAppsCmd(get func() *app) *cobra.Command {
	var space string
	cmd := &cobra.Command{
		Use: "apps", Short: "Inspect and manage apps in your Spaces",
		Long: `Sign in with nan auth login. Use an app ID or an exact name.
If a name occurs in more than one Space, pass --space or use the ID.
Run nan deploy --help to create an app or rebuild it from GitHub.`,
		Example: `  nan apps ls --space demo
  nan apps show web
  nan apps logs web --build 42
  nan apps rm web --space demo --dry-run`,
		Args: cobra.ArbitraryArgs, RunE: appSubcommand,
	}
	cmd.PersistentFlags().StringVar(&space, "space", "", "Limit to a Space slug or ID")
	list := &cobra.Command{
		Use: "ls", Aliases: []string{"list"}, Short: "List your apps", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a := get()
			spaceID, err := appSpace(cmd, a, space)
			if err != nil {
				return err
			}
			apps, err := a.client.ListApps(cmd.Context(), spaceID)
			if err != nil {
				return err
			}
			if a.p.JSONMode() {
				return a.p.JSON(apps)
			}
			table := ui.Table{Columns: []ui.Column{{Title: "ID"}, {Title: "APP"}, {Title: "SPACE ID"}, {Title: "STATUS"}, {Title: "REPOSITORY", DropBelow: 1}}}
			for _, item := range apps {
				table.Rows = append(table.Rows, []string{fmt.Sprint(item.ID), item.Name, fmt.Sprint(item.SpaceID), runs.SanitizeLine(item.Status), runs.SanitizeLine(item.RepoFullName)})
			}
			a.p.Table(table, "No apps found. Run nan deploy --help to create one.")
			return nil
		},
	}
	show := &cobra.Command{
		Use: "show APP", Short: "Show app settings, status and the expected public address", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := get()
			item, err := resolveApp(cmd, a, space, args[0])
			if err != nil {
				return err
			}
			url, err := a.client.AppAddress(cmd.Context(), item)
			if err != nil {
				return err
			}
			if a.p.JSONMode() {
				return a.p.JSON(struct {
					api.App
					URL string `json:"url,omitempty"`
				}{item, url})
			}
			if url == "" {
				url = "Worker (no inbound traffic)"
			}
			a.p.KV([][2]string{
				{"App", fmt.Sprintf("%s (ID %d)", item.Name, item.ID)},
				{"Space ID", fmt.Sprint(item.SpaceID)},
				{"Status", runs.SanitizeLine(item.Status)},
				{"Address", url},
				{"Repository", runs.SanitizeLine(item.RepoFullName)},
				{"Branch", runs.SanitizeLine(item.Branch)},
				{"Context", runs.SanitizeLine(item.BuildContext)},
				{"Dockerfile", runs.SanitizeLine(item.DockerfilePath)},
				{"Port", fmt.Sprint(item.ContainerPort)},
				{"Replicas", fmt.Sprint(item.Replicas)},
				{"Auto deploy", fmt.Sprint(item.AutoDeploy)},
				{"CPU", runs.SanitizeLine(item.CPU)},
				{"Memory", runs.SanitizeLine(item.Memory)},
				{"Persistent disk", runs.SanitizeLine(item.PersistSize)},
			})
			return nil
		},
	}
	builds := &cobra.Command{
		Use: "builds APP", Short: "Show recent builds and their IDs", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := get()
			item, err := resolveApp(cmd, a, space, args[0])
			if err != nil {
				return err
			}
			return appBuilds(cmd.Context(), a, item)
		},
	}
	var build int64
	logs := &cobra.Command{
		Use: "logs APP", Short: "Follow runtime or build logs until the stream ends or you interrupt it",
		Long: `Follow runtime logs or choose --build ID from nan apps builds APP.
Use --json for JSON Lines. Log content may include sensitive application output.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("build") && build <= 0 {
				return usageErrorf("use a positive build ID from nan apps builds APP")
			}
			a := get()
			item, err := resolveApp(cmd, a, space, args[0])
			if err != nil {
				return err
			}
			path := item.Path()
			if build > 0 {
				path += fmt.Sprintf("/builds/%d", build)
			}
			return cloudLogs(cmd.Context(), a, path+"/logs")
		},
	}
	logs.Flags().Int64Var(&build, "build", 0, "Follow the logs of this build ID")
	cmd.AddCommand(list, show, builds, logs, newAppsEnvCmd(get, &space))
	for _, spec := range []struct {
		use, short, action string
	}{
		{"restart APP", "Restart the running app with its current image", "restart"},
		{"rm APP", "Delete the app and its persistent data", "delete"},
	} {
		var ch appChange
		op := &cobra.Command{Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			a := get()
			item, err := resolveApp(cmd, a, space, args[0])
			if err != nil {
				return err
			}
			return ch.apply(cmd.Context(), a, item, spec.action)
		}}
		if spec.action == "delete" {
			op.Long = spec.short + ".\n" + appDeleteWarning
		}
		ch.flags(op)
		cmd.AddCommand(op)
	}
	return guardCloudFlags(cmd)
}

func appSpace(cmd *cobra.Command, a *app, space string) (int64, error) {
	if err := cloudSession(a); err != nil {
		return 0, err
	}
	if space == "" {
		if cmd.Flags().Changed("space") {
			return 0, usageErrorf("provide a Space slug or ID after --space")
		}
		return 0, nil
	}
	s, err := a.client.ResolveSpace(cmd.Context(), space)
	if err != nil {
		return 0, err
	}
	return s.ID, nil
}

func resolveApp(cmd *cobra.Command, a *app, space, ref string) (api.App, error) {
	spaceID, err := appSpace(cmd, a, space)
	if err != nil {
		return api.App{}, err
	}
	return a.client.ResolveApp(cmd.Context(), ref, spaceID)
}

func appBuilds(ctx context.Context, a *app, item api.App) error {
	var builds []api.AppBuild
	if err := a.client.CloudJSON(ctx, http.MethodGet, item.Path()+"/builds", nil, &builds); err != nil {
		return err
	}
	table := ui.Table{Columns: []ui.Column{{Title: "ID"}, {Title: "STATUS"}, {Title: "COMMIT"}, {Title: "STARTED", DropBelow: 1}}}
	for _, b := range builds {
		if b.ID <= 0 || b.AppID != item.ID {
			return errors.New("unexpected build for this app")
		}
		table.Rows = append(table.Rows, []string{strconv.FormatInt(b.ID, 10), runs.SanitizeLine(b.Status), runs.Truncate(runs.SanitizeLine(b.CommitSHA), 12), runs.SanitizeLine(b.StartedAt)})
	}
	if a.p.JSONMode() {
		return a.p.JSON(builds)
	}
	a.p.Table(table, "No builds yet. If one does not appear, retry with nan deploy "+fmt.Sprint(item.ID)+".")
	return nil
}

type appAction struct {
	Action                string `json:"action"`
	DryRun                bool   `json:"dry_run"`
	ID                    int64  `json:"id"`
	Name                  string `json:"name"`
	SpaceID               int64  `json:"spaceId"`
	Scope                 string `json:"scope,omitempty"`
	Variable              string `json:"variable,omitempty"`
	DeletesPersistentData bool   `json:"deletes_persistent_data,omitempty"`
	RepoFullName          string `json:"repoFullName,omitempty"`
	Branch                string `json:"branch,omitempty"`
	Warning               string `json:"warning,omitempty"`
}

func (op appAction) confirm(a *app, yes bool, description string) error {
	if op.Warning != "" {
		description = op.Warning + " " + description
	}
	return cloudConfirm(a, yes, description+"?")
}

func (op appAction) result(a *app, description string) error {
	if a.p.JSONMode() {
		return a.p.JSON(op)
	}
	if op.Warning != "" {
		a.p.Line(op.Warning)
	}
	if op.DryRun {
		a.p.Line("Would " + description + ". No changes made.")
	} else {
		a.p.Line("Request accepted to " + description + ".")
	}
	return nil
}

func (ch appChange) apply(ctx context.Context, a *app, item api.App, action string) error {
	op := appAction{Action: action, DryRun: ch.dryRun, ID: item.ID, Name: item.Name, SpaceID: item.SpaceID}
	method, path := http.MethodPost, item.Path()
	description := fmt.Sprintf("%s %s (ID %d, Space %d)", action, item.Name, item.ID, item.SpaceID)
	switch action {
	case "delete":
		method = http.MethodDelete
		op.DeletesPersistentData = true
		op.Warning = appDeleteWarning
		description += " and permanently remove any persistent disk"
	case "restart":
		path += "/restart"
	case "redeploy":
		if err := checkAppBuild(ctx, a, item.SpaceID, item.ID, item.Name); err != nil {
			return err
		}
		path += "/deploy"
		op.RepoFullName, op.Branch = item.RepoFullName, item.Branch
		description += " from " + runs.SanitizeLine(item.RepoFullName) + " at " + runs.SanitizeLine(item.Branch)
	default:
		return errors.New("unknown app change")
	}
	if !ch.dryRun {
		if err := op.confirm(a, ch.yes, description); err != nil {
			return err
		}
		if err := a.client.CloudJSON(ctx, method, path, nil, nil); err != nil {
			return fmt.Errorf("check nan apps ls and any recent builds before retrying: %w", err)
		}
		if action == "delete" {
			op.Warning = "Environment variables may remain after deletion. Use a fresh name for the next app."
		}
	}
	return op.result(a, description)
}
