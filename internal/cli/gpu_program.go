package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const isolatedProgramHelp = `For a long-running program choose --mode background or --mode http.
On quote, supply either --minutes 5..43200 or --continuous. Repeat the mode
on start. A fixed run requires --max-micros. A continuous run requires
--continuous, --max-hourly-micros and --max-first-window-micros.
The first hold includes startup, one 15 minute window and release. Renewals
continue every 15 minutes while credit lasts, with no total cap by default. Review your
automatic top-up settings. Use nan gpu jobs isolated stop JOB_ID to end it.
On continuous start, add --max-total-micros to set a lifetime
cap with the first reservation. Use a positive integer in EUR micros at
least as large as --max-first-window-micros and at most 1000000000000.
It covers billable startups, renewals, replacements and release across the
whole chain. It cannot be raised or removed. Check nan gpu budget show
PROGRAM_ID using the root program_id or the original job ID if absent.
After start use nan gpu budget set to set or lower the cap. A replay may
report a lower cap. On budget_conflict or an uncertain start, check
nan gpu jobs isolated list and the budget. Do not retry the purchase.
By default there is no automatic replacement. Add --recover to both quote
and start with --continuous to authorize up to 3 paid replacements after VM
loss. Each requires a confirmed checkpoint and verified release. Startup
is billable each time. Work since the last checkpoint can repeat.
To authorize persistent recovery, add --persistent-recovery to both
quote and start with --continuous --recover.
` + persistentProgramNotice + `
For a limited exception to VM validation failures, add --retry-isolation
to both quote and start with --continuous --recover --persistent-recovery.
This requires --max-total-micros on start. Verify retry_isolation is true
in both responses.
` + retryIsolationNotice + `
Check recovery_retry_at with isolated get for the next retry time.
Read /nan-resume.bin at startup (initially empty). Flush a line to stdout
with NAN_CHECKPOINT_V1, one space and standard base64 for 1 to 65536 bytes
(up to 1 MiB with --persistent-recovery). The checkpoint budget refills at
1 MiB per second and allows a burst of 1 MiB or one full encoded line,
whichever is larger.
Check checkpoint_at with isolated get. Follow replacement_id to the new job.
Private HTTP uses port 8080. Check GET /health before writes. NaN does not
replay requests. Never repeat a POST with an unknown outcome.
The final result retains the last 1 MiB of ordinary stdout. Use
nan gpu jobs isolated logs JOB_ID --out NEW_FILE for the last 65536 bytes.
Programs have no outbound network access. Never upload secrets.`

const persistentFirstStart = "NaN may retry an initial startup timeout only if its records prove the program was never dispatched across the entire chain. After dispatch, NaN never restarts without a checkpoint."

const persistentTriggers = "Persistent recovery resumes from the last confirmed checkpoint after VM loss, a nonzero exit or a replacement startup timeout. "

const retryIsolationNotice = "If a confirmed replacement fails with isolation_unavailable before readiness and dispatch, NaN may carry its authenticated checkpoint to a new VM after verified release and credential cleanup. The failed VM is never used. An unconfirmed creation or an initial VM validation failure ends recovery."

const persistentProgramNotice = persistentTriggers + "An unconfirmed creation or VM validation failure ends recovery. " +
	persistentFirstStart + " " + persistentWindow +
	" NaN keeps searching after verified release within the original hourly and first hold limits while credit lasts. Each startup is billable. Work can repeat. Never replay an uncertain POST."

func (p gpuIsolatedProgram) persistentNotice() string {
	if !p.RetryIsolation {
		return persistentProgramNotice
	}
	return persistentTriggers + retryIsolationNotice + " " + persistentFirstStart + " " + persistentWindow +
		" Credit, hourly and first hold limits and the lifetime cap apply. Each startup is billable. Work can repeat. Never replay an uncertain POST."
}

const programRecoveryNotice = "After VM loss and verified release, NaN may start up to 3 paid replacements per chain from the last confirmed checkpoint. Each stays in the same region and has at least as much VRAM as the original GPU. The original hourly and first hold limits apply. Each startup is billable. Work can repeat. Never replay an uncertain POST."

