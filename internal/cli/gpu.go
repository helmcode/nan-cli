package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/session"
)

type gpuCommands func() *app

func newGPUCmd(get func() *app) *cobra.Command {
	g := gpuCommands(get)
	cmd := &cobra.Command{
		Use: "gpu", Short: "Manage dedicated GPU endpoints, keys, machines and batch jobs",
		Long: `Compare inference engines offline with nan gpu engines.
For live requests sign in with nan auth login, then run nan gpu status --json.
Online GPU commands use your signed-in session even when NAN_TOKEN is set.

Checking a model and requesting quotes do not reserve credit. Launching with
a quote ID spends credit. Choose a maximum total in EUR or authorize
continuous inference with no total cap by default. After launch, use
nan gpu budget to set a total limit on a continuous service. Billing starts at
allocation and includes startup and release. With --json, read successful
results from stdout and errors from stderr. Check the exit code first.`,
	}
	status := g.command("status", "Show credit, endpoint IDs, progress and costs", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		return gpuQuery(c.Context(), a, "", nil)
	})
	status.Long = status.Short + ".\n\n" + continuousHelp
	cmd.AddCommand(status, g.incidents(), g.budget(), g.engines(), g.compare(), g.comparisonCost(), g.keys(), g.model(false), g.model(true), g.launch(false), g.stop(false), g.jobs(), g.machines(), g.storage())
	return cmd
}

func (g gpuCommands) command(use, short string, validate cobra.PositionalArgs, run func(*app, *cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: func(c *cobra.Command, args []string) error {
		// Do not create a key or download a file literally named --json if
		// a caller forgot the preceding flag's required value.
		var missing error
		c.Flags().Visit(func(f *pflag.Flag) {
			if f.NoOptDefVal == "" && (f.Value.String() == "--json" || strings.HasPrefix(f.Value.String(), "--json=")) {
				missing = gpuInvalid("--" + f.Name + " requires a value before --json")
			}
		})
		if missing != nil {
			return missing
		}
		if err := validate(c, args); err != nil {
			var local *gpuReportedError
			if errors.As(err, &local) {
				return err
			}
			return gpuProblem("invalid_arguments", "check the command arguments with --help", err)
		}
		return nil
	}, RunE: func(c *cobra.Command, args []string) error {
		a := g()
		if !a.session.SignedIn() {
			return session.ErrNotLoggedIn
		}
		// Let a cancelled download remove its temporary file and an interrupted
		// launch explain how to check for a billable allocation.
		switch c.Name() {
		case "delete-snapshot", "exec", "result", "pause", "push", "pull", "stage", "delete", "rm", "clean", "launch", "set", "download", "create", "publish", "enable", "cancel", "start", "output", "logs", "checkpoint", "upload", "wait", "stop", "request":
			ctx, cancel := signal.NotifyContext(c.Context(), os.Interrupt)
			defer cancel()
			c.SetContext(ctx)
		}
		return run(a, c, args)
	}}
}

