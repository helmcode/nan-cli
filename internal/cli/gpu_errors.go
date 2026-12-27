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
	api.GPUJobDiagnostic
	MinMinutes    int                  `json:"min_minutes,omitempty"`
	ProjectID     string               `json:"project_id,omitempty"`
	Code          string               `json:"error"`
	Message       string               `json:"message"`
	Status        int                  `json:"status,omitempty"`
	Alternatives  []api.GPUAlternative `json:"alternatives,omitempty"`
	Quantizations []string             `json:"quantizations,omitempty"`
	ModelIssue    string               `json:"model_issue,omitempty"`
	SuggestedBase string               `json:"suggested_base_model,omitempty"`
	SuggestedLoRA string               `json:"suggested_lora,omitempty"`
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
	var blocked *api.AccountError
	var status int
	if errors.As(err, &remote) {
		status = remote.Status
	}
	switch {
	case errors.As(err, &local):
		d := local.diagnostic
		if status != 0 {
			d.Status = status
		}
		return d
	case errors.Is(err, session.ErrNotLoggedIn):
		return gpuDiagnostic{Code: "not_logged_in", Message: "run nan auth login"}
	case errors.Is(err, api.ErrSessionExpired):
		return gpuDiagnostic{Code: "session_expired", Message: "session expired, run nan auth login", Status: 401}
	case errors.Is(err, api.ErrAccountMismatch):
		return gpuDiagnostic{Code: "account_mismatch", Message: "nothing was sent, this session is not the account pinned for this profile. Sign in with the pinned account or run nan config inspect account"}
	case errors.Is(err, api.ErrAccountPin):
		return gpuDiagnostic{Code: "account_pin_unreadable", Message: "nothing was sent, the account pinned for this profile could not be read. Check ~/.config/nan/config.json"}
	case errors.As(err, &blocked):
		return gpuDiagnostic{Code: "account_unverified", Message: "nothing was sent, the account of this session could not be checked against the one pinned for this profile. Your session is kept, try again later"}
	case remote != nil && remote.GPUCode != "":
		return gpuDiagnostic{
			Code: remote.GPUCode, Message: remote.Message, Status: status, MinMinutes: remote.GPUMinMinutes,
			GPUJobDiagnostic: remote.GPUJobDiagnostic,
			Alternatives:     remote.GPUAlternatives, ModelIssue: remote.GPUModelIssue, Quantizations: remote.GPUQuantizations,
		}
	case errors.Is(err, context.Canceled):
		return gpuDiagnostic{Code: "cancelled", Message: "request cancelled, verify GPU status"}
	case errors.Is(err, context.DeadlineExceeded):
		return gpuDiagnostic{Code: "timeout", Message: "request timed out, verify GPU status"}
	case errors.Is(err, api.ErrUnreachable):
		return gpuDiagnostic{Code: "unreachable", Message: "could not reach nan.builders, check your connection and GPU status"}
	case errors.As(err, &flag):
		return gpuDiagnostic{Code: "invalid_arguments", Message: "check the command arguments with --help"}
	default:
		return gpuDiagnostic{Code: "gpu_request_failed", Message: "GPU command could not be completed. Check nan gpu status before retrying", Status: status}
	}
}

// Only definitive client rejections are safe to present without a warning.
// A proxy timeout can hide a successful launch or a newly issued key.
func gpuOutcomeUnknown(err error) bool {
	var refusal *api.Error
	var blocked *api.AccountError // never sent
	if err == nil || errors.Is(err, api.ErrSessionExpired) || errors.As(err, &blocked) {
		return false
	}
	return !errors.As(err, &refusal) || refusal.Status < 400 || refusal.Status >= 500 || refusal.Status == http.StatusRequestTimeout
}

// Validate both HF IDs before constructing a copyable command. Never follow
// an adapter's suggested base repository without an explicit new request.
func gpuAdapterHint(request gpuQuote, err error) error {
	var remote *api.Error
	if request.Job != nil || request.LoRA != "" || request.Quantization != "" || !errors.As(err, &remote) || remote.GPUModelIssue != "adapter_only" {
		return err
	}
	base, adapter := remote.GPUBaseCandidate, remote.GPUAdapterCandidate
	if !strings.EqualFold(request.Model, adapter) || strings.EqualFold(base, adapter) {
		return err
	}
	for _, candidate := range []string{base, adapter} {
		id, invalid := gpuModel(candidate)
		if invalid != nil || id != candidate || gpuRepoCredential.MatchString(id) || gpuCredential.MatchString(id) {
			return err
		}
	}
	d := gpuFailure(err)
	d.SuggestedBase, d.SuggestedLoRA = base, adapter
	d.Message = "this repository contains an adapter. Review the suggested base, then run nan gpu check " + base + " --lora " + adapter + " --engine vllm"
	if request.TextOnly {
		d.Message += " --text-only"
	}
	remote.Message = d.Message
	return &gpuReportedError{diagnostic: d, cause: err}
}