// Pointers distinguish an explicit zero duration and false consent from
// fields absent in the original one-shot protocol.
type gpuIsolatedProgram struct {
	Mode               string `json:"mode,omitempty"`
	Minutes            *int   `json:"minutes,omitempty"`
	Continuous         *bool  `json:"continuous,omitempty"`
	Recovery           string `json:"recovery,omitempty"`
	PersistentRecovery bool   `json:"persistent_recovery,omitempty"`
	RetryIsolation     bool   `json:"retry_isolation,omitempty"`
}

func programMode(mode string) bool { return mode == "background" || mode == "http" }

func (p gpuIsolatedProgram) valid() bool {
	if (p.RetryIsolation && !p.PersistentRecovery) || (p.PersistentRecovery && p.Recovery != "checkpoint") {
		return false
	}
	if p.Recovery != "" && (p.Recovery != "checkpoint" || !p.renews()) {
		return false
	}
	if p.Mode == "" {
		return p.Minutes == nil && p.Continuous == nil
	}
	if !programMode(p.Mode) || p.Minutes == nil || p.Continuous == nil {
		return false
	}
	if *p.Continuous {
		return *p.Minutes == 0
	}
	return *p.Minutes >= 5 && *p.Minutes <= 43200
}

func (p gpuIsolatedProgram) renews() bool {
	return p.Continuous != nil && *p.Continuous
}

func (job gpuIsolatedJob) validProgram() bool {
	if !job.valid() || !job.validRecovery() {
		return false
	}
	if job.MaxTotalMicros != 0 {
		// Until release is confirmed, the entire current hold is committed.
		committed := job.MaxMicros
		if job.Status == "stopped" || job.Status == "failed" {
			committed = job.CostMicros
		}
		if !job.renews() || job.MaxTotalMicros < committed || job.MaxTotalMicros > maxServiceBudget {
			return false
		}
	}
	if job.Mode == "" {
		return job.HourlyMicros == 0 && job.FirstWindowMicros == 0 && job.FundedUntil == ""
	}
	if job.HourlyMicros <= 0 || job.FirstWindowMicros <= 0 || job.FirstWindowMicros > job.MaxMicros {
		return false
	}
	if job.FundedUntil != "" {
		if _, err := time.Parse(time.RFC3339, job.FundedUntil); err != nil {
			return false
		}
	}
	return true
}

func (job gpuIsolatedJob) validRecovery() bool {
	// Older checkpoint jobs may not expose the stable root ID.
	if job.ProgramID != nil {
		root := *job.ProgramID
		if job.Recovery != "checkpoint" || !validGPUID(root) || strings.EqualFold(root, job.ReplacementID) ||
			(job.PreviousID != "" && strings.EqualFold(root, job.ID)) {
			return false
		}
	}
	if job.RecoveryRetryAt != "" && (!job.PersistentRecovery || !validRecoveryTime(job.RecoveryRetryAt)) {
		return false
	}
	if job.Recovery == "" {
		return job.CheckpointAt == "" && job.RecoveryAttempts == nil && job.PreviousID == "" && job.ReplacementID == ""
	}
	if job.CheckpointAt != "" {
		if _, err := time.Parse(time.RFC3339, job.CheckpointAt); err != nil {
			return false
		}
	}
	if n := job.RecoveryAttempts; n != nil && (*n < 0 || *n > 3) {
		return false
	}
	for _, id := range []string{job.PreviousID, job.ReplacementID} {
		if id != "" && (!validGPUID(id) || strings.EqualFold(id, job.ID)) {
			return false
		}
	}
	return job.PreviousID == "" || !strings.EqualFold(job.PreviousID, job.ReplacementID)
}

type isolatedProgramFlags struct {
	recover              bool
	persistent           bool
	retryIsolation       bool
	mode                 string
	continuous           bool
	minutes              int
	hourly, first, total string
	lifetime             []string
}

