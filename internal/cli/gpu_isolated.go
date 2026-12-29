package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

const (
	gpuIsolatedBundleLimit       = 2 << 20
	gpuIsolatedDockerLimit       = 8 << 20
	gpuIsolatedOutputLimit       = 1 << 20
	gpuIsolatedPacketLimit       = 64<<20 + 128<<10
	gpuIsolatedTimeout           = 70
	gpuIsolatedPacketMagic       = "nan-app-v1\x00"
	gpuIsolatedDisclosure        = "Upload only non-sensitive inputs. Infrastructure may be inferred; NaN enforces cleanup but cannot guarantee physical sanitization. There is no physical erasure guarantee."
	gpuIsolatedPriceDisclosure   = "The maximum covers startup (up to 45 min), the 5 min service window and up to 120 s for release. Billing is metered until release is confirmed."
	gpuIsolatedReleaseDisclosure = "A status of stopped or failed means release is verified and billing has ended."
	gpuIsolatedBudgetHint        = "Do not repeat the purchase. Check nan gpu jobs isolated list and nan gpu budget show PROGRAM_ID using the root program_id or the original job ID."
	gpuIsolatedStartHint         = "start outcome unknown. Check nan gpu jobs isolated list before retrying or requesting a new quote"
)

var (
	gpuIsolatedSHA       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	gpuIsolatedMaxMicros = regexp.MustCompile(`^[0-9]{1,19}$`)
	gpuIsolatedQuotePath = "/jobs/isolated/quote"
	gpuIsolatedStartPath = "/jobs/isolated/start"
	gpuIsolatedListPath  = "/jobs/isolated"
	errIsolatedTooLarge  = errors.New("isolated bundle too large")

	gpuIsolatedFailureHints = map[string]string{
		"isolation_unavailable": "hosted custom execution is unavailable because the VM failed validation; check nan gpu jobs capabilities",
		"startup_timeout":       "the disposable VM did not become ready within the 45 minute startup limit; check nan gpu jobs isolated list before retrying",
		"execution_failed":      "the program failed during execution; check nan gpu jobs isolated get before requesting a new quote",
		"output_limit":          "The supervisor reported an output limit. Older programs stop after 1 MiB of cumulative stdout, including logs.",
		"vm_unreachable":        "the disposable VM became unreachable; check nan gpu jobs isolated get before retrying",
		"capacity_busy":         "no isolated GPU capacity is available right now; try again later or request a new quote",
		"balance":               "insufficient GPU balance; check nan gpu status",
		"insufficient_balance":  "insufficient GPU balance; check nan gpu status",
	}
)

type gpuIsolatedQuoteRequest struct {
	PersistentRecovery bool   `json:"persistent_recovery,omitempty"`
	RetryIsolation     bool   `json:"retry_isolation,omitempty"`
	Recovery           string `json:"recovery,omitempty"`
	Mode               string `json:"mode,omitempty"`
	Minutes            *int   `json:"minutes,omitempty"`
	Runtime            string `json:"runtime"`
	BundleB64          string `json:"bundle_b64"`
	SHA256             string `json:"sha256"`
}

type gpuIsolatedQuote struct {
	gpuIsolatedProgram
	QuoteID        string `json:"quote_id"`
	Runtime        string `json:"runtime"`
	SHA256         string `json:"sha256"`
	GPU            string `json:"gpu"`
	Region         string `json:"region"`
	HourlyMicros   int64  `json:"hourly_micros"`
	MaxMicros      int64  `json:"max_micros"`
	ExpiresAt      string `json:"expires_at"`
	TimeoutSeconds *int   `json:"timeout_seconds"`
}

