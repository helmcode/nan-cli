package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/build"
	catalog "github.com/helmcode/nan-cli/internal/models"
	"github.com/helmcode/nan-cli/internal/session"
	"github.com/helmcode/nan-cli/internal/tools"
	"github.com/helmcode/nan-cli/internal/ui"
)

// saveKeyHint is how to save a missing API key without it passing through a
// chat or a shell history: whoever reads it may be an agent.
const saveKeyHint = "copy yours from https://cloud.nan.builders and save it from your own terminal with nan auth login --api-token " +
	"(it asks for the key and hides it). Never paste a key into a chat"

var errNoAPIKey = errors.New("no API key on this machine: " + saveKeyHint + ". Scripts can pipe it into --key -")

func newSetupCmd(get func() *app) *cobra.Command {
	var apiKey string
	var all bool
	var toolName string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Point the coding tools on this machine at NaN",
		Long: "Point the coding tools on this machine at NaN: " + tools.List() + ".\n\n" +
			"This needs your inference API key. Signing in and reading your usage\n" +
			"with nan metrics usage do not need setup.\n\n" +
			"Paste your API key - from cloud.nan.builders - and this writes it into the\n" +
			"tools you pick. Only installed tools are offered, only NaN's part of each\n" +
			"config is touched, and unticking a tool takes NaN back out of it.\n\n" +
			"The key is checked against the cluster before anything is written, so a\n" +
			"mistyped one is caught here rather than as a 401 inside every tool.\n\n" +
			"With --tool NAME, configure only that one tool. The rest of the tools and\n" +
			"the saved selection are left exactly as they are.\n\n" +
			"With --all, configure every supported tool installed on this machine,\n" +
			"without asking.\n\n" +
			"With --dry-run, which needs --tool, show what would be written without\n" +
			"changing anything:\n\n" +
			"  nan setup --tool codex --dry-run\n\n" +
			"For a machine with nobody at the keyboard:\n\n" +
			"  echo \"$NAN_API_KEY\" | nan setup --key - --all\n" +
			"  echo \"$NAN_API_KEY\" | nan setup --key - --tool Codex\n\n" +
			"Guide: " + installGuideURL + "\n",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("tool") {
				if strings.TrimSpace(toolName) == "" {
					return fmt.Errorf("--tool needs a tool name. Supported: %s", tools.List())
				}
				return runSetupTool(cmd.Context(), get(), apiKey, cmd.Flags().Changed("key"), toolName, dryRun)
			}
			if dryRun {
				return fmt.Errorf("--dry-run requires --tool")
			}
			return runSetup(cmd.Context(), get(), apiKey, all)
		},
	}
	cmd.Flags().StringVar(&apiKey, "key", "",
		`the API key to write ("-" reads it from stdin, keeping it out of your shell history)`)
	cmd.Flags().BoolVar(&all, "all", false, "configure every installed tool without asking")
	cmd.Flags().StringVar(&toolName, "tool", "", "configure only this tool (e.g. Codex, Pi, \"Factory AI\")")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be written without changing anything")
	cmd.MarkFlagsMutuallyExclusive("all", "tool")
	cmd.AddCommand(newSetupStatusCmd(get), newSetupRemoveCmd(get))
	return cmd
}

