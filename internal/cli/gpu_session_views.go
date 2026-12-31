package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

// Decode only public fields. In particular, a snapshot error can include an
// untrusted guest filename. Keep that out of both terminal and agent output.
type sessionRental struct {
	IdleSeconds   *int   `json:"idle_seconds,omitempty"`
	RentalID      string `json:"rental_id"`
	SessionID     string `json:"session_id"`
	QuoteID       string `json:"quote_id"`
	Runtime       string `json:"runtime"`
	GPU           string `json:"gpu"`
	Region        string `json:"region"`
	State         string `json:"state"`
	Phase         string `json:"phase"`
	FailureCode   string `json:"failure_code,omitempty"`
	Warning       string `json:"warning,omitempty"`
	PausePending  *bool  `json:"pause_pending"`
	CommandID     string `json:"command_id,omitempty"`
	SnapshotError *struct {
		Code string `json:"code"`
	} `json:"snapshot_error,omitempty"`
	CreatedAt         string  `json:"created_at"`
	BillingStartedAt  *string `json:"billing_started_at,omitempty"`
	ReadyAt           *string `json:"ready_at,omitempty"`
	Deadline          *string `json:"deadline,omitempty"`
	BillingEndedAt    *string `json:"billing_ended_at,omitempty"`
	HourlyMicros      int64   `json:"hourly_micros"`
	MaxMicros         int64   `json:"max_micros"`
	HeldMicros        *int64  `json:"held_micros"`
	CostMicros        *int64  `json:"cost_micros"`
	LimitMicros       int64   `json:"limit_micros"`
	RemainingMicros   *int64  `json:"remaining_micros"`
	SnapshotBytes     *int64  `json:"snapshot_bytes"`
	SnapshotExpiresAt *string `json:"snapshot_expires_at,omitempty"`
	Resumable         *bool   `json:"resumable"`
}

func (v sessionRental) settled() bool {
	return v.State == "stopped" || v.State == "failed"
}

func (v sessionRental) valid() bool {
	if !validGPUID(v.RentalID) || !validGPUID(v.SessionID) || v.RentalID == v.SessionID || !validGPUID(v.QuoteID) || v.CommandID != "" && !validGPUID(v.CommandID) ||
		!machineLabel(v.GPU) || !machineLabel(v.Region) || (v.Runtime != machineRuntime && v.Runtime != machineBlenderRuntime) ||
		!machineOptionalTime(&v.CreatedAt) || !machineOptionalTime(v.BillingStartedAt) || !machineOptionalTime(v.ReadyAt) || !machineOptionalTime(v.Deadline) || !machineOptionalTime(v.BillingEndedAt) || !machineOptionalTime(v.SnapshotExpiresAt) {
		return false
	}
	if v.IdleSeconds != nil && *v.IdleSeconds != quickIdleSeconds && *v.IdleSeconds != 900 {
		return false
	}
	if v.HourlyMicros <= 0 || v.MaxMicros <= 0 || v.MaxMicros > v.LimitMicros || v.LimitMicros > 1_000_000_000_000 ||
		v.CostMicros == nil || *v.CostMicros < 0 || *v.CostMicros > v.MaxMicros || v.HeldMicros == nil || *v.HeldMicros < 0 || *v.HeldMicros > v.MaxMicros ||
		v.RemainingMicros == nil || *v.RemainingMicros < 0 || *v.RemainingMicros > v.LimitMicros-*v.HeldMicros || v.settled() && *v.HeldMicros != 0 {
		return false
	}
	if v.PausePending == nil || v.Resumable == nil || v.SnapshotBytes == nil || *v.SnapshotBytes < 0 || *v.SnapshotBytes > machineMaxCheckpoint ||
		(*v.SnapshotBytes > 0) != (v.SnapshotExpiresAt != nil) || *v.Resumable && (!v.settled() || v.SnapshotExpiresAt == nil || *v.RemainingMicros == 0) {
		return false
	}
	if v.FailureCode != "" && gpuPublicText("failure_code", v.FailureCode) != v.FailureCode ||
		!slices.Contains([]string{"", "storage_full", "transfer_failed", "snapshot_failed"}, v.Warning) ||
		v.SnapshotError != nil && (v.Warning != "snapshot_failed" || !slices.Contains([]string{"snapshot_invalid", "snapshot_too_large", "snapshot_too_many", "snapshot_path", "snapshot_unsupported", "snapshot_unreadable", "snapshot_io", "snapshot_destination"}, v.SnapshotError.Code)) {
		return false
	}
	switch v.State {
	case "queued", "provisioning", "stopping", "failed":
		return v.Phase == v.State
	case "stopped":
		return v.Phase == "stopped" || v.Phase == "paused" && v.SnapshotExpiresAt != nil
	case "ready":
		switch v.Phase {
		case "idle":
			return !*v.PausePending
		case "pausing":
			return *v.PausePending
		case "executing":
			return v.CommandID != ""
		case "staging", "saving":
			return true
		case "correction_needed":
			return v.Warning != ""
		}
	}
	return false
}