type gpuIsolatedJob struct {
	gpuIsolatedProgram
	ProgramID         *string `json:"program_id,omitempty"`
	RecoveryRetryAt   string  `json:"recovery_retry_at,omitempty"`
	CheckpointAt      string  `json:"checkpoint_at,omitempty"`
	RecoveryAttempts  *int    `json:"recovery_attempts,omitempty"`
	PreviousID        string  `json:"previous_id,omitempty"`
	ReplacementID     string  `json:"replacement_id,omitempty"`
	HourlyMicros      int64   `json:"hourly_micros,omitempty"`
	FirstWindowMicros int64   `json:"first_window_micros,omitempty"`
	MaxTotalMicros    int64   `json:"max_total_micros,omitempty"`
	FundedUntil       string  `json:"funded_until,omitempty"`
	ID                string  `json:"id"`
	QuoteID           string  `json:"quote_id"`
	Runtime           string  `json:"runtime"`
	SHA256            string  `json:"sha256"`
	Status            string  `json:"status"`
	FailureCode       string  `json:"failure_code"`
	CostMicros        int64   `json:"cost_micros"`
	MaxMicros         int64   `json:"max_micros"`
	OutputReady       bool    `json:"output_ready"`
}

type gpuIsolatedJobList struct {
	Jobs []gpuIsolatedJob `json:"jobs"`
}

type gpuIsolatedOutputResponse struct {
	OutputB64 *string `json:"output_b64"`
	SHA256    string  `json:"sha256"`
}

func gpuIsolatedError(err error) error {
	if errors.Is(err, api.ErrInvalidGPUResponse) {
		return gpuProblem("invalid_response", "could not verify the isolated GPU response", nil)
	}
	var remote *api.Error
	if errors.As(err, &remote) && remote.GPUCode != "isolation_unavailable" {
		if hint, ok := gpuIsolatedFailureHints[remote.GPUCode]; ok {
			return gpuProblem(remote.GPUCode, hint, fmt.Errorf("%s: %w", hint, err))
		}
	}
	return err
}

func (req gpuIsolatedStartRequest) unknown(err error) error {
	hint := gpuIsolatedStartHint
	if req.MaxTotal > 0 {
		hint = "start outcome unknown. Billing may continue without the requested cap. " + gpuIsolatedBudgetHint
	}
	return gpuProblem("start_outcome_unknown", hint, fmt.Errorf("%s. %w", hint, err))
}

func (g gpuCommands) jobIsolated() *cobra.Command {
	isolated := &cobra.Command{
		Use:   "isolated",
		Short: "Price and run one isolated custom Python or Docker job on a single GPU",
		Long: `Run one reviewed program on one external disposable VM with one
on-demand GPU in an isolated namespace. The quote uploads the bundle for
validation and pricing without reserving a GPU. Starting requires an explicit
human spending limit in EUR micros. For one-shot runs without --mode,
the following terms apply. ` + gpuIsolatedPriceDisclosure + `
The program runs for at most 70 seconds with no network or SSH.
` + gpuIsolatedDisclosure + ` Failed one-shot attempts never start another paid run
automatically.

` + isolatedProgramHelp,
	}
	isolated.AddCommand(
		g.isolatedQuote(),
		g.isolatedStart(),
		g.isolatedList(),
		g.isolatedGet(),
		g.isolatedStop(),
		g.isolatedOutput(),
		g.isolatedLogs(),
		g.isolatedRequest(),
	)
	return isolated
}

