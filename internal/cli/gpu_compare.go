package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type compareOptions struct {
	Checkpoint, RentalUntil                    string
	Batch                                      int
	Diagnostics, TaskLabels, Resume, Progress  bool
	journal                                    *compareJournal
	progressOut                                io.Writer
	deadline                                   time.Time
	Base, Variant, Paired, Input, KeyFile, Out string
	Send, Answers                              bool
	MaxTokens, MaxFailures                     int
	Timeout, Duration                          time.Duration
}

func (g gpuCommands) compare() *cobra.Command {
	var o compareOptions
	cmd := &cobra.Command{
		Use: "compare", Short: "Score two ready endpoints or a single LoRA endpoint against its base",
		Long: `Send the same messages to two ready endpoints or use --paired with one ready
single-GPU vLLM LoRA endpoint with prefix caching disabled. Paired mode sends the base
first, then the adapter on the same rental. NaN receives messages, selectors,
generation settings and a random comparison ID for paired runs.
Expected answers stay local. Current rentals continue billing normally.
This command never buys, restarts or stops a GPU. Check nan gpu status first.

Provide 1 to 1024 JSONL rows, up to 128 KiB per row and 8 MiB total.
Use short, non-sensitive IDs and optional task labels. Example rows
{"id":"a","messages":[{"role":"user","content":"2 + 2?"}],"exact":"4"}
{"id":"b","messages":[{"role":"user","content":"Return a JSON sum of 2 and 2."}],"fields":{"sum":4}}
{"id":"c","messages":[{"role":"user","content":"Cite the clause."}],"citations":["Article 1"],"exclude":["Article 2"]}

For fields, field_metrics measures exact JSON objects, keys and values separately
from the original pass rule (all expected fields must match, extras allowed).
Use --diagnostics for optional Markdown and explicit alias diagnostics. Supply
"aliases":{"sum":"total"} alongside "fields":{"sum":4} to diagnose alternate
keys. Diagnostics never change the primary score.

Use --checkpoint NEW_DIR for durable private receipts, --batch-size N to pause
between pairs and --resume to continue with the same input, settings, endpoints
and key. Choose a new --out each time. Checkpoints include IDs, task and scores,
and answers only with --include-answers. Never retry an uncertain in-flight pair.
--progress writes JSON lines to stderr. Set --rental-until to the earliest
expiry from gpu status to stop before the last 30 seconds. Rentals keep running.

All supplied rules must pass. Omit rules to evaluate exported answers yourself.
Use --out for a new private JSONL report. Add --include-answers only if you
can store sensitive, untrusted model text safely. Treat missing evidence and
costs as unknown. Check status and stop_reason in the JSON summary even on
exit 0. Unattempted cases are marked skipped after an early stop.`,
		Example:     "  nan gpu compare --base BASE_UUID --variant VARIANT_UUID --key-file gpu.key --input cases.jsonl --send-messages --out results.jsonl --json\n  nan gpu compare --paired ENDPOINT_UUID --key-file gpu.key --input cases.jsonl --send-messages --json > summary.json",
		Annotations: map[string]string{"local-only": "true"},
		Args: func(cmd *cobra.Command, args []string) error {
			f := cmd.Flags()
			if f.Changed("paired") && (o.Paired == "" || f.Changed("base") || f.Changed("variant")) {
				return gpuInvalid("use --paired alone with one ready LoRA endpoint UUID")
			}
			if len(args) != 0 {
				return gpuInvalid("use --paired or --base and --variant with endpoint IDs, and --key-file for the dedicated key")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer cancel()
			return o.run(ctx, g().p, nil)
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return gpuInvalid("check nan gpu compare --help for valid flags")
	})
	f := cmd.Flags()
	f.StringVar(&o.Checkpoint, "checkpoint", "", "new private directory for durable per-pair results")
	f.BoolVar(&o.Resume, "resume", false, "reuse the verified prefix in --checkpoint without repeating completed pairs")
	f.IntVar(&o.Batch, "batch-size", 0, "pause after N new pairs (1 to 1024, requires --checkpoint)")
	f.BoolVar(&o.Progress, "progress", false, "report completed and pending counts on stderr as JSON lines")
	f.StringVar(&o.RentalUntil, "rental-until", "", "earliest rental expiry (RFC3339), leave 30 seconds for shutdown")
	f.BoolVar(&o.Diagnostics, "diagnostics", false, "also diagnose fenced JSON and explicitly mapped aliases without changing pass rates")
	f.BoolVar(&o.TaskLabels, "task-labels", false, "include local task names in the JSON summary")
	f.StringVar(&o.Paired, "paired", "", "ready single-GPU LoRA endpoint UUID with prefix caching disabled")
	f.StringVar(&o.Base, "base", "", "ready baseline endpoint UUID")
	f.StringVar(&o.Variant, "variant", "", "different ready candidate endpoint UUID")
	f.StringVar(&o.Input, "input", "", "local JSONL file of text cases")
	f.StringVar(&o.KeyFile, "key-file", "", "private file containing a dedicated account key")
	f.BoolVar(&o.Send, "send-messages", false, "allow sending input messages for both models")
	f.StringVar(&o.Out, "out", "", "optional new private JSONL result file")
	f.BoolVar(&o.Answers, "include-answers", false, "store final text in --out for local evaluation")
	f.IntVar(&o.MaxTokens, "max-tokens", 512, "maximum output tokens per answer (1 to 8192)")
	f.IntVar(&o.MaxFailures, "max-failures", 3, "stop after this many failed pairs (1 to 10)")
	f.DurationVar(&o.Timeout, "timeout", 60*time.Second, "per-request timeout (1s to 2m)")
	f.DurationVar(&o.Duration, "max-duration", 30*time.Minute, "comparison time limit (1s to 2h), leaves endpoints running")
	return cmd
}

func (o compareOptions) validate() error {
	if o.Paired != "" {
		if !validGPUID(o.Paired) || o.Base != "" || o.Variant != "" {
			return gpuInvalid("use --paired alone with one ready LoRA endpoint UUID")
		}
	} else if !validGPUID(o.Base) || !validGPUID(o.Variant) || o.Base == o.Variant {
		return gpuInvalid("use --base and --variant with two distinct ready endpoint UUIDs")
	}
	if !o.Send {
		return gpuInvalid("review --input and pass --send-messages to share the messages for both models")
	}
	if o.KeyFile == "" || o.Input == "" || o.Answers && o.Out == "" {
		return gpuInvalid("provide --key-file and --input. --include-answers also requires --out")
	}
	if o.Checkpoint == "" && (o.Resume || o.Batch != 0) || o.Batch < 0 || o.Batch > 1024 {
		return gpuInvalid("use --checkpoint with --resume or --batch-size 1 to 1024")
	}
	for _, path := range []string{o.Input, o.KeyFile, o.Out, o.Checkpoint} {
		if strings.HasPrefix(path, "-") || strings.Contains(path, "://") || gpuCredential.MatchString(path) {
			return gpuInvalid("use local file paths, never inline keys or URLs")
		}
	}
	if o.MaxTokens < 1 || o.MaxTokens > 8192 || o.MaxFailures < 1 || o.MaxFailures > 10 || o.Timeout < time.Second || o.Timeout > 2*time.Minute || o.Duration < time.Second || o.Duration > 2*time.Hour {
		return gpuInvalid("use the documented comparison limits in nan gpu compare --help")
	}
	return nil
}

func (o compareOptions) run(ctx context.Context, p *Printer, rt http.RoundTripper) error {
	o.Base, o.Variant = strings.ToLower(o.Base), strings.ToLower(o.Variant)
	if err := o.validate(); err != nil {
		return err
	}
	if o.Paired != "" {
		o.Paired = strings.ToLower(o.Paired)
		o.Base, o.Variant = o.Paired, o.Paired
	}
	data, err := readGPURegularFile(o.Input, 8<<20)
	if err != nil {
		return gpuInvalid("--input must be a regular JSONL file up to 8 MiB")
	}
	rows, err := compareRead(data)
	if err != nil {
		return err
	}
	info, err := os.Lstat(o.KeyFile)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return gpuInvalid("--key-file must be a private regular file (chmod 600)")
	}
	secret, err := readGPURegularFile(o.KeyFile, 256)
	key := strings.TrimSpace(string(secret))
	if err != nil || !gpuKeyPattern.MatchString(key) {
		return gpuInvalid("--key-file must contain one dedicated account key")
	}
	o.progressOut = p.errOut
	if o.RentalUntil != "" {
		o.deadline, err = time.Parse(time.RFC3339, o.RentalUntil)
		if err != nil {
			return gpuInvalid("provide the earliest --rental-until in RFC3339 format with time zone")
		}
	}
	var summary compareSummary
	execute := func(w io.Writer) error {
		ctx, cancel := context.WithTimeout(ctx, o.Duration)
		defer cancel()
		service := newCompareService(key, o.Timeout, rt)
		defer service.client.CloseIdleConnections()
		if err := service.verify(ctx, o.Base, o.Variant); err != nil {
			return err
		}
		if o.Checkpoint != "" {
			j, e := o.openJournal(data, key, len(rows))
			if e != nil {
				return e
			}
			defer func() { _ = j.root.Close() }()
			o.journal = j
		}
		var runErr error
		summary, runErr = service.evaluate(ctx, o, rows, w)
		return runErr
	}
	if o.Out != "" {
		if err := gpuSave(o.Out, func(f *os.File) error { return execute(f) }); err != nil {
			var local *gpuReportedError
			if errors.As(err, &local) {
				return err
			}
			return gpuProblem("comparison_write_failed", "could not save --out. Some requests may have completed", nil)
		}
	} else if err := execute(nil); err != nil {
		return err
	}
	if p.JSONMode() {
		return p.JSON(summary)
	}
	summary.print(p)
	return nil
}

