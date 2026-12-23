package cli

import (
	"testing"

	"github.com/spf13/cobra"
)

// newRootForTest builds a root for one test without leaking it into the
// tests that drive the package's shared rootCmd. NewRootCmd hangs the
// package-level commands (auth, me, run, ...) off the root it builds, so
// rootCmd gets them back when the test ends. And a command keeps the
// --json and --no-color it inherits first, so they are inherited from
// rootCmd before another root can lend its own, as in a real process,
// where rootCmd is the only root.
func newRootForTest(t *testing.T) *cobra.Command {
	t.Helper()
	var inherit func(*cobra.Command)
	inherit = func(c *cobra.Command) {
		_ = c.InheritedFlags()
		for _, sub := range c.Commands() {
			inherit(sub)
		}
	}
	inherit(rootCmd)
	t.Cleanup(func() {
		for _, c := range rootCmd.Commands() {
			rootCmd.RemoveCommand(c)
			rootCmd.AddCommand(c)
		}
	})
	return NewRootCmd()
}

// However many roots are built, auth has one status, one login and one
// logout: adding status in every NewRootCmd used to leave one per root, and
// cobra ran the first, bound to an earlier root's app.
func TestAuthStatusIsRegisteredOnce(t *testing.T) {
	roots := make([]*cobra.Command, 0, 3)
	for range 3 {
		roots = append(roots, newRootForTest(t))
	}
	for i, root := range roots {
		auth, _, err := root.Find([]string{"auth"})
		if err != nil {
			t.Fatalf("root %d: %v", i, err)
		}
		count := map[string]int{}
		for _, c := range auth.Commands() {
			count[c.Name()]++
		}
		for _, name := range []string{"status", "login", "logout"} {
			if count[name] != 1 {
				t.Errorf("root %d: %d %q commands under auth, want 1", i, count[name], name)
			}
		}
		login, _, err := root.Find([]string{"auth", "login"})
		if err != nil || login != loginCmd || login.Parent() != authCmd {
			t.Errorf("root %d: auth login is not loginCmd under authCmd: %v", i, err)
		}
		for _, f := range []string{"token", "no-browser", "api-token"} {
			if login.Flags().Lookup(f) == nil {
				t.Errorf("root %d: auth login lost --%s", i, f)
			}
		}
		logout, _, err := root.Find([]string{"auth", "logout"})
		if err != nil || logout != logoutCmd || logout.Flags().Lookup("keep-tools") == nil {
			t.Errorf("root %d: auth logout is not logoutCmd with --keep-tools: %v", i, err)
		}
	}
}

// auth status reads the app of the root that runs it, with that run's
// flags, not one built for an earlier root.
func TestAuthStatusUsesTheRunningRootsApp(t *testing.T) {
	fakeHome(t, "") // signed out: status asks nobody anything
	for _, tc := range []struct {
		args []string
		json bool
	}{
		{[]string{"auth", "status", "--json"}, true},
		{[]string{"auth", "status"}, false},
		{[]string{"--json", "auth", "status"}, true},
	} {
		root := newRootForTest(t)
		// What a new process starts with: pflag keeps a value parsed by an
		// earlier Execute, and status is a package-level command.
		resetCommandFlags(root)
		root.SetArgs(tc.args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got := currentApp().p.JSONMode(); got != tc.json {
			t.Errorf("%v ran with JSON mode %v, want %v", tc.args, got, tc.json)
		}
	}
}

// The update notice can ask for the latest release and save that it did:
// read-only status, setup previews and single-tool setup skip it.
func TestChecksForUpdate(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"update"}, false},
		{[]string{"auth", "status"}, false},
		{[]string{"auth", "status", "--json"}, false},
		{[]string{"setup", "--tool", "codex", "--dry-run"}, false},
		{[]string{"setup", "--tool", "codex"}, false},
		{[]string{"setup", "--dry-run"}, false},
		{[]string{"config"}, false},
		{[]string{"config", "get", "account"}, false},
		{[]string{"config", "inspect", "account"}, false},

		{[]string{"setup"}, true},
		{[]string{"setup", "--dry-run=false"}, true},
		{[]string{"setup", "status"}, true},
		{[]string{"auth", "logout"}, true},
		{[]string{"metrics"}, true},
	} {
		root := newRootForTest(t)
		cmd, rest, err := root.Find(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if err := cmd.ParseFlags(rest); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got := checksForUpdate(cmd); got != tc.want {
			t.Errorf("checksForUpdate(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