func (f *isolatedProgramFlags) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.mode, "mode", "", "program mode (background or http), omit for a 70 second job")
	cmd.Flags().BoolVar(&f.continuous, "continuous", false, "renew every 15 minutes while credit lasts with no total cap by default")
	cmd.Flags().BoolVar(&f.recover, "recover", false, "authorize paid checkpoint recovery with --continuous (default limit of 3 replacements per chain)")
	cmd.Flags().BoolVar(&f.persistent, "persistent-recovery", false, "with --continuous --recover, retry from checkpoints with up to 3 paid replacements per rolling 24-hour window")
	cmd.Flags().BoolVar(&f.retryIsolation, "retry-isolation", false, "with --persistent-recovery, authorize another paid VM after replacement validation fails (requires --max-total-micros on start)")
	if cmd.Name() == "quote" {
		cmd.Flags().IntVar(&f.minutes, "minutes", 0, "fixed program duration from 5 to 43200 minutes")
	} else {
		cmd.Flags().StringArrayVar(&f.lifetime, "max-total-micros", nil, "lifetime cap (required with --retry-isolation) in EUR `micros` for --continuous, cannot be raised or removed")
		cmd.Flags().StringVar(&f.total, "max-micros", "", "maximum total EUR micros for a fixed duration or one-shot job")
		cmd.Flags().StringVar(&f.hourly, "max-hourly-micros", "", "maximum EUR micros per hour for a continuous program")
		cmd.Flags().StringVar(&f.first, "max-first-window-micros", "", "maximum EUR micros for the first hold of a continuous program")
	}
}

func (f isolatedProgramFlags) validateMode(c *cobra.Command) error {
	if c.Flags().Changed("retry-isolation") && (!f.retryIsolation || !f.persistent || !f.recover || !f.continuous) {
		return gpuInvalid("use --retry-isolation only with --continuous --recover --persistent-recovery on both quote and start")
	}
	if c.Flags().Changed("persistent-recovery") && (!f.persistent || !f.recover || !f.continuous) {
		return gpuInvalid("use --persistent-recovery only with --continuous --recover on both quote and start")
	}
	if c.Flags().Changed("recover") && (!f.recover || !f.continuous) {
		return gpuInvalid("use --recover only with --continuous on both quote and start. Omit --recover to disable replacement")
	}
	if c.Flags().Changed("mode") && !programMode(f.mode) {
		return gpuInvalid("choose --mode background or --mode http")
	}
	if c.Flags().Changed("continuous") && (!f.continuous || f.mode == "") {
		return gpuInvalid("use --continuous only with --mode background or --mode http. Omit it for fixed duration")
	}
	return nil
}

func (f isolatedProgramFlags) quote(c *cobra.Command) (gpuIsolatedProgram, error) {
	var p gpuIsolatedProgram
	if err := f.validateMode(c); err != nil {
		return p, err
	}
	if f.mode != "" {
		p = gpuIsolatedProgram{Mode: f.mode, Minutes: &f.minutes, Continuous: &f.continuous}
	}
	if f.recover {
		p.Recovery = "checkpoint"
		p.PersistentRecovery = f.persistent
		p.RetryIsolation = f.retryIsolation
	}
	if !p.valid() || c.Flags().Changed("minutes") && (f.continuous || f.mode == "") {
		return gpuIsolatedProgram{}, gpuInvalid("use --mode background or --mode http with either --minutes 5..43200 or --continuous")
	}
	return p, nil
}

type gpuIsolatedStartRequest struct {
	QuoteID            string `json:"quote_id"`
	Mode               string `json:"mode,omitempty"`
	Continuous         *bool  `json:"continuous,omitempty"`
	Recovery           string `json:"recovery,omitempty"`
	PersistentRecovery bool   `json:"persistent_recovery,omitempty"`
	RetryIsolation     bool   `json:"retry_isolation,omitempty"`
	MaxMicros          int64  `json:"max_micros,omitempty"`
	MaxHourly          int64  `json:"max_hourly_micros,omitempty"`
	MaxFirst           int64  `json:"max_first_window_micros,omitempty"`
	MaxTotal           int64  `json:"max_total_micros,omitempty"`
}

