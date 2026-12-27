package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/runs"
)

const continuousHelp = `Continuous inference renews every 15 minutes while credit lasts.
Account auto-recharge settings apply. The hourly ceiling covers replacements. The first hold covers one
window plus startup and release. There is no total cap by default. Startup and automatic
replacements are billable even if startup fails. By default up to 3 replacements are
allowed before a pause. The limit resets after 24 hours of stable operation.
For persistent recovery, add --persistent-recovery to both quote and launch.
` + persistentInferenceNotice + `
Check recovery_retry_at in nan gpu status --json for the next retry time.
Recovery keeps the same endpoint. NaN does not replay interrupted requests.
Use nan gpu budget set ENDPOINT_ID after launch to limit total spending.
Run nan gpu stop ENDPOINT_ID to end renewals and check nan gpu status until
release is confirmed.`

const (
	persistentInferenceFlag   = "with --continuous, keep looking for capacity and retry transient failures including startup"
	persistentWindow          = "After 3 paid replacements in a rolling 24-hour window, NaN waits for a slot to reopen."
	persistentInferenceNotice = "Persistent recovery retries transient failures, including startup, and keeps searching for capacity within the hourly ceiling while credit lasts. An unconfirmed purchase without allocation evidence ends recovery. " + persistentWindow + " There is no total cap by default."
)

func validateInferenceRecovery(c *cobra.Command, continuous, persistent bool) error {
	if c.Flags().Changed("persistent-recovery") && (!persistent || !continuous) {
		return gpuInvalid("use --persistent-recovery only with --continuous on both quote and launch")
	}
	return nil
}

func validRecoveryTime(value string) bool {
	at, err := time.Parse(time.RFC3339, value)
	return err == nil && !at.IsZero()
}

type gpuLaunch struct {
	PersistentRecovery bool   `json:"persistent_recovery,omitempty"`
	ID                 string `json:"quote_id"`
	Billing            string `json:"billing_mode"`
	Max                int64  `json:"max_micros,omitempty"`
	Continuous         bool   `json:"continuous,omitempty"`
	MaxHourly          int64  `json:"max_hourly_micros,omitempty"`
	MaxFirstWindow     int64  `json:"max_first_window_micros,omitempty"`
	Restricted         bool   `json:"accept_restricted,omitempty"`
	Unverified         bool   `json:"accept_unverified,omitempty"`
}

func (in *gpuLaunch) limits(c *cobra.Command, total, hourly, first string) error {
	if err := validateInferenceRecovery(c, in.Continuous, in.PersistentRecovery); err != nil {
		return err
	}
	var err error
	if !in.Continuous {
		if c.Flags().Changed("max-hourly-eur") || c.Flags().Changed("max-first-window-eur") {
			return gpuInvalid("--max-hourly-eur and --max-first-window-eur require --continuous")
		}
		in.Max, err = gpuMicros(total)
		return err
	}
	if c.Flags().Changed("max-eur") {
		return gpuInvalid("--continuous has no total cap. Omit --max-eur or use a time-limited quote")
	}
	if in.MaxHourly, err = gpuMicros(hourly); err != nil {
		return gpuInvalid("set --max-hourly-eur to a positive EUR amount with up to six decimal places")
	}
	if in.MaxFirstWindow, err = gpuMicros(first); err != nil {
		return gpuInvalid("set --max-first-window-eur to a positive EUR amount with up to six decimal places")
	}
	return nil
}

// Require explicit zero minutes and non-Spot capacity. A server that omits
// either field has not confirmed the continuous rental contract.
func (v gpuViewData) continuousTerms() bool {
	return v.Job == nil && v.Unlimited && v.Recovery == "continuous" &&
		v.Minutes != nil && *v.Minutes == 0 && v.ReservationMinutes == 15 &&
		v.Spot != nil && !*v.Spot && v.Billing == "allocation" &&
		v.Hourly > 0 && v.DemandCap == v.Hourly && v.FirstWindow > 0 &&
		v.Engine != "" && v.Engine != "unknown" && revision40(v.Revision)
}

func (v gpuViewData) capped() bool {
	return !v.PersistentRecovery && !v.Unlimited && (v.Recovery == "" || v.Recovery == "none")
}

func (v gpuViewData) confirmsLaunch(in gpuLaunch) bool {
	if !in.Continuous {
		return v.capped()
	}
	// The outstanding hold can change after launch. A replay of the same
	// quote ID must confirm the original first window, not the current hold.
	return v.PersistentRecovery == in.PersistentRecovery && v.continuousTerms() && validGPUID(v.EndpointID) &&
		v.DemandCap <= in.MaxHourly && v.FirstWindow <= in.MaxFirstWindow
}

func (v gpuViewData) continuousSummary(p *Printer, quote bool) {
	p.Line(fmt.Sprintf("  Continuous   maximum %s/hour   first hold %s", gpuEUR(v.DemandCap), gpuEUR(v.FirstWindow)))
	if !quote {
		p.Line("  Allocation rate " + gpuEUR(v.Hourly) + "/hour")
	}
	switch {
	case !quote && v.PersistentRecovery && v.RecoveryRetryAt != "":
		p.Line("  Waiting to retry recovery at " + v.RecoveryRetryAt)
	case !quote && v.Status == "paused":
		p.Line("  Renewals paused. Check credit and capacity before requesting another quote.")
	case !quote && (v.Status == "stopped" || v.Status == "failed"):
		p.Line("  Renewals ended for this allocation. A replacement may still be billing. Check nan gpu status before launching again.")
	case !quote && v.Status == "stopping":
		p.Line("  Releasing this allocation. Check status until release is confirmed.")
	default:
		p.Line("  Renews every 15 minutes while credit lasts, with no total cap by default.")
	}
	p.Line("  NaN bills startup and replacements, including failed starts.")
	flags := "--continuous"
	if v.PersistentRecovery {
		flags += " --persistent-recovery"
		if quote || v.Recovering || v.RecoveryRetryAt != "" || v.Status == "ready" || v.Status == "provisioning" || v.Status == "queued" {
			p.Line("  " + persistentInferenceNotice)
		}
	} else {
		p.Line("  Up to 3 automatic replacements before a pause. The limit resets after 24 hours of stable operation.")
	}
	p.Line("  Recovery keeps the same endpoint. NaN does not replay interrupted requests.")
	if quote {
		p.Line("  Account auto-recharge settings apply.")
		p.Line(fmt.Sprintf("  Launch with %s --max-hourly-eur %d.%06d --max-first-window-eur %d.%06d", flags, v.DemandCap/1000000, v.DemandCap%1000000, v.FirstWindow/1000000, v.FirstWindow%1000000))
		p.Line("  End renewals with nan gpu stop ENDPOINT_ID.")
		return
	}
	state := fmt.Sprintf("  Replacement attempts %d/3", v.RecoveryAttempts)
	if v.Recovering {
		state += "   recovering"
	}
	if v.ReservationExpires != "" {
		state += "   reservation through " + v.ReservationExpires
	}
	p.Line(runs.SanitizeLine(state))
	if validGPUID(v.EndpointID) {
		p.Line("  Check total spending with nan gpu budget show " + v.EndpointID)
	}
	if validGPUID(v.EndpointID) && (v.Status != "paused" || v.PersistentRecovery) {
		p.Line("  End renewals with nan gpu stop " + v.EndpointID)
	}
}