func runSetup(ctx context.Context, a *app, apiKey string, all bool) error {
	p := a.p

	// The key, from the flag, from what is already saved, or from a prompt.
	if apiKey != "" {
		var err error
		if apiKey, err = flagValue(apiKey); err != nil {
			return err
		}
	}
	if apiKey == "" {
		apiKey = a.session.APIKey
	}
	if apiKey == "" {
		if !p.Interactive() {
			return errNoAPIKey
		}
		var err error
		if apiKey, err = askAPIKey(ctx); err != nil {
			return err
		}
	}

	// Checked before a byte is written. A key that fails here is one
	// message; the same key written into five configs is five tools that
	// start, answer, and fail deep into a session.
	// Only a refusal stops it. A cluster that cannot be reached, or answers
	// with its own trouble, says nothing about the key: refusing then would
	// leave somebody offline unable to set up at all, and the dashboard's
	// Setup lets it through for the same reason.
	served, err := api.ListModels(ctx, apiKey)
	checked := "Key accepted by the cluster · " + fmt.Sprintf("%d models", len(served))
	switch {
	case errors.Is(err, api.ErrKeyRefused):
		return fmt.Errorf("the cluster refused this key - %w", err)
	case err != nil:
		p.Warn("Could not check the key (%v): it is used as it is.", err)
		checked = "Key not checked"
	}

	installed := tools.Installed(tools.Detect())
	if len(installed) == 0 {
		a.session.APIKey = apiKey
		if err := session.Save(a.session); err != nil {
			return err
		}
		p.Success("%s. Saved.", checked)
		p.Note("None of %s is installed on this machine yet.", tools.List())
		return nil
	}

	chosen, err := pickTools(ctx, a, installed, all)
	if err != nil {
		return err
	}

	// What is written is the member's own list, read before the first byte.
	// Without one nothing is written: a config made of guesses is a tool that
	// offers a model and answers 403. The key is still kept, so the next run
	// only has to repeat this step.
	cat, err := catalog.Load(ctx, a.client, apiKey)
	if err != nil {
		a.session.APIKey = apiKey
		if serr := session.Save(a.session); serr != nil {
			return serr
		}
		return fmt.Errorf("nothing was written: %s (key saved; run nan setup again)", describeCatalogueError(err))
	}

	result := tools.Apply(apiKey, chosen, cat)

	a.session.APIKey = apiKey
	a.session.EnabledTools = chosen
	if err := session.Save(a.session); err != nil {
		return err
	}

	p.Success("%s  ·  %s", checked, result.Summary())
	if len(result.Written) > 0 {
		p.Section("now open them")
		steps := map[string]tools.Tool{}
		for _, t := range tools.Registry() {
			steps[t.Name] = t
		}
		rows := make([][2]string, 0, len(result.Written))
		for _, name := range result.Written {
			step := result.StepFor(steps[name])
			rows = append(rows, [2]string{ui.Mono(step.Open), step.Next})
		}
		p.KV(rows)
		p.Blank()
	}
	for _, f := range result.Failed {
		p.Warn("%s: %s", f.Tool, f.FirstLine())
	}
	if len(result.Failed) > 0 {
		p.Note("The rest went in. Its page on nan.builders has the manual steps.")
		return fmt.Errorf("%d tool(s) could not be configured", len(result.Failed))
	}
	return nil
}

// findTool looks up a tool by name, ignoring case and surrounding spaces.
func findTool(name string) (tools.Tool, bool) {
	name = strings.TrimSpace(name)
	for _, t := range tools.Registry() {
		if strings.EqualFold(t.Name, name) {
			return t, true
		}
	}
	return tools.Tool{}, false
}

