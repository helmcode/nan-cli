package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/session"
)

func cloudSession(a *app) error {
	if !a.session.SignedIn() {
		return session.ErrNotLoggedIn
	}
	return nil
}

func cloudConfirm(a *app, yes bool, question string) error {
	question = runs.SanitizeLine(question)
	if !yes && (a.p.JSONMode() || !a.p.Interactive()) {
		return usageErrorf("%s. Pass --yes to confirm", strings.TrimRight(question, "?. "))
	}
	return confirm(&runsEnv{stderr: a.p.errOut}, yes, question)
}

// A missing option value can consume the next flag, silently turning a
// preview into a write. Reject this before invoking any resource command.
func cloudFlagValues(cmd *cobra.Command) error {
	var missing error
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if f.NoOptDefVal != "" {
			return
		}
		values := []string{f.Value.String()}
		if list, ok := f.Value.(pflag.SliceValue); ok {
			values = list.GetSlice()
		}
		for _, v := range values {
			if strings.HasPrefix(v, "--") {
				missing = usageErrorf("--%s needs a value before the next flag", f.Name)
			}
		}
	})
	return missing
}
