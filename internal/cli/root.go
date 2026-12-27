// Package cli is the command tree: what `nan` does when it is given words,
// as opposed to the dashboard it opens when it is given none.
package cli

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/build"
	"github.com/helmcode/nan-cli/internal/pulse"
	"github.com/helmcode/nan-cli/internal/update"
)

// openDashboard is the dashboard. A variable so a test can tell whether a
// command line reached it.
var openDashboard = pulse.Run

// NewRootCmd builds the command tree.
//
// The account and setup commands are built here, fresh each time. The run
// commands (run, runs, automations, approvals, secrets) are declared once at
// package level with their flags, as they always were, and hung off each new
// root: their tests drive them through those declarations.
func NewRootCmd() *cobra.Command {
	var asJSON bool
	var noColor bool
	// dashboard is set when the run opened the dashboard, which says there
	// is an update in its own header.
	var dashboard bool
	var a *app

	// Lazily, and not only in PersistentPreRunE: cobra runs just the CLOSEST
	// PersistentPreRunE up the chain.
	get := func() *app {
		if a == nil {
			a = newApp(asJSON, noColor)
		}
		return a
	}

	root := &cobra.Command{
		Use:   build.Name,
		Short: "nan.builders cloud CLI",
		Long: "NaN account management CLI for nan.builders. Run nan for the dashboard.\n" +
			"If a terminal agent also uses the name nan, check the executable first.\n" +
			"\n" +
			"Check access before reading usage:\n" +
			"  nan auth status --json     check the saved session and available credentials\n" +
			"  nan metrics usage --json   read token usage with an active session\n" +
			"\n" +
			"Reuse an active session. If unverified, retry later. For missing, expired\n" +
			"or unreadable sessions, a person runs nan auth login and approves it in\n" +
			"the browser. Keep keys, tokens, codes and sign-in links out of chat.\n" +
			"\n" +
			"Optional tool setup (requires an inference API key):\n" +
			"  nan setup --tool codex --dry-run   validate the key and preview changes\n" +
			"Ask before writing settings. Reading usage does not require setup.\n" +
			"\n" +
			"More help:\n" +
			"  nan metrics usage --help   see what a command returns\n" +
			"  nan auth status --help     check credentials by operation\n" +
			"  nan config --help          pin this profile to one account (optional)\n" +
			"\n" +
			"Other examples:\n" +
			"  nan update                 install the latest stable release\n" +
			"  nan run \"review PR 42\"     run an agent in your workspace\n" +
			"  nan runs ls                your recent runs\n" +
			"\n" +
			"Guide: " + installGuideURL + "\n",

		// A failure is not a usage mistake. Printing the flag list under "your
		// session has expired" buries the one line that says what happened.
		SilenceUsage:  true,
		SilenceErrors: true,

		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// Read from the command that runs, not from this root's
			// variables: a package-level command keeps the --json and
			// --no-color it first inherited, bound to the root built first.
			if v, err := cmd.Flags().GetBool("json"); err == nil {
				asJSON = v
			}
			if v, err := cmd.Flags().GetBool("no-color"); err == nil {
				noColor = v
			}
			if LocalOnly(cmd) {
				a = &app{p: NewPrinter(asJSON, noColor)}
				return nil
			}
			if cmd.Flags().Lookup("dry-run") != nil && cmd.Flags().Lookup("yes") != nil {
				if err := cloudFlagValues(cmd); err != nil {
					return err
				}
			}
			a = newApp(asJSON, noColor)
			activeApp.Store(&get)
			return nil
		},

		RunE: func(cmd *cobra.Command, _ []string) error {
			// The dashboard is a live view, and a live view written to a
			// pipe is unreadable noise: anything that is not a terminal
			// gets the help instead, which says what can be asked for.
			if !a.p.Interactive() {
				return cmd.Help()
			}
			dashboard = true
			return openDashboard(cmd.Context(), a.client, a.session)
		},

		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			if checksForUpdate(cmd) && !LocalOnly(cmd) {
				noticeUpdate(cmd.Context(), a, dashboard)
			}
		},
	}

	// A mistyped flag IS a usage mistake, and the flag list is the answer to
	// it - which is the half SilenceUsage above would otherwise take away.
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		c.Println(c.UsageString())
		return &flagError{err: err}
	})

	root.PersistentFlags().BoolVar(&asJSON, "json", false,
		"print the platform's JSON instead of a rendering of it")
	root.PersistentFlags().BoolVar(&noColor, "no-color", false,
		"print without styling (NO_COLOR in the environment does the same)")

	// One line a script can parse (`nan --version | cut -d' ' -f2`), as it
	// has always been: a second line made that print two values. See
	// build.Line for why this is not the banner.
	root.Version = build.Version
	root.SetVersionTemplate(build.Line() + "\n")

	addAuthStatus.Do(func() { authCmd.AddCommand(newAuthStatusCmd(currentApp)) })
	root.AddCommand(
		authCmd,
		meCmd,
		metricsCmd,
		newSetupCmd(get),
		newConfigCmd(get),
		newGPUCmd(get),
		newAppsCmd(get),
		newDeployCmd(get),
		newUpdateCmd(update.Run),
		runCmd,
		runsCmd,
		automationsCmd,
		approvalsCmd,
		secretsCmd,
		notificationsCmd,
	)
	return root
}

// `nan auth status` hangs off the package-level authCmd, next to login and
// logout, so it is added once however many roots are built: adding it in
// every NewRootCmd left one status per root there, and cobra ran the first,
// bound to the app of an earlier root. It reads the app of the root that is
// running, which the root's PersistentPreRunE stores in activeApp.
var (
	addAuthStatus sync.Once
	activeApp     atomic.Pointer[func() *app]
)

// currentApp is the app of the root running a command now.
func currentApp() *app {
	if get := activeApp.Load(); get != nil {
		return (*get)()
	}
	return newApp(false, false)
}

// checksForUpdate reports whether a command ends with the update notice,
// which may ask for the latest release and save that it did. update says
// it itself; auth status is read only, and so is most of config, which a
// script reads; a setup preview (--dry-run) or one aimed at a single tool
// (--tool) must leave nothing behind.
func checksForUpdate(cmd *cobra.Command) bool {
	path := cmd.CommandPath()
	if path == build.Name+" config" || strings.HasPrefix(path, build.Name+" config ") {
		return false
	}
	switch path {
	case build.Name + " update", build.Name + " auth status":
		return false
	case build.Name + " setup":
		if cmd.Flags().Changed("tool") {
			return false
		}
	}
	dry, _ := cmd.Flags().GetBool("dry-run")
	return !dry
}

// ExitCode is how a failed command ends. `nan run` and `nan runs` have a
// documented table, and a script reads their codes: there anything that is
// not already an ExitError is cobra refusing the arguments - an unknown
// flag, a missing id, two flags that exclude each other - which is a usage
// error. Every other command exits 1.
func ExitCode(cmd *cobra.Command, err error) int {
	var exit *ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	if cmd != nil && cmd.Annotations[sysexitsAnnotation] != "" {
		return exitUsage
	}
	return 1
}

// Silent reports whether an error has nothing to print: `--detach` and a
// Ctrl-C that left a run going end with a code and no message.
func Silent(err error) bool {
	var exit *ExitError
	return errors.As(err, &exit) && exit.Err == nil
}