// Never substitute requested settings for observed execution metadata.
type compareEvidence struct {
	RentalID            string  `json:"rental_id,omitempty"`
	Engine              string  `json:"engine,omitempty"`
	Variant             string  `json:"variant,omitempty"`
	AdapterRevision     string  `json:"adapter_revision,omitempty"`
	BaseRevision        *string `json:"base_revision"`
	AdapterFingerprint  *string `json:"adapter_fingerprint"`
	EngineVersion       *string `json:"engine_version"`
	Template            *string `json:"template"`
	Precision           *string `json:"precision"`
	EffectiveParameters *string `json:"effective_parameters"`
}

type compareArm struct {
	FieldMetrics     compareFieldTotals `json:"field_metrics"`
	Selector         string             `json:"selector,omitempty"`
	Endpoint         string             `json:"endpoint_id"`
	Evidence         compareEvidence    `json:"evidence"`
	Valid            int                `json:"valid"`
	Scored           int                `json:"scored"`
	Passed           int                `json:"passed"`
	UsageSamples     int                `json:"usage_samples"`
	PromptTokens     int64              `json:"observed_prompt_tokens"`
	CompletionTokens int64              `json:"observed_completion_tokens"`
	Cost             *int64             `json:"cost_micros"`
	Per100           *int64             `json:"cost_per_100_valid_micros"`
	Outcomes         map[string]int     `json:"outcomes"`
}

