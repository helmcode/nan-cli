package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/build"
	"github.com/helmcode/nan-cli/internal/ui"
	"github.com/helmcode/nan-cli/internal/update"
)

// After a command, one line when a newer release is out - what gh and most
// CLIs do - with the command that updates this copy.
//
// On stderr, and only to a person: never with --json, never into a pipe,
// never under a script. Asked for at most once a day (update.CheckEvery),
// and then with a short timeout, so a slow or missing endpoint costs a run
// a second at worst and usually nothing. The dashboard says the same in its
// own header, so it is not repeated when the dashboard was what ran.

// updateCheckTimeout bounds the one request this adds, on the days it adds one.
const updateCheckTimeout = 1500 * time.Millisecond

// noticeUpdate is run after every command.
func noticeUpdate(ctx context.Context, a *app, dashboard bool) {
	if a == nil || dashboard || a.p.JSONMode() || !a.p.Interactive() || !term.IsTerminal(os.Stderr.Fd()) {
		return
	}
	st := update.Load()
	if st.DueForCheck(time.Now()) {
		ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
		release, err := api.LatestRelease(ctx)
		cancel()
		recordCheck(&st, time.Now(), release, err)
		_ = st.Save()
	}
	if v := st.Available(); v != "" {
		_, _ = fmt.Fprintf(a.p.errOut, "\n%s%s %s\n%s%s\n", indent,
			ui.Accent(build.Name+" "+v+" is out"), ui.Faint("(you have "+build.Version+"). Update with:"),
			indent+"  ", ui.Value(update.Command()))
	}
}

// recordCheck notes that a check happened, whatever came of it: "nothing
// newer" is an answer, and so is a network that did not answer. Asking again
// on the next run would make every run pay for it, up to the timeout each on
// a machine that is offline. The newest release seen is kept when the check
// failed.
func recordCheck(st *update.State, now time.Time, release *api.Release, err error) {
	st.CheckedAt = now.UTC().Format(time.RFC3339)
	if err == nil && release != nil {
		st.Latest = release.Version
	}
}

func newUpdateCmd(run func(context.Context, bool) (update.Result, error)) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:     "update",
		Short:   "Update this copy of nan to the latest stable release",
		Long:    "Update this executable from github.com/helmcode/nan-cli after SHA-256 verification. Your login and settings are preserved. Use --check to preview and --json for machine-readable output.",
		Example: "  nan update\n  nan update --check\n  nan update --check --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			asJSON, _ := cmd.Flags().GetBool("json")
			if !asJSON && !check && term.IsTerminal(os.Stderr.Fd()) {
				cmd.PrintErrln("Checking for a newer release and installing it if available...")
			}
			result, err := run(cmd.Context(), check)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
			}
			switch {
			case result.Updated:
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Updated nan from %s to %s.\n", result.Current, result.Latest)
				if result.Backup != "" {
					cmd.PrintErrf("Windows kept the previous executable at %q. The next update will retry cleanup.\n", result.Backup)
				}
			case result.Available:
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "nan %s is available (installed %s). Install with %s\n", result.Latest, result.Current, update.Command())
			case result.Current != result.Latest:
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Installed nan %s (latest stable %s). No change.\n", result.Current, result.Latest)
			default:
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "nan %s is up to date.\n", result.Current)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "check for a new release without installing it")
	return cmd
}