func (v sessionRental) warningText() string {
	switch v.Warning {
	case "storage_full":
		return "storage_full. Free private volume quota. Collection retries automatically."
	case "transfer_failed":
		return "transfer_failed. Collection retries automatically. Check the last confirmed snapshot."
	case "snapshot_failed":
		code := ""
		if v.SnapshotError != nil {
			code = " (" + v.SnapshotError.Code + ")"
		}
		return "snapshot_failed" + code + ". Correct /tmp/project and request pause again while time remains."
	}
	return ""
}

func (v sessionRental) showIdle(p *Printer) {
	if v.IdleSeconds != nil {
		p.Line(fmt.Sprintf("Idle pause threshold %d minutes", *v.IdleSeconds/60))
	}
}

func (v sessionRental) summary(p *Printer) {
	status := v.Phase
	if *v.PausePending && !v.settled() {
		status += " (pause pending)"
	}
	if v.FailureCode != "" {
		status += " " + v.FailureCode
	}
	if v.Warning != "" {
		status += " " + v.Warning
	}
	if *v.Resumable {
		status += " resumable"
	}
	p.Line(fmt.Sprintf("Rental %s  %s  %s  cost %s  held %s", v.RentalID, status, v.GPU, gpuEUR(*v.CostMicros), gpuEUR(*v.HeldMicros)))
	p.Line(fmt.Sprintf("Session %s  quote %s  remaining %s", v.SessionID, v.QuoteID, gpuEUR(*v.RemainingMicros)))
	v.showIdle(p)
}

func (v sessionRental) render(p *Printer) {
	p.Line(fmt.Sprintf("Rental %s  %s  %s  %s  %s  %s", v.RentalID, v.State, v.Phase, v.GPU, v.Region, v.Runtime))
	p.Line(fmt.Sprintf("Session %s  limit %s (%d EUR micros)  committed %s  remaining after holds %s", v.SessionID, gpuEUR(v.LimitMicros), v.LimitMicros, gpuEUR(v.LimitMicros-*v.RemainingMicros), gpuEUR(*v.RemainingMicros)))
	p.Line(fmt.Sprintf("Rental cost %s  held %s  maximum %s  hourly %s", gpuEUR(*v.CostMicros), gpuEUR(*v.HeldMicros), gpuEUR(v.MaxMicros), gpuEUR(v.HourlyMicros)))
	v.showIdle(p)
	p.Line("Quote " + v.QuoteID + "  created " + v.CreatedAt)
	if v.CommandID != "" {
		p.Line("Latest command " + v.CommandID)
	}
	if v.BillingStartedAt != nil {
		p.Line("Billing started " + *v.BillingStartedAt)
	}
	if v.ReadyAt != nil {
		p.Line("VM ready for staging " + *v.ReadyAt)
	}
	if v.Deadline != nil {
		p.Line("Service deadline " + *v.Deadline)
	}
	if v.BillingEndedAt != nil {
		p.Line("Billing ended " + *v.BillingEndedAt)
	}
	if v.FailureCode != "" {
		p.Warn("Rental failure %s", v.FailureCode)
		if v.FailureCode == "allocation_failed" {
			p.Note("%s", allocationFailureHint)
		}
	}
	if v.Warning != "" {
		if v.settled() {
			p.Warn("Snapshot warning %s. Only a previously confirmed snapshot can be recovered.", v.Warning)
		} else {
			p.Warn("%s", v.warningText())
		}
	}
	if v.SnapshotExpiresAt != nil {
		p.Line(fmt.Sprintf("Last confirmed snapshot %d bytes, expires %s", *v.SnapshotBytes, *v.SnapshotExpiresAt))
		if *v.Resumable {
			p.Note("Review a new quote with nan gpu machines sessions quote --resume %s --runtime %s --minutes MINUTES.", v.SessionID, v.Runtime)
		} else {
			p.Note("Resume unavailable. Download the saved files before expiry.")
		}
	} else if v.settled() {
		p.Note("No snapshot shown for this rental. Check the latest rental of this session before resuming.")
	}
	if !v.settled() {
		if *v.PausePending {
			p.Note("Pause pending. Wait for settlement before resuming.")
		}
		p.Note("Billing may continue until release, including idle time. Check nan gpu machines sessions get %s.", v.RentalID)
	}
}

func (v sessionRental) show(p *Printer) error {
	if p.JSONMode() {
		return p.JSON(v)
	}
	v.render(p)
	return nil
}

func readSessionRental(ctx context.Context, a *app, id string) (sessionRental, error) {
	var v sessionRental
	id = strings.ToLower(id)
	if err := a.client.GPU(ctx, http.MethodGet, gpuSessionPath+"/"+id, nil, &v); err != nil {
		return sessionRental{}, err
	}
	if !v.valid() || v.RentalID != id {
		return sessionRental{}, machineInvalid()
	}
	return v, nil
}