// runSetupTool configures one named tool and nothing else: every other
// tool's config, and the saved selection of tools, stay as they are. With
// dryRun it does every check and shows the plan, and writes nothing.
//
// Stricter than runSetup on purpose, because it is meant for scripts: the
// key has to be checked and the model list read, both from the key's own
// /models in one request, or nothing happens. There is no prompt, no
// fallback to the saved key when --key was given, and no fallback to the
// platform's list.
func runSetupTool(ctx context.Context, a *app, apiKey string, keyGiven bool, toolName string, dryRun bool) error {
	p := a.p

	// The name is not echoed back: it came from a terminal and may carry
	// anything.
	target, ok := findTool(toolName)
	if !ok {
		return fmt.Errorf("not a supported tool. Supported: %s", tools.List())
	}
	var status tools.Status
	for _, st := range tools.Detect() {
		if st.Name == target.Name {
			status = st
			break
		}
	}
	if !status.Installed {
		return fmt.Errorf("%s is not installed on this machine", target.Name)
	}

	if keyGiven {
		var err error
		if apiKey, err = flagValue(apiKey); err != nil {
			return err
		}
		if apiKey == "" {
			return fmt.Errorf("--key is empty - pass the key, or \"--key -\" to read it from stdin")
		}
	} else if apiKey = a.session.APIKey; apiKey == "" {
		return errNoAPIKey
	}
	// The saved key is the one every configured tool shares. Writing another
	// into one tool would split them, and saving it would change the rest
	// behind the member's back.
	if saved := a.session.APIKey; saved != "" && saved != apiKey {
		return fmt.Errorf("this is not the key saved on this machine, which the other tools use - run %s setup --all to switch every tool to it", build.Name)
	}

	// One request both checks the key and lists what it can call. Any
	// failure stops here, in our words: a remote's own error text is not
	// passed on.
	served, err := api.ListModels(ctx, apiKey)
	switch {
	case errors.Is(err, api.ErrKeyRefused):
		return fmt.Errorf("the cluster refused this key - nothing was written")
	case err != nil:
		return fmt.Errorf("nothing was written: could not check the key with the cluster - check your connection and run it again")
	}
	cat := catalog.FromAPI(served)
	if len(cat) == 0 {
		return fmt.Errorf("nothing was written: %s", describeCatalogueError(catalog.ErrNoModels))
	}
	checked := fmt.Sprintf("Key accepted by the cluster · %d models", len(cat))

	if dryRun {
		if p.JSONMode() {
			return p.JSON(map[string]any{
				"dry_run":    true,
				"tool":       target.Name,
				"config":     target.ConfigPath,
				"configured": status.Configured,
				"key_saved":  a.session.APIKey != "",
				"models":     len(cat),
			})
		}
		p.Section("dry run")
		p.KV([][2]string{
			{"Tool", target.Name},
			{"Config", ui.Mono(ui.HomePath(target.ConfigPath))},
			{"Key", checked},
		})
		p.Note("Nothing was written (--dry-run).")
		p.Blank()
		return nil
	}

	if err := status.Apply(apiKey, cat); err != nil {
		return fmt.Errorf("%s could not be configured: %s", target.Name, tools.Failure{Tool: target.Name, Err: err}.FirstLine())
	}

	// Only what this run changes: a first key, and the tool ticked if it had
	// been unticked. A tool missing from the selection already counts as
	// ticked, so the rest of it is left exactly as it was.
	save := a.session.APIKey == ""
	a.session.APIKey = apiKey
	if !tools.Enabled(a.session.EnabledTools, target.Name) {
		a.session.EnabledTools[target.Name] = true
		save = true
	}
	if save {
		if err := session.Save(a.session); err != nil {
			return err
		}
	}

	p.Success("%s  ·  %s configured", checked, target.Name)
	p.KV([][2]string{{ui.Mono(target.Open), target.NextStep}})
	p.Blank()
	return nil
}

func askAPIKey(ctx context.Context) (string, error) {
	var key string
	form := ui.NewForm(huh.NewGroup(
		huh.NewInput().
			Title("Your NaN API key").
			Description("Copy it from cloud.nan.builders. It is checked against the cluster before anything is written.").
			Placeholder("paste your NaN API key here").
			// Dots, not the key: a terminal is shared and screenshotted.
			EchoMode(huh.EchoModePassword).
			Value(&key).
			Validate(func(v string) error {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("paste the key")
				}
				return nil
			}),
	))

	if err := form.RunWithContext(ctx); err != nil {
		if errorsIsUserAbort(err) {
			return "", fmt.Errorf("cancelled")
		}
		return "", err
	}
	return strings.TrimSpace(key), nil
}

// pickTools asks which tools to configure, or takes every installed one when
// there is nobody to ask and --all was passed.
func pickTools(ctx context.Context, a *app, installed []tools.Status, all bool) (map[string]bool, error) {
	if all || !a.p.Interactive() {
		if !all {
			return nil, fmt.Errorf("there is nobody here to ask which tools - pass --all to configure every installed one")
		}
		chosen := map[string]bool{}
		for _, st := range installed {
			chosen[st.Name] = true
		}
		return chosen, nil
	}

	options := make([]huh.Option[string], 0, len(installed))
	selected := make([]string, 0, len(installed))
	for _, st := range installed {
		label := st.Name
		if st.Configured {
			label += " · configured with NaN"
		}
		on := tools.Enabled(a.session.EnabledTools, st.Name)
		options = append(options, huh.NewOption(label, st.Name).Selected(on))
		if on {
			selected = append(selected, st.Name)
		}
	}

	// A Picker rather than a bare MultiSelect, which shows no options at all
	// under a description - see ui.Picker.
	form := ui.NewForm(huh.NewGroup(
		ui.NewPicker(
			"Which tools should use NaN?",
			"Only the tools installed here are listed. Unticking one takes NaN back out of its config.",
			options,
		).Value(&selected),
	))

	if err := form.RunWithContext(ctx); err != nil {
		if errorsIsUserAbort(err) {
			return nil, fmt.Errorf("cancelled")
		}
		return nil, err
	}

	// Every installed tool, ticked or not: one missing from the map counts as
	// ticked, so an untick has to be written down to stick.
	chosen := make(map[string]bool, len(installed))
	for _, st := range installed {
		chosen[st.Name] = false
	}
	for _, name := range selected {
		chosen[name] = true
	}
	return chosen, nil
}

