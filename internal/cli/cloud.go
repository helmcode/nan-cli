package cli

import (
	"errors"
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

// Check each assignment while parsing, including repeated flags. Looking at
// only the final value would miss --name --dry-run --name demo --yes.
func guardCloudFlags(c *cobra.Command) *cobra.Command {
	guard := func(f *pflag.Flag) {
		if _, ok := f.Value.(*cloudOption); !ok && (f.Value.Type() == "string" || f.Name == "dry-run") {
			f.Value = &cloudOption{Value: f.Value, flag: f}
		}
	}
	c.Flags().VisitAll(guard)
	c.PersistentFlags().VisitAll(guard)
	for _, child := range c.Commands() {
		guardCloudFlags(child)
	}
	return c
}

type cloudOption struct {
	pflag.Value
	flag *pflag.Flag
}

func (o *cloudOption) Set(value string) error {
	if strings.HasPrefix(value, "--") {
		return errors.New("provide a value before the next flag")
	}
	preview := o.flag.Name == "dry-run" && o.flag.Changed && o.String() == "true"
	if err := o.Value.Set(value); err != nil {
		return err
	}
	if preview && o.String() != "true" {
		return errors.New("cannot turn off an earlier --dry-run")
	}
	return nil
}