func (f isolatedProgramFlags) start(c *cobra.Command, id string) (gpuIsolatedStartRequest, error) {
	req := gpuIsolatedStartRequest{QuoteID: id, Mode: f.mode}
	if err := f.validateMode(c); err != nil {
		return req, err
	}
	if f.mode != "" {
		req.Continuous = &f.continuous
	}
	if f.recover {
		req.Recovery = "checkpoint"
		req.PersistentRecovery = f.persistent
		req.RetryIsolation = f.retryIsolation
	}
	var err error
	if !f.continuous {
		if c.Flags().Changed("max-hourly-micros") || c.Flags().Changed("max-first-window-micros") || c.Flags().Changed("max-total-micros") {
			return req, gpuInvalid("--max-hourly-micros, --max-first-window-micros and --max-total-micros require --continuous")
		}
		req.MaxMicros, err = gpuIsolatedMicros(f.total)
		return req, err
	}
	if c.Flags().Changed("max-micros") {
		return req, gpuInvalid("use --max-total-micros instead of --max-micros with --continuous")
	}
	if req.MaxHourly, err = gpuIsolatedMicros(f.hourly); err != nil {
		return req, gpuInvalid("set --max-hourly-micros to a positive integer in EUR micros")
	}
	if req.MaxFirst, err = gpuIsolatedMicros(f.first); err != nil {
		return req, gpuInvalid("set --max-first-window-micros to a positive integer in EUR micros")
	}
	if f.retryIsolation && !c.Flags().Changed("max-total-micros") {
		return req, gpuInvalid("--retry-isolation requires an explicit lifetime cap with --max-total-micros on start")
	}
	if c.Flags().Changed("max-total-micros") {
		if len(f.lifetime) != 1 {
			return req, gpuInvalid("specify --max-total-micros only once")
		}
		req.MaxTotal, err = gpuIsolatedMicros(f.lifetime[0])
		if err != nil || req.MaxTotal > maxServiceBudget || req.MaxTotal < req.MaxFirst {
			return req, gpuInvalid("set --max-total-micros to an integer from --max-first-window-micros through 1000000000000")
		}
	}
	return req, nil
}

func (req gpuIsolatedStartRequest) confirmed(job gpuIsolatedJob) bool {
	if job.QuoteID != req.QuoteID || job.Mode != req.Mode || job.Recovery != req.Recovery ||
		job.PersistentRecovery != req.PersistentRecovery || job.RetryIsolation != req.RetryIsolation || job.renews() != (req.Continuous != nil && *req.Continuous) {
		return false
	}
	// A replay can report a stricter cap, even below the original hold
	// if the owner lowered it after release.
	if req.MaxTotal > 0 && (job.MaxTotalMicros <= 0 || job.MaxTotalMicros > req.MaxTotal) {
		return false
	}
	if job.renews() {
		// A replay can return an accumulated hold after several renewals.
		return job.HourlyMicros <= req.MaxHourly && job.FirstWindowMicros <= req.MaxFirst
	}
	return job.MaxMicros <= req.MaxMicros
}

func (q gpuIsolatedQuote) matchesProgram(p gpuIsolatedProgram) bool {
	if !q.valid() || q.Mode != p.Mode || q.Recovery != p.Recovery ||
		q.PersistentRecovery != p.PersistentRecovery || q.RetryIsolation != p.RetryIsolation || q.TimeoutSeconds == nil {
		return false
	}
	if p.Mode == "" {
		return *q.TimeoutSeconds == gpuIsolatedTimeout
	}
	return q.renews() == p.renews() && *q.Minutes == *p.Minutes && *q.TimeoutSeconds == *p.Minutes*60
}