func (g gpuCommands) sessionViews() []*cobra.Command {
	list := g.command("list", "List the 100 most recent session rentals", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var page struct {
			Rentals []sessionRental `json:"rentals"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, gpuSessionPath, nil, &page); err != nil {
			return err
		}
		if page.Rentals == nil || len(page.Rentals) > 100 {
			return machineInvalid()
		}
		seen := make(map[string]bool, len(page.Rentals))
		for _, v := range page.Rentals {
			if !v.valid() || seen[v.RentalID] {
				return machineInvalid()
			}
			seen[v.RentalID] = true
		}
		if a.p.JSONMode() {
			return a.p.JSON(page)
		}
		if len(page.Rentals) == 0 {
			a.p.Line("No session rentals.")
		}
		for _, v := range page.Rentals {
			v.summary(a.p)
		}
		if slices.ContainsFunc(page.Rentals, func(v sessionRental) bool { return v.FailureCode == "allocation_failed" }) {
			a.p.Note("%s", allocationFailureHint)
		}
		return nil
	})
	get := g.command("get RENTAL_ID", "Check a rental, its session budget and the latest snapshot", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		v, err := readSessionRental(c.Context(), a, args[0])
		if err != nil {
			return err
		}
		return v.show(a.p)
	})
	return []*cobra.Command{list, get, g.sessionWait()}
}

// Only retry reads. Cancelling a local wait must never interrupt guest work.
func pollSession(ctx context.Context, id string, interval time.Duration, read func(context.Context) (bool, error)) error {
	hint := " Ending the local wait does not cancel the rental. Check nan gpu machines sessions get " + id + "."
	retries := 0
	for ctx.Err() == nil {
		done, err := read(ctx)
		if ctx.Err() != nil {
			break
		}
		delay := interval
		switch {
		case err != nil:
			if !api.MachineReadTransient(err) || retries >= 3 {
				d := gpuFailure(err)
				return gpuProblem(d.Code, strings.TrimSuffix(d.Message, ".")+"."+hint, nil)
			}
			delay = min(interval<<retries, 40*time.Second)
			retries++
		case done:
			return nil
		default:
			retries = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return gpuProblem("wait_timeout", "Local wait timed out."+hint, nil)
	}
	return gpuProblem("wait_cancelled", "Local wait interrupted."+hint, nil)
}

func (g gpuCommands) sessionWait() *cobra.Command {
	var waitForSpace bool
	var until string
	var timeout time.Duration
	cmd := g.command("wait RENTAL_ID", "Wait for a command slot or confirmed release", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if waitForSpace && until != "settled" {
			return gpuInvalid("use --wait-for-space with --until settled after freeing private quota")
		}
		if until != "idle" && until != "settled" || timeout <= 0 {
			return gpuInvalid("choose --until idle or --until settled and a positive --timeout")
		}
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		defer cancel()
		var result sessionRental
		var last, warned string
		err := pollSession(ctx, args[0], 5*time.Second, func(ctx context.Context) (bool, error) {
			v, err := readSessionRental(ctx, a, args[0])
			if err != nil {
				return false, err
			}
			// A warning survives until the last block is published. Only a
			// failed capture needs a new request after a correction.
			if v.Phase == "correction_needed" && !*v.PausePending {
				switch {
				case v.Warning == "snapshot_failed":
					return false, gpuProblem("correction_needed", v.warningText()+" Billing may continue.", nil)
				case v.Warning == "storage_full" && !waitForSpace:
					return false, gpuProblem("storage_full", v.warningText()+" After freeing space, use wait --until settled --wait-for-space. Billing may continue.", nil)
				case !a.p.JSONMode() && warned != v.Warning:
					a.p.Warn("%s Billing may continue.", v.warningText())
				}
				warned = v.Warning
			} else {
				warned = ""
			}
			switch {
			case v.settled() && until == "idle":
				if !a.p.JSONMode() && v.FailureCode == "allocation_failed" {
					a.p.Warn("Rental failure %s. %s", v.FailureCode, allocationFailureHint)
				}
				return false, gpuProblem("session_ended", "Rental ended before it could accept a command", nil)
			case v.settled() || until == "idle" && v.Phase == "idle":
				result = v
				return true, nil
			}
			if !a.p.JSONMode() && v.Phase != last && v.Phase != "correction_needed" {
				a.p.Note("Rental %s, phase %s. Ctrl+C ends the local wait only.", v.State, v.Phase)
				last = v.Phase
			}
			return false, nil
		})
		if err != nil {
			return err
		}
		return result.show(a.p)
	})
	cmd.Flags().BoolVar(&waitForSpace, "wait-for-space", false, "keep waiting through storage_full after freeing private quota (requires --until settled)")
	cmd.Flags().StringVar(&until, "until", "idle", "idle for a command slot or settled for stopped or failed")
	cmd.Flags().DurationVar(&timeout, "timeout", 9*time.Hour, "local wait limit, such as 30m or 9h")
	cmd.Long = `Poll every five seconds. The ready state includes project staging.
Use --until idle to wait for the command slot. Use --until settled to
wait for release, then check state, failure_code and the saved snapshot.
Transfer errors retry automatically. A failed capture stops the local wait.
If storage is full, free private quota and run wait again with
--until settled --wait-for-space. This does not extend the rental.
Timeout and Ctrl+C leave the rental running and billing may continue.`
	return cmd
}