func (g gpuCommands) isolatedQuote() *cobra.Command {
	var pythonPath, imagePath, digest string
	var flags isolatedProgramFlags
	cmd := g.command("quote", "Price an isolated Python or Docker job without reserving credit", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		program, err := flags.quote(c)
		if err != nil {
			return err
		}
		hasPython := c.Flags().Changed("python")
		hasImage := c.Flags().Changed("image")
		hasDigest := c.Flags().Changed("digest")
		switch {
		case hasPython && (hasImage || hasDigest):
			return gpuInvalid("use either --python BUNDLE.json or --image DIRECTORY --digest sha256:HEX")
		case hasPython:
			if pythonPath == "" {
				return gpuInvalid("--python must name a prepared bundle file")
			}
		case hasImage && hasDigest:
			if imagePath == "" {
				return gpuInvalid("--image must name a local layout directory")
			}
			if !manifestDigest.MatchString(digest) {
				return gpuInvalid("--digest must be sha256: followed by 64 lowercase hex characters")
			}
		case hasImage != hasDigest:
			return gpuInvalid("use --image DIRECTORY together with --digest sha256:HEX")
		default:
			return gpuInvalid("use --python BUNDLE.json or --image DIRECTORY --digest sha256:HEX")
		}
		var runtimeName string
		var payload []byte
		if hasPython {
			runtimeName = "python"
			payload, err = readIsolatedPythonBundle(pythonPath)
		} else {
			runtimeName = "docker"
			payload, err = packGPUImage(c.Context(), imagePath, digest)
		}
		if err != nil {
			return err
		}
		if runtimeName == "docker" && len(payload) > gpuIsolatedDockerLimit {
			return oversizedDocker()
		}
		sum := sha256.Sum256(payload)
		hash := hex.EncodeToString(sum[:])
		request := gpuIsolatedQuoteRequest{
			Mode: program.Mode, Minutes: program.Minutes, Recovery: program.Recovery,
			PersistentRecovery: program.PersistentRecovery,
			RetryIsolation:     program.RetryIsolation,
			Runtime:            runtimeName,
			BundleB64:          base64.StdEncoding.EncodeToString(payload),
			SHA256:             hash,
		}
		var raw json.RawMessage
		if err := a.client.GPU(c.Context(), http.MethodPost, gpuIsolatedQuotePath, request, &raw); err != nil {
			return gpuIsolatedError(err)
		}
		var quote gpuIsolatedQuote
		if !decodeGPUJSON(raw, &quote, true, false) {
			return gpuIsolatedError(api.ErrInvalidGPUResponse)
		}
		if err := validateIsolatedQuote(&quote, runtimeName, hash, program); err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(quote)
		}
		quote.render(a.p)
		return nil
	})
	flags.flags(cmd)
	cmd.Flags().StringVar(&pythonPath, "python", "", "Python bundle from prepare-python or prepare-hf")
	cmd.Flags().StringVar(&imagePath, "image", "", "local app-v1 OCI or Docker layout directory")
	cmd.Flags().StringVar(&digest, "digest", "", "trusted linux/amd64 manifest digest for --image")
	cmd.Long = `Price one isolated custom job on one external disposable VM with one
on-demand GPU from a local bundle.

Use --python BUNDLE.json with a file produced by nan gpu jobs prepare-python
or nan gpu jobs prepare-hf. Review the source and input before uploading.
The Python runtime includes PyTorch and CUDA.
Or use --image DIRECTORY --digest sha256:HEX with an offline Linux amd64
app-v1 OCI or Docker schema 2 layout containing an executable /app/job. The
CLI verifies and packs the image locally before sending the bundle. Use
nan gpu jobs pull-image for a pinned registry image. Before base64, the
limit is 2 MiB for Python or 8 MiB for Docker including packet framing.

Requesting a quote uploads the bundle for validation and pricing but does not
reserve a GPU. Review the runtime, GPU, coarse region, hourly and maximum
costs and expiry. Starting requires explicit approval in EUR micros.
For a one-shot job without --mode use
--max-micros APPROVED_MICROS.
` + gpuIsolatedPriceDisclosure + `
The one-shot job runs for at most 70 seconds with no network or SSH. Output is
untrusted bytes and is never rendered. No automatic retry charges.

` + gpuIsolatedDisclosure + "\n\n" + isolatedProgramHelp
	cmd.Example = `  nan gpu jobs isolated quote --python bundle.json --json
  nan gpu jobs isolated quote --image ./layout --digest sha256:HEX --json
  nan gpu jobs isolated quote --python bundle.json --mode http --continuous --recover --persistent-recovery --retry-isolation --json
  nan gpu jobs isolated quote --python bundle.json --mode background --minutes 120 --json`
	return cmd
}

func oversizedDocker() error {
	return gpuProblem("bundle_too_large", "the packed Docker application must be at most 8 MiB including framing", nil)
}

func readIsolatedPythonBundle(path string) ([]byte, error) {
	data, err := readIsolatedFile(path, gpuIsolatedBundleLimit)
	if err != nil {
		if errors.Is(err, errIsolatedTooLarge) {
			return nil, gpuProblem("bundle_too_large", "--python bundle must be a regular file up to 2 MiB", nil)
		}
		return nil, gpuProblem("invalid_bundle", "--python must name a regular prepared bundle file", nil)
	}
	if err := validatePreparedPythonBundle(data); err != nil {
		return nil, gpuProblem("invalid_bundle", "--python must name a bundle prepared by nan gpu jobs prepare-python or prepare-hf", nil)
	}
	return data, nil
}