func newSetupStatusCmd(get func() *app) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "What is configured on this machine",
		Long: "What is configured on this machine: whether there is an API key, and\n" +
			"which tools are pointed at NaN.\n\n" +
			"Reads nothing over the network, so it works with no connection and\n" +
			"without being signed in.\n",
		RunE: func(_ *cobra.Command, _ []string) error {
			a := get()
			detected := tools.Detect()

			if a.p.JSONMode() {
				out := make([]map[string]any, 0, len(detected))
				for _, st := range detected {
					out = append(out, map[string]any{
						"tool": st.Name, "installed": st.Installed,
						"configured": st.Configured, "config": st.ConfigPath,
					})
				}
				return a.p.JSON(map[string]any{"hasKey": a.session.APIKey != "", "tools": out})
			}

			a.p.Section("your api key")
			if a.session.APIKey == "" {
				a.p.Note("No key on this machine. Run: %s setup", build.Name)
			} else {
				a.p.KV([][2]string{
					{"Key", ui.Mono(ui.Fingerprint(a.session.APIKey))},
					{"Endpoint", ui.Mono(api.InferenceURL())},
				})
			}

			a.p.Section("tools on this machine")
			rows := make([][]string, 0, len(detected))
			for _, st := range detected {
				status := ui.Faint("not installed")
				switch {
				case st.Configured:
					status = ui.Tag("nan", ui.TagOK)
				case st.Installed:
					status = ui.Faint("not configured")
				}
				rows = append(rows, []string{ui.Value(st.Name), status, ui.Faint(ui.HomePath(st.ConfigPath))})
			}
			a.p.Table(ui.Table{Columns: []ui.Column{
				{Title: "tool", Max: 18}, {Title: "status"}, {Title: "config", Max: 50},
			}, Rows: rows}, "No supported tools found.")
			a.p.Blank()
			return nil
		},
	}
}

func newSetupRemoveCmd(get func() *app) *cobra.Command {
	return &cobra.Command{
		Use:   "remove",
		Short: "Take NaN back out of every tool",
		Long: "Take NaN back out of every tool, and forget the key here.\n\n" +
			"Only our section of each config is removed; everything else in those\n" +
			"files is left exactly as it was.\n",
		RunE: func(_ *cobra.Command, _ []string) error {
			a := get()
			removed, failed := tools.RemoveAll()

			a.session.APIKey = ""
			a.session.EnabledTools = nil
			// A machine that never had a session keeps not having one: an
			// empty file written here would read as a sign-in that expired.
			if _, statErr := os.Stat(session.Path()); statErr == nil {
				if err := session.Save(a.session); err != nil {
					return err
				}
			}

			if len(removed) > 0 {
				a.p.Success("Removed the key from %s.", strings.Join(removed, ", "))
			} else {
				a.p.Note("No tool on this machine was using it.")
			}
			for _, f := range failed {
				a.p.Warn("%s: %s", f.Tool, f.FirstLine())
			}
			if len(failed) > 0 {
				return fmt.Errorf("the key is still in %d tool(s)", len(failed))
			}
			return nil
		},
	}
}

// describeCatalogueError is the reason no model list could be had, in words
// rather than a Go network error, with the next step.
func describeCatalogueError(err error) string {
	if errors.Is(err, catalog.ErrNoModels) {
		return "your account lists no models yet - check your plan at cloud.nan.builders"
	}
	return "could not read the models your account can use - check your connection"
}
