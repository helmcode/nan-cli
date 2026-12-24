package cli

import (
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"
)

const isolatedProgramHelp = `For a long-running program choose --mode background or --mode http.
On quote, supply either --minutes 5..43200 or --continuous. Repeat the mode
on start. A fixed run requires --max-micros. A continuous run requires
--continuous, --max-hourly-micros and --max-first-window-micros.
The first hold includes startup, one 15 minute window and release. Renewals
continue every 15 minutes while credit lasts, with no total cap. Review your
automatic top-up settings. Use nan gpu jobs isolated stop JOB_ID to end it.
There is no automatic replacement or request replay. HTTP is private on
port 8080. Check readiness with GET /health before sending writes.
Exceeding 1 MiB of cumulative stdout, including logs, ends the program.
Programs have no outbound network access. Never upload secrets.`

// Pointers distinguish an explicit zero duration and false consent from
// fields absent in the original one-shot protocol.
type gpuIsolatedProgram struct {
	Mode       string `json:"mode,omitempty"`
	Minutes    *int   `json:"minutes,omitempty"`
	Continuous *bool  `json:"continuous,omitempty"`
}

func programMode(mode string) bool { return mode == "background" || mode == "http" }

func (p gpuIsolatedProgram) valid() bool {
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
	if !job.valid() {
		return false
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

type isolatedProgramFlags struct {
	mode                 string
	continuous           bool
	minutes              int
	hourly, first, total string
}

func (f *isolatedProgramFlags) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.mode, "mode", "", "program mode (background or http), omit for a 70 second job")
	cmd.Flags().BoolVar(&f.continuous, "continuous", false, "renew every 15 minutes while credit lasts with no total cap")
	if cmd.Name() == "quote" {
		cmd.Flags().IntVar(&f.minutes, "minutes", 0, "fixed program duration from 5 to 43200 minutes")
	} else {
		cmd.Flags().StringVar(&f.total, "max-micros", "", "maximum total EUR micros for a fixed duration or one-shot job")
		cmd.Flags().StringVar(&f.hourly, "max-hourly-micros", "", "maximum EUR micros per hour for a continuous program")
		cmd.Flags().StringVar(&f.first, "max-first-window-micros", "", "maximum EUR micros for the first hold of a continuous program")
	}
}

func (f isolatedProgramFlags) validateMode(c *cobra.Command) error {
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
	if !p.valid() || c.Flags().Changed("minutes") && (f.continuous || f.mode == "") {
		return gpuIsolatedProgram{}, gpuInvalid("use --mode background or --mode http with either --minutes 5..43200 or --continuous")
	}
	return p, nil
}

type gpuIsolatedStartRequest struct {
	QuoteID    string `json:"quote_id"`
	Mode       string `json:"mode,omitempty"`
	Continuous *bool  `json:"continuous,omitempty"`
	MaxMicros  int64  `json:"max_micros,omitempty"`
	MaxHourly  int64  `json:"max_hourly_micros,omitempty"`
	MaxFirst   int64  `json:"max_first_window_micros,omitempty"`
}

func (f isolatedProgramFlags) start(c *cobra.Command, id string) (gpuIsolatedStartRequest, error) {
	req := gpuIsolatedStartRequest{QuoteID: id, Mode: f.mode}
	if err := f.validateMode(c); err != nil {
		return req, err
	}
	if f.mode != "" {
		req.Continuous = &f.continuous
	}
	var err error
	if !f.continuous {
		if c.Flags().Changed("max-hourly-micros") || c.Flags().Changed("max-first-window-micros") {
			return req, gpuInvalid("--max-hourly-micros and --max-first-window-micros require --continuous")
		}
		req.MaxMicros, err = gpuIsolatedMicros(f.total)
		return req, err
	}
	if c.Flags().Changed("max-micros") {
		return req, gpuInvalid("--continuous has no total cap. Omit --max-micros or use a fixed duration")
	}
	if req.MaxHourly, err = gpuIsolatedMicros(f.hourly); err != nil {
		return req, gpuInvalid("set --max-hourly-micros to a positive integer in EUR micros")
	}
	if req.MaxFirst, err = gpuIsolatedMicros(f.first); err != nil {
		return req, gpuInvalid("set --max-first-window-micros to a positive integer in EUR micros")
	}
	return req, nil
}

func (req gpuIsolatedStartRequest) confirmed(job gpuIsolatedJob) bool {
	if job.QuoteID != req.QuoteID || job.Mode != req.Mode || job.renews() != (req.Continuous != nil && *req.Continuous) {
		return false
	}
	if job.renews() {
		// A replay can return an accumulated hold after several renewals.
		return job.HourlyMicros <= req.MaxHourly && job.FirstWindowMicros <= req.MaxFirst
	}
	return job.MaxMicros <= req.MaxMicros
}

func (q gpuIsolatedQuote) matchesProgram(p gpuIsolatedProgram) bool {
	if !q.valid() || q.Mode != p.Mode || q.TimeoutSeconds == nil {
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
	if q.renews() {
		p.Note("The first hold covers one window plus startup and release. Renews every 15 minutes while credit lasts, with no total cap. Check automatic top-ups. End with nan gpu jobs isolated stop JOB_ID.")
	}
	if q.Mode == "http" {
		p.Note("Listen on private port 8080. Use nan gpu jobs isolated request JOB_ID to reach the program. A ready VM may still be starting the service. Probe GET /health before writes.")
	}
	p.Note("Exceeding 1 MiB of cumulative stdout, including logs, ends the program.")
	p.Note("Programs have no outbound network access, no automatic replacement and no replay. Never upload secrets.")
	p.Note("%s", gpuIsolatedDisclosure)
}

func (job gpuIsolatedJob) programSummary() string {
	line := fmt.Sprintf("  %s  %d minutes  max %s", job.Mode, *job.Minutes, gpuEUR(job.MaxMicros))
	if job.renews() {
		line = fmt.Sprintf("  %s  continuous  hold %s  first hold %s", job.Mode, gpuEUR(job.MaxMicros), gpuEUR(job.FirstWindowMicros))
	}
	line += "  " + gpuEUR(job.HourlyMicros) + "/hour"
	if job.FundedUntil != "" {
		line += "  funded until " + job.FundedUntil
	}
	return line
}
