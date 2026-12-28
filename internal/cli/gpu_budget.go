package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const maxServiceBudget int64 = 1_000_000_000_000

type gpuBudget struct {
	Period     string `json:"period,omitempty"`
	EndpointID string `json:"endpoint_id"`
	Limit      *int64 `json:"limit_micros"`
	Spent      *int64 `json:"spent_micros"`
	Held       *int64 `json:"held_micros"`
}

func (g gpuCommands) budget() *cobra.Command {
	budget := &cobra.Command{
		Use: "budget", Short: "Inspect or limit total spending on a continuous GPU service",
		Long: `Use the stable endpoint_id for continuous inference or the root program_id
for a continuous background or private HTTP program. For programs without
a program_id, use the original job ID.

A budget includes past charges and current holds across all replacements,
including startup and release. It cannot be raised, removed or set below
the amount already committed. NaN stops renewing or buying replacements
when the next hold would exceed the limit. A budget does not guarantee
runtime or stop a rental already in progress.

With --period daily or monthly, limit gross reservations within each UTC
calendar day or month. Releases do not restore room within that period.
A new period does not automatically restart a stopped service.`,
	}
	show := g.command("show ENDPOINT_ID", "Show the total limit, charges and holds", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		return gpuBudgetRequest(a, c, args[0], 0)
	})
	show.Long = show.Short + ". In JSON, limit_micros of 0 means no limit for the selected period.\n\n" + budget.Long
	var amount string
	var confirm bool
	set := g.command("set ENDPOINT_ID", "Set or lower the total EUR limit for this service", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		limit, err := gpuMicros(amount)
		if err != nil {
			return err
		}
		if limit > maxServiceBudget {
			return gpuInvalid("--max-eur cannot exceed 1000000")
		}
		if !confirm {
			return gpuInvalid("--confirm is required. The budget cannot be raised or removed")
		}
		return gpuBudgetRequest(a, c, args[0], limit)
	})
	set.Long = set.Short + ".\n\n" + budget.Long
	set.Flags().StringVar(&amount, "max-eur", "", "total EUR limit from 0.000001 to 1000000, for lifetime spending or gross reservations in the selected UTC period")
	set.Flags().BoolVar(&confirm, "confirm", false, "confirm this limit cannot be raised or removed")
	for _, cmd := range []*cobra.Command{show, set} {
		cmd.Flags().String("period", "lifetime", "lifetime spending or daily/monthly gross UTC reservations")
	}
	budget.AddCommand(show, set)
	return budget
}

func (b gpuBudget) valid(id string) bool {
	// All monetary fields are mandatory. Never interpret a missing value as
	// an uncapped service or an empty hold. Subtract to avoid integer overflow.
	return validGPUID(b.EndpointID) && strings.EqualFold(b.EndpointID, id) &&
		b.Limit != nil && *b.Limit >= 0 && *b.Limit <= maxServiceBudget &&
		b.Spent != nil && *b.Spent >= 0 && b.Held != nil && *b.Held >= 0 &&
		(*b.Limit == 0 || *b.Limit-*b.Spent >= *b.Held)
}

func gpuBudgetRequest(a *app, c *cobra.Command, id string, limit int64) error {
	id = strings.ToLower(id)
	route := "/budgets/" + id
	period, _ := c.Flags().GetString("period")
	guidance := id
	switch period {
	case "lifetime":
		period = ""
	case "daily", "monthly":
		route += "/" + period
		guidance += " --period " + period
	default:
		return gpuInvalid("--period must be lifetime, daily or monthly")
	}
	method := http.MethodGet
	var body any
	if limit > 0 {
		method = http.MethodPut
		body = map[string]any{"limit_micros": limit, "confirm": true}
	}
	var raw json.RawMessage
	err := a.client.GPU(c.Context(), method, route, body, &raw)
	if err != nil && (method == http.MethodGet || !gpuOutcomeUnknown(err)) {
		return err
	}
	var b gpuBudget
	if err != nil || !decodeGPUJSON(raw, &b, true, false) || !b.valid(id) || b.Period != period || period != "" && *b.Spent != 0 || limit > 0 && *b.Limit != limit {
		if method == http.MethodGet {
			return gpuProblem("invalid_budget", "could not verify the budget. Check nan gpu status", nil)
		}
		return gpuProblem("budget_outcome_unknown", "budget outcome unknown, billing may continue. Run nan gpu budget show "+guidance+" before retrying", nil)
	}
	if a.p.JSONMode() {
		return a.p.JSON(b)
	}
	if period != "" {
		a.p.Line(fmt.Sprintf("Service %s   %s UTC gross reservations %s", id, period, gpuEUR(*b.Held)))
		if *b.Limit == 0 {
			a.p.Note("No %s reservation limit set.", period)
		} else {
			a.p.Line(fmt.Sprintf("Reservation limit %s   remaining %s", gpuEUR(*b.Limit), gpuEUR(*b.Limit-*b.Held)))
		}
		a.p.Note("Limits cannot be raised or removed. Releases do not replenish this period. A new period does not restart a stopped service.")
		return nil
	}
	a.p.Line(fmt.Sprintf("Service %s   spent %s   held %s", b.EndpointID, gpuEUR(*b.Spent), gpuEUR(*b.Held)))
	if *b.Limit == 0 {
		a.p.Note("This service has no total cap. To set one, run nan gpu budget set %s --max-eur AMOUNT --confirm.", id)
		return nil
	}
	a.p.Line(fmt.Sprintf("Total limit %s   remaining %s", gpuEUR(*b.Limit), gpuEUR(*b.Limit-*b.Spent-*b.Held)))
	a.p.Note("This limit cannot be raised or removed. Renewals and replacements stop when the next hold would exceed it.")
	return nil
}

func budgetFailureNote(p *Printer, root string) {
	p.Note("The next reservation exceeds a service limit. The limit cannot be raised or removed.")
	if validGPUID(root) {
		p.Note("Check charges and reservations with nan gpu budget show %s and check --period daily and --period monthly.", root)
	}
}
