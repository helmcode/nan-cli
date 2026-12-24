package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

// nan config: the settings of this profile. There is one, the account this
// profile is for. See api.AccountPin for what it blocks.

const configLong = `Settings of this profile, kept in ~/.config/nan/config.json. There is one:
account.

Pin an account and nan sends your session only while it belongs to that
account. Before each command that uses the session, it asks nan.builders whose
session it is, and sends nothing else if it is another account or it cannot
tell. Without a pin, nothing changes.

  nan config inspect account           which account the session is, checked now
  nan config set account ACCOUNT_ID    pin it (it must be the session's own)
  nan config get account               the pinned account
  nan config unset account             remove the pin

The pin is kept when you sign out and when you sign in again.

It covers the session only. A platform token (nan_pat_...) and an API key
(sk-...) are separate credentials: nan does not check whose they are, so
commands that use one, nan setup included, work the same with any pin.

It is a guard against using the wrong account by mistake, not a security
boundary: whoever can run nan as you can change it.`

// pinStatus is how the live account compares with the pin.
const (
	pinMatch    = "match"
	pinMismatch = "mismatch"
	pinNone     = "not_pinned"
)

type accountSetting struct {
	Account string `json:"account"`
}

type accountInspection struct {
	Account string `json:"account"`
	Pin     string `json:"pin"`
}

func newConfigCmd(get func() *app) *cobra.Command {
	cmd := configGroup("config", "Pin this profile to one account")
	cmd.Long = configLong

	set := configGroup("set", "Change a setting: account")
	set.AddCommand(&cobra.Command{
		Use:   "account ACCOUNT_ID",
		Short: "Pin this profile to the account you are signed in to",
		Long: "Pin this profile to the account you are signed in to. nan.builders is asked\n" +
			"whose session it is, and nothing is saved unless ACCOUNT_ID is that account.\n" +
			"nan config inspect account shows the ID. What a pin covers: nan config --help",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usageErrorf("give one account ID: nan config set account ACCOUNT_ID. To see yours: nan config inspect account")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return setAccount(cmd.Context(), get(), args[0])
		},
	})

	getCmd := configGroup("get", "Show a setting: account")
	getCmd.AddCommand(&cobra.Command{
		Use:   "account",
		Short: "Show the pinned account, without asking nan.builders",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pin, err := readPin()
			if err != nil {
				return err
			}
			a := get()
			switch {
			case a.p.JSONMode():
				return a.p.JSON(accountSetting{pin})
			case pin == "":
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "no account is pinned for this profile")
			default:
				a.p.Line(pin)
			}
			return nil
		},
	})

	unset := configGroup("unset", "Remove a setting: account")
	unset.AddCommand(&cobra.Command{
		Use:   "account",
		Short: "Remove the account pin",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if err := session.SetAccountPin(""); err != nil {
				return &ExitError{Code: exitConfig, Err: err}
			}
			a := get()
			if a.p.JSONMode() {
				return a.p.JSON(accountSetting{})
			}
			a.p.Success("No account is pinned for this profile.")
			return nil
		},
	})

	inspect := configGroup("inspect", "Check a setting against nan.builders: account")
	inspect.AddCommand(&cobra.Command{
		Use:   "account",
		Short: "Show which account your session belongs to, and whether the pin matches",
		Long: "Show the ID of the account your session belongs to, as nan.builders says now,\n" +
			"and whether it is the pinned one. It changes nothing. The ID identifies you:\n" +
			"nan auth status, which is safe to share, never prints it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return inspectAccount(cmd.Context(), get())
		},
	})

	cmd.AddCommand(set, getCmd, unset, inspect)
	return cmd
}

// configGroup is a command that only holds others. cobra prints the help and
// exits 0 for a subcommand it does not know, and whoever mistyped "account"
// would believe it is pinned.
func configGroup(use, short string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			return usageErrorf("not something nan config knows, and nothing was changed; see: nan config --help")
		},
	}
}

func setAccount(ctx context.Context, a *app, id string) error {
	// Not repeated back: what was typed by mistake may be an email or a key.
	if !session.ValidAccountID(id) {
		return usageErrorf("that is not an account ID, and nothing was changed. To see yours: nan config inspect account")
	}
	live, err := liveAccount(ctx, "nan config set account")
	if err != nil {
		return err
	}
	if live != id {
		return exitf(exitAuth, "your session belongs to another account, and nothing was changed. "+
			"To see which one: nan config inspect account")
	}
	if err := session.SetAccountPin(id); err != nil {
		return &ExitError{Code: exitConfig, Err: err}
	}
	if a.p.JSONMode() {
		return a.p.JSON(accountSetting{id})
	}
	a.p.Success("This profile is pinned to the account you are signed in to.")
	a.p.Note("It covers your session only: a platform token or an API key is not checked.")
	return nil
}

func inspectAccount(ctx context.Context, a *app) error {
	live, err := liveAccount(ctx, "nan config inspect account")
	if err != nil {
		return err
	}
	pin, err := readPin()
	if err != nil {
		return err
	}
	out := accountInspection{Account: live, Pin: pinNone}
	say := "not pinned"
	switch pin {
	case "":
	case live:
		out.Pin, say = pinMatch, "matches"
	default:
		out.Pin, say = pinMismatch, "another account: commands that use the session are blocked"
	}
	if a.p.JSONMode() {
		return a.p.JSON(out)
	}
	a.p.KV([][2]string{{"Account", live}, {"Pin", say}})
	return nil
}

// liveAccount is the account the saved session belongs to, asked now.
func liveAccount(ctx context.Context, command string) (string, error) {
	sess, err := requireSession(command)
	if err != nil {
		return "", err
	}
	id, err := newAPIClient(sess.Token).AccountID(ctx)
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, api.ErrSessionExpired):
		return "", authError(credential{kind: credSession})
	case errors.Is(err, api.ErrUnreachable):
		return "", exitf(exitUnavailable, "%w: nothing was changed and your session is kept; try again when online", err)
	case errors.Is(err, api.ErrAccountUnverified):
		return "", exitf(exitUnavailable, "%w: nothing was changed and your session is kept; try again later", err)
	}
	return "", err
}

func readPin() (string, error) {
	pin, err := session.AccountPin()
	if err != nil {
		return "", &ExitError{Code: exitConfig, Err: fmt.Errorf("%w (%s)", api.ErrAccountPin, session.ConfigPath())}
	}
	return pin, nil
}