func readIsolatedFile(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: the member selects the local input file.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("not a regular file")
	}
	if opened.Size() > int64(limit) {
		return nil, errIsolatedTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errIsolatedTooLarge
	}
	return data, nil
}

func validatePreparedPythonBundle(data []byte) error {
	if len(data) == 0 || len(data) > gpuIsolatedBundleLimit {
		return errors.New("invalid bundle size")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var bundle gpuPrepareBundle
	if err := decoder.Decode(&bundle); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	if bundle.Version != 1 || bundle.Source == "" || len(bundle.Source) > gpuPrepareSourceLimit ||
		strings.IndexByte(bundle.Source, 0) >= 0 || !utf8.ValidString(bundle.Source) {
		return errors.New("invalid source")
	}
	input, err := base64.StdEncoding.DecodeString(bundle.InputB64)
	if err != nil || len(input) > gpuPrepareInputLimit || base64.StdEncoding.EncodeToString(input) != bundle.InputB64 {
		return errors.New("invalid input")
	}
	return nil
}

func packGPUImage(ctx context.Context, dir, digest string) ([]byte, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, gpuProblem("unsupported_platform", "use Linux or macOS for the local image pack", nil)
	}
	if dir == "" || !utf8.ValidString(dir) {
		return nil, gpuInvalid("use a UTF-8 directory path")
	}
	raw, err := json.Marshal([]string{dir, digest})
	if err != nil || len(raw) > 32768 {
		return nil, gpuInvalid("use a shorter local directory path")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Keep credentials, image bytes and paths out of arguments and diagnostics.
	cmd := exec.CommandContext(ctx, "python3", "-I", "-S", "-B", "-c", imageProfile, "--pack") //nolint:gosec // Embedded verifier, only fixed arguments
	cmd.Env = []string{"LC_ALL=C", "HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(string(raw))
	stdout, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, gpuProblem("image_check_incomplete", "image packing interrupted or timed out", ctx.Err())
	}
	if err != nil {
		switch strings.TrimSpace(string(stdout)) {
		case "layout":
			return nil, gpuProblem("invalid_image", "check the manifest digest, metadata and local blobs/sha256 files", nil)
		case "layer":
			return nil, gpuProblem("invalid_image_layer", "check layer hashes, sizes and app/ paths in the restricted USTAR format", nil)
		case "profile":
			return nil, gpuProblem("invalid_image_profile", "use an executable /app/job entrypoint without arguments, ports or volumes", nil)
		case "platform":
			return nil, gpuProblem("invalid_image_platform", "select the linux/amd64 manifest", nil)
		}
		return nil, gpuProblem("python_required", "make a working Python 3.10+ available as python3 on PATH", nil)
	}
	if len(stdout) > gpuIsolatedPacketLimit || !bytes.HasPrefix(stdout, []byte(gpuIsolatedPacketMagic)) {
		return nil, gpuProblem("invalid_image", "check the manifest digest, metadata and local blobs/sha256 files", nil)
	}
	return stdout, nil
}

func validateIsolatedQuote(q *gpuIsolatedQuote, runtimeName, hash string, program gpuIsolatedProgram) error {
	if !validGPUID(q.QuoteID) || q.Runtime != runtimeName || q.SHA256 != hash ||
		q.GPU == "" || q.Region == "" || q.HourlyMicros <= 0 || q.MaxMicros <= 0 ||
		!q.matchesProgram(program) {
		return gpuProblem("invalid_response", "could not verify the isolated GPU quote response", nil)
	}
	if _, err := time.Parse(time.RFC3339, q.ExpiresAt); err != nil {
		return gpuProblem("invalid_response", "could not verify the isolated GPU quote response", nil)
	}
	q.GPU = strings.TrimSpace(runs.SanitizeLine(gpuPublicText("", q.GPU)))
	q.Region = strings.TrimSpace(runs.SanitizeLine(gpuPublicText("", q.Region)))
	if q.GPU == "" || q.Region == "" {
		return gpuProblem("invalid_response", "could not verify the isolated GPU quote response", nil)
	}
	return nil
}

func (q gpuIsolatedQuote) render(p *Printer) {
	if q.Mode != "" {
		q.renderProgram(p)
		return
	}
	p.KV([][2]string{
		{"Quote", q.QuoteID},
		{"Runtime", q.Runtime},
		{"SHA-256", q.SHA256},
		{"GPU", q.GPU},
		{"Region", q.Region},
		{"Hourly", gpuEUR(q.HourlyMicros)},
		{"Maximum", gpuEUR(q.MaxMicros)},
		{"Maximum (EUR micros)", strconv.FormatInt(q.MaxMicros, 10)},
		{"Expires", q.ExpiresAt},
		{"Timeout", fmt.Sprintf("%d seconds", *q.TimeoutSeconds)},
	})
	q.warnExpired(p)
	p.Note("Review the quote, then start it with: nan gpu jobs isolated start %s --max-micros %s", q.QuoteID, strconv.FormatInt(q.MaxMicros, 10))
	p.Note("One external disposable VM. %s The program runs for at most 70 seconds with no network or SSH. No automatic retry charges.", gpuIsolatedPriceDisclosure)
	p.Note("%s", gpuIsolatedDisclosure)
}

func (q gpuIsolatedQuote) warnExpired(p *Printer) {
	if expires, err := time.Parse(time.RFC3339, q.ExpiresAt); err == nil && !expires.After(time.Now()) {
		p.Warn("This quote has expired. Request a new quote before starting.")
	}
}

func gpuIsolatedMicros(value string) (int64, error) {
	if !gpuIsolatedMaxMicros.MatchString(value) {
		return 0, gpuInvalid("set --max-micros to an explicit positive integer in EUR micros")
	}
	limit, err := strconv.ParseInt(value, 10, 64)
	if err != nil || limit <= 0 {
		return 0, gpuInvalid("set --max-micros to an explicit positive integer in EUR micros")
	}
	return limit, nil
}

func (g gpuCommands) isolatedStart() *cobra.Command {
	var flags isolatedProgramFlags
	cmd := g.command("start QUOTE_ID", "Start a quoted isolated job with explicit spending limits", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		request, err := flags.start(c, args[0])
		if err != nil {
			return err
		}
		var raw json.RawMessage
		err = a.client.GPU(c.Context(), http.MethodPost, gpuIsolatedStartPath, request, &raw)
		if err != nil {
			if errors.Is(err, api.ErrInvalidGPUResponse) || gpuOutcomeUnknown(err) {
				return request.unknown(err)
			}
			var remote *api.Error
			if request.MaxTotal > 0 && errors.As(err, &remote) && remote.Status == http.StatusConflict && remote.GPUCode == "budget_conflict" {
				return &api.Error{
					Status: remote.Status, GPUCode: remote.GPUCode,
					Message: "the requested cap conflicts with the original reservation or existing budget. " + gpuIsolatedBudgetHint,
				}
			}
			return gpuIsolatedError(err)
		}
		var job gpuIsolatedJob
		if !decodeGPUJSON(raw, &job, true, false) {
			return request.unknown(api.ErrInvalidGPUResponse)
		}
		job, err = validateIsolatedJob(job)
		if err != nil {
			return request.unknown(err)
		}
		if !request.confirmed(job) {
			return request.unknown(errors.New("start response does not match the quote or approved spending limits"))
		}
		if a.p.JSONMode() {
			return a.p.JSON(job)
		}
		a.p.Line(isolatedJobLine(job))
		isolatedJobNotes(a.p, job)
		a.p.Note("Use nan gpu jobs isolated get %s to check progress. Replaying this quote does not start another job.", job.ID)
		return nil
	})
	flags.flags(cmd)
	cmd.Long = `Start the isolated job described by a quote with an explicit human
spending limit in EUR micros. It runs on one external disposable VM with one
on-demand GPU in an isolated namespace. Without --mode the one-shot terms
apply. ` + gpuIsolatedPriceDisclosure + `
The one-shot job runs for at most 70 seconds with no network or SSH.
If the outcome is uncertain, check nan gpu jobs isolated list and the
program budget before taking any action. Do not retry the purchase.
The same quote cannot create two jobs, but another start can buy a job
if the first request never reached the server.
Failed one-shot attempts never retry automatically.

` + gpuIsolatedDisclosure + "\n\n" + isolatedProgramHelp
	cmd.Example = `  nan gpu jobs isolated start QUOTE_ID --max-micros APPROVED_MICROS --json
  nan gpu jobs isolated start QUOTE_ID --mode background --max-micros APPROVED_MICROS
  nan gpu jobs isolated start QUOTE_ID --mode http --continuous --recover --persistent-recovery --retry-isolation --max-hourly-micros APPROVED_HOURLY --max-first-window-micros APPROVED_FIRST_HOLD --max-total-micros APPROVED_TOTAL`
	return cmd
}