func validGPUID(id string) bool {
	return runIDPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

func gpuIDArg(_ *cobra.Command, args []string) error {
	if len(args) != 1 || !validGPUID(args[0]) {
		return gpuInvalid("provide one nonzero UUID")
	}
	return nil
}

var gpuRepo = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,95}/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,95}$`)

func gpuModel(input string) (string, error) {
	s := strings.TrimPrefix(strings.TrimSpace(input), "https://huggingface.co/")
	if !gpuRepo.MatchString(s) || strings.Contains(s, "..") || strings.Contains(s, "--") || strings.HasSuffix(s, ".git") {
		return "", gpuInvalid("use a Hugging Face owner/repository ID")
	}
	return s, nil
}

type gpuEngineOptions struct {
	Context       int   `json:"max_model_len,omitempty"`
	Sequences     int   `json:"max_num_seqs,omitempty"`
	PrefixCaching *bool `json:"enable_prefix_caching,omitempty"`
}

type gpuQuote struct {
	EngineConfig         *gpuEngineOptions `json:"engine_config,omitempty"`
	Revision             string            `json:"revision,omitempty"`
	MinCheckpointStep    int               `json:"min_checkpoint_step,omitempty"`
	AllowStaleCheckpoint bool              `json:"allow_stale_checkpoint,omitempty"`
	Engine               string            `json:"inference_engine,omitempty"`
	Quantization         string            `json:"quantization,omitempty"`
	Model                string            `json:"model,omitempty"`
	LoRA                 string            `json:"lora,omitempty"`
	TextOnly             bool              `json:"text_only,omitempty"`
	Minutes              *int              `json:"minutes,omitempty"`
	Recovery             string            `json:"recovery,omitempty"`
	PersistentRecovery   bool              `json:"persistent_recovery,omitempty"`
	Currency             string            `json:"currency,omitempty"`
	Billing              string            `json:"billing_mode,omitempty"`
	Region               string            `json:"region,omitempty"`
	Spot                 bool              `json:"spot,omitempty"`
	Context              int               `json:"context_length,omitempty"`
	Sequences            int               `json:"max_sequences,omitempty"`
	Job                  *gpuJobSpec       `json:"job,omitempty"`
}

func (q *gpuQuote) flags(c *cobra.Command) {
	q.Currency, q.Billing = "eur", "allocation"
	q.Minutes = c.Flags().Int("minutes", 0, "required time limit in minutes (5 to 120)")
	c.Flags().StringVar(&q.Region, "region", "", "Africa, Asia, Europe, Latam, North America or Oceania")
	c.Flags().BoolVar(&q.Spot, "spot", false, "request interruptible capacity without automatic replacement")
}

func (q gpuQuote) request(ctx context.Context, a *app, path string) error {
	if q.Recovery != "continuous" && (q.Minutes == nil || *q.Minutes < 5 || *q.Minutes > 120) {
		return gpuInvalid("set --minutes between 5 and 120")
	}
	err := gpuQuery(ctx, a, path+"/quotes?regions=2", q)
	var refusal *api.Error
	if !errors.As(err, &refusal) || len(refusal.GPUAlternatives) == 0 {
		return err
	}
	if q.Recovery == "continuous" || refusal.Status == http.StatusServiceUnavailable && !q.Spot {
		refusal.GPUAlternatives = nil
		return err
	}
	reason := "requested GPU capacity unavailable"
	switch refusal.GPUCode {
	case "no_recovery_capacity":
		reason = "automatic replacement unavailable for this selection"
	case "no_capacity_for_hardware_floor":
		reason = "no available GPUs meet the model's hardware requirements in this selection"
	case "unavailable":
		reason = "Spot pricing temporarily unavailable"
	}
	refusal.Message = reason + ". Alternatives are estimates only. Request a new quote and review the total before launch"
	if a.p.JSONMode() {
		return err
	}
	var choices strings.Builder
	for _, option := range refusal.GPUAlternatives {
		label := "GPU"
		if option.GPUCount > 1 {
			label = "GPUs"
		}
		fmt.Fprintf(&choices, "\n  --region %q --spot=%t    %d %s    %s/hr total", option.Region, option.Spot, option.GPUCount, label, gpuEUR(option.HourlyMicros))
	}
	return fmt.Errorf("%w%s", err, choices.String())
}

func (q *gpuQuote) selectEngine(input string, hasQuantization bool) error {
	model, suffix, hasSuffix := strings.Cut(strings.TrimPrefix(strings.TrimSpace(input), "https://huggingface.co/"), ":")
	id, err := gpuModel(model)
	if err != nil {
		return err
	}
	q.Model = id
	switch q.Engine {
	case "auto":
		q.Engine = ""
	case "llama.cpp":
		q.Engine = "llama_cpp"
	case "llama_cpp", "transformers", "vllm":
	default:
		return gpuInvalid("choose --engine auto, vllm, llama_cpp or transformers")
	}
	q.Quantization = strings.ToUpper(q.Quantization)
	if hasSuffix {
		suffix = strings.ToUpper(suffix)
		if hasQuantization && suffix != q.Quantization {
			return gpuInvalid("choose a single GGUF format with MODEL:FORMAT or --quantization")
		}
		q.Quantization = suffix
	}
	if hasSuffix || hasQuantization {
		if !api.ValidGGUFLabel(q.Quantization) {
			return gpuInvalid("use a GGUF format such as Q4_K_M")
		}
		if q.Engine != "" && q.Engine != "llama_cpp" {
			return gpuInvalid("GGUF requires --engine auto or llama_cpp")
		}
	}
	if (q.Engine == "llama_cpp" || q.Engine == "transformers" || q.Quantization != "") && (q.LoRA != "" || q.Sequences > 1) {
		return gpuInvalid("this engine requires one sequence and no LoRA. Use --engine vllm for adapters or concurrent sequences")
	}
	return nil
}

func (g gpuCommands) model(quote bool) *cobra.Command {
	use, short := "check MODEL", "Check Hugging Face model compatibility without reserving credit"
	if quote {
		use, short = "quote MODEL", "Compare time-limited or continuous GPU offers without reserving credit"
	}
	var q gpuQuote
	var loraJob string
	var continuous, prefixCaching bool
	cmd := g.command(use, short, cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		if c.Flags().Changed("revision") && !revision40(q.Revision) {
			return gpuInvalid("set --revision to a full 40-character lowercase hexadecimal commit SHA")
		}
		if c.Flags().Changed("lora-job") {
			if c.Flags().Changed("lora") || !validGPUID(loraJob) {
				return gpuInvalid("use --lora-job with one completed finetune job UUID, or --lora with a Hugging Face adapter")
			}
			q.LoRA = "job:" + strings.ToLower(loraJob)
		}
		if err := q.selectEngine(args[0], c.Flags().Changed("quantization")); err != nil {
			return fmt.Errorf("%w\n%s", err, engineGuideHint)
		}
		if c.Flags().Changed("lora") {
			var err error
			q.LoRA, err = gpuModel(q.LoRA)
			if err != nil {
				return err
			}
		}
		if !quote {
			return engineGuidance(gpuQuery(c.Context(), a, "/model-info", q))
		}
		if err := validateInferenceRecovery(c, continuous, q.PersistentRecovery); err != nil {
			return err
		}
		if continuous {
			if c.Flags().Changed("minutes") || c.Flags().Changed("spot") {
				return gpuInvalid("--continuous cannot be combined with --minutes or --spot")
			}
			q.Recovery = "continuous"
		}
		if c.Flags().Changed("context-length") && q.Context < 1 || c.Flags().Changed("max-sequences") && q.Sequences < 1 {
			return gpuInvalid("context length and max sequences must be positive")
		}
		if c.Flags().Changed("enable-prefix-caching") {
			if q.Engine == "transformers" || q.Engine == "llama_cpp" || q.Quantization != "" {
				return gpuInvalid("--enable-prefix-caching requires vLLM")
			}
			// The API rejects legacy sizing fields alongside engine_config.
			q.EngineConfig = &gpuEngineOptions{Context: q.Context, Sequences: q.Sequences, PrefixCaching: &prefixCaching}
			q.Context, q.Sequences = 0, 0
		}
		return engineGuidance(q.request(c.Context(), a, ""))
	})
	cmd.Long = short + ".\n" + engineGuideHint + ".\n" + engineGuideDocs
	cmd.Flags().StringVar(&q.Revision, "revision", "", "pin the base model to a full 40-character lowercase hexadecimal commit SHA")
	cmd.Flags().StringVar(&q.Engine, "engine", "auto", "inference engine (auto, vllm, llama_cpp or transformers). llama_cpp and transformers serve text only, one sequence at a time")
	cmd.Flags().StringVar(&q.Quantization, "quantization", "", "GGUF format, e.g. Q4_K_M (also accepted as MODEL:Q4_K_M)")
	cmd.Flags().StringVar(&loraJob, "lora-job", "", "your completed NaN finetune job UUID (vLLM only, exclusive with --lora)")
	cmd.Flags().StringVar(&q.LoRA, "lora", "", "Hugging Face owner/adapter ID")
	cmd.Flags().BoolVar(&q.TextOnly, "text-only", false, "disable image inputs")
	if quote {
		q.flags(cmd)
		cmd.Example = "  nan gpu quote owner/model --continuous --persistent-recovery --json"
		cmd.Long += "\n\nChoose --minutes or --continuous. Spot requires --minutes.\n" + continuousHelp
		cmd.Flags().Lookup("minutes").Usage = "time limit in minutes (5 to 120), required unless --continuous"
		cmd.Flags().BoolVar(&q.PersistentRecovery, "persistent-recovery", false, persistentInferenceFlag)
		cmd.Flags().BoolVar(&continuous, "continuous", false, "quote renewable on-demand inference with automatic replacement and no total cap by default")
		cmd.Flags().BoolVar(&prefixCaching, "enable-prefix-caching", false, "set vLLM prefix caching. Use =false for paired comparisons")
		cmd.Flags().IntVar(&q.Context, "context-length", 0, "context length in tokens")
		cmd.Flags().IntVar(&q.Sequences, "max-sequences", 0, "maximum concurrent sequences")
	}
	return cmd
}

var euroPattern = regexp.MustCompile(`^[0-9]{1,13}(\.[0-9]{1,6})?$`)

// Never round a spending limit through floating point.
func gpuMicros(eur string) (int64, error) {
	if euroPattern.MatchString(eur) {
		whole, fraction, _ := strings.Cut(eur, ".")
		micros, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 6-len(fraction)), 10, 64)
		if err == nil && micros > 0 {
			return micros, nil
		}
	}
	return 0, gpuInvalid("set --max-eur to a positive total in EUR with up to six decimal places")
}

func (g gpuCommands) launch(job bool) *cobra.Command {
	path := "/deployments"
	if job {
		path = "/jobs"
	}
	var eur, hourly, first string
	var in gpuLaunch
	cmd := g.command("launch QUOTE_ID", "Start a paid allocation with explicit spending limits", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if err := in.limits(c, eur, hourly, first); err != nil {
			return err
		}
		in.ID, in.Billing = args[0], "allocation"
		err := gpuQuery(c.Context(), a, path, in)
		if !gpuOutcomeUnknown(err) {
			return err
		}
		check := "nan gpu status"
		if job {
			check = "nan gpu jobs ls"
		}
		hint := "launch outcome unknown, billing may have started. Run " + check + " before retrying or requesting a new quote"
		return gpuProblem("launch_outcome_unknown", hint, fmt.Errorf("%s. %w", hint, err))
	})
	cmd.Flags().StringVar(&eur, "max-eur", "", "required maximum total cost in EUR including startup and release")
	if !job {
		cmd.Example = "  nan gpu launch QUOTE_ID --continuous --persistent-recovery --max-hourly-eur HOURLY --max-first-window-eur FIRST_HOLD"
		cmd.Long = cmd.Short + ".\nUse --max-eur for a fixed duration. For continuous inference, supply\n--continuous, --max-hourly-eur and --max-first-window-eur together.\n\n" + continuousHelp
		cmd.Flags().Lookup("max-eur").Usage = "maximum total EUR including startup and release, required for fixed duration"
		cmd.Flags().BoolVar(&in.PersistentRecovery, "persistent-recovery", false, persistentInferenceFlag)
		cmd.Flags().BoolVar(&in.Continuous, "continuous", false, "authorize automatic renewals and replacements with no total cap by default")
		cmd.Flags().StringVar(&hourly, "max-hourly-eur", "", "maximum EUR/hour for continuous inference and replacements")
		cmd.Flags().StringVar(&first, "max-first-window-eur", "", "maximum EUR for the initial hold only, including startup and release")
	}
	cmd.Flags().BoolVar(&in.Restricted, "accept-restricted", false, "allow restricted weights to be shared with the rented GPU")
	cmd.Flags().BoolVar(&in.Unverified, "accept-unverified", false, "accept startup charges even if the unverified model fails to load")
	return cmd
}

func (g gpuCommands) stop(job bool) *cobra.Command {
	var ifIdle bool
	cmd := g.command("stop ID", "Request a final stop, billable until release is verified", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		check := "nan gpu status"
		if job {
			check = "nan gpu jobs show " + args[0]
		}
		action := "/stop"
		if ifIdle {
			// A server that predates conditional stops must never stop a busy endpoint.
			action = "/stop-if-idle"
		}
		return gpuChange(c.Context(), a, http.MethodPost, "/deployments/"+args[0]+action, "stop requested, run "+check+" until release is confirmed")
	})
	if !job {
		cmd.Long = cmd.Short + ". For continuous inference, use the stable endpoint_id from nan gpu status --json, including during recovery."
		cmd.Flags().BoolVar(&ifIdle, "if-idle", false, "refuse to stop when requests are pending (billing continues, no automatic retry)")
	}
	return cmd
}

func gpuChange(ctx context.Context, a *app, method, path, msg string) error {
	var result struct {
		OK bool `json:"ok"`
	}
	if err := a.client.GPU(ctx, method, path, nil, &result); err != nil {
		return err
	}
	if !result.OK {
		return errors.New("GPU change was not confirmed")
	}
	if a.p.JSONMode() {
		return a.p.JSON(result)
	}
	a.p.Success("%s", msg)
	return nil
}

// Keep the full public wire shape for agents. The terminal uses just the
// fields needed to compare offers and to check progress.
type gpuViewData struct {
	api.GPUJobDiagnostic
	Revision     string                   `json:"revision"`
	Capabilities gpuInferenceCapabilities `json:"inference_capabilities"`
	gpuCheckpoint
	LoRA                           json.RawMessage
	ContextLength                  int              `json:"context_length"`
	EngineConfig                   gpuEngineOptions `json:"engine_config"`
	Engine                         string           `json:"inference_engine"`
	Validation                     string           `json:"validation_status"`
	Quantization                   string
	Quantizations                  []string
	Events                         []gpuObservation `json:"startup_events"`
	EffectiveEager                 *bool            `json:"effective_enforce_eager"`
	ID, Model, Region, GPU         string
	Status, Compatibility, Failure string
	FailureCode                    string `json:"failure_code"`
	Unlimited                      bool
	Recovery                       string
	GPUCount                       int    `json:"gpu_count"`
	EndpointID                     string `json:"endpoint_id"`
	Phase                          string `json:"startup_phase"`
	Cost                           int64  `json:"cost_micros"`
	MaxCost                        int64  `json:"max_cost_micros"`
	Hourly                         int64  `json:"hourly_micros"`
	Expires                        string `json:"expires_at"`
	Startup                        int    `json:"startup_seconds"`
	Release                        int    `json:"release_seconds"`
	Minutes                        *int
	Spot                           *bool
	Restricted                     bool
	Billing                        string `json:"billing_mode"`
	ReservationMinutes             int    `json:"reservation_minutes"`
	ReservationExpires             string `json:"reservation_expires_at"`
	FirstWindow                    int64  `json:"first_window_cost_micros"`
	DemandCap                      int64  `json:"demand_cap_micros"`
	RecoveryAttempts               int    `json:"recovery_attempts"`
	PersistentRecovery             bool   `json:"persistent_recovery"`
	RecoveryRetryAt                string `json:"recovery_retry_at"`
	Recovering                     bool
	Consent                        bool     `json:"requires_consent"`
	Reasons                        []string `json:"compatibility_reasons"`
	Context                        int      `json:"supported_context_length"`
	Images                         bool     `json:"supports_images"`
	Job                            *gpuJobSpec
	JobState                       string         `json:"job_state"`
	Plan                           jobPlanReceipt `json:"plan"`
	Step, Total                    int
	Checkpoint                     bool  `json:"has_checkpoint"`
	Bytes                          int64 `json:"artifact_bytes"`
	UploadBytes                    int64 `json:"upload_bytes"`
}

func (v gpuViewData) singleSequence() bool {
	return v.Engine == "llama_cpp" || v.Engine == "transformers"
}

func (v gpuViewData) selectionError() error {
	if v.Engine == "unknown" {
		return gpuProblem("unrecognized_engine", "unrecognized inference engine. Run nan update and check the model again", nil)
	}
	return gpuProblem("engine_mismatch", "the response did not confirm the same model, engine, format and adapter. Check the selection before requesting another quote", nil)
}

const gpuJobAdapter = "_nan--jobs/"

func (v gpuViewData) jobRevision() string {
	var adapter struct{ Model, Revision string }
	if (v.Engine != "vllm" && (v.Job == nil || v.Job.LoRAJob == "")) || json.Unmarshal(v.LoRA, &adapter) != nil || !strings.HasPrefix(adapter.Model, gpuJobAdapter) || !revision40(adapter.Revision) {
		return ""
	}
	return adapter.Revision
}

// Never display an offer for a silently substituted engine or GGUF format.
func (v gpuViewData) matchesEngine(request gpuQuote) bool {
	if v.Engine == "unknown" || request.Engine != "" && request.Engine != v.Engine {
		return false
	}
	if request.Quantization != "" && request.Quantization != v.Quantization {
		return false
	}
	if v.Quantization != "" && v.Engine != "llama_cpp" {
		return false
	}
	// json.RawMessage keeps explicit JSON null as bytes. Both null and
	// an omitted field mean the server selected no adapter.
	hasAdapter := len(v.LoRA) > 0 && string(v.LoRA) != "null"
	if request.LoRA != "" || v.Engine != "" && hasAdapter {
		var adapter struct{ Model string }
		if request.LoRA == "" || json.Unmarshal(v.LoRA, &adapter) != nil {
			return false
		}
		if job, managed := strings.CutPrefix(request.LoRA, "job:"); managed {
			if adapter.Model != gpuJobAdapter+job || v.jobRevision() == "" {
				return false
			}
		} else if !strings.EqualFold(adapter.Model, request.LoRA) {
			return false
		}
	}
	if v.singleSequence() && (v.Images || request.LoRA != "" || request.Sequences > 1 || v.EngineConfig.Sequences > 1) {
		return false
	}
	return v.Engine == "" || strings.EqualFold(v.Model, request.Model)
}

func (v gpuViewData) checkInference(request gpuQuote) error {
	if request.Revision != "" && (v.Revision != request.Revision || !strings.EqualFold(v.Model, request.Model) || v.Engine == "" || v.Job != nil) {
		return gpuProblem("revision_mismatch", "the server did not confirm the requested model revision and engine. Check the commit SHA and server support before quoting again", nil)
	}
	if cfg := request.EngineConfig; cfg != nil && cfg.PrefixCaching != nil {
		got := v.EngineConfig
		if v.Engine != "vllm" || got.PrefixCaching == nil || *got.PrefixCaching != *cfg.PrefixCaching ||
			cfg.Context != 0 && cfg.Context != got.Context || cfg.Sequences != 0 && cfg.Sequences != got.Sequences {
			return v.selectionError()
		}
	}
	if !v.matchesEngine(request) {
		return v.selectionError()
	}
	return nil
}

func gpuQuery(ctx context.Context, a *app, path string, body any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	var raw json.RawMessage
	if err := a.client.GPU(ctx, method, path, body, &raw); err != nil {
		var refusal *api.Error
		if errors.As(err, &refusal) && refusal.FailureReason != "" {
			refusal.Message = "Quote expired or changed. " + gpuJobAdvice(refusal.GPUJobDiagnostic)
		}
		if request, ok := body.(gpuQuote); ok {
			return gpuAdapterHint(request, err)
		}
		return err
	}
	var r struct {
		Currency                  string
		Balance                   int64 `json:"balance_micros"`
		Available                 int64 `json:"available_micros"`
		ActiveJobs                int   `json:"active_jobs"`
		UnavailableJobs           int   `json:"unavailable_jobs"`
		Deployments, Quotes, Jobs []gpuViewData
		Deployment, Job           *gpuViewData
	}
	var info gpuViewData
	var public map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	inference := path == "" || path == "/model-info" || strings.HasPrefix(path, "/quotes?")
	if decoder.Decode(&public) != nil || !gpuPublicValue(public, 0, inference, gpuJobViewKey(method, path)) {
		return errors.New("invalid GPU response")
	}
	// Render both the terminal and JSON from the same filtered response.
	raw, err := json.Marshal(public)
	if err != nil || json.Unmarshal(raw, &r) != nil {
		return errors.New("invalid GPU response")
	}
	p := a.p
	switch {
	case path == "/model-info" && json.Unmarshal(raw, &info) == nil && info.Model != "":
		if request, ok := body.(gpuQuote); ok {
			if err := info.checkInference(request); err != nil {
				return err
			}
		}
		if !p.JSONMode() {
			p.Line(fmt.Sprintf("%s   context %d tokens   images %t   %s", runs.SanitizeLine(info.modelLabel()), info.Context, info.Images, runs.SanitizeLine(info.Compatibility)))
			if len(info.Quantizations) > 0 {
				p.Line("GGUF formats   " + strings.Join(info.Quantizations, ", "))
			}
			info.Capabilities.show(p)
			info.warnings(p)
			if info.Engine != "" {
				p.Note("%s", engineGuideHint)
			}
		}
	case strings.Contains(path, "/quotes?") && r.Quotes != nil && r.Currency == "eur":
		if len(r.Quotes) == 0 {
			return gpuProblem("no_capacity", "no offers match, try another region, duration or capacity type", nil)
		}
		for _, q := range r.Quotes {
			if request, ok := body.(gpuQuote); ok && request.Job == nil {
				if err := q.checkInference(request); err != nil {
					return err
				}
				if q.Engine != r.Quotes[0].Engine || q.Quantization != r.Quotes[0].Quantization || q.jobRevision() != r.Quotes[0].jobRevision() {
					return q.selectionError()
				}
			}
			if request, ok := body.(gpuQuote); ok && request.Job != nil {
				if request.Revision != "" && (q.Revision != request.Revision || q.Model != request.Model || q.Job == nil || q.Job.Kind != request.Job.Kind) {
					return gpuProblem("revision_mismatch", "the offer did not confirm the requested model, job and revision. Check the tokenizer commit before quoting again", nil)
				}
				if request.Job.Kind == "abliterate" && (q.Job == nil || q.Job.Kind != request.Job.Kind || q.Job.Adapter != request.Job.Adapter || !q.Job.validEvaluationBudget()) {
					return gpuProblem("invalid_response", "the offer did not confirm the requested output mode and evaluation budget", nil)
				}
				if !request.matchesQuantizeAdapter(q, r.Quotes[0]) {
					return gpuProblem("lora_mismatch", "the offer did not confirm the requested GGUF format, base revision and NaN adapter job. Check the original model and adapter before quoting again", nil)
				}
				if err := request.checkResume(q.Job, r.Quotes[0].Job); err != nil {
					return err
				}
			}
			if request, ok := body.(gpuQuote); ok && request.Recovery == "continuous" {
				if !validGPUID(q.ID) || !q.continuousTerms() || q.PersistentRecovery != request.PersistentRecovery || q.FirstWindow != q.MaxCost || q.Revision != r.Quotes[0].Revision {
					return gpuProblem("continuous_quote_mismatch", "the server did not confirm consistent continuous inference terms. Request a fresh quote", nil)
				}
			} else if !validGPUID(q.ID) || q.MaxCost <= 0 || !q.capped() {
				return errors.New("expected a capped GPU quote without automatic recovery")
			}
		}
		if !p.JSONMode() {
			for _, q := range r.Quotes {
				q.offer(p)
			}
			if request, ok := body.(gpuQuote); ok && request.Job == nil && r.Quotes[0].Engine != "" {
				p.Note("%s", engineGuideHint)
			}
		}
	case path == "" && r.Deployments != nil && r.Currency == "eur":
		if !p.JSONMode() {
			p.Line("GPU balance " + gpuEUR(r.Balance) + "   available " + gpuEUR(r.Available))
			if r.ActiveJobs > 0 {
				label := "jobs"
				if r.ActiveJobs == 1 {
					label = "job"
				}
				p.Note("%d active %s - see nan gpu jobs ls", r.ActiveJobs, label)
			}
			gpuList(p, r.Deployments)
		}
	case path == "/jobs" && method == http.MethodGet && r.Jobs != nil:
		if !p.JSONMode() {
			if r.UnavailableJobs > 0 {
				label := "jobs"
				if r.UnavailableJobs == 1 {
					label = "job"
				}
				p.Note("%d %s unavailable. GPU billing may still be active. Check again before launching.", r.UnavailableJobs, label)
			}
			gpuList(p, r.Jobs)
		}
	case strings.HasPrefix(path, "/jobs/") && r.Job != nil && validGPUID(r.Job.ID):
		if !p.JSONMode() {
			r.Job.progress(p)
		}
	case (path == "/jobs" || path == "/deployments") && method == http.MethodPost && r.Deployment != nil && validGPUID(r.Deployment.ID):
		if in, ok := body.(gpuLaunch); ok && !r.Deployment.confirmsLaunch(in) {
			return errors.New("GPU deployment did not confirm the requested spending limits")
		}
		if !p.JSONMode() {
			r.Deployment.progress(p)
		}
	default:
		return errors.New("unexpected GPU response, check status before retrying")
	}
	if p.JSONMode() {
		return p.JSON(public)
	}
	return nil
}

// Keep the GPU wire format, including optional and zero-valued fields, but
// only publish reviewed metadata. Engine settings can themselves contain
// "tokens" in a field name (for instance max_num_batched_tokens).
func gpuPublicField(field string) bool {
	switch field {
	case "request_id", "currency", "balance_micros", "available_micros", "active_jobs", "unavailable_jobs", "deployments", "deployment", "quotes", "jobs", "job",
		"id", "model", "region", "gpu", "gpu_count", "vram_gb", "status", "endpoint_id", "platform_model", "base_url",
		"context_length", "max_sequences", "max_context_length", "supported_context_length", "supports_images", "runtime_profile", "inference_engine", "quantizations", "validation_status",
		"restricted", "text_only", "lora", "revision", "compatibility", "compatibility_reasons", "requires_consent", "min_hardware",
		"recipe", "url", "successful_engine_config", "engine_config", "max_model_len", "max_num_seqs", "max_num_batched_tokens",
		"gpu_memory_utilization", "enable_prefix_caching", "enable_chunked_prefill", "enforce_eager", "effective_enforce_eager", "dtype", "kv_cache_dtype",
		"generation_config", "scheduling_policy", "cost_micros", "max_cost_micros", "first_window_cost_micros", "hourly_micros",
		"spot", "recovery", "spot_cap_micros", "demand_cap_micros", "unlimited", "minutes", "reservation_minutes", "billing_mode",
		"startup_seconds", "release_seconds", "created_at", "ready_at", "expires_at", "reservation_expires_at",
		"billing_started_at", "billing_ended_at", "recovering", "recovery_attempts", "persistent_recovery", "recovery_retry_at", "startup_phase", "startup_events",
		"code", "at", "failure", "failure_code", "resume_id", "kind", "data_id", "resume_from", "steps", "sequence_length",
		"checkpoint_step", "checkpoint_at", "checkpoint_expires_at", "checkpoint_lag_steps", "checkpoint_status", "next_checkpoint_seconds",
		"restored_step", "restored_at", "restored_examples", "optimizer_restored", "restored_fingerprint", "replayed_steps", "cumulative_cost_micros", "steps_per_second", "eta_seconds",
		"resume_step", "resume_file", "resume_fingerprint",
		"quantization", "base_precision", "adapter", "learning_rate", "rank", "seed", "diffusion", "job_state", "step", "total", "artifact_bytes", "artifact_parts", "upload_bytes", "has_checkpoint":
		return true
	}
	return false
}

// Also reject recognizable credentials embedded in a public string. Short
// Hugging Face names and status codes such as hf_access_lost are public.
const gpuRedactionPattern = `(?i)(?:^|[^a-z0-9])(?:bearer[[:space:]]+|nan_session=|nan_pat_|hf_[a-z0-9]{20,}|sk-[a-z0-9_-]{8,}|eyJ[a-z0-9_-]+\.[a-z0-9_-]+\.)`

// time.Parse also accepts one-digit hours and out-of-range time zone offsets.
var gpuTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

var gpuCredential = regexp.MustCompile(gpuRedactionPattern + `|(?:^|[^a-z0-9])ngpu_`)

// A repository name can start with sk- or ngpu_. Check for full key
// formats there so a classifier named sk-classifier-v2 remains visible.
var (
	gpuRepoCredential = regexp.MustCompile(`(?i)(?:^|/)(?:nan_pat_|ngpu_[0-9a-f]{64}|hf_[a-z0-9]{20,}|sk-[a-z0-9_-]{20,}|eyJ[a-z0-9_-]+\.[a-z0-9_-]+\.)`)
	gpuFailureCode    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

func gpuPublicText(field, value string) string {
	if field == "model" || field == "lora" {
		if model, err := gpuModel(value); err == nil && !gpuRepoCredential.MatchString(model) {
			return model
		}
	}
	if gpuCredential.MatchString(value) || (field == "failure" || field == "failure_code") && !gpuFailureCode.MatchString(value) {
		return "[redacted]"
	}
	return value
}

func gpuPublicValue(value any, depth int, inference bool, jobKey string) bool {
	if depth > 12 {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		var detail api.GPUJobDiagnostic
		if depth > 0 && jobKey != "" {
			detail = gpuJobPlacement(v)
		}
		for key, item := range v {
			if key == "evaluation_max_tokens" {
				if v["kind"] != "abliterate" {
					delete(v, key)
				} else if item != json.Number("96") && item != json.Number("256") {
					// Never turn a malformed budget into a valid legacy offer.
					return false
				}
				continue
			}
			if key == "lora_job" {
				id, _ := item.(string)
				if v["kind"] != "quantize" || !validGPUID(id) || id != strings.ToLower(id) {
					delete(v, key)
				}
				continue
			}
			if inference && key == "revision" {
				if revision, ok := item.(string); !ok || !revision40(revision) {
					delete(v, key)
				}
				continue
			}
			if inference && key == "inference_capabilities" {
				if profile := gpuInferenceProfile(item); len(profile) > 0 {
					v[key] = profile
				} else {
					delete(v, key)
				}
				continue
			}
			if key == "plan" && depth > 0 && jobKey != "" {
				v[key] = gpuJobPlanView(v, item)
				continue
			}
			if !gpuPublicField(key) || !validCheckpointField(key, item) {
				delete(v, key)
				continue
			}
			switch key {
			case "recovery_retry_at":
				value, _ := item.(string)
				if !validRecoveryTime(value) {
					delete(v, key)
				}
				continue
			case "quantizations":
				list, _ := item.([]any)
				v[key] = api.GPUQuantizations(list)
				continue
			case "inference_engine":
				if item != "vllm" && item != "llama_cpp" && item != "transformers" {
					v[key] = "unknown"
				}
				continue
			case "validation_status":
				if item != "verified" && item != "compatible" && item != "experimental" {
					delete(v, key)
				}
				continue
			case "quantization":
				if label, ok := item.(string); !ok || (!api.ValidGGUFLabel(label) && !slices.Contains(strings.Fields(gpuFormats), label)) {
					delete(v, key)
				}
				continue
			}
			if key == "effective_enforce_eager" {
				if _, ok := item.(bool); !ok {
					delete(v, key)
				}
				continue
			}
			if key == "startup_events" {
				v[key] = gpuObservations(item)
				continue
			}
			childJob := ""
			if depth == 0 && key == jobKey {
				childJob = jobKey
			}
			if text, ok := item.(string); ok {
				v[key] = gpuPublicText(key, text)
			} else if !gpuPublicValue(item, depth+1, inference && depth == 0 && (key == "quotes" || key == "deployments"), childJob) {
				return false
			}
		}
		// The generic filter removed all three original fields.
		if detail.FailureReason != "" {
			v["failure_reason"] = detail.FailureReason
		}
		if detail.NewHourlyMicros > 0 {
			v["new_hourly_micros"] = detail.NewHourlyMicros
			v["new_max_cost_micros"] = detail.NewMaxCostMicros
		}
		if depth > 0 && jobKey != "" {
			// Reconstruct from known codes only. Never copy free text from a worker.
			if message := gpuFailureMessage(v, detail); message != "" {
				v["failure_message"] = message
			}
		}
		if !gpuPublicUploadBytes(v) {
			delete(v, "upload_bytes")
		}
	case []any:
		for i, item := range v {
			if text, ok := item.(string); ok {
				v[i] = gpuPublicText("", text)
			} else if !gpuPublicValue(item, depth+1, inference, jobKey) {
				return false
			}
		}
	}
	return true
}

func gpuPublicUploadBytes(fields map[string]any) bool {
	raw, ok := fields["upload_bytes"]
	if !ok {
		return true
	}
	number, ok := raw.(json.Number)
	if !ok {
		return false
	}
	size, err := strconv.ParseInt(string(number), 10, 64)
	if err != nil || size <= 0 || size > 64<<30 {
		return false
	}
	state, _ := fields["job_state"].(string)
	status, _ := fields["status"].(string)
	if state != "running" || (status != "starting" && status != "ready") {
		return false
	}
	for _, key := range []string{"artifact_bytes", "artifact_parts"} {
		value, exists := fields[key]
		if !exists {
			continue
		}
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		artifact, err := strconv.ParseInt(string(number), 10, 64)
		if err != nil || artifact != 0 {
			return false
		}
	}
	return true
}

func gpuEUR(micros int64) string {
	whole, fraction := micros/1000000, micros%1000000
	sign := ""
	if micros < 0 {
		whole, fraction, sign = -whole, -fraction, "-"
	}
	amount := fmt.Sprint(whole)
	for i := len(amount) - 3; i > 0; i -= 3 {
		amount = amount[:i] + "." + amount[i:]
	}
	if fraction != 0 {
		amount += strings.TrimRight(fmt.Sprintf(",%06d", fraction), "0")
	}
	return sign + amount + " €"
}

func gpuList(p *Printer, list []gpuViewData) {
	if len(list) == 0 {
		p.Note("No entries yet.")
	}
	rows := planRows(list)
	for i, item := range list {
		if v := item.Plan.view; v != nil && rows[strings.ToLower(v.Root)] != i {
			item.Plan = jobPlanReceipt{}
		}
		item.progress(p)
	}
}

func (v gpuViewData) modelLabel() string {
	label := v.Model
	if v.Engine != "" {
		label = strings.TrimSpace(label + "  " + v.Engine + " " + v.Quantization)
	}
	if v.Job == nil && revision40(v.Revision) {
		label += "  revision " + v.Revision
	}
	if revision := v.jobRevision(); revision != "" {
		label += "  LoRA revision " + revision
	}
	return label
}

func (v gpuViewData) warnings(p *Printer) {
	switch v.Validation {
	case "verified":
		p.Note("Your account previously generated output with this engine and revision.")
	case "compatible", "experimental":
		p.Note("Engine validation  %s", v.Validation)
	}
	if v.Restricted && v.jobRevision() != "" {
		p.Warn("Sharing your NaN adapter and any restricted base weights requires --accept-restricted")
	} else if v.Restricted {
		p.Warn("Restricted weights require --accept-restricted")
	}
	if v.Consent || v.Compatibility == "unverified" {
		reasons := runs.SanitizeLine(strings.Join(v.Reasons, ", "))
		if v.Validation == "verified" {
			if reasons == "" {
				reasons = "the compatibility risks"
			}
			p.Warn("Consent is still required despite the earlier run. Review %s before using --accept-unverified", reasons)
		} else {
			p.Warn("Unverified model %s requires --accept-unverified", reasons)
		}
	}
}

func (v gpuViewData) eagerLabel() string {
	if v.Job != nil || v.EffectiveEager == nil {
		return ""
	}
	if *v.EffectiveEager {
		return "Eager execution on"
	}
	return "Eager execution off"
}

func (v gpuViewData) offer(p *Printer) {
	mode := "on-demand"
	if v.Engine == "vllm" && v.EngineConfig.PrefixCaching != nil && *v.EngineConfig.PrefixCaching {
		p.Note("Prefix caching enabled. Paired comparisons require --enable-prefix-caching=false.")
	}
	if v.Spot != nil && *v.Spot {
		mode = "interruptible Spot"
	}
	if eager := v.eagerLabel(); eager != "" {
		mode += "  " + eager
	}
	label := v.modelLabel()
	if v.Job != nil {
		label = strings.TrimSpace(v.Job.label() + " " + label)
		if (v.Job.Kind == "finetune" || v.Job.LoRAJob != "") && importCommit.MatchString(v.Revision) {
			label += "  revision " + v.Revision
		}
	}
	p.Line(runs.SanitizeLine(fmt.Sprintf("%s  %s  %dx %s  %s  %s", v.ID, label, v.GPUCount, v.GPU, v.Region, mode)))
	if v.Recovery == "continuous" {
		if v.Expires != "" {
			p.Line("  Quote expires " + runs.SanitizeLine(v.Expires))
		}
		v.continuousSummary(p, true)
	} else {
		var minutes int
		if v.Minutes != nil {
			minutes = *v.Minutes
		}
		p.Line(fmt.Sprintf("  %s/hour   maximum %s   %d min   expires %s", gpuEUR(v.Hourly), gpuEUR(v.MaxCost), minutes, runs.SanitizeLine(v.Expires)))
	}
	v.Capabilities.show(p)
	if v.singleSequence() {
		context := v.ContextLength
		if context <= 0 {
			context = v.EngineConfig.Context
		}
		limits := "  text only   one sequence at a time"
		if context > 0 {
			limits += fmt.Sprintf("   context %d tokens", context)
		}
		p.Line(limits)
	}
	p.Line(fmt.Sprintf("  Billed from allocation, including up to %ds startup and %ds release.", v.Startup, v.Release))
	if v.Job != nil {
		v.Job.resumeSummary(p)
	}
	v.warnings(p)
}

// Observations are public codes and timestamps, never infrastructure logs.
type gpuObservation struct {
	Code string    `json:"code"`
	At   time.Time `json:"at"`
}

var gpuActivity = map[string]string{
	"image_download":   "Downloading runtime files",
	"image_extract":    "Preparing runtime files",
	"runtime_started":  "Runtime started",
	"engine_init":      "Initializing inference engine",
	"distributed_init": "Connecting GPU workers",
	"rank_assigned":    "GPU worker assigned",
	"weights_loading":  "Loading model weights",
	"weights_loaded":   "Model weights loaded",
	"compiling":        "Compiling model",
	"warmup":           "Warming up",
	"adapter_loaded":   "Adapter loaded",
	"gpu_memory":       "Insufficient GPU memory",
	"disk_full":        "Insufficient disk space",
	"context_memory":   "Insufficient memory for the chosen context",
	"adapter_error":    "Adapter could not load",
	"model_access":     "Model access failed",
	"comms_error":      "GPU communication failed",
	"weights_error":    "Model weights could not load",
}

func gpuObservations(value any) []gpuObservation {
	items, _ := value.([]any)
	events := make([]gpuObservation, 0, len(items))
	for _, item := range items {
		row, _ := item.(map[string]any)
		code, _ := row["code"].(string)
		stamp, _ := row["at"].(string)
		if _, ok := gpuActivity[code]; !ok {
			continue
		}
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			continue
		}
		events = append(events, gpuObservation{Code: code, At: at.UTC()})
	}
	return events
}

func (v gpuViewData) progress(p *Printer) {
	if v.FailureCode != "" {
		v.Failure = v.FailureCode
	}
	fields := []string{v.ID, v.modelLabel(), v.Status, v.Phase, v.Failure, v.GPU, gpuEUR(v.Cost), v.eagerLabel()}
	if v.Expires != "" {
		fields = append(fields, "expires", v.Expires)
	}
	p.Line(runs.SanitizeLine(strings.Join(strings.Fields(strings.Join(fields, " ")), " ")))
	v.Capabilities.show(p)
	if advice := gpuJobAdvice(v.GPUJobDiagnostic); advice != "" {
		p.Note("%s", advice)
	}
	if v.Job == nil && v.Failure == "budget_limit" {
		budgetFailureNote(p, v.EndpointID)
	} else if v.Job == nil && v.Recovery == "continuous" {
		v.continuousSummary(p, false)
	}
	if v.Failure == "insufficient_balance" {
		p.Note("Wait for verified release, check credit with nan gpu status, then request a fresh quote and approval. No automatic retry.")
	}
	if v.Job != nil {
		progress := "  " + v.Job.label() + "  " + v.JobState
		if v.UploadBytes > 0 {
			progress += fmt.Sprintf("  uploading %d bytes", v.UploadBytes)
		} else if v.Total > 0 {
			progress += fmt.Sprintf("  %d/%d", v.Step, v.Total)
		}
		if v.Health == "" {
			progress += fmt.Sprintf("  checkpoint %t", v.Checkpoint)
		}
		if v.UploadBytes == 0 {
			progress += fmt.Sprintf("  artifact %d bytes", v.Bytes)
		}
		p.Line(runs.SanitizeLine(progress))
		v.checkpointSummary(p)
		if v.JobState == "failed" && v.Failure == "quantizer_unavailable" {
			p.Note("The conversion tools could not be verified or started. Check support before paying for another attempt.")
		}
		if v.JobState == "failed" && v.Failure == "invalid_dataset" {
			switch v.Job.Kind {
			case "quantize":
				p.Note("For AWQ or GPTQ, upload 8 to 64 distinct calibration texts, 2 to 256 tokens each and 128 to 4096 total.")
			case "train", "finetune":
				p.Note("Each text must encode to at least two tokens with the selected tokenizer. Check short examples and upload the corrected dataset.")
			case "abliterate":
				p.Note("Use 128 to 512 positive/negative pairs. Keep all prompts distinct after tokenization. Each prompt including the chat template must fit within --sequence-length. Remove every occurrence of <| and upload the corrected pairs.")
			}
		}
		if v.JobState == "failed" && v.Job.Kind == "abliterate" {
			if msg := gpuBaselineAdvice(v.Failure); msg != "" {
				p.Note("%s", msg)
			}
		}
	} else if validGPUID(v.EndpointID) {
		p.Line("  dedicated/" + v.EndpointID)
	}
	if v.Plan.view != nil {
		v.Plan.view.print(p)
	} else if v.Plan.present {
		p.Warn("Could not verify the continuation plan. Automatic purchases may still be active. Check the plan before resuming.")
	}
	showActivity := v.Status == "starting" || v.Status == "failed"
	if v.Job != nil {
		showActivity = v.JobState == "loading" || v.JobState == "failed"
	}
	if showActivity && len(v.Events) > 0 {
		last := v.Events[len(v.Events)-1]
		p.Line(fmt.Sprintf("  Last startup activity  %s  %s", last.At.Format("2006-01-02 15:04:05 UTC"), gpuActivity[last.Code]))
	}
}
