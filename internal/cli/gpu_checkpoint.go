package cli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Optional measurements. A missing value is not a measured zero.
type gpuCheckpoint struct {
	SavedStep    *int     `json:"checkpoint_step"`
	SavedAt      string   `json:"checkpoint_at"`
	SavedExpiry  string   `json:"checkpoint_expires_at"`
	Lag          *int     `json:"checkpoint_lag_steps"`
	Health       string   `json:"checkpoint_status"`
	NextSave     *int     `json:"next_checkpoint_seconds"`
	RestoredAt   string   `json:"restored_at"`
	Restored     *int     `json:"restored_step"`
	Examples     *int     `json:"restored_examples"`
	Optimizer    *bool    `json:"optimizer_restored"`
	RestoredHash string   `json:"restored_fingerprint"`
	Replayed     *int     `json:"replayed_steps"`
	Cumulative   *int64   `json:"cumulative_cost_micros"`
	Rate         *float64 `json:"steps_per_second"`
	ETA          *int     `json:"eta_seconds"`
}

var checkpointFingerprint = regexp.MustCompile(`^[a-f0-9]{64}$`)

// A malformed optional metric must not prevent an owner from seeing or
// stopping a running job. Only publish typed, bounded diagnostics.
func validCheckpointField(key string, item any) bool {
	value, _ := item.(string)
	switch key {
	case "checkpoint_status":
		switch value {
		case "pending", "saving", "saved", "stale", "retrying", "failed", "unknown", "expired":
			return true
		}
		return false
	case "checkpoint_at", "checkpoint_expires_at", "restored_at":
		t, err := time.Parse(time.RFC3339, value)
		return err == nil && !t.IsZero()
	case "restored_fingerprint", "resume_fingerprint":
		return checkpointFingerprint.MatchString(value)
	case "resume_file", "resume_from":
		return validGPUID(value)
	case "optimizer_restored", "has_checkpoint":
		_, ok := item.(bool)
		return ok
	case "steps_per_second":
		n, ok := item.(json.Number)
		speed, err := n.Float64()
		return ok && err == nil && speed >= 0
	case "checkpoint_step", "checkpoint_lag_steps", "restored_step", "restored_examples", "replayed_steps", "cumulative_cost_micros", "resume_step", "next_checkpoint_seconds", "eta_seconds":
		n, ok := item.(json.Number)
		number, err := n.Int64()
		if key == "eta_seconds" || key == "next_checkpoint_seconds" {
			return ok && err == nil && number >= 0 && number <= 1<<31-1
		}
		return ok && err == nil && number >= 0 && number <= 1<<53-1
	default:
		return true
	}
}

func (q gpuQuote) checkResume(offer, first *gpuJobSpec) error {
	if q.Job == nil {
		return nil
	}
	if q.Job.Resume == "" {
		if offer != nil && (offer.Resume != "" || offer.ResumeFile != "" || offer.ResumeStep != 0 || offer.ResumeFingerprint != "") {
			return gpuProblem("invalid_checkpoint", "unexpected resume quote, check the selected job", nil)
		}
		return nil
	}
	if offer == nil || first == nil || offer.Kind != q.Job.Kind || !strings.EqualFold(offer.Resume, q.Job.Resume) || !validGPUID(offer.ResumeFile) ||
		offer.ResumeFile != first.ResumeFile || offer.ResumeStep != first.ResumeStep || offer.ResumeFingerprint != first.ResumeFingerprint {
		return gpuProblem("invalid_checkpoint", "the quote did not confirm the same checkpoint. Check nan gpu jobs show and request a new quote", nil)
	}
	if offer.ResumeStep < q.MinCheckpointStep || ((offer.ResumeStep <= 0 || offer.ResumeFingerprint == "") && (q.MinCheckpointStep > 0 || !q.AllowStaleCheckpoint)) {
		return gpuProblem("checkpoint_too_old", "the quote did not confirm an acceptable saved step. Check nan gpu jobs show before requesting another quote", nil)
	}
	return nil
}

func (j gpuJobSpec) resumeSummary(p *Printer) {
	if j.Resume == "" {
		return
	}
	step := "unknown"
	if j.ResumeStep > 0 {
		step = strconv.Itoa(j.ResumeStep)
	}
	p.Line("  resume step " + step + "   checkpoint file " + j.ResumeFile)
	if j.ResumeFingerprint != "" {
		p.Line("  checkpoint fingerprint " + j.ResumeFingerprint)
	}
	p.Warn("Progress after the saved step may be repeated and billed again. Review the checkpoint before launch.")
}

func (v gpuViewData) checkpointSummary(p *Printer) {
	if v.Job.Kind != "train" && v.Job.Kind != "finetune" && v.Job.Kind != "simulation" {
		return
	}
	if v.Checkpoint || v.Health != "" || v.SavedStep != nil {
		status := v.Health
		if status == "" {
			status = "unknown"
		}
		step := "unknown"
		if v.SavedStep != nil && *v.SavedStep > 0 {
			step = strconv.Itoa(*v.SavedStep)
		}
		parts := []string{"checkpoint " + status, "saved step " + step}
		if v.Lag != nil {
			parts = append(parts, fmt.Sprintf("lag %d steps", *v.Lag))
		}
		if v.NextSave != nil {
			parts = append(parts, "next save in ~"+(time.Duration(*v.NextSave)*time.Second).String())
		}
		p.Line("  " + strings.Join(parts, "   "))
		if v.SavedAt != "" {
			p.Line("  saved at " + v.SavedAt)
		}
		if v.SavedExpiry != "" {
			p.Line("  checkpoint expires " + v.SavedExpiry)
		}
		if status == "expired" {
			p.Warn("Checkpoint expired. This job cannot be resumed from that file.")
		} else if status == "retrying" || status == "failed" || status == "stale" || status == "unknown" || status == "saved" && step == "unknown" {
			p.Warn("Checkpoint progress is uncertain. Unsaved steps may be lost.")
			if v.JobState == "running" && validGPUID(v.ID) {
				p.Warn("Continue or run nan gpu jobs stop %s. Stopping cannot force a new save.", v.ID)
			}
		}
		if v.Lag != nil && *v.Lag > 0 {
			p.Note("Resuming can repeat work after the saved step and incur charges.")
		}
	}
	if v.Restored != nil {
		p.Line(fmt.Sprintf("  restored step %d", *v.Restored))
	}
	if v.RestoredAt != "" {
		p.Line("  restored at " + v.RestoredAt)
	}
	if v.RestoredHash != "" {
		p.Line("  restored fingerprint " + v.RestoredHash)
	}
	if v.Examples != nil {
		p.Line(fmt.Sprintf("  restored %d examples", *v.Examples))
	}
	if v.Optimizer != nil {
		if *v.Optimizer {
			p.Line("  optimizer restored")
		} else {
			p.Warn("optimizer not restored")
		}
	}
	if v.Replayed != nil {
		p.Line(fmt.Sprintf("  %d replayed steps", *v.Replayed))
	}
	if v.Rate != nil {
		p.Line("  " + strings.ReplaceAll(strconv.FormatFloat(*v.Rate, 'g', 5, 64), ".", ",") + " steps/s")
	}
	if v.ETA != nil {
		p.Line("  estimated time to finish " + (time.Duration(*v.ETA) * time.Second).String())
	}
	if v.Cumulative != nil {
		p.Line("  cumulative cost " + gpuEUR(*v.Cumulative))
	}
}