func validateIsolatedJob(job gpuIsolatedJob) (gpuIsolatedJob, error) {
	if !validGPUID(job.ID) || !validGPUID(job.QuoteID) ||
		(job.Runtime != "python" && job.Runtime != "docker") ||
		!gpuIsolatedSHA.MatchString(job.SHA256) || !job.validProgram() ||
		job.CostMicros < 0 || job.MaxMicros <= 0 || job.CostMicros > job.MaxMicros {
		return gpuIsolatedJob{}, gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
	}
	switch job.Status {
	case "queued", "provisioning", "ready", "stopping", "stopped", "failed":
	default:
		return gpuIsolatedJob{}, gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
	}
	if job.FailureCode != "" && !gpuFailureCode.MatchString(job.FailureCode) {
		return gpuIsolatedJob{}, gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
	}
	return job, nil
}

func isolatedJobLine(job gpuIsolatedJob) string {
	line := fmt.Sprintf("%s  quote %s  %s  %s  %s  cost %s", job.ID, job.QuoteID, job.Runtime, job.Status, job.SHA256, gpuEUR(job.CostMicros))
	if job.Mode == "" {
		line += "  max " + gpuEUR(job.MaxMicros)
	} else {
		line += job.programSummary()
	}
	line += fmt.Sprintf("  output %t", job.OutputReady)
	if job.FailureCode != "" {
		line += "  failure " + job.FailureCode
	}
	return runs.SanitizeLine(line)
}

