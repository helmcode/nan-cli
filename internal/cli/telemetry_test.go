package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
	"github.com/helmcode/nan-cli/internal/telemetry"
)

// telemetry.Commands is the list of names that may leave the machine. A
// command added or removed without it would go out as "unknown" or leave a
// stale name behind, so the tree and the list are compared here.
func TestTelemetryCommandsMatchTheTree(t *testing.T) {
	var tree []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		tree = append(tree, CommandName(c))
		for _, sub := range c.Commands() {
			// cobra adds these while a command runs, and earlier tests ran
			// some; they are reported as "unknown".
			if sub.Name() == "help" || sub.Name() == "completion" {
				continue
			}
			walk(sub)
		}
	}
	walk(rootCmd) // never a second NewRootCmd: it re-parents the package-level commands
	want := slices.Clone(telemetry.Commands)
	slices.Sort(tree)
	slices.Sort(want)
	if !slices.Equal(tree, want) {
		t.Errorf("command tree and telemetry.Commands differ:\ntree: %v\nlist: %v", tree, want)
	}
}

func TestCommandNameIsThePathWithoutArguments(t *testing.T) {
	root := rootCmd
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "root"},
		{[]string{"--version"}, "root"},
		{[]string{"runs", "show", "https://canary.example/x", "--json"}, "runs show"},
		{[]string{"automations", "triggers", "add", "sk-canary"}, "automations triggers add"},
	} {
		cmd, _, err := root.Find(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if got := CommandName(cmd); got != tc.want {
			t.Errorf("%v: CommandName = %q, want %q", tc.args, got, tc.want)
		}
	}
	if got := CommandName(nil); got != "unknown" {
		t.Errorf("CommandName(nil) = %q", got)
	}
	// cobra adds help and completion while the command runs.
	help := &cobra.Command{Use: "help"}
	(&cobra.Command{Use: "nan"}).AddCommand(help)
	if got := CommandName(help); got != "unknown" {
		t.Errorf("an unlisted command reads as %q", got)
	}
}

func TestErrorKindReadsTheErrorNotItsText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		want string
	}{
		{session.ErrNotLoggedIn, 1, "not_logged_in"},
		{fmt.Errorf("x: %w", api.ErrSessionExpired), 1, "session_expired"},
		{fmt.Errorf("%w: dial tcp", api.ErrUnreachable), 1, "unreachable"},
		{context.DeadlineExceeded, 1, "timeout"},
		{&ExitError{Code: exitTimedOut, Err: errors.New("timed out")}, exitTimedOut, "timeout"},
		{context.Canceled, 1, "cancelled"},
		{&ExitError{Code: exitInterrupted}, exitInterrupted, "cancelled"},
		{usageErrorf("bad flag https://canary.example"), exitUsage, "usage"},
		{exitf(exitAuth, "refused"), exitAuth, "auth"},
		{exitf(exitConfig, "no key"), exitConfig, "config"},
		{exitf(exitUnavailable, "down"), exitUnavailable, "unavailable"},
		{&api.Error{Status: 404, Message: "not found"}, 1, "api"},
		{&api.APIError{Status: 409, Code: "conflict"}, 1, "api"},
		{errors.New("sk-canary leaked into text"), 1, "other"},
	} {
		if got := ErrorKind(tc.err, tc.code); got != tc.want {
			t.Errorf("ErrorKind(%v, %d) = %q, want %q", tc.err, tc.code, got, tc.want)
		}
		if !slices.Contains(telemetry.ErrorKinds, ErrorKind(tc.err, tc.code)) {
			t.Errorf("%q is not in telemetry.ErrorKinds", ErrorKind(tc.err, tc.code))
		}
	}
}
