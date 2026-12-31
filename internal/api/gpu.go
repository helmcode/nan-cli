package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Project, volume and dataset parts are immutable at a given offset.
var (
	machineUploadPart = regexp.MustCompile(`^/machines/(projects|volumes|datasets)/[^/]+/parts/[0-9]+$`)
	machineStagePart  = regexp.MustCompile(`^/machines/volumes/[^/]+/projects/[^/]+/parts/[0-9]+$`)
)

// Dedicated GPUs use the CLI session as a bearer. The browser can revoke
// access per session. Never fall back to a cookie or inference key.
func (c *Client) gpuRequest(ctx context.Context, method, path string, body any, binary bool) (*http.Response, error) {
	if c.token == "" {
		return nil, ErrSessionExpired
	}
	if err := c.CheckAccount(ctx); err != nil {
		return nil, err
	}
	var payload io.Reader
	contentType := "application/json"
	switch value := body.(type) {
	case []byte:
		payload = bytes.NewReader(value)
		contentType = "application/octet-stream"
	case nil:
	default:
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/api/gpu"+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", userAgent())
	req.Header.Set("Accept", "application/json")
	if path == "/machines" || strings.HasPrefix(path, "/machines/") {
		req.Header.Set("X-NaN-Machine-Storage", "1")
	}
	if binary {
		req.Header.Set("Accept", "application/octet-stream")
	}
	if payload != nil {
		req.Header.Set("Content-Type", contentType)
	}
	client := c.http
	if method == http.MethodPut && (machineUploadPart.MatchString(path) || machineStagePart.MatchString(path)) {
		// Leave room for the server's 40s part read limit and its reply.
		uploader := *client
		uploader.Timeout = 55 * time.Second
		client = &uploader
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated && !strings.HasPrefix(path, "/storage/") {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w - run nan auth login", ErrSessionExpired)
	}
	return nil, gpuError(resp, method, path)
}

type GPUAlternative struct {
	Region       string `json:"region"`
	Spot         bool   `json:"spot"`
	GPUCount     int    `json:"gpu_count"`
	HourlyMicros int64  `json:"hourly_micros"`
}

func gpuAlternatives(items []json.RawMessage) []GPUAlternative {
	var options []GPUAlternative
	for _, item := range items {
		var wire struct {
			Region       string
			Spot         *bool
			GPUCount     int   `json:"gpu_count"`
			HourlyMicros int64 `json:"hourly_micros"`
		}
		if json.Unmarshal(item, &wire) != nil || wire.Spot == nil || wire.GPUCount <= 0 || wire.HourlyMicros <= 0 ||
			!slices.Contains([]string{"Africa", "Asia", "Europe", "Latam", "North America", "Oceania"}, wire.Region) {
			continue
		}
		if slices.ContainsFunc(options, func(a GPUAlternative) bool { return a.Region == wire.Region && a.Spot == *wire.Spot }) {
			continue
		}
		options = append(options, GPUAlternative{wire.Region, *wire.Spot, wire.GPUCount, wire.HourlyMicros})
		if len(options) == 3 {
			break
		}
	}
	return options
}

var ggufLabel = regexp.MustCompile(`^(?:UD-)?(?:[IT]?Q[0-9](?:_[0-9A-Z]+)*|MXFP4|NVFP4|BF16|F16|F32|FP16|FP32)$`)

// ValidGGUFLabel checks a canonical selector, never a path or a filename.
func ValidGGUFLabel(s string) bool { return len(s) <= 32 && ggufLabel.MatchString(s) }

// GPUQuantizations filters untrusted model metadata and diagnostics alike.
func GPUQuantizations(values []any) []string {
	labels := make([]string, 0)
	for _, item := range values {
		label, ok := item.(string)
		if ok && ValidGGUFLabel(label) && !slices.Contains(labels, label) {
			labels = append(labels, label)
			if len(labels) == 128 {
				break
			}
		}
	}
	return labels
}

var machineSessionHints = map[string]string{
	"session_not_settled":      "wait for the previous rental to settle before quoting a resume",
	"session_not_ready":        "inspect the rental with nan gpu machines sessions get RENTAL_ID and wait for idle",
	"session_busy":             "wait for the current command to finish before submitting another",
	"session_pausing":          "the rental is saving a snapshot. Check its status before issuing another command",
	"session_window_exhausted": "the command window has closed. Check for a saved snapshot and settlement",
	"command_id_conflict":      "this command ID has different content. Inspect the original result before submitting a new command",
	"command_not_active":       "check the result for this command ID before requesting cancellation",
	"budget_conflict":          "check the original --limit-micros and remaining session budget. A resume keeps the original limit",
	"job_input_changed":        "check the project or session and runtime. A resume requires the latest snapshot with over an hour left",
	"quote_type_mismatch":      "use a quote from nan gpu machines sessions quote",
	"not_found":                "check session access, the rental or command ID and snapshot expiry",
	"endpoint_limit":           "check nan gpu machines sessions list and other active GPU rentals before trying again",
}

var machineHints = map[string]string{
	"machine_no_match":      "no available offer matches the requested GPU or region. Check existing rentals before requesting a fresh quote. Changing filters requires a new approval",
	"spend_limit_required":  "this cost exceeds --max-micros. Choose a shorter job or review a fresh quote before starting",
	"quote_type_mismatch":   "use a GPU Machines quote from nan gpu machines quote",
	"capacity_busy":         "isolated GPU capacity is busy. Check existing machines before requesting a fresh quote",
	"isolation_unavailable": "hosted machines unavailable. Check nan gpu machines capabilities",
	"endpoint_limit":        "shared rental limit reached. Check nan gpu machines list, nan gpu jobs isolated list, nan gpu jobs ls and nan gpu status. Wait for a rental to finish before retrying",
	"job_input_changed":     "verify the project and checkpoint belong to the same project digest and have more than the longer of three hours or the requested duration plus one hour left",
	"invalid_project":       "verify the project archive and reviewed SHA-256, then pack the project again",
	"invalid_part":          "check the project ID and uploaded byte count",
	"incomplete_upload":     "resume uploading the reviewed project before requesting a quote",
	"invalid_dataset":       "use one regular file from 1 byte to 8 GiB with the matching lowercase SHA-256 from nan gpu machines datasets pack or shasum -a 256, and pass --accept-external. A dataset is one staged file, not a job bundle",
	"dataset_in_use":        "the dataset still has staged copies. Wait for those rentals to finish before deleting it",
	"active_job":            "a rental still uses this dataset. Wait for it to finish before deleting",
	"machine_not_ready":     "logs are available only while the machine is ready. Wait for startup to finish, or check final artifacts if it has stopped",
}

// GPUJobDiagnostic contains public placement or upload details, never a launchable quote.
type GPUJobDiagnostic struct {
	FailureReason    string `json:"failure_reason,omitempty"`
	NextExpiryAt     string `json:"next_expiry_at,omitempty"`
	NewHourlyMicros  int64  `json:"new_hourly_micros,omitempty"`
	NewMaxCostMicros int64  `json:"new_max_cost_micros,omitempty"`
}

// GPUJobDetails applies the same allowlist to job views and launch refusals.
// Keep the reason even when either retail estimate is missing or malformed.
func GPUJobDetails(reason, hourly, maximum any) GPUJobDiagnostic {
	code, _ := reason.(string)
	d := GPUJobDiagnostic{}
	switch code {
	case "capacity_unavailable", "quote_terms_changed", "offer_changed", "startup_budget_exhausted", "allocation_rejected_or_unconfirmed":
		d.FailureReason = code
	case "price_increased":
		d.FailureReason = code
		rate, _ := hourly.(json.Number)
		total, _ := maximum.(json.Number)
		h, errH := rate.Int64()
		m, errM := total.Int64()
		if errH == nil && errM == nil && h > 0 && m > 0 {
			d.NewHourlyMicros, d.NewMaxCostMicros = h, m
		}
	}
	return d
}

var gpuUploadLimits = map[string]string{
	"dataset_limit": "this upload would exceed 24 shared slots of 512 MiB or 64 unexpired inputs. Each dataset or program uses one slot. Machine projects count at their declared size up to one slot each. Wait for inputs to expire. For training, reuse --data-id for an identical dataset if more than three hours remain",
	"upload_limit":  "upload limit reached (8 incomplete uploads). Wait for an upload to finish or expire",
	"file_limit":    "job file limit reached. Wait for stored files to expire before uploading",
	"storage_limit": "job storage is limited to 128 GiB and 128 files, including reservations. Wait for jobs to finish or stored files to expire",
}

var gpuUTCExpiry = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|\+00:00)$`)

// An expiry is a hint, not a reservation or an instruction to resend data.
func gpuUploadConflict(err *Error, reason, expiry any) {
	code, _ := reason.(string)
	hint, ok := gpuUploadLimits[code]
	if !ok {
		return
	}
	err.FailureReason, err.Message = code, hint+". Check nan gpu storage status and nan gpu storage ls"
	raw, _ := expiry.(string)
	if !gpuUTCExpiry.MatchString(raw) {
		return
	}
	if at, parseErr := time.Parse(time.RFC3339, raw); parseErr == nil && !at.IsZero() {
		err.NextExpiryAt = at.UTC().Format(time.RFC3339Nano)
		err.Message += ". Next expiry " + err.NextExpiryAt + " (space is not guaranteed)"
	}
}

func gpuError(resp *http.Response, method, path string) error {
	// Neither diagnostics nor unrecognised error strings may echo uploaded data.
	var wire struct {
		Error         string
		FailureReason any    `json:"failure_reason"`
		NextExpiryAt  any    `json:"next_expiry_at"`
		NewHourly     any    `json:"new_hourly_micros"`
		NewMaxCost    any    `json:"new_max_cost_micros"`
		MinMinutes    any    `json:"min_minutes"`
		ModelIssue    string `json:"model_issue"`
		SuggestedBase string `json:"suggested_base_model"`
		SuggestedLoRA string `json:"suggested_lora"`
		Alternatives  []json.RawMessage
		Quantizations []any
	}
	// Allow up to 128 labels of 32 characters each, including JSON overhead.
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 8<<10))
	decoder.UseNumber()
	decodeErr := decoder.Decode(&wire)
	err := &Error{Status: resp.StatusCode, GPUCode: wire.Error}
	if resp.StatusCode == http.StatusTooManyRequests {
		err.retryAfter = resp.Header.Get("Retry-After")
	}
	route, _, _ := strings.Cut(path, "?")
	if decodeErr == nil && (route == "/storage/rm" || route == "/storage/clean") && method == http.MethodPost {
		switch {
		case err.Status == http.StatusConflict && wire.Error == "storage_file_protected":
			err.Message = "file protected. Check nan gpu storage ls for the reason"
			return err
		case err.Status == http.StatusConflict && wire.Error == "storage_selection_changed":
			err.Message = "the selection changed. Review a new preview before confirming"
			return err
		case err.Status == http.StatusBadRequest && wire.Error == "invalid_storage_request":
			err.Message = "invalid storage request. Check the file ID and preview again without --confirm"
			return err
		case err.Status == http.StatusNotFound && wire.Error == "not_found":
			err.Message = "file unavailable. Check nan gpu storage ls for current file IDs"
			return err
		}
	}
	if decodeErr == nil && method == http.MethodPost && (route == "/machines/quote" || route == "/machines/sessions/quote") && err.Status == http.StatusConflict && wire.Error == "minutes_too_short" {
		number, _ := wire.MinMinutes.(json.Number)
		if minimum, parseErr := number.Int64(); parseErr == nil && minimum >= 15 && minimum <= 480 {
			err.GPUMinMinutes = int(minimum)
			err.Message = fmt.Sprintf("this project needs at least --minutes %d to stage inputs and collect results. Review a new quote before approving any spend", minimum)
			return err
		}
	}
	if method == http.MethodPut && machineStagePart.MatchString(route) {
		switch wire.Error {
		case "invalid_part", "incomplete_upload":
			err.Message = "check the archive for possible credentials or invalid paths. Verify the reviewed digest and destination project ID before resuming the stage command"
		case "job_storage_unavailable":
			err.Message = "project storage unavailable. Check nan gpu storage status before resuming the stage command"
		case "not_found":
			err.Message = "snapshot or destination project unavailable. Check both IDs and their expiration"
		}
		if err.Message != "" {
			return err
		}
	} else if strings.HasPrefix(route, "/machines/volumes") {
		switch wire.Error {
		case "invalid_volume":
			err.Message = "verify the volume name, size and reviewed SHA-256"
		case "invalid_part", "incomplete_upload":
			err.Message = "check the uploaded byte count with nan gpu machines volume get ID before resuming"
		case "job_storage_unavailable":
			err.Message = "volume storage unavailable. Check total bytes and unfinished uploads with nan gpu machines volume list"
		case "not_found":
			err.Message = "snapshot unavailable. Check nan gpu machines volume list and nan gpu machines capabilities"
		}
		if err.Message != "" {
			return err
		}
	}
	if decodeErr == nil && method == http.MethodDelete && strings.HasPrefix(route, "/machines/session-snapshots/") {
		switch {
		case err.Status == http.StatusConflict && wire.Error == "session_not_settled":
			err.Message = "wait for the rental to settle, then check nan gpu machines sessions snapshots"
		case err.Status == http.StatusConflict && wire.Error == "snapshot_changed":
			err.Message = "the snapshot changed. Review nan gpu machines sessions snapshots and obtain new confirmation before deleting a different version"
		case err.Status == http.StatusNotFound && wire.Error == "not_found":
			err.Message = "snapshot unavailable. Check nan gpu machines sessions snapshots before retrying"
		}
		if err.Message != "" {
			return err
		}
	}
	if decodeErr == nil && method == http.MethodPost && err.Status == http.StatusConflict && wire.Error == "start_options_conflict" && (route == "/machines/start" || route == "/machines/sessions/start") {
		list := "nan gpu machines list"
		if route == "/machines/sessions/start" {
			list = "nan gpu machines sessions list"
		}
		err.Message = "start options differ from the original rental. Check its status with " + list + ". Do not start another rental"
		return err
	}
	if decodeErr == nil && strings.HasPrefix(route, "/machines/sessions") {
		if hint, ok := machineSessionHints[wire.Error]; ok {
			err.Message = hint
			return err
		}
	}
	if strings.HasPrefix(route, "/machines/") {
		if hint, ok := machineHints[wire.Error]; ok {
			err.Message = hint
			return err
		}
	}
	capacityError := err.Status == http.StatusConflict && (wire.Error == "no_capacity" ||
		wire.Error == "no_capacity_for_hardware_floor" || wire.Error == "no_recovery_capacity")
	outage := err.Status == http.StatusServiceUnavailable && wire.Error == "unavailable"
	if (route == "/quotes" || route == "/jobs/quotes") && (capacityError || outage) {
		err.GPUAlternatives = gpuAlternatives(wire.Alternatives)
	}
	if err.Status == http.StatusUnprocessableEntity && wire.Error == "variant_search_unavailable" {
		err.Message = "variant search requires a public repository. Check the exact model ID and Hugging Face access with nan gpu check"
		return err
	}
	if err.Status == http.StatusUnprocessableEntity && (route == "/model-info" || route == "/quotes") {
		switch wire.Error {
		case "quantization_unavailable":
			err.Message = "choose an available GGUF format with --quantization"
			err.GPUQuantizations = GPUQuantizations(wire.Quantizations)
			if len(err.GPUQuantizations) > 0 {
				err.Message += " (" + strings.Join(err.GPUQuantizations, ", ") + ")"
			}
			return err
		case "engine_incompatible":
			err.Message = "this engine cannot run the selected weights. Try --engine auto or choose a compatible model"
			return err
		case "engine_config_incompatible":
			err.Message = "these settings require a different engine. Try --engine vllm or remove the LoRA and use --max-sequences 1"
			return err
		}
		if wire.Error == "unsupported_weights" || wire.Error == "unsupported_model" {
			switch wire.ModelIssue {
			case "gguf_only":
				err.Message = "only GGUF weights found. Try --engine auto or --engine llama_cpp with --quantization FORMAT. Open Quantizations in Dedicated GPU to see available formats"
			case "adapter_only":
				err.GPUBaseCandidate, err.GPUAdapterCandidate = wire.SuggestedBase, wire.SuggestedLoRA
				err.Message = "this repository contains an adapter. Use the base model ID with --lora owner/adapter"
			case "missing_weight_metadata":
				err.Message = "could not verify weight sizes. Choose a Safetensors repository with complete file metadata"
			case "missing_checkpoint":
				err.Message = "no complete checkpoint found. Check the model ID or open Quantizations in Dedicated GPU"
			}
			if err.Message != "" {
				err.GPUModelIssue = wire.ModelIssue
				return err
			}
		}
	}
	switch wire.Error {
	case "gpu_cli_approval_required":
		// Older servers can still return a session code during a rollout.
		err.Message = "Dedicated GPU sign-in is unavailable on this server, try again later"
	case "gpu_cli_revoked":
		err.Message = "GPU access for this session was revoked. Run nan auth login to start a new session"
	case "browser_session_required":
		err.Message = "run nan auth login to sign in through your browser"
	case "email_verification_required":
		err.Message = "confirm your email to use Dedicated GPU. Open https://cloud.nan.builders/gpu in your browser and sign in with the link we email you. If you are already signed in there, choose Sign in again first. Then retry this command. You can stay signed in here"
	case "invalid_revision":
		err.Message = "invalid model revision. Use the full 40-character lowercase hexadecimal commit SHA"
	case "revision_mismatch":
		err.Message = "the model revision does not match the requested commit. Check the SHA before quoting again"
	case "requests_pending":
		err.Message = "requests are pending. The endpoint remains active and billing continues. Wait for clients to finish, then run nan gpu stop ID --if-idle again"
	case "price_changed":
		err.Message = "the GPU offer changed, request a new quote and review the price"
	case "lora_unavailable":
		err.Message = "check adapter access or use your completed finetune job with an unexpired result"
	case "lora_mismatch":
		err.Message = "use the same base model and revision used to train the adapter"
	case "job_input_changed":
		err.Message = "the job input changed, verify the original file before requesting another quote"
	case "isolation_unavailable":
		err.Message = "hosted custom execution is unavailable, check nan gpu jobs capabilities"
	case "invalid_bundle":
		err.Message = "invalid bundle, prepare it again and check the runtime, size and digest"
	case "bundle_too_large":
		err.Message = "bundle exceeds the runtime limit (2 MiB for Python, 8 MiB for Docker)"
	case "bundle_digest_mismatch", "digest_mismatch":
		err.Message = "bundle digest does not match the transmitted bytes, prepare it again"
	case "runtime_unavailable":
		err.Message = "the selected isolated runtime is unavailable, check nan gpu jobs capabilities"
	case "program_logs_unavailable":
		err.Message = "program logs are unavailable. Check nan gpu jobs isolated get JOB_ID"
	case "program_not_ready":
		err.Message = "the program is not ready. Check nan gpu jobs isolated get JOB_ID"
	case "output_not_ready", "output_unavailable":
		err.Message = "output is not available, check nan gpu jobs isolated get"
	case "invalid_max_micros", "max_micros_required":
		err.Message = "set --max-micros to an explicit positive maximum in EUR micros"
	case "quote_not_found":
		err.Message = "quote not found, request a new quote"
	case "quote_expired", "quote_terms_outdated":
		if decodeErr == nil && method == http.MethodPost && route == "/jobs" && resp.StatusCode == http.StatusConflict && wire.Error == "quote_expired" {
			err.GPUJobDiagnostic = GPUJobDetails(wire.FailureReason, wire.NewHourly, wire.NewMaxCost)
		}
		err.Message = "quote expired or changed, request a new quote and review the price"
	case "quote_type_mismatch":
		err.Message = "use nan gpu jobs launch for a job quote or nan gpu launch for an inference quote. Use --continuous only with a continuous quote"
	case "budget_conflict":
		err.Message = "a limit must cover charges and holds for lifetime limits or gross reservations for the selected UTC period. It can only be set or lowered on a renewable service. Check nan gpu budget show ENDPOINT_ID and the daily and monthly limits with --period"
	case "budget_limit":
		err.Message = "this reservation would exceed the service spending limit. Check nan gpu budget show ENDPOINT_ID and the daily and monthly limits with --period"
	case "invalid_budget":
		err.Message = "check the service ID and use --max-eur between 0.000001 and 1000000 with --confirm"
	case "plan_conflict":
		err.Message = "plan unavailable or already configured. Check nan gpu jobs plan show ROOT_ID and verify the original job is running"
	case "plan_limit":
		err.Message = "plan limits do not cover the required rental. Check nan gpu jobs plan show ROOT_ID and review charges, holds and deadline"
	case "checkpoint_too_old":
		err.Message = "the save is old or unverified. Inspect nan gpu jobs show JOB_ID and review --min-checkpoint-step. Only use --allow-stale-checkpoint if you accept paying for repeated work. It never lowers an explicit minimum"
	case "checkpoint_already_resumed":
		err.Message = "this checkpoint has already been used for a continuation. Check nan gpu jobs ls before any new purchase"
	case "invalid_checkpoint":
		err.Message = "resume requires a failed or stopped job with an available checkpoint of the same kind"
	case "invalid_job_inputs":
		err.Message = "check dataset and checkpoint ownership, format and expiry (more than three hours must remain)"
	case "job_storage_unavailable":
		err.Message = "job storage unavailable, try again later"
		switch {
		case method == http.MethodPost && route == "/jobs/data":
			switch err.Status {
			case http.StatusConflict:
				err.Message = "job storage unavailable for this upload. Check existing uploads and wait for space before trying again"
				if decodeErr == nil {
					gpuUploadConflict(err, wire.FailureReason, wire.NextExpiryAt)
				}
			case http.StatusServiceUnavailable:
				err.Message = "job storage unavailable for this upload. A quota or a temporary outage may be blocking it. Avoid automatic retries and check existing uploads first"
			}
		case resp.StatusCode == http.StatusConflict && method == http.MethodPost && route == "/machines/projects":
			err.Message = "project storage unavailable. Up to three unexpired projects over 512 MiB can coexist. Use upload --resume PROJECT_ID for interrupted uploads or wait for files to expire"
		case resp.StatusCode == http.StatusConflict:
			err.Message = "not enough job storage for another result. Active jobs reserve space within the 128 GiB limit. Wait for a job to finish or for stored files to expire before requesting a new quote"
		}
	case "persistent_consent_required":
		if route == "/jobs/isolated/start" || route == "/jobs/isolated/quote" {
			err.Message = "match the approved recovery policy on quote and start. Use --retry-isolation only if approved with --persistent-recovery and specify --max-total-micros on start"
			break
		}
		err.Message = "the recovery policy must match the quote. Review paid replacements with no total cap before authorizing --persistent-recovery"
	case "continuous_consent_required":
		err.Message = "review automatic renewals and replacements before authorizing --continuous with both spending limits and no total cap"
	case "spend_limit_required":
		if route == "/jobs/isolated/start" {
			err.Message = "match the quoted mode and recovery policy (--recover and --persistent-recovery only if approved). Check --max-micros for fixed runs or --max-hourly-micros and --max-first-window-micros for --continuous"
			break
		}
		err.Message = "check --max-eur for a fixed duration or both --max-hourly-eur and --max-first-window-eur for --continuous. Request a quote within your approved budget"
	case "insufficient_balance":
		err.Message = "insufficient GPU balance, check nan gpu status or choose a shorter duration"
	case "compatibility_consent_required":
		err.Message = "unverified model, review compatibility before using --accept-unverified"
	case "hf_consent_required":
		err.Message = "restricted weights, review the sharing terms before using --accept-restricted"
	case "hf_unavailable":
		err.Message = "could not verify Hugging Face access, try again later"
	case "hf_gated":
		err.Message = "request access or accept the terms on Hugging Face, then check the account connected in Dedicated GPU"
	case "hf_access_required", "hf_invalid_token":
		err.Message = "connect a Hugging Face token with read access to this repository in Dedicated GPU"
	case "no_capacity", "no_capacity_for_hardware_floor":
		err.Message = "no compatible GPU available, try another region or quote later"
	case "invalid_dataset":
		err.Message = "invalid dataset. Use UTF-8 JSONL without a BOM, no duplicate JSON keys and nonempty text. Limit each line to 64 KiB and the file to 8 MiB. For training or fine-tuning, use one text field per row with at least two tokens. For abliteration only, use 128 to 512 positive/negative pairs without <| and keep all prompts distinct after tokenization. Each prompt including the chat template must fit within --sequence-length"
	case "training_checkpoint_too_large":
		err.Message = "full training would exceed the 64 GiB checkpoint limit. Request a finetune quote for LoRA or choose a smaller model"
	case "job_model_too_large":
		err.Message = "the model exceeds the input limit for this job. Choose a smaller model within the 128 GiB LoRA limit"
	case "architecture_unsupported":
		err.Message = "the model architecture or tokenizer is incompatible with this operation. Check the model type in config.json and choose a supported checkpoint"
	case "quantization_unsupported":
		err.Message = "this operation requires a dense Llama, Mistral, Qwen2 or Qwen3 checkpoint with aligned projection dimensions. Check the source architecture and output format"
	case "unsupported_weights":
		if err.Status == http.StatusUnprocessableEntity && (route == "/jobs/check" || route == "/jobs/quotes") && wire.ModelIssue == "pytorch_only" {
			err.GPUModelIssue = wire.ModelIssue
		}
		err.Message = "could not validate the weights. Check the Safetensors format, shard layout, file sizes and checkpoint metadata"
	case "invalid_spec", "invalid_model", "invalid_payload", "invalid_request", "unsupported_model",
		"invalid_lora", "lora_unsupported", "lora_changed", "model_mismatch",
		"vision_layout_unsupported", "context_metadata_missing", "invalid_engine_config", "conflicting_engine_config",
		"billing_mode_required", "currency_required", "invalid_recovery", "no_recovery_capacity", "unavailable",
		"invalid_region", "invalid_minutes", "invalid_key_name", "rate_limited", "key_limit", "endpoint_limit",
		"context_exceeds_model", "not_found", "checkpoint_unavailable", "artifact_unavailable":
		err.Message = strings.ReplaceAll(wire.Error, "_", " ")
	default:
		err.GPUCode = "gpu_request_failed"
		err.Message = fmt.Sprintf("Dedicated GPU request failed (HTTP %d). Check nan gpu status", resp.StatusCode)
	}
	return err
}

func (c *Client) GPU(ctx context.Context, method, path string, body, out any) error {
	// Project, volume and dataset parts are immutable at a given offset. Retry only the
	// identical bytes. Never replay a create, quote, start, stop or finish.
	if _, binary := body.([]byte); method == http.MethodPut && (binary && machineUploadPart.MatchString(path) || body == nil && machineStagePart.MatchString(path)) {
		return c.retryMachinePart(ctx, func() error { return c.gpuJSON(ctx, method, path, body, out) })
	}
	return c.gpuJSON(ctx, method, path, body, out)
}

func (c *Client) gpuJSON(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.gpuRequest(ctx, method, path, body, false)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxResponseBytes || json.Unmarshal(b, out) != nil {
		return ErrInvalidGPUResponse
	}
	return nil
}

const GPUChunkSize = 8 << 20

// ErrInvalidGPUResponse marks a response body this CLI cannot decode.
var ErrInvalidGPUResponse = errors.New("invalid response from Dedicated GPU")

func (c *Client) GPUArtifact(ctx context.Context, id string, size int64, dst io.Writer) error {
	if size <= 0 {
		return errors.New("no artifact available for this job")
	}
	// Match the job store limit of 8192 parts per object.
	if size > 8192*int64(GPUChunkSize) {
		return errors.New("artifact exceeds the 64 GiB limit")
	}
	for part := 0; size > 0; part++ {
		path := "/jobs/" + url.PathEscape(id) + "/artifact?part=" + strconv.Itoa(part)
		want := min(size, GPUChunkSize)
		if err := c.copyGPUPart(ctx, path, dst, want); err != nil {
			return fmt.Errorf("artifact part %d: %w", part, err)
		}
		size -= want
	}
	return nil
}

func (c *Client) openGPUPart(ctx context.Context, path string) (io.ReadCloser, error) {
	resp, err := c.gpuRequest(ctx, http.MethodGet, path, nil, true)
	if err != nil {
		return nil, err
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/octet-stream" || resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, errors.New("expected a binary response")
	}
	return resp.Body, nil
}

func (c *Client) copyGPUPart(ctx context.Context, path string, dst io.Writer, want int64) error {
	body, err := c.openGPUPart(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	n, err := io.Copy(dst, io.LimitReader(body, want+1))
	if err != nil {
		return err
	}
	if n != want {
		return errors.New("unexpected size")
	}
	return nil
}

// MachineReadTransient identifies transient failures for reads and immutable
// project parts. Never retry a non-idempotent request using this policy.
func MachineReadTransient(err error) bool {
	var remote *Error
	if errors.As(err, &remote) {
		return remote.Status == http.StatusTooManyRequests || remote.Status >= 500 && remote.Status < 600
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		// macOS can report a lost connection as a missing DNS record.
		return dns.IsTimeout || dns.IsTemporary || dns.IsNotFound
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// The API wraps all HTTP transport errors as unreachable, including
	// certificate and protocol failures. Retry only timeouts and socket I/O.
	var transport net.Error
	var socket *net.OpError
	if errors.As(err, &transport) {
		return transport.Timeout() || errors.As(err, &socket)
	}
	return errors.Is(err, ErrUnreachable)
}

// GPUMachineLargeBytes is the largest supported Machine project or output.
// Callers enforce the selected storage profile before starting the transfer.
const GPUMachineLargeBytes int64 = 4 << 30

// GPUMachineDatasetBytes is the largest reusable dataset a Machine can stage.
const GPUMachineDatasetBytes int64 = 8 << 30

// GPUMachineFile streams an immutable file ID so a newer checkpoint cannot
// silently replace the one selected at the start of this download.
func (c *Client) GPUMachineFile(ctx context.Context, id, fileID string, size int64, dst io.Writer) error {
	if size <= 0 || size > GPUMachineLargeBytes {
		return ErrInvalidGPUResponse
	}
	prefix := "/machines/" + url.PathEscape(id) + "/files/" + url.PathEscape(fileID) + "/parts/"
	return c.downloadMachineParts(ctx, prefix, 0, size, dst)
}

// GPUMachineVolume resumes only at a part boundary of an immutable snapshot.
func (c *Client) GPUMachineVolume(ctx context.Context, id string, size, offset int64, dst io.Writer) error {
	if size <= 0 || size > 64<<30 || offset < 0 || offset >= size || offset%GPUChunkSize != 0 {
		return ErrInvalidGPUResponse
	}
	return c.downloadMachineParts(ctx, "/machines/volumes/"+url.PathEscape(id)+"/parts/", int(offset/GPUChunkSize), size-offset, dst)
}

func (c *Client) downloadMachineParts(ctx context.Context, prefix string, part int, size int64, dst io.Writer) error {
	// Scope the longer timeout to each file part. Preserve the shared
	// transport, redirect policy, caller deadline and ordinary JSON timeouts.
	downloader := *c
	client := *c.http
	client.Timeout = 2 * time.Minute
	downloader.http = &client

	// Hold one complete chunk plus an overrun sentinel. A partial response
	// must not reach the destination or its digest before a successful retry.
	buf := make([]byte, min(size, GPUChunkSize)+1)

	for ; size > 0; part++ {
		want := min(size, GPUChunkSize)
		if err := downloader.retryMachinePart(ctx, func() error { return downloader.readMachinePart(ctx, prefix+strconv.Itoa(part), buf[:want+1]) }); err != nil {
			return err
		}
		n, err := dst.Write(buf[:want])
		if err != nil {
			return err
		}
		if int64(n) != want {
			return io.ErrShortWrite
		}
		size -= want
	}
	return nil
}

func (c *Client) retryMachinePart(ctx context.Context, transfer func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := transfer()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || attempt >= 2 || !MachineReadTransient(err) {
			return err
		}
		delay := time.Second << attempt
		var remote *Error
		if errors.As(err, &remote) && remote.retryAfter != "" {
			delay = max(delay, machineRetryAfter(remote.retryAfter, c.now()))
			// Don't let an untrusted header keep a transfer waiting indefinitely
			// or resend a request sooner than the server permits.
			if delay > c.http.Timeout {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.after(delay):
		}
	}
}

func machineRetryAfter(header string, now time.Time) time.Duration {
	// Saturate at uint32 seconds to avoid overflowing a time.Duration.
	if seconds, err := strconv.ParseUint(header, 10, 32); err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(header); err == nil {
		return at.Sub(now)
	}
	return 0
}

func (c *Client) readMachinePart(ctx context.Context, path string, buf []byte) error {
	body, err := c.openGPUPart(ctx, path)
	if err != nil {
		var remote *Error
		if errors.As(err, &remote) && (remote.Status == http.StatusNotFound || remote.Status == http.StatusGone) {
			if strings.HasPrefix(path, "/machines/volumes/") {
				remote.Message = "snapshot unavailable. Check nan gpu machines volume list"
				return err
			}
			remote.Message = "machine file unavailable. It may have expired or a newer checkpoint replaced it. Check nan gpu machines get MACHINE_ID before downloading again"
		}
		return err
	}
	defer func() { _ = body.Close() }()
	// Require clean EOF after the expected bytes. ReadFull into the entire
	// buffer would conflate a missing trailer with a clean end of payload.
	for len(buf) > 0 {
		n, readErr := body.Read(buf)
		buf = buf[n:]
		if len(buf) == 0 {
			return ErrInvalidGPUResponse
		}
		if readErr == io.EOF {
			if len(buf) == 1 {
				return nil
			}
			return io.ErrUnexpectedEOF
		}
		if readErr != nil {
			// A reset after valid response headers interrupts the part even
			// when the transport's stream error has no public Go type.
			return fmt.Errorf("%w: %w", io.ErrUnexpectedEOF, readErr)
		}
	}
	return ErrInvalidGPUResponse
}
