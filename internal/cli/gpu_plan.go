package cli

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const planBudgetLimit int64 = 1<<53 - 1

type planRequest struct {
	Budget      int64     `json:"budget_micros"`
	Until       time.Time `json:"until"`
	MaxSegments int       `json:"max_segments"`
	Confirm     bool      `json:"confirm"`
}

type planView struct {
	Root        string    `json:"root_id"`
	Current     string    `json:"current_id"`
	State       string    `json:"state"`
	Reason      string    `json:"reason,omitempty"`
	Budget      int64     `json:"budget_micros"`
	Spent       *int64    `json:"spent_micros"`
	Until       time.Time `json:"until"`
	Segments    int       `json:"segments"`
	MaxSegments int       `json:"max_segments"`
	GPU         string    `json:"gpu"`
	Region      string    `json:"region"`
	Spot        *bool     `json:"spot"`
	Minutes     int       `json:"minutes"`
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
	var confirmEnable, confirmCancel bool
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
		if err != nil || limit < 2 || limit > 10 {
			return gpuInvalid("set --max-segments between 2 and 10 including the root job")
		}
		deadline, err := time.Parse(time.RFC3339, until)
		if err != nil || !planDeadline.MatchString(until) || !deadline.After(time.Now()) || deadline.UTC().Year() > 9999 {
			return gpuInvalid("set --until to a future RFC3339 timestamp with a time zone")
		}
		// Round down to the database timestamp precision, never extend consent.
		in := &planRequest{Budget: budget, Until: deadline.UTC().Truncate(time.Microsecond), MaxSegments: limit, Confirm: true}
		return gpuPlanRequest(a, c, args[0], http.MethodPost, in)
	})
	enable.Long = plan.Long + `

The budget and segment count include the original rental. The server
checks charges and holds before each new purchase. Only a timeout or
Spot interruption with verified checkpoint progress can continue. The
model, GPU, region, Spot setting and minutes stay fixed. Prices can change.
Allow time for startup, service and release before the deadline.`
	enable.Flags().StringVar(&amount, "max-eur", "", "required total EUR budget including the original rental")
	enable.Flags().StringVar(&until, "until", "", "required future RFC3339 deadline including timezone")
	enable.Flags().StringVar(&segments, "max-segments", "", "required total number of rentals, 2 to 10 including the original")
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
	return validGPUID(v.Root) && strings.EqualFold(v.Root, root) && validGPUID(v.Current) &&
		slices.Contains([]string{"active", "cancelled", "blocked", "completed"}, v.State) &&
		v.Budget > 0 && v.Budget <= planBudgetLimit && v.Spent != nil && *v.Spent >= 0 && *v.Spent <= v.Budget &&
		!v.Until.IsZero() && v.MaxSegments >= 2 && v.MaxSegments <= 10 && v.Segments > 0 && v.Segments <= v.MaxSegments &&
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
	v.Until = v.Until.UTC()
	switch v.Reason {
	case "", "access_lost", "budget_limit", "capacity_unavailable", "checkpoint_unavailable", "completed", "deadline", "input_unavailable", "job_stopped", "job_unavailable", "segment_limit", "cancelled", "manual_stop":
	default:
		v.Reason = "unknown"
	}
	if a.p.JSONMode() {
		return a.p.JSON(result)
	}
	v.print(a.p)
	return nil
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
	if v.State == "active" {
		p.Warn("The server can make automatic purchases after the CLI closes.")
		p.Note("Cancel future purchases with nan gpu jobs plan cancel %s --confirm", v.Root)
	}
	if v.State == "cancelled" {
		p.Warn("Cancelled future purchases only. A running job can still incur charges.")
		p.Note("Check nan gpu jobs show %s. To stop it separately, run nan gpu jobs stop %s", v.Current, v.Current)
	}
}