func isolatedJobNotes(p *Printer, job gpuIsolatedJob) {
	root := ""
	switch {
	case job.ProgramID != nil:
		root = *job.ProgramID
	case job.PreviousID == "":
		root = job.ID
	}
	active := job.renews() && job.Status != "stopped" && job.Status != "failed" && job.Status != "stopping"
	if job.MaxTotalMicros > 0 {
		p.Note("The lifetime cap includes startup, renewals, replacements and release. It cannot be raised or removed.")
	}
	if (active || job.MaxTotalMicros > 0) && job.FailureCode != "budget_limit" {
		if root != "" {
			p.Note("Check total spending with nan gpu budget show %s.", root)
		} else {
			p.Note("Check total spending with nan gpu budget show using the original job ID.")
		}
	}
	if job.ReplacementID != "" {
		p.Note("This rental has a replacement. Follow nan gpu jobs isolated get %s through the last job to check charges and release.", job.ReplacementID)
		return
	}
	if job.FailureCode == "budget_limit" {
		budgetFailureNote(p, root)
		return
	}
	if job.PersistentRecovery && job.Status == "stopping" && job.pendingRecoveryNote(p) {
		return
	}
	if job.FailureCode == "interrupted" {
		job.interruptedProgramNote(p)
		return
	}
	if active {
		if job.MaxTotalMicros > 0 || job.RetryIsolation {
			p.Note("Renews every 15 minutes while credit and the lifetime cap allow. End with nan gpu jobs isolated stop %s.", job.ID)
		} else {
			p.Note("Renews every 15 minutes while credit lasts, with no total cap by default. End with nan gpu jobs isolated stop %s.", job.ID)
		}
		switch {
		case job.PersistentRecovery:
			p.Note("%s", job.persistentNotice())
		case job.RecoveryAttempts != nil && *job.RecoveryAttempts == 3:
			p.Note("The chain has reached its replacement limit. Further VM loss ends the program.")
		case job.Recovery != "":
			p.Note("%s", programRecoveryNotice)
		default:
			p.Note("No automatic replacement or request replay.")
		}
	}
	if job.Recovery != "" && job.FailureCode == "output_limit" {
		p.Note("Space out checkpoint lines. Their budget refills at 1 MiB per second, separate from ordinary stdout.")
		return
	}
	if hint := gpuIsolatedFailureHints[job.FailureCode]; hint != "" {
		p.Note("%s", hint)
	}
}

