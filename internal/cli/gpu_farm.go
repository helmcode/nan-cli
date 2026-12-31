package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

const farmWarning = "External hosts can read the entire packed scene, including hidden data. Each range creates a separate billable rental. Holds may trigger automatic card top-ups if enabled. Keep this CLI open until launch finishes. Interrupting it does not stop existing rentals."

func (p farmPlan) show(pr *Printer) error {
	if pr.JSONMode() {
		return pr.JSON(map[string]any{"plan": p, "plan_sha256": p.digest(), "runtime": p.Runtime.name(), "storage": machineMediumStorage, "warning": farmWarning})
	}
	pr.Line(fmt.Sprintf("Blender 4.5 / medium-v1 · %d rentals · %d minutes each", len(p.Parts), p.Parts[0].Spec.Minutes))
	if p.Runtime == farmLeanRuntime {
		pr.Note("Lean farm runtime %s. Includes Blender and the Python standard library. PyTorch is unavailable.", p.Runtime)
	}
	pr.Note("Hold per worker covers %d minutes at the quoted rate, including 47 extra minutes for setup and release. A shorter service window reduces the hold.", p.Parts[0].Spec.Minutes+47)
	if len(p.Damaged) > 0 {
		pr.Warn("Damaged artifacts in previous range indices %v (zero-based). Review the missing frames before paying again.", p.Damaged)
	}
	pr.Line("Scene SHA-256 " + p.Scene)
	for _, part := range p.Parts {
		s := part.Spec
		pr.Line(fmt.Sprintf("Range %d · %d x %d · %d samples · frames %v", s.Index+1, s.Width, s.Height, s.Samples, s.Frames))
		pr.Line("  Project SHA-256 " + part.SHA)
	}
	pr.Line("Plan SHA-256 " + p.digest())
	pr.Note("No rental requested. Review the archives and use farm start with this plan digest.")
	pr.Warn("%s", farmWarning)
	return nil
}

func (v farmReport) show(pr *Printer) error {
	if pr.JSONMode() {
		return pr.JSON(v)
	}
	for _, part := range v.Parts {
		pr.Line(fmt.Sprintf("Range %d · %s %s %s · %s · %d verified · %s", part.Index+1, part.Status, part.Phase, part.Failure, gpuEUR(part.Cost), len(part.Verified), part.Rental))
		if part.Failure == "allocation_failed" {
			pr.Note("%s", allocationFailureHint)
		}
		if part.Status == "uncertain" {
			pr.Warn("Unconfirmed quote %s. Check machines list. Do not start a replacement.", part.Quote)
		}
		if part.Collection != "" {
			pr.Warn("An archive could not be verified. Check the original files and retry farm wait before paying for missing frames.")
		}
		if part.Expires != "" {
			pr.Note("Remote result expires %s", part.Expires)
		}
	}
	pr.Line("Rental cost " + gpuEUR(v.Cost))
	switch {
	case v.Complete:
		pr.Success("All frames verified in frames/")
	case !v.Settled:
		pr.Note("Rentals may still be billing. Use farm wait or machines stop MACHINE_ID.")
	default:
		pr.Note("Use farm wait to collect results, then farm resume to plan missing frames.")
	}
	return nil
}

func (g gpuCommands) farmPlanCommand() *cobra.Command {
	var lean bool
	var s farmRange
	var p farmPlan
	var out string
	var workers int
	cmd := &cobra.Command{
		Use: "plan SCENE.blend", Short: "Split a packed scene into private render projects offline", Args: cobra.ExactArgs(1),
		Annotations: map[string]string{"local-only": "true"},
		RunE: func(_ *cobra.Command, args []string) error {
			plan := p
			if lean {
				plan.Runtime = farmLeanRuntime
			}
			result, e := farmPrepare(args[0], out, plan, s, workers, nil)
			if e != nil {
				return e
			}
			return result.show(g().p)
		},
	}
	f := cmd.Flags()
	f.StringVar(&out, "out", "", "New private farm directory on a local disk")
	f.BoolVar(&lean, "lean", false, "Use Blender 4.5 and the Python standard library without PyTorch. Requires server support")
	f.IntVar(&p.First, "first", 1, "First frame, inclusive")
	f.IntVar(&p.Last, "last", 0, "Required last frame, inclusive")
	f.IntVar(&workers, "workers", 2, "One detached rental per range, 1 to 4")
	f.IntVar(&s.Width, "width", 1440, "Width in pixels")
	f.IntVar(&s.Height, "height", 810, "Height in pixels")
	f.IntVar(&s.Samples, "samples", 64, "Cycles sample limit per frame")
	f.IntVar(&s.Minutes, "minutes", 90, "Service minutes per rental including transfers and collection")
	return cmd
}

