package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

const appNameWarning = "Use a fresh name. Reusing an app name in a Space may inherit environment variables from an earlier deployment."

func newDeployCmd(get func() *app) *cobra.Command {
	var change appChange
	var spec api.AppCreate
	var space string
	var worker bool
	cmd := &cobra.Command{
		Use: "deploy [APP]", Short: "Deploy a GitHub repository to a Space or rebuild an existing app",
		Long: `Run nan auth login and connect GitHub in the NaN portal first.

Create with nan deploy --space SLUG inside a GitHub checkout. This reads the
origin and current branch, then builds the pushed source from GitHub. Local
changes are never uploaded. Alternatively, specify --repo OWNER/REPO and
optionally --branch (default main). Apps are public unless you pass --worker.
Use a fresh name to avoid inheriting variables from a deleted app.
Automatic deployments require the exact GitHub repository and branch names.

To rebuild an existing app from its saved settings, pass its name or ID
instead of creation flags. A successful request does not mean the build
has finished. Check nan apps builds APP and nan apps show APP.`,
		Example: `  nan deploy --space demo --dry-run
  nan deploy --space demo --repo example/web --name api --port 8080
  nan deploy web --space demo --yes --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := get()
			if len(args) == 1 {
				var extra bool
				cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
					if f.Changed && f.Name != "space" && f.Name != "yes" && f.Name != "dry-run" {
						extra = true
					}
				})
				if extra {
					return usageErrorf("redeploy uses saved settings, omit creation flags or omit APP to create a new app")
				}
				item, err := resolveApp(cmd, a, space, args[0])
				if err != nil {
					return err
				}
				return change.apply(cmd.Context(), a, item, "redeploy")
			}
			if err := cloudSession(a); err != nil {
				return err
			}
			if space == "" {
				return usageErrorf("provide --space SLUG to create an app or pass an existing app name or ID to redeploy")
			}
			plan := spec
			plan.Exposed = !worker
			plan.Persistent = plan.PersistSize != ""
			if err := prepareDeploy(cmd, &plan); err != nil {
				return err
			}
			return change.create(cmd.Context(), a, space, plan, cmd.Flags().Changed("dockerfile"))
		},
	}
	f := cmd.Flags()
	f.StringVar(&space, "space", "", "Target Space slug or ID (required to create)")
	f.StringVar(&spec.Name, "name", "", "App name, defaults to the lowercase repository name")
	f.StringVar(&spec.RepoFullName, "repo", "", "Use GitHub OWNER/REPO, defaults to the current repository's origin")
	f.Int64Var(&spec.InstallationID, "installation-id", 0, "Choose a linked GitHub installation if more than one matches")
	f.StringVar(&spec.Branch, "branch", "", "Choose the GitHub branch or tag (current branch locally, main with --repo)")
	f.StringVar(&spec.BuildContext, "context", ".", "Build directory relative to the repository root")
	f.StringVar(&spec.DockerfilePath, "dockerfile", "Dockerfile", "Dockerfile relative to the build context")
	f.IntVar(&spec.ContainerPort, "port", 3000, "Application port")
	f.IntVar(&spec.Replicas, "replicas", 1, "Replica count (1-3)")
	f.StringVar(&spec.CPU, "cpu", "", "Set CPU per replica, for example 250m or 1")
	f.StringVar(&spec.Memory, "memory", "", "Memory per replica, for example 512Mi or 1Gi")
	f.StringVar(&spec.PersistSize, "storage", "", "Enable a persistent disk at /data, for example 1Gi")
	f.BoolVar(&worker, "worker", false, "Run without a public endpoint")
	f.BoolVar(&spec.AutoDeploy, "auto-deploy", false, "Deploy pushes to this branch (exact GitHub names required, no tags)")
	change.flags(cmd)
	return guardCloudFlags(cmd)
}

var (
	appRepository = regexp.MustCompile(`^[A-Za-z0-9_-]{1,39}/[A-Za-z0-9_.-]{1,100}$`)
	appCPU        = regexp.MustCompile(`^[1-9][0-9]*m?$`)
	appSize       = regexp.MustCompile(`^[1-9][0-9]*(\.[0-9]+)?(Ki|Mi|Gi|Ti)$`)
)

func prepareDeploy(cmd *cobra.Command, spec *api.AppCreate) error {
	changed := cmd.Flags().Changed
	if !changed("repo") {
		origin, err := exec.CommandContext(cmd.Context(), "git", "config", "--local", "--get", "remote.origin.url").Output()
		if err == nil {
			for _, prefix := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
				if repo, ok := strings.CutPrefix(strings.TrimRight(string(origin), "\r\n"), prefix); ok {
					spec.RepoFullName = strings.TrimSuffix(repo, ".git")
					break
				}
			}
		}
	}
	_, repo, _ := strings.Cut(spec.RepoFullName, "/")
	if !appRepository.MatchString(spec.RepoFullName) || repo == "." || repo == ".." {
		return usageErrorf("provide --repo OWNER/REPO or use a checkout with a GitHub origin")
	}
	if !changed("name") {
		spec.Name = strings.ToLower(repo)
	}
	if !changed("branch") {
		spec.Branch = "main"
		if !changed("repo") {
			// --short can return heads/main when a tag is also called main.
			ref, err := exec.CommandContext(cmd.Context(), "git", "symbolic-ref", "--quiet", "HEAD").Output()
			branch, local := strings.CutPrefix(strings.TrimRight(string(ref), "\r\n"), "refs/heads/")
			if err != nil || !local {
				return usageErrorf("could not determine the current branch, use --branch")
			}
			spec.Branch = branch
		}
	}
	switch {
	case !api.ValidAppName(spec.Name):
		return usageErrorf("use --name with 1 to 40 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit")
	case strings.HasSuffix(spec.Name, "-build"):
		return usageErrorf("the suffix -build is reserved, choose another --name")
	case changed("installation-id") && spec.InstallationID <= 0:
		return usageErrorf("provide a positive --installation-id")
	case !validAppBranch(spec.Branch):
		return usageErrorf("provide a valid GitHub branch or tag with --branch")
	case !validBuildPath(spec.BuildContext) || !validBuildPath(spec.DockerfilePath) || spec.DockerfilePath == ".":
		return usageErrorf("use relative paths inside the repository for --context and --dockerfile")
	case spec.ContainerPort < 1 || spec.ContainerPort > 65535:
		return usageErrorf("use --port from 1 to 65535")
	case spec.Replicas < 1 || spec.Replicas > 3:
		return usageErrorf("choose 1 to 3 replicas")
	case changed("cpu") && !appCPU.MatchString(spec.CPU):
		return usageErrorf("use positive cores or millicores for --cpu, for example 1 or 250m")
	case changed("memory") && !appSize.MatchString(spec.Memory), changed("storage") && !appSize.MatchString(spec.PersistSize):
		return usageErrorf("use a positive size for --memory and --storage, for example 512Mi or 1Gi")
	}
	return nil
}

func validAppBranch(branch string) bool {
	if len(branch) > 255 || branch == "" || branch == "@" || strings.HasPrefix(branch, "-") || strings.HasSuffix(branch, ".") ||
		strings.ContainsAny(branch, " ~^:?*[\\%\t\n") || strings.Contains(branch, "..") || strings.Contains(branch, "@{") || runs.SanitizeLine(branch) != branch {
		return false
	}
	for part := range strings.SplitSeq(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validBuildPath(s string) bool {
	if s == "" || strings.TrimSpace(s) != s || path.IsAbs(s) || strings.ContainsAny(s, "\\:\t\n") || runs.SanitizeLine(s) != s {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// Check the target and any conflicting legacy name before a build or a
// change to its inputs. An ID of zero is a request to create a new app.
func checkAppBuild(ctx context.Context, a *app, spaceID, id int64, name string) error {
	apps, err := a.client.ListApps(ctx, spaceID)
	if err != nil {
		return err
	}
	found := false
	for _, existing := range apps {
		if existing.Name == name+"-build" {
			return usageErrorf("this name conflicts with a legacy app in this Space, choose a fresh name or contact support")
		}
		if existing.Name == name {
			if id == 0 {
				return usageErrorf("that app already exists in this Space, use nan deploy %d to rebuild it or choose another --name", existing.ID)
			}
			if existing.ID != id {
				return usageErrorf("the app has changed, check nan apps ls before retrying")
			}
			found = true
		}
	}
	if id != 0 && !found {
		return usageErrorf("the app is no longer listed in this Space, check nan apps ls")
	}
	return nil
}

func (ch appChange) create(ctx context.Context, a *app, space string, spec api.AppCreate, explicitDockerfile bool) error {
	target, err := a.client.ResolveSpace(ctx, space)
	if err != nil {
		return err
	}
	if target.Status != "active" {
		return usageErrorf("choose an active Space before deploying")
	}
	spec.SpaceID = target.ID
	spec.InstallationID, err = a.client.AppInstallation(ctx, spec.RepoFullName, spec.InstallationID)
	if err != nil {
		return err
	}
	if err := checkAppBuild(ctx, a, target.ID, 0, spec.Name); err != nil {
		return err
	}
	if spec.AutoDeploy {
		if err := a.client.CheckAutoDeploy(ctx, spec); err != nil {
			return err
		}
	}

	// A failed first build can still leave an app registered. Check that the
	// linked installation can read the pushed ref before creating anything.
	var files []string
	endpoint := fmt.Sprintf("/api/github/installations/%d/repos/%s/dockerfiles?ref=%s", spec.InstallationID, spec.RepoFullName, url.QueryEscape(spec.Branch))
	if err := a.client.CloudJSON(ctx, http.MethodGet, endpoint, nil, &files); err != nil {
		return fmt.Errorf("check repository access and the pushed branch or tag: %w", err)
	}
	if !explicitDockerfile && !slices.Contains(files, path.Join(spec.BuildContext, spec.DockerfilePath)) {
		return usageErrorf("no default Dockerfile found on GitHub in the build context, check --context or specify --dockerfile")
	}
	mode := "public app"
	if !spec.Exposed {
		mode = "private worker"
	}
	description := fmt.Sprintf("create %s %s in Space %s (ID %d) from %s at %s", mode, spec.Name, target.Slug, target.ID, spec.RepoFullName, spec.Branch)
	if spec.AutoDeploy {
		description += " and automatically deploy pushes to this exact branch"
	}
	if ch.dryRun && a.p.JSONMode() {
		return a.p.JSON(struct {
			Action  string        `json:"action"`
			DryRun  bool          `json:"dry_run"`
			Request api.AppCreate `json:"request"`
			Warning string        `json:"warning"`
		}{"create", true, spec, appNameWarning})
	}
	if ch.dryRun || (!ch.yes && !a.p.JSONMode() && a.p.Interactive()) {
		a.p.Line("Would " + description + ".")
		a.p.Line(appNameWarning)
		a.p.Line(fmt.Sprintf("Context %s, Dockerfile %s, port %d, replicas %d, automatic deploys %t", spec.BuildContext, spec.DockerfilePath, spec.ContainerPort, spec.Replicas, spec.AutoDeploy))
		if spec.CPU != "" {
			a.p.Line("CPU per replica " + spec.CPU)
		}
		if spec.Memory != "" {
			a.p.Line("Memory per replica " + spec.Memory)
		}
		if spec.Persistent {
			a.p.Line("Persistent disk " + spec.PersistSize + " at /data")
		}
	}
	if ch.dryRun {
		return nil
	}
	if err := cloudConfirm(a, ch.yes, description+"?"); err != nil {
		return err
	}
	item, err := a.client.CreateApp(ctx, spec)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		return a.p.JSON(item)
	}
	a.p.Line(fmt.Sprintf("Created %s (ID %d), status %s.", item.Name, item.ID, runs.SanitizeLine(item.Status)))
	a.p.Line(fmt.Sprintf("Check the first build with nan apps builds %d and the app with nan apps show %d.", item.ID, item.ID))
	return nil
}
