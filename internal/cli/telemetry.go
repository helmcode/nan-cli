package cli

import (
	"context"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
	"github.com/helmcode/nan-cli/internal/telemetry"
)

// exitInterrupted is the status a shell gives a command ended by ctrl-c.
const exitInterrupted = 130

// CommandName is the command for telemetry: its path without "nan", "root"
// for `nan` alone, "unknown" for anything not in telemetry.Commands.
func CommandName(cmd *cobra.Command) string {
	if cmd == nil {
		return telemetry.Command("")
	}
	path := strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()))
	if path == "" {
		path = "root"
	}
	return telemetry.Command(path)
}

// ErrorKind sorts an error the CLI printed into telemetry.ErrorKinds. It
// looks at what the error is and the exit code it ends with, never at its
// text, which can carry what the member typed or what a server said.
func ErrorKind(err error, code int) string {
	switch {
	case errors.Is(err, session.ErrNotLoggedIn):
		return "not_logged_in"
	case errors.Is(err, api.ErrSessionExpired):
		return "session_expired"
	case errors.Is(err, api.ErrUnreachable):
		return "unreachable"
	case errors.Is(err, context.DeadlineExceeded), code == exitTimedOut:
		return "timeout"
	case errors.Is(err, context.Canceled), code == exitInterrupted, code == exitCancelled:
		return "cancelled"
	case errors.Is(err, api.ErrAccountMismatch):
		return "auth"
	case errors.Is(err, api.ErrAccountUnverified):
		return "unavailable"
	case errors.Is(err, api.ErrAccountPin):
		return "config"
	}
	// What the error is wins over the exit code, which kinds share.
	var exit *ExitError
	if errors.As(err, &exit) && exit.Kind != "" {
		return exit.Kind
	}
	var flagErr *flagError
	if errors.As(err, &flagErr) {
		return "usage"
	}
	switch code {
	case exitUsage:
		return "usage"
	case exitAuth:
		return "auth"
	case exitConfig:
		return "config"
	case exitUnavailable:
		return "unavailable"
	}
	var platformErr *api.Error
	var runsErr *api.APIError
	if errors.As(err, &platformErr) || errors.As(err, &runsErr) {
		return "api"
	}
	return "other"
}
