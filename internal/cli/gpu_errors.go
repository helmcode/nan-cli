package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"charm.land/fang/v2"
	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

// CommandErrorHandler configures the selected GPU command before execution.
// Cobra can stop parsing at a bad flag before it reaches --json. Keep
// usage text and untrusted argument values out of the error stream.
func CommandErrorHandler(root *cobra.Command, args []string) fang.ErrorHandler {
	cmd, _, _ := root.Find(args)
	parent := cmd
	for parent.HasParent() && parent.Parent() != root {
		parent = parent.Parent()
	}
	if parent.Name() != "gpu" || !gpuJSONRequested(cmd, args) {
		return ErrorHandler
	}
	// Cobra normally returns success and prints help for incomplete command
	// groups. Keep explicit --help, but reject missing or unknown operations.
	if !cmd.Runnable() {
		cmd.RunE = func(*cobra.Command, []string) error {
			return gpuInvalid("choose a subcommand from " + cmd.CommandPath() + " --help")
		}
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &flagError{err: err} })
	return func(w io.Writer, _ fang.Styles, err error) {
		_ = json.NewEncoder(w).Encode(gpuFailure(err))
	}
}

// Match pflag's consumption of required values even if a value looks
// like another flag. A misplaced --json must never change the output mode.
func gpuJSONRequested(cmd *cobra.Command, args []string) bool {
	var requested bool
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		flag, ok := strings.CutPrefix(args[i], "--")
		if !ok {
			continue
		}
		name, value, inline := strings.Cut(flag, "=")
		if name == "json" {
			enabled, err := strconv.ParseBool(value)
			requested = !inline || err != nil || enabled
		} else if f := cmd.Flags().Lookup(name); f != nil && !inline && f.NoOptDefVal == "" {
			i++
		}
	}
	return requested
}

type gpuDiagnostic struct {
	Code    string `json:"error"`
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
}

type gpuReportedError struct {
	diagnostic gpuDiagnostic
	cause      error
}

func (e *gpuReportedError) Error() string { return e.cause.Error() }
func (e *gpuReportedError) Unwrap() error { return e.cause }

func gpuProblem(code, message string, cause error) error {
	if cause == nil {
		cause = errors.New(message)
	}
	return &gpuReportedError{gpuDiagnostic{Code: code, Message: message}, cause}
}

func gpuInvalid(message string) error { return gpuProblem("invalid_arguments", message, nil) }

// Only explicit CLI hints and allowlisted GPU responses cross this boundary.
// A wrapped error can contain private paths, URLs, credentials or user input.
func gpuFailure(err error) gpuDiagnostic {
	var local *gpuReportedError
	var remote *api.Error
	var flag *flagError
	var status int
	if errors.As(err, &remote) {
		status = remote.Status
	}
	switch {
	case errors.As(err, &local):
		d := local.diagnostic
		d.Status = status
		return d
	case errors.Is(err, session.ErrNotLoggedIn):
		return gpuDiagnostic{"not_logged_in", "run nan auth login", 0}
	case errors.Is(err, api.ErrSessionExpired):
		return gpuDiagnostic{"session_expired", "session expired, run nan auth login", 401}
	case remote != nil && remote.GPUCode != "":
		return gpuDiagnostic{remote.GPUCode, remote.Message, status}
	case errors.Is(err, context.Canceled):
		return gpuDiagnostic{"cancelled", "request cancelled, verify GPU status", 0}
	case errors.Is(err, context.DeadlineExceeded):
		return gpuDiagnostic{"timeout", "request timed out, verify GPU status", 0}
	case errors.Is(err, api.ErrUnreachable):
		return gpuDiagnostic{"unreachable", "could not reach nan.builders, check your connection and GPU status", 0}
	case errors.As(err, &flag):
		return gpuDiagnostic{"invalid_arguments", "check the command arguments with --help", 0}
	default:
		return gpuDiagnostic{"gpu_request_failed", "GPU command could not be completed. Check nan gpu status before retrying", status}
	}
}

// Only definitive client rejections are safe to present without a warning.
// A proxy timeout can hide a successful launch or a newly issued key.
func gpuOutcomeUnknown(err error) bool {
	var refusal *api.Error
	if err == nil || errors.Is(err, api.ErrSessionExpired) {
		return false
	}
	return !errors.As(err, &refusal) || refusal.Status < 400 || refusal.Status >= 500 || refusal.Status == http.StatusRequestTimeout
}