func (a *compareArm) record(r compareResult) {
	if a.Outcomes == nil {
		a.Outcomes = make(map[string]int)
	}
	a.Outcomes[r.Status]++
	if r.Status == "valid" {
		a.Valid++
		a.FieldMetrics.record(r.Score)
	}
	if r.Score.Pass != nil {
		a.Scored++
		if *r.Score.Pass {
			a.Passed++
		}
	}
	if r.PromptTokens != nil && r.CompletionTokens != nil {
		a.UsageSamples++
		a.PromptTokens += int64(*r.PromptTokens)
		a.CompletionTokens += int64(*r.CompletionTokens)
	}
}

type comparePairs struct {
	Cases       int `json:"cases"`
	ValidPairs  int `json:"valid_pairs"`
	ScoredPairs int `json:"scored_pairs"`
	Wins        int `json:"wins"`
	Losses      int `json:"losses"`
}

func (p *comparePairs) record(a, b compareResult) {
	p.Cases++
	if a.Status == "valid" && b.Status == "valid" {
		p.ValidPairs++
	}
	if a.Score.Pass != nil && b.Score.Pass != nil {
		p.ScoredPairs++
		switch {
		case *a.Score.Pass && !*b.Score.Pass:
			p.Losses++
		case !*a.Score.Pass && *b.Score.Pass:
			p.Wins++
		}
	}
}

type compareTask struct {
	Task     string `json:"task,omitempty"`
	FirstRow int    `json:"first_row"`
	comparePairs
}

type compareSummary struct {
	Restored        int    `json:"restored_pairs,omitempty"`
	Pending         int    `json:"pending_pairs"`
	RentalsContinue bool   `json:"rentals_continue"`
	Paired          bool   `json:"paired,omitempty"`
	ComparisonID    string `json:"comparison_id,omitempty"`
	SchemaVersion   int    `json:"schema_version"`
	Status          string `json:"status"`
	StopReason      string `json:"stop_reason,omitempty"`
	comparePairs
	Tasks       []*compareTask `json:"by_task,omitempty"`
	Base        compareArm     `json:"base"`
	Variant     compareArm     `json:"variant"`
	Skipped     int            `json:"skipped"`
	Elapsed     int64          `json:"elapsed_ms"`
	MaxTokens   int            `json:"requested_max_tokens"`
	Temperature int            `json:"requested_temperature"`
	Cost        *int64         `json:"cost_per_valid_pair_micros"`
	Exported    bool           `json:"exported"`
}