func (job gpuIsolatedJob) pendingRecoveryNote(p *Printer) bool {
	switch job.FailureCode {
	case "isolation_unavailable":
		if !job.RetryIsolation || job.PreviousID == "" || job.CheckpointAt == "" {
			p.Note("This VM failed validation and is not eligible for automatic replacement. Check nan gpu jobs isolated get %s for release.", job.ID)
			return true
		}
		p.Note("%s", retryIsolationNotice)
	case "interrupted", "execution_failed", "startup_timeout":
		if job.CheckpointAt == "" {
			if job.FailureCode != "startup_timeout" {
				p.Note("NaN will not restart the program without a confirmed checkpoint. Check nan gpu jobs isolated get %s for release.", job.ID)
				return true
			}
			p.Note("%s", persistentFirstStart)
		}
	default:
		return false
	}
	p.Note("%s", persistentWindow)
	p.Note("Check nan gpu jobs isolated get %s for a replacement or cancel with nan gpu jobs isolated stop %s.", job.ID, job.ID)
	return true
}

func (g gpuCommands) isolatedList() *cobra.Command {
	cmd := g.command("list", "List the newest isolated jobs and their costs", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result gpuIsolatedJobList
		if err := a.client.GPU(c.Context(), http.MethodGet, gpuIsolatedListPath, nil, &result); err != nil {
			return gpuIsolatedError(err)
		}
		if result.Jobs == nil || len(result.Jobs) > 50 {
			return gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
		}
		for i := range result.Jobs {
			job, err := validateIsolatedJob(result.Jobs[i])
			if err != nil {
				return err
			}
			result.Jobs[i] = job
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		if len(result.Jobs) == 0 {
			a.p.Note("No isolated jobs yet.")
			return nil
		}
		for _, job := range result.Jobs {
			a.p.Line(isolatedJobLine(job))
			isolatedJobNotes(a.p, job)
		}
		return nil
	})
	cmd.Long = `List up to the newest 50 isolated GPU jobs with their status, cost,
maximum price or current hold and output availability. This read-only command does not upload
anything, reserve a GPU or retry a failed attempt.`
	cmd.Example = "  nan gpu jobs isolated list --json"
	return cmd
}

func (g gpuCommands) isolatedGet() *cobra.Command {
	cmd := g.command("get JOB_ID", "Show one isolated job, its cost and output availability", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var job gpuIsolatedJob
		if err := a.client.GPU(c.Context(), http.MethodGet, gpuIsolatedListPath+"/"+args[0], nil, &job); err != nil {
			return gpuIsolatedError(err)
		}
		job, err := validateIsolatedJob(job)
		if err != nil || job.ID != args[0] {
			return gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
		}
		if a.p.JSONMode() {
			return a.p.JSON(job)
		}
		a.p.Line(isolatedJobLine(job))
		isolatedJobNotes(a.p, job)
		return nil
	})
	cmd.Long = `Show one isolated GPU job by ID. This read-only command does not render
the job output. Use nan gpu jobs isolated output JOB_ID --out NEW_FILE to save
the result bytes as a new private file. For checkpoint recovery, follow
replacement_id to each new rental and previous_id to its predecessor.
When present, program_id is the stable root job ID for HTTP and logs.
For persistent recovery, recovery_retry_at shows when NaN may retry.
Use nan gpu jobs isolated logs JOB_ID --out NEW_FILE to save recent stdout.
Charges and release status apply to each rental separately. ` + gpuIsolatedReleaseDisclosure
	cmd.Example = "  nan gpu jobs isolated get JOB_ID --json"
	return cmd
}

