package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	planBudgetLimit      int64 = 1<<53 - 1
	planStandardSegments       = 10
	planMaxSegments            = 1008
	planMaxDuration            = 31 * 24 * time.Hour
)

type planRequest struct {
	Budget      int64     `json:"budget_micros"`
	Until       time.Time `json:"until"`
	MaxSegments int       `json:"max_segments"`
	Confirm     bool      `json:"confirm"`
	LongRunning bool      `json:"long_running,omitempty"`
	RetainInput bool      `json:"retain_input,omitempty"`
}

type planView struct {
	Root        string          `json:"root_id"`
	Current     string          `json:"current_id"`
	State       string          `json:"state"`
	Reason      string          `json:"reason,omitempty"`
	Budget      int64           `json:"budget_micros"`
	Spent       *int64          `json:"spent_micros"`
	Held        *int64          `json:"held_micros,omitempty"`
	Furthest    *int            `json:"furthest_step,omitempty"`
	Total       *int            `json:"total_steps,omitempty"`
	Until       time.Time       `json:"until"`
	Segments    int             `json:"segments"`
	MaxSegments int             `json:"max_segments"`
	GPU         string          `json:"gpu"`
	Region      string          `json:"region"`
	Spot        *bool           `json:"spot"`
	Minutes     int             `json:"minutes"`
	LongRunning json.RawMessage `json:"long_running,omitempty"`
	RetainInput json.RawMessage `json:"retain_input,omitempty"`
}

var (
	planGPU      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .()+_-]{0,95}$`)
	planDeadline = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

func (g gpuCommands) jobPlan() *cobra.Command {
	plan := &cobra.Command{
		Use:   "plan",
		Short: "Manage automatic purchases for a running root job",
		Long: `Enable automatic paid continuations of a running train, finetune or
simulation job. Use the original job ID, never a resumed job ID.
The service can purchase another segment even after you close the CLI.
Check plan status before retrying an uncertain request.`,
	}
	show := g.command("show ROOT_ID", "Check the current job, charges and plan limits", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		return gpuPlanRequest(a, c, args[0], http.MethodGet, nil)
	})
	var confirmEnable, confirmCancel, longRunning, retainInput bool
	var amount, until, segments string
	enable := g.command("enable ROOT_ID", "Authorize automatic paid continuations under a total budget", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !confirmEnable {
			return gpuInvalid("--confirm is required to authorize automatic GPU purchases")
		}
		budget, err := gpuMicros(amount)
		if err != nil {
			return err
		}
		if budget > planBudgetLimit {
			return gpuInvalid("--max-eur exceeds the plan budget limit")
		}
		limit, err := strconv.Atoi(segments)
		if err != nil || limit < 2 || limit > planMaxSegments {
			return gpuInvalid("set --max-segments between 2 and 1008 including the root job")
		}
		if limit > planStandardSegments {
			if !longRunning || !retainInput {
				return gpuInvalid("11 to 1008 rentals require --long-running and --retain-input. Review paid purchases and data retention with nan gpu jobs plan enable --help")
			}
		} else if c.Flags().Changed("long-running") || c.Flags().Changed("retain-input") {
			return gpuInvalid("omit --long-running and --retain-input for 2 to 10 rentals")
		}
		deadline, err := time.Parse(time.RFC3339, until)
		now := time.Now()
		if err != nil || !planDeadline.MatchString(until) || !deadline.After(now) || deadline.UTC().Year() > 9999 {
			return gpuInvalid("set --until to a future RFC3339 timestamp with a time zone")
		}
		if longRunning && deadline.After(now.Add(planMaxDuration)) {
			return gpuInvalid("set --until no more than 31 days ahead for a long-running plan")
		}
		// Round down to the database timestamp precision, never extend consent.
		in := &planRequest{
			Budget: budget, Until: deadline.UTC().Truncate(time.Microsecond), MaxSegments: limit,
			Confirm: true, LongRunning: longRunning, RetainInput: retainInput,
		}
		return gpuPlanRequest(a, c, args[0], http.MethodPost, in)
	})
	enable.Long = plan.Long + `

The budget and segment count include the original rental. The server
checks charges and holds before each new purchase. Only a timeout or
Spot interruption with verified checkpoint progress can continue. The
model, GPU, region, Spot setting and minutes stay fixed. Prices can change.
Allow time for startup, service and release before the deadline. Each
segment lasts 5 to 120 minutes, as configured for the original job.

