package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/session"
)

func TestCloudRequiresSessionAndConsent(t *testing.T) {
	var stderr bytes.Buffer
	a := &app{session: &session.Session{APIKey: "test-key", PlatformToken: "test-pat"}, p: &Printer{errOut: &stderr}}
	if err := cloudSession(a); !errors.Is(err, session.ErrNotLoggedIn) {
		t.Fatal(err)
	}
	a.session.Token = "test-session"
	if err := cloudSession(a); err != nil {
		t.Fatal(err)
	}
	if err := cloudConfirm(a, false, "Change resource?"); err == nil || !strings.Contains(err.Error(), "--yes") || strings.Contains(err.Error(), "?:") {
		t.Errorf("noninteractive hint: %v", err)
	}
	oldIn, oldTTY := writeStdin, writeStdinTTY
	t.Cleanup(func() { writeStdin, writeStdinTTY = oldIn, oldTTY })
	for _, tc := range []struct {
		json, tty, yes bool
		input          string
		ok             bool
	}{
		{true, true, false, "y\n", false}, {false, false, false, "y\n", false}, {false, true, false, "n\n", false}, {false, true, false, "y\n", true}, {true, false, true, "", true},
	} {
		a.p.asJSON, a.p.tty = tc.json, tc.tty
		writeStdin, writeStdinTTY = strings.NewReader(tc.input), func() bool { return tc.tty }
		if err := cloudConfirm(a, tc.yes, "Change resource?"); (err == nil) != tc.ok {
			t.Errorf("%+v => %v", tc, err)
		}
	}
}

func TestCloudDryRunFlags(t *testing.T) {
	c := &cobra.Command{Use: "change"}
	c.Flags().Bool("dry-run", false, "")
	c.Flags().String("name", "", "")
	if err := c.ParseFlags([]string{"--dry-run"}); err != nil || checksForUpdate(c) {
		t.Fatalf("update check for preview: %v", err)
	}
	if err := c.ParseFlags([]string{"--name", "--dry-run"}); err != nil || cloudFlagValues(c) == nil {
		t.Errorf("swallowed dry run flag: %v", err)
	}
}