type compareRecord struct {
	Paired       bool          `json:"paired,omitempty"`
	ComparisonID string        `json:"comparison_id,omitempty"`
	ID           string        `json:"id"`
	Task         string        `json:"task,omitempty"`
	Base         compareResult `json:"base"`
	Variant      compareResult `json:"variant"`
}

func (s compareService) evaluate(ctx context.Context, o compareOptions, cases []compareCase, w io.Writer) (compareSummary, error) {
	start := time.Now()
	summary := compareSummary{RentalsContinue: true, SchemaVersion: 1, Status: "complete", MaxTokens: o.MaxTokens, Exported: w != nil}
	summary.Base.Endpoint, summary.Variant.Endpoint = o.Base, o.Variant
	var track pairTracker
	if o.Paired != "" {
		summary.Paired = true
		summary.ComparisonID = newComparisonID()
		if o.journal != nil {
			summary.ComparisonID = o.journal.id
		}
		s.comparisonID = summary.ComparisonID
		summary.Variant.Selector = "dedicated/" + o.Paired
		summary.Base.Selector = summary.Variant.Selector + ":base"
		track.seen = make(map[string]bool)
	}
	failures := 0
	enc := json.NewEncoder(w)
	tasks := map[string]*compareTask{}
	for i, c := range cases {
		row := compareRecord{ID: c.ID, Task: c.Task, Paired: summary.Paired, ComparisonID: summary.ComparisonID}
		restored := o.journal != nil && i < o.journal.done
		if !restored && summary.StopReason == "" {
			switch {
			case ctx.Err() != nil:
				summary.StopReason = compareNetworkError(ctx.Err())
			case !o.deadline.IsZero() && time.Until(o.deadline) <= 30*time.Second:
				summary.StopReason = "rental_deadline"
			case o.Batch > 0 && i-summary.Restored >= o.Batch:
				summary.StopReason = "batch_limit"
			}
		}
		if !restored && summary.StopReason != "" {
			row.Base.Status, row.Variant.Status = "skipped", "skipped"
			summary.Skipped++
		} else {
			if err := s.runPair(ctx, o, c, i, &row, &track, &summary, restored); err != nil {
				return summary, err
			}
			if restored {
				summary.Restored++
			}
			if row.Base.Status != "valid" || row.Variant.Status != "valid" {
				summary.Status = "partial"
				if !restored {
					failures++
					if failures >= o.MaxFailures && summary.StopReason == "" {
						summary.StopReason = "failure_limit"
					}
					if row.Base.unavailable() || row.Variant.unavailable() {
						summary.StopReason = "endpoint_unavailable"
					}
					if ctx.Err() != nil {
						summary.StopReason = compareNetworkError(ctx.Err())
					}
					if !o.deadline.IsZero() && time.Until(o.deadline) <= 30*time.Second {
						summary.StopReason = "rental_deadline"
					}
				}
			}
		}
		row.Base.Endpoint, row.Variant.Endpoint = o.Base, o.Variant
		row.Base.Selector, row.Variant.Selector = summary.Base.Selector, summary.Variant.Selector
		summary.Base.record(row.Base)
		summary.Variant.record(row.Variant)
		summary.record(row.Base, row.Variant)
		if c.Task != "" {
			if tasks[c.Task] == nil {
				tasks[c.Task] = &compareTask{FirstRow: i + 1}
				if o.TaskLabels {
					tasks[c.Task].Task = c.Task
				}
				summary.Tasks = append(summary.Tasks, tasks[c.Task])
			}
			tasks[c.Task].record(row.Base, row.Variant)
		}
		if summary.Skipped == 0 {
			o.progress(i+1, len(cases), summary.StopReason)
		}
		if w != nil {
			if err := enc.Encode(row); err != nil {
				return summary, gpuProblem("comparison_write_failed", "could not write results. Some requests may have completed", nil)
			}
		}
	}
	if summary.StopReason != "" {
		summary.Status = "stopped"
	}
	summary.Pending = summary.Skipped
	if summary.Skipped > 0 {
		o.progress(len(cases)-summary.Skipped, len(cases), summary.StopReason)
	}
	summary.Elapsed = time.Since(start).Milliseconds()
	return summary, nil
}

