package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/update"
)

// A check that failed is still a check. Only a successful one used to be
// recorded, so a machine with no network asked again after every command and
// waited out the timeout each time.
func TestAFailedUpdateCheckWaitsADayToo(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	st := update.State{Latest: "0.2.0"}
	recordCheck(&st, now, nil, errors.New("could not reach github.com"))
	if st.DueForCheck(now.Add(time.Hour)) {
		t.Error("an hour after a failed check, the next command checks again")
	}
	if st.Latest != "0.2.0" {
		t.Errorf("a failed check forgot the newest release seen: %q", st.Latest)
	}
}

func TestASuccessfulUpdateCheckKeepsTheAnswer(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	var st update.State
	recordCheck(&st, now, &api.Release{Version: "0.2.1"}, nil)
	if st.Latest != "0.2.1" || st.DueForCheck(now.Add(time.Hour)) {
		t.Errorf("after a successful check: %+v", st)
	}
}

func TestUpdateCommand(t *testing.T) {
	registered, _, err := rootCmd.Find([]string{"update"})
	if err != nil || registered.Name() != "update" {
		t.Fatal("nan update is not registered")
	}
	for _, tc := range []struct {
		name                      string
		args                      []string
		check, available, applied bool
		want                      string
	}{
		{name: "check", args: []string{"--check"}, check: true, available: true, want: "nan update"},
		{name: "apply", available: true, applied: true, want: "Updated nan"},
		{name: "current", want: "up to date"},
		{name: "ahead", check: true, args: []string{"--check"}, want: "latest stable"},
		{name: "machine", args: []string{"--check", "--json"}, check: true, available: true, want: "available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			// A second application root would reparent the package-level
			// commands shared with the other CLI tests.
			root := &cobra.Command{Use: "nan"}
			root.PersistentFlags().Bool("json", false, "")
			root.SetOut(&buf)
			calls := 0
			root.AddCommand(newUpdateCmd(func(_ context.Context, check bool) (update.Result, error) {
				calls++
				if check != tc.check {
					t.Errorf("check mode %v", check)
				}
				result := update.Result{Current: "0.1.0", Latest: "0.1.1", Available: tc.available, Updated: tc.applied}
				if tc.name == "current" {
					result.Latest = result.Current
				}
				if tc.name == "ahead" {
					result.Current = "0.2.0-dev"
				}
				return result, nil
			}))
			root.SetArgs(append([]string{"update"}, tc.args...))
			if err := root.Execute(); err != nil || calls != 1 || !strings.Contains(buf.String(), tc.want) {
				t.Fatalf("output %q calls %d error %v", buf.String(), calls, err)
			}
			if tc.name == "machine" {
				var x update.Result
				if err := json.Unmarshal(buf.Bytes(), &x); err != nil || !x.Available || x.Updated || x.Current != "0.1.0" || x.Latest != "0.1.1" {
					t.Errorf("invalid output %s", buf.String())
				}
			}
		})
	}
}

func TestUpdateRejectsArguments(t *testing.T) {
	cmd := newUpdateCmd(func(context.Context, bool) (update.Result, error) {
		t.Fatal("unexpected install")
		return update.Result{}, nil
	})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"v1.2.3"})
	if cmd.Execute() == nil {
		t.Error("unexpected version accepted")
	}
}