For 11 to 1008 rentals, including simulations, set --until within 31 days
and pass both --long-running and --retain-input. Enrollment and each
confirmed purchase can extend encrypted input retention for up to 24 hours,
at most 3 hours past the deadline. A later existing expiry is preserved.
After a confirmed restore and new verified progress, only the latest
checkpoint is kept. Cancellation stops extensions and future purchases,
leaving the current checkpoint and any running rental in place.`
	enable.Flags().StringVar(&amount, "max-eur", "", "required total EUR budget including the original rental")
	enable.Flags().StringVar(&until, "until", "", "required future RFC3339 deadline including timezone")
	enable.Flags().StringVar(&segments, "max-segments", "", "required total rentals including the original, 2 to 10 or 11 to 1008 with both opt-ins")
	enable.Flags().BoolVar(&longRunning, "long-running", false, "authorize 11 to 1008 rentals within 31 days and keep only the latest verified checkpoint")
	enable.Flags().BoolVar(&retainInput, "retain-input", false, "allow encrypted input retention extensions at enrollment and each confirmed purchase")
	enable.Flags().BoolVar(&confirmEnable, "confirm", false, "authorize automatic GPU purchases within these limits")
	cancel := g.command("cancel ROOT_ID", "Cancel future purchases only, leaving any current rental running", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !confirmCancel {
			return gpuInvalid("--confirm is required to cancel future purchases. Stop any running job separately")
		}
		return gpuPlanRequest(a, c, args[0], http.MethodDelete, nil)
	})
	cancel.Flags().BoolVar(&confirmCancel, "confirm", false, "cancel future purchases only")
	plan.AddCommand(show, enable, cancel)
	return plan
}

func (v planView) valid(root string) bool {
	// The only valid consent values are two literal true fields for extended
	// plans or two absent fields for standard plans. Reject null and false.
	if v.MaxSegments > planStandardSegments {
		if string(v.LongRunning) != "true" || string(v.RetainInput) != "true" {
			return false
		}
	} else if v.LongRunning != nil || v.RetainInput != nil {
		return false
	}
	// Older servers omit the whole summary. Never present an incomplete
	// receipt as a zero hold or count replayed steps as additional work.
	if v.Held != nil || v.Furthest != nil || v.Total != nil {
		if v.MaxSegments <= planStandardSegments || v.Held == nil || v.Furthest == nil || v.Total == nil ||
			*v.Total < 1 || *v.Total > 10000 || *v.Furthest < 0 || *v.Furthest > *v.Total ||
			v.Spent == nil || *v.Held < 0 || *v.Held > v.Budget-*v.Spent {
			return false
		}
	}
	return validGPUID(v.Root) && strings.EqualFold(v.Root, root) && validGPUID(v.Current) &&
		slices.Contains([]string{"active", "cancelled", "blocked", "completed"}, v.State) &&
		v.Budget > 0 && v.Budget <= planBudgetLimit && v.Spent != nil && *v.Spent >= 0 && *v.Spent <= v.Budget &&
		!v.Until.IsZero() && v.MaxSegments >= 2 && v.MaxSegments <= planMaxSegments && v.Segments > 0 && v.Segments <= v.MaxSegments &&
		planGPU.MatchString(v.GPU) && !gpuCredential.MatchString(v.GPU) &&
		slices.Contains([]string{"Africa", "Asia", "Europe", "Latam", "North America", "Oceania"}, v.Region) &&
		v.Spot != nil && v.Minutes >= 5 && v.Minutes <= 120
}

func gpuPlanRequest(a *app, c *cobra.Command, root, method string, in *planRequest) error {
	var body any
	if in != nil {
		body = in
	}
	var result struct {
		Plan planView `json:"plan"`
	}
	err := a.client.GPU(c.Context(), method, "/jobs/"+root+"/plan", body, &result)
	if err != nil && (method == http.MethodGet || !gpuOutcomeUnknown(err)) {
		return err
	}
	v := &result.Plan
	// Both transport loss and an unexpected receipt can conceal an active plan.
	// Do not retry a mutation or interpret a different budget as confirmation.
	if err != nil || !v.valid(root) || method == http.MethodDelete && v.State != "cancelled" ||
		in != nil && (v.State != "active" || v.Budget != in.Budget || v.MaxSegments != in.MaxSegments || !v.Until.Equal(in.Until)) {
		if method == http.MethodGet {
			return gpuProblem("invalid_plan", "could not verify plan details. Check nan gpu jobs ls", nil)
		}
		hint := "plan outcome unknown, automatic purchases and billing may continue. Run nan gpu jobs plan show " + root + " before retrying"
		return gpuProblem("plan_outcome_unknown", hint, nil)
	}
	v.normalize()
	if a.p.JSONMode() {
		return a.p.JSON(result)
	}
	v.print(a.p)
	return nil
}

func (v *planView) normalize() {
	v.Until = v.Until.UTC()
	switch v.Reason {
	case "", "access_lost", "budget_limit", "capacity_unavailable", "checkpoint_unavailable", "completed", "deadline", "input_unavailable", "job_stopped", "job_unavailable", "segment_limit", "cancelled", "manual_stop":
	default:
		v.Reason = "unknown"
	}
}

// A missing plan is normal. An explicit null in the filtered response
// means a receipt was present but could not be verified.
type jobPlanReceipt struct {
	view    *planView
	present bool
}

func (r *jobPlanReceipt) UnmarshalJSON(data []byte) error {
	r.present = true
	return json.Unmarshal(data, &r.view)
}

// Show each plan once in text lists, even if the current segment is
// missing from the page. JSON and single-job views keep every receipt.
func planRows(list []gpuViewData) map[string]int {
	rows := make(map[string]int)
	for i, item := range list {
		if v := item.Plan.view; v != nil {
			root := strings.ToLower(v.Root)
			if _, seen := rows[root]; !seen || strings.EqualFold(item.ID, v.Current) {
				rows[root] = i
			}
		}
	}
	return rows
}

// Project the nested job receipt through the same checks as plan show.
// Unknown plan fields must not pass through the generic GPU response filter.
func gpuJobPlanView(job map[string]any, raw any) *planView {
	id, _ := job["id"].(string)
	spec, ok := job["job"].(map[string]any)
	if !ok || !validGPUID(id) {
		return nil
	}
	var v planView
	b, err := json.Marshal(raw)
	if err != nil || json.Unmarshal(b, &v) != nil || !v.valid(v.Root) {
		return nil
	}
	if parent, _ := spec["resume_from"].(string); !strings.EqualFold(v.Root, id) && !validGPUID(parent) {
		return nil
	}
	v.normalize()
	return &v
}

func (v planView) print(p *Printer) {
	mode := "On-demand"
	if *v.Spot {
		mode = "Spot"
	}
	p.Line(strings.TrimSpace("Plan " + v.Root + "   " + v.State + "   " + v.Reason))
	p.Line("  current job " + v.Current)
	p.Line(fmt.Sprintf("  %s   %s   %s   %d min", v.GPU, v.Region, mode, v.Minutes))
	p.Line(fmt.Sprintf("  %s settled of %s   %d/%d segments including root   until %s", gpuEUR(*v.Spent), gpuEUR(v.Budget), v.Segments, v.MaxSegments, v.Until.Format(time.RFC3339Nano)))
	if v.MaxSegments > planStandardSegments {
		if v.Held != nil {
			p.Line(fmt.Sprintf("  highest reported step %d/%d across all segments   %s held", *v.Furthest, *v.Total, gpuEUR(*v.Held)))
		}
		switch v.State {
		case "active":
			p.Note("Enrollment and each confirmed purchase can keep encrypted input for up to 24 hours, capped at 3 hours past the deadline. A later existing expiry is preserved.")
			p.Note("After verified restore and progress, only the latest checkpoint is kept.")
		case "completed":
			p.Note("Input retention extensions stopped.")
		default:
			p.Note("Input retention extensions stopped. The latest checkpoint keeps its expiry.")
		}
	}
	if v.State == "active" {
		p.Warn("The server can make automatic purchases after the CLI closes.")
		p.Note("Cancel future purchases with nan gpu jobs plan cancel %s --confirm", v.Root)
	}
	if v.State == "cancelled" {
		p.Warn("Cancelled future purchases only. A running job can still incur charges.")
		p.Note("Check nan gpu jobs show %s. To stop it separately, run nan gpu jobs stop %s", v.Current, v.Current)
	}
}

// completedPlanJob never enrolls, resumes or purchases. A failed read
// stops the collector. Only a verified terminal receipt selects a job.
func completedPlanJob(a *app, c *cobra.Command, root string, wait bool, interval time.Duration) (string, error) {
	for {
		var result struct {
			Plan planView `json:"plan"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, "/jobs/"+root+"/plan", nil, &result); err != nil {
			return "", err
		}
		v := result.Plan
		if !v.valid(root) {
			return "", gpuProblem("invalid_plan", "could not verify plan details. Check nan gpu jobs plan show "+root, nil)
		}
		if v.State == "completed" {
			return v.Current, nil
		}
		if !wait || v.State != "active" || time.Now().After(v.Until.Add(time.Hour)) {
			return "", gpuProblem("plan_not_completed", "no completed plan to collect. Check nan gpu jobs plan show "+root, nil)
		}
		select {
		case <-c.Context().Done():
			return "", c.Context().Err()
		case <-time.After(interval):
		}
	}
}
