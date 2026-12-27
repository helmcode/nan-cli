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
		Long: "nan.builders from the terminal: your account, your usage, the coding tools\n" +
			"on this machine, and agent runs in your workspaces.\n\n" +
			"Run it with no arguments for the dashboard; run a subcommand to get one\n" +
			"answer and your shell back.\n\n" +
			"Examples:\n" +
			"  nan                        open the dashboard\n" +
			"  nan update                 install the latest stable release\n" +
			"  nan auth status --json     check whether you are signed in\n" +
			"  nan auth login             sign in through your browser\n" +
			"  nan setup                  point the coding tools here at NaN\n" +
			"  nan run \"review PR 42\"     run an agent in your workspace\n" +
			"  nan runs ls                your recent runs\n\n" +
			"Getting access, for you or for an agent working for you:\n" +
			"  1. nan auth status --json\n" +
			"     Is there a session already? \"active\" needs no new sign-in, and\n" +
			"     \"unverified\" is a connection problem: try again later.\n" +
			"  2. nan auth login\n" +
			"     Only when it is \"missing\", \"expired\" or \"unreadable\". You approve it\n" +
			"     in your browser.\n" +
			"  3. nan setup --tool codex --dry-run\n" +
			"     Checks the saved API key and shows what would change, changing nothing.\n" +
			"Keep keys, tokens, codes and sign-in links out of any chat.\n\n" +
			"Steps 1 and 3 need v0.2.17 or later: see nan --version. To know whether\n" +
			"this version can pin an account, try nan config --help.\n" +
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
		if dry, err := cmd.Flags().GetBool("dry-run"); err == nil && dry {
			return false
		}
	}
	return true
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