func (q gpuIsolatedQuote) renderProgram(p *Printer) {
	label, duration := "Maximum", fmt.Sprintf("%d minutes", *q.Minutes)
	flags := fmt.Sprintf("--max-micros %d", q.MaxMicros)
	if q.renews() {
		label, duration = "First hold", "Continuous"
		flags = fmt.Sprintf("--continuous --max-hourly-micros %d --max-first-window-micros %d", q.HourlyMicros, q.MaxMicros)
	}
	if q.Recovery != "" {
		flags += " --recover"
		if q.PersistentRecovery {
			flags += " --persistent-recovery"
		}
		if q.RetryIsolation {
			flags += " --retry-isolation --max-total-micros APPROVED_TOTAL"
		}
	}
	p.KV([][2]string{
		{"Quote", q.QuoteID},
		{"Runtime", q.Runtime},
		{"Mode", q.Mode},
		{"SHA-256", q.SHA256},
		{"GPU", q.GPU},
		{"Region", q.Region},
		{"Duration", duration},
		{"Hourly", gpuEUR(q.HourlyMicros)},
		{label, gpuEUR(q.MaxMicros)},
		{label + " (EUR micros)", strconv.FormatInt(q.MaxMicros, 10)},
		{"Expires", q.ExpiresAt},
	})
	q.warnExpired(p)
	p.Note("After approval run nan gpu jobs isolated start %s --mode %s %s", q.QuoteID, q.Mode, flags)
	p.Note("Charges include startup up to 45 minutes and release up to 120 seconds. Billing continues until release is confirmed.")
	if q.RetryIsolation {
		p.Note("Replace APPROVED_TOTAL with the approved lifetime cap in EUR micros, at least %d. Renewals every 15 minutes, startups, replacements and release all count toward it. Check automatic top-ups. End with nan gpu jobs isolated stop JOB_ID.", q.MaxMicros)
	} else if q.renews() {
		p.Note("The first hold covers one window plus startup and release. Renews every 15 minutes while credit lasts, with no total cap by default. On start, add --max-total-micros to limit spending across the chain. Check automatic top-ups. End with nan gpu jobs isolated stop JOB_ID.")
	}
	if q.Mode == "http" {
		p.Note("Listen on private port 8080. Use nan gpu jobs isolated request JOB_ID to reach the program. A ready VM may still be starting the service. Probe GET /health before writes.")
	}
	p.Note("The final result retains the last 1 MiB of ordinary stdout. Use nan gpu jobs isolated logs JOB_ID --out NEW_FILE for recent logs.")
	if q.Recovery != "" {
		if q.PersistentRecovery {
			p.Note("%s", q.persistentNotice())
		} else {
			p.Note("%s", programRecoveryNotice)
		}
		p.Note("Programs have no outbound network access. Never upload secrets.")
	} else {
		p.Note("Programs have no outbound network access, no automatic replacement and no replay. Never upload secrets.")
	}
	p.Note("%s", gpuIsolatedDisclosure)
}

func (job gpuIsolatedJob) interruptedProgramNote(p *Printer) {
	switch {
	case job.Recovery == "":
		p.Note("The VM was interrupted. This job has no automatic replacement.")
	case job.Status == "stopped" || job.Status == "failed":
		p.Note("Recovery ended without a replacement. NaN discarded any saved checkpoint.")
	case job.RecoveryAttempts != nil && *job.RecoveryAttempts == 3:
		p.Note("The chain has reached its replacement limit. Check nan gpu jobs isolated get %s for release.", job.ID)
	case job.CheckpointAt == "":
		p.Note("Recovery requires a confirmed checkpoint. Check nan gpu jobs isolated get %s for release.", job.ID)
	case job.Status == "stopping":
		p.Note("NaN may be searching for a replacement for up to 15 minutes from the interruption. Check nan gpu jobs isolated get %s or cancel with nan gpu jobs isolated stop %s.", job.ID, job.ID)
	}
}

func (job gpuIsolatedJob) programSummary() string {
	line := fmt.Sprintf("  %s  %d minutes  max %s", job.Mode, *job.Minutes, gpuEUR(job.MaxMicros))
	if job.renews() {
		line = fmt.Sprintf("  %s  continuous  hold %s  first hold %s", job.Mode, gpuEUR(job.MaxMicros), gpuEUR(job.FirstWindowMicros))
	}
	if job.MaxTotalMicros > 0 {
		line += "  lifetime cap " + gpuEUR(job.MaxTotalMicros)
	}
	line += "  " + gpuEUR(job.HourlyMicros) + "/hour"
	if job.FundedUntil != "" {
		line += "  funded until " + job.FundedUntil
	}
	if job.Recovery != "" {
		if job.ProgramID != nil {
			line += "  program_id " + *job.ProgramID
		}
		if job.PersistentRecovery {
			line += "  persistent checkpoint recovery"
			if job.RetryIsolation {
				line += "  isolation retry authorized"
			}
			if job.RecoveryRetryAt != "" {
				line += "  retry at " + job.RecoveryRetryAt
			}
		} else {
			line += "  checkpoint recovery"
		}
		if job.RecoveryAttempts != nil {
			line += fmt.Sprintf("  replacement attempts %d/3", *job.RecoveryAttempts)
		}
		if job.CheckpointAt == "" {
			line += "  no confirmed checkpoint"
		} else {
			line += "  checkpoint at " + job.CheckpointAt
		}
		if job.PreviousID != "" {
			line += "  previous " + job.PreviousID
		}
		if job.ReplacementID != "" {
			line += "  replacement " + job.ReplacementID
		}
	}
	return line
}