func (g gpuCommands) farmStart() *cobra.Command {
	var approve farmApproval
	var before string
	cmd := g.command("start DIRECTORY", "Authorize every planned range once within explicit limits", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		var err error
		approve.Before, err = time.Parse(time.RFC3339, before)
		if err != nil {
			return gpuInvalid("set --buy-before to a future RFC3339 time with zone")
		}
		j, err := openFarm(args[0])
		if err != nil {
			return err
		}
		defer j.close()
		p, err := j.load()
		if err != nil {
			return err
		}
		if approve.QuoteWait < 0 || approve.QuoteWait > 2*time.Minute {
			return gpuInvalid("set --quote-wait between 0 and 2m")
		}
		if !approve.valid(p) {
			return gpuInvalid("check --approve, --gpu, --region, --accept-external and both spending limits")
		}
		client := farmClient{a: a, runtime: p.Runtime}
		if !a.p.JSONMode() {
			approve.notify = func(i int, id string) {
				a.p.Note("Range %d started on %s. Use machines list while launch is in progress.", i+1, id)
			}
			a.p.Warn("%s", farmWarning)
			if approve.QuoteWait > 0 {
				a.p.Note("Wait up to %s per later range for busy quotes. Existing rentals continue billing.", approve.QuoteWait)
			}
			if approve.SharedBudget {
				a.p.Note("Shared budget. The first quote estimates all holds. Later prices can leave ranges unstarted.")
			}
			a.p.Line(fmt.Sprintf("%d rentals · %s · %s · up to %s per rental · %s total cap", len(p.Parts), approve.GPU, approve.Region, gpuEUR(approve.maximum(p)), gpuEUR(approve.Budget)))
		}
		if err = j.launch(c.Context(), p, approve, client); err != nil {
			if !a.p.JSONMode() {
				a.p.Warn("Check farm status before any new launch. Existing rentals continue billing.")
			}
			return err
		}
		v, err := j.inspect(c.Context(), p, client, false)
		if err != nil {
			return farmUncertain()
		}
		return v.show(a.p)
	})
	cmd.Long = farmWarning + " When quote_filters is enabled the server searches for the approved model and region. Older servers return a global offer. Each quote must match all limits. No automatic purchase retry. Use farm status after an interruption."
	f := cmd.Flags()
	f.StringVar(&approve.Digest, "approve", "", "Exact plan SHA-256 from farm plan or resume")
	f.StringVar(&approve.Email, "account", "", "Exact signed-in account email")
	f.StringVar(&approve.GPU, "gpu", "", machineGPUHelp)
	f.StringVar(&approve.Region, "region", "", machineRegionHelp)
	f.Int64Var(&approve.Hourly, "max-hourly-micros", 0, "Maximum EUR micros per hour per worker")
	f.Int64Var(&approve.Budget, "budget-micros", 0, "Total EUR micros for all holds, including 47 extra minutes per worker. By default must cover every worker at the hourly cap")
	f.DurationVar(&approve.QuoteWait, "quote-wait", 0, "Retry only capacity_busy quotes for later ranges every 5s, up to 2m per range or --buy-before. Existing rentals continue billing")
	f.BoolVar(&approve.SharedBudget, "shared-budget", false, "Share the total across quoted holds while keeping each hourly cap. The first quote must fit for all workers. Later ranges may not start")
	f.StringVar(&before, "buy-before", "", "Latest time for new start requests (RFC3339)")
	f.BoolVar(&approve.External, "accept-external", false, "Consent to share all reviewed projects with external hosts")
	f.BoolVar(&approve.Alternate, "alternate-host", false, "Allow one immediate equivalent host change before each purchase")
	return cmd
}

func (g gpuCommands) farm() *cobra.Command {
	cmd := &cobra.Command{Use: "farm", Short: "Distribute independent Blender frames over detached Machines (Linux and macOS)"}
	cmd.AddCommand(g.farmPlanCommand(), g.farmStart(), g.farmAssemble())
	for _, op := range []struct{ name, desc string }{
		{"status", "Inspect rentals without downloading or purchasing"},
		{"wait", "Wait for release and verify outputs and checkpoints without purchasing"},
		{"resume", "Prepare a new plan for missing frames after release, without purchasing"},
	} {
		var scene, out string
		var workers int
		sub := g.command(op.name+" DIRECTORY", op.desc, cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
			j, e := openFarm(args[0])
			if e != nil {
				return e
			}
			defer j.close()
			p, e := j.load()
			if e != nil {
				return e
			}
			client := farmClient{a: a, runtime: p.Runtime}
			var v farmReport
			if op.name == "wait" {
				v, e = j.wait(c.Context(), p, client)
			} else {
				v, e = j.inspect(c.Context(), p, client, op.name == "resume")
			}
			if e != nil {
				return e
			}
			if op.name != "resume" {
				return v.show(a.p)
			}
			p, e = v.resumePlan(p)
			if e != nil {
				return e
			}
			base := p.Parts[0].Spec
			next, e := farmPrepare(scene, out, p, base, min(workers, len(v.Missing)), j)
			if e != nil {
				return e
			}
			return next.show(a.p)
		})
		if op.name == "resume" {
			sub.Flags().StringVar(&scene, "scene", "", "Original packed .blend")
			sub.Flags().StringVar(&out, "out", "", "New private directory for a fresh approval")
			sub.Flags().IntVar(&workers, "workers", 2, "Maximum number of ranges for missing frames, 1 to 4")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