func (s compareService) runPair(ctx context.Context, o compareOptions, c compareCase, index int, row *compareRecord, track *pairTracker, summary *compareSummary, restored bool) error {
	name := fmt.Sprintf("%04d.json", index+1)
	var f *os.File
	if restored {
		if err := o.journal.read(name, row); err != nil {
			return err
		}
		if row.ID != c.ID || row.Task != c.Task || row.ComparisonID != summary.ComparisonID || row.Paired != summary.Paired {
			return journalError()
		}
	} else {
		if !o.deadline.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, o.deadline.Add(-30*time.Second))
			defer cancel()
		}
		if o.journal != nil {
			claim, err := o.journal.reserve(name + ".started")
			if err != nil {
				return err
			}
			if claim.Close() != nil {
				return journalError()
			}
			f, err = o.journal.reserve(name)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
		}
	}
	if summary.Paired {
		if !restored {
			row.Base = s.infer(ctx, c, o.Base+":base", o)
		}
		if err := track.accept(row.Base, &summary.Base, summary); err != nil {
			return err
		}
		if !restored {
			if row.Base.unavailable() || summary.StopReason != "" {
				row.Variant.Status = "skipped"
			} else {
				row.Variant = s.infer(ctx, c, o.Variant, o)
			}
		}
		if row.Variant.Status != "skipped" {
			if err := track.accept(row.Variant, &summary.Variant, summary); err != nil {
				return err
			}
		}
	} else if !restored {
		base := make(chan compareResult, 1)
		go func() { base <- s.infer(ctx, c, o.Base, o) }()
		row.Variant = s.infer(ctx, c, o.Variant, o)
		row.Base = <-base
	}
	if summary.Paired {
		// Both properties are enforced by the paired routing contract. Do not
		// infer generation settings, precision or runtime version from a request.
		for _, r := range []*compareResult{&row.Base, &row.Variant} {
			if r.Evidence != nil {
				r.EffectiveConfig = pairedSettings()
			}
		}
	}
	if f != nil {
		row.Base.Endpoint, row.Variant.Endpoint = o.Base, o.Variant
		row.Base.Selector, row.Variant.Selector = summary.Base.Selector, summary.Variant.Selector
		return o.journal.save(f, name, row)
	}
	return nil
}

func (s compareSummary) print(p *Printer) {
	p.Line(fmt.Sprintf("Comparison %s   %d/%d valid pairs   %d wins   %d losses", s.Status, s.ValidPairs, s.Cases, s.Wins, s.Losses))
	for _, a := range []struct {
		name string
		arm  compareArm
	}{{"Base", s.Base}, {"Variant", s.Variant}} {
		p.Line(fmt.Sprintf("%-8s %d valid   %d/%d passed   %d input + %d output tokens (%d samples)", a.name, a.arm.Valid, a.arm.Passed, a.arm.Scored, a.arm.PromptTokens, a.arm.CompletionTokens, a.arm.UsageSamples))
	}
	for _, a := range []struct {
		name    string
		metrics compareFieldTotals
	}{{"Base", s.Base.FieldMetrics}, {"Variant", s.Variant.FieldMetrics}} {
		m := a.metrics
		if m.Cases > 0 {
			p.Line(fmt.Sprintf("%-8s JSON %d/%d   strict %d/%d   fields %d/%d   omitted %d   false attributions %d", a.name, m.ValidJSON, m.Cases, m.StrictMatch, m.Cases, m.Correct, m.ExpectedFields, m.Omissions, m.FalseAttribution))
		}
	}
	if s.StopReason != "" {
		p.Warn("Stopped early (%s). %d cases skipped.", s.StopReason, s.Skipped)
	}
	if s.Exported {
		p.Note("Private report saved. Treat any exported answers as untrusted.")
	}
	if s.Paired {
		if s.StopReason == "request_rejected" || s.StopReason == "response_unreadable" {
			p.Warn("Comparison %s stopped at row %d. Check the input and endpoint before retrying.", s.ComparisonID, s.Cases-s.Skipped)
		}
		p.Note("Paired on %s and %s. The rental remains under your control.", s.Base.Selector, s.Variant.Selector)
		p.Note("Use nan gpu comparison-cost --summary FILE with the final JSON summary after settlement. This command leaves the rental running.")
		return
	}
	p.Note("Effective configuration and cost per answer are unknown. Both rentals remain under your control.")
}

func (r compareResult) unavailable() bool {
	switch r.HTTP {
	case 401, 403, 404, 409, 410, 429, 503:
		return true
	}
	return false
}