func (g gpuCommands) isolatedStop() *cobra.Command {
	cmd := g.command("stop JOB_ID", "Request a stop for one isolated job", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var job gpuIsolatedJob
		if err := a.client.GPU(c.Context(), http.MethodPost, gpuIsolatedListPath+"/"+args[0]+"/stop", nil, &job); err != nil {
			return gpuIsolatedError(err)
		}
		job, err := validateIsolatedJob(job)
		if err != nil || job.ID != args[0] {
			return gpuProblem("invalid_response", "could not verify the isolated GPU job response", nil)
		}
		if a.p.JSONMode() {
			return a.p.JSON(job)
		}
		a.p.Line(isolatedJobLine(job))
		// An accepted stop cancels replacement search even while release is pending.
		if job.Status != "stopping" || (!job.PersistentRecovery && job.FailureCode != "interrupted") || job.ReplacementID != "" {
			isolatedJobNotes(a.p, job)
		}
		if job.ReplacementID != "" {
			a.p.Note("Requested a stop for the entire chain. Verify release of the last replacement.")
		} else {
			a.p.Note("Stop requested. Check nan gpu jobs isolated get %s. %s", job.ID, gpuIsolatedReleaseDisclosure)
		}
		return nil
	})
	cmd.Long = `Request a final stop for one isolated GPU job. Billing may continue
until release is verified. For checkpoint recovery, stopping the original job
also stops its active replacement. Check nan gpu jobs isolated get JOB_ID
and follow replacement_id through the last job. Check each rental separately.
` + gpuIsolatedReleaseDisclosure + `
Replaying a stop does not start another job.`
	cmd.Example = "  nan gpu jobs isolated stop JOB_ID --json"
	return cmd
}

func (g gpuCommands) isolatedOutput() *cobra.Command {
	var out string
	cmd := g.command("output JOB_ID", "Save untrusted result bytes to a new private file", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var size int
		var digest string
		err := gpuSave(out, func(f *os.File) error {
			var response gpuIsolatedOutputResponse
			if err := a.client.GPU(c.Context(), http.MethodGet, gpuIsolatedListPath+"/"+args[0]+"/output", nil, &response); err != nil {
				return gpuIsolatedError(err)
			}
			digest = response.SHA256
			var err error
			size, err = saveIsolatedBytes(f, response.OutputB64, digest, gpuIsolatedOutputLimit)
			return err
		})
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"id": args[0], "output_bytes": size, "sha256": digest})
		}
		a.p.Success("Saved %d bytes to the requested file", size)
		a.p.Note("Treat the saved output as untrusted bytes. It was not executed or printed.")
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "required new file for the verified result bytes")
	cmd.Long = `Download the verified result bytes of a finished isolated job that has
output_ready:true into a new private file of mode 0600. The file holds the
program's stdout bytes, including the trailing newline. Long-running programs
retain only the last 1 MiB of ordinary stdout. In checkpoint mode,
the supervisor removes checkpoint lines from the result. The response is
checked for canonical base64, a matching lowercase SHA-256 digest and at most
1 MiB decoded. The result is untrusted bytes and is never rendered, executed
or extracted. Existing files are never overwritten.`
	cmd.Example = "  nan gpu jobs isolated output JOB_ID --out result.untrusted --json"
	return cmd
}

func saveIsolatedBytes(f *os.File, encoded *string, digest string, limit int) (int, error) {
	invalid := gpuProblem("invalid_response", "could not verify the isolated output response", nil)
	if encoded == nil || !gpuIsolatedSHA.MatchString(digest) || len(*encoded) > base64.StdEncoding.EncodedLen(limit) {
		return 0, invalid
	}
	data, err := base64.StdEncoding.DecodeString(*encoded)
	if err != nil || len(data) > limit || base64.StdEncoding.EncodeToString(data) != *encoded {
		return 0, invalid
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return 0, invalid
	}
	if err := f.Chmod(0o600); err != nil {
		return 0, gpuProblem("output_not_saved", "could not save the output to the requested new file", nil)
	}
	if _, err := f.Write(data); err != nil {
		return 0, gpuProblem("output_not_saved", "could not save the output to the requested new file", nil)
	}
	return len(data), nil
}
