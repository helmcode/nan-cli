package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/ui"
)

func newSpacesCmd(get func() *app) *cobra.Command {
	group := &cobra.Command{
		Use:   "spaces",
		Short: "Manage Spaces for apps and services",
		Long: `Manage Spaces for apps and services with your nan auth login session.
These commands use that session even when NAN_TOKEN is set.
Use the exact slug or numeric ID shown by nan spaces ls.

Preview a change with --dry-run. Changes ask for confirmation in a
terminal and require --yes in scripts or with --json.`,
		Example: `  nan spaces ls --json
  nan spaces catalog
  nan spaces create demo --free --dry-run
  nan spaces create staging --tier medium --dry-run
  nan spaces usage demo`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 0 {
				return usageErrorf("unknown Spaces command, see nan spaces --help")
			}
			return cmd.Help()
		},
	}
	command := func(use, short string, validate cobra.PositionalArgs, run func(context.Context, *app, string) error) *cobra.Command {
		cmd := &cobra.Command{Use: use, Short: short, Args: validate, RunE: func(cmd *cobra.Command, args []string) error {
			a := get()
			if err := cloudSession(a); err != nil {
				return err
			}
			var ref string
			if len(args) > 0 {
				ref = args[0]
			}
			return run(cmd.Context(), a, ref)
		}}
		group.AddCommand(cmd)
		return cmd
	}
	command("ls", "List your Spaces and their IDs", cobra.NoArgs, listSpaces).Aliases = []string{"list"}
	command("catalog", "Show tier limits, prices and availability for your account", cobra.NoArgs, listSpaceTiers)
	command("show SLUG|ID", "Show status, tier and billing details", cobra.ExactArgs(1), showSpace)
	command("usage SLUG|ID", "Show resource usage against the Space limits", cobra.ExactArgs(1), showSpaceUsage)

	var create, resize, remove spaceFlags
	claim := command("create SLUG", "Claim a free Basic Space or start a paid checkout", cobra.ExactArgs(1), create.create)
	claim.Long = `Choose --free to claim an included Basic Space if eligible. Any --tier,
including --tier basic, starts a paid Stripe checkout. Finish payment in
your browser. Keep the checkout link private, including in JSON output.
A canceled Space can be reactivated on its current paid tier.

A slug is 1 to 20 lowercase letters, digits or dashes, starting with a letter and ending with a letter or digit.`
	claim.Example = `  nan spaces create demo --free
  nan spaces create staging --tier medium --dry-run`
	create.bind(claim)
	claim.Flags().BoolVar(&create.free, "free", false, "claim an included Basic Space if eligible")
	claim.Flags().StringVar(&create.tier, "tier", "", "start paid checkout for basic, medium or large")
	claim.MarkFlagsMutuallyExclusive("tier", "free")

	change := command("resize SLUG|ID", "Change the tier with immediate prorated billing", cobra.ExactArgs(1), resize.resize)
	change.Long = `Change the Space tier. Billing is prorated immediately. Moving off Basic
removes any free Basic discount. A downgrade must fit current usage.
Check nan spaces usage and nan spaces catalog before confirming.`
	change.Example = "  nan spaces resize demo --tier medium --dry-run"
	resize.bind(change)
	change.Flags().StringVar(&resize.tier, "tier", "", "required target tier (basic, medium or large)")

	drop := command("rm SLUG|ID", "Permanently delete a Space, its apps and data immediately", cobra.ExactArgs(1), remove.remove)
	drop.Long = `Permanently delete the Space, apps and data immediately, without a refund.
To keep it until the paid period ends, cancel in the portal under Settings > Billing.`
	drop.Example = "  nan spaces rm demo --dry-run"
	remove.bind(drop)
	return guardCloudFlags(group)
}

func listSpaces(ctx context.Context, a *app, _ string) error {
	list, err := a.client.ListSpaces(ctx)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		return a.p.JSON(list)
	}
	rows := make([][]string, 0, len(list))
	for _, s := range list {
		rows = append(rows, []string{strconv.FormatInt(s.ID, 10), s.Slug, runs.SanitizeLine(s.Tier), runs.SanitizeLine(s.Status)})
	}
	a.p.Table(ui.Table{
		Columns: []ui.Column{{Title: "ID"}, {Title: "Slug"}, {Title: "Tier"}, {Title: "Status"}},
		Rows:    rows,
	}, "No Spaces yet. See nan spaces create --help.")
	return nil
}

func listSpaceTiers(ctx context.Context, a *app, _ string) error {
	tiers, err := a.client.SpaceCatalog(ctx)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		return a.p.JSON(tiers)
	}
	rows := make([][]string, 0, len(tiers))
	for _, t := range tiers {
		price := runs.SanitizeLine(t.PrettyPrice)
		if price == "" {
			price = "unavailable"
		} else if !t.Purchasable {
			price += " (unavailable)"
		}
		rows = append(rows, []string{
			runs.SanitizeLine(t.ID), price, runs.SanitizeLine(t.CPULimit), runs.SanitizeLine(t.MemoryLimit),
			runs.SanitizeLine(t.Storage), strconv.Itoa(t.MaxPods), strconv.Itoa(t.MaxIngresses),
		})
	}
	a.p.Table(ui.Table{
		Columns: []ui.Column{
			{Title: "Tier"},
			{Title: "Price"},
			{Title: "CPU"},
			{Title: "Memory"},
			{Title: "Storage"},
			{Title: "Pods", DropBelow: 1},
			{Title: "Ingresses", DropBelow: 2},
		},
		Rows: rows,
	}, "No Space tiers available.")
	return nil
}

func showSpace(ctx context.Context, a *app, ref string) error {
	s, err := a.client.ResolveSpace(ctx, ref)
	if err != nil {
		return err
	}
	detail, err := a.client.Space(ctx, s)
	if err != nil {
		return err
	}
	return printSpace(a.p, detail)
}

func printSpace(p *Printer, s api.Space) error {
	if p.JSONMode() {
		return p.JSON(s)
	}
	rows := [][2]string{
		{"Space", fmt.Sprintf("%s (%d)", s.Slug, s.ID)},
		{"Tier", runs.SanitizeLine(s.Tier)},
		{"Status", runs.SanitizeLine(s.Status)},
		{"Created", runs.SanitizeLine(s.CreatedAt)},
		{"Persistence allowed", strconv.FormatBool(s.AllowPersistence)},
		{"Inference discount", strconv.FormatBool(s.InferenceDiscountAttached)},
		{"Ends at period close", strconv.FormatBool(s.CancelAtPeriodEnd)},
	}
	if s.GraceUntil != nil {
		rows = append(rows, [2]string{"Grace until", runs.SanitizeLine(*s.GraceUntil)})
	}
	p.KV(rows)
	return nil
}

func showSpaceUsage(ctx context.Context, a *app, ref string) error {
	s, err := a.client.ResolveSpace(ctx, ref)
	if err != nil {
		return err
	}
	u, err := a.client.SpaceUsage(ctx, s.ID)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		return a.p.JSON(u)
	}
	a.p.KV([][2]string{
		{"Space", fmt.Sprintf("%s (%d)", s.Slug, s.ID)},
		{"CPU", runs.SanitizeLine(u.CPUUsed + " / " + u.CPUHard)},
		{"Memory", runs.SanitizeLine(u.MemoryUsed + " / " + u.MemoryHard)},
		{"Storage", runs.SanitizeLine(u.StorageUsed + " / " + u.StorageHard)},
		{"Persistent volumes", fmt.Sprintf("%d / %d", u.PVCsUsed, u.PVCsHard)},
		{"Pods", fmt.Sprintf("%d / %d", u.PodsUsed, u.PodsHard)},
		{"Live apps", strconv.FormatInt(u.AppsLive, 10)},
		{"Highest usage", fmt.Sprintf("%.0f%%", u.PercentMaxOf)},
	})
	return nil
}

type spaceFlags struct {
	yes, dry, free bool
	tier           string
}

func (f *spaceFlags) bind(c *cobra.Command) {
	c.Flags().BoolVar(&f.yes, "yes", false, "confirm the change (required with --json or without a terminal)")
	c.Flags().BoolVar(&f.dry, "dry-run", false, "preview the change without submitting it")
}

type spacePlan struct {
	Action      string `json:"action"`
	ID          int64  `json:"id,omitempty"`
	Slug        string `json:"slug"`
	Tier        string `json:"tier,omitempty"`
	PrettyPrice string `json:"prettyPrice,omitempty"`
	Impact      string `json:"impact"`
}

func (f *spaceFlags) apply(a *app, plan spacePlan, run func() error) error {
	if f.dry {
		if a.p.JSONMode() {
			return a.p.JSON(struct {
				DryRun bool `json:"dry_run"`
				spacePlan
			}{true, plan})
		}
		a.p.Line("Preview only. " + plan.Impact)
		return nil
	}
	if err := cloudConfirm(a, f.yes, plan.Impact); err != nil {
		return err
	}
	return run()
}

func validSpaceTier(tier string) bool { return tier == "basic" || tier == "medium" || tier == "large" }

func spacePrice(ctx context.Context, c *api.Client, tier string) (string, error) {
	tiers, err := c.SpaceCatalog(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range tiers {
		if t.ID == tier && t.Purchasable {
			return t.PrettyPrice, nil
		}
	}
	return "", fmt.Errorf("no available price for %s, check nan spaces catalog and your billing settings", tier)
}

func (f *spaceFlags) create(ctx context.Context, a *app, slug string) error {
	if !api.ValidSpaceSlug(slug) || strings.HasSuffix(slug, "-") {
		return usageErrorf("use 1 to 20 lowercase letters, digits or dashes, starting with a letter and ending with a letter or digit")
	}
	if f.free {
		plan := spacePlan{
			Action: "claim", Slug: slug, Tier: "basic",
			Impact: fmt.Sprintf("Claim the included Basic subscription for %s if eligible. No paid fallback.", slug),
		}
		return f.apply(a, plan, func() error {
			result, err := a.client.ClaimFreeSpace(ctx, slug)
			if err != nil {
				return fmt.Errorf("%w. Check nan spaces ls and your free Basic eligibility", err)
			}
			return printSpace(a.p, result)
		})
	}
	if !validSpaceTier(f.tier) {
		return usageErrorf("choose --free or a paid --tier basic, medium or large")
	}
	list, err := a.client.ListSpaces(ctx)
	if err != nil {
		return err
	}
	plan := spacePlan{Action: "checkout", Slug: slug, Tier: f.tier}
	target := "create " + slug
	for _, s := range list {
		if s.Slug != slug {
			continue
		}
		if s.Status == "pending" {
			return errors.New("this Space is pending, check nan spaces show and the original checkout before trying again")
		}
		if s.Status != "canceled" || plan.ID != 0 {
			return errors.New("this Space slug is already in use, check nan spaces ls")
		}
		if s.Tier != f.tier {
			return errors.New("reactivate the canceled Space on its current tier first, check nan spaces ls")
		}
		plan.ID = s.ID
		target = fmt.Sprintf("reactivate %s (%d)", slug, s.ID)
	}
	price, err := spacePrice(ctx, a.client, f.tier)
	if err != nil {
		return err
	}
	plan.PrettyPrice = price
	plan.Impact = fmt.Sprintf("Start a paid checkout to %s on %s at %s. Payment in your browser is required for activation.", target, f.tier, price)
	return f.apply(a, plan, func() error {
		checkout, err := a.client.CheckoutSpace(ctx, slug, f.tier, plan.ID)
		if err != nil {
			return fmt.Errorf("%w. Check nan spaces ls before starting another checkout", err)
		}
		if a.p.JSONMode() {
			return a.p.JSON(checkout)
		}
		a.p.Line(fmt.Sprintf("Space %s (%d), %s at %s. Finish payment in your browser. Keep this link private.", slug, checkout.SpaceID, f.tier, price))
		a.p.Line(checkout.CheckoutURL)
		return nil
	})
}

func (f *spaceFlags) resize(ctx context.Context, a *app, ref string) error {
	if !validSpaceTier(f.tier) {
		return usageErrorf("choose --tier basic, medium or large")
	}
	s, err := a.client.ResolveSpace(ctx, ref)
	if err != nil {
		return err
	}
	if s.Status != "active" || !validSpaceTier(s.Tier) {
		return errors.New("resize needs an active Space with a known tier, check nan spaces ls")
	}
	if s.Tier == f.tier {
		return fmt.Errorf("this Space (%s) already uses %s", s.Slug, s.Tier)
	}
	price, err := spacePrice(ctx, a.client, f.tier)
	if err != nil {
		return err
	}
	plan := spacePlan{Action: "resize", ID: s.ID, Slug: s.Slug, Tier: f.tier, PrettyPrice: price}
	plan.Impact = fmt.Sprintf("Resize %s (%d) from %s to %s at %s. Stripe prorates billing immediately.", s.Slug, s.ID, s.Tier, f.tier, price)
	if s.Tier == "basic" {
		plan.Impact += " This removes any free Basic discount."
	}
	return f.apply(a, plan, func() error {
		if err := a.client.ResizeSpace(ctx, s.ID, f.tier); err != nil {
			return fmt.Errorf("%w. Check nan spaces usage %s and billing before retrying", err, s.Slug)
		}
		s.Tier = f.tier
		if a.p.JSONMode() {
			return a.p.JSON(s)
		}
		a.p.Success("Resized %s (%d) to %s at %s.", s.Slug, s.ID, s.Tier, price)
		return nil
	})
}

func (f *spaceFlags) remove(ctx context.Context, a *app, ref string) error {
	s, err := a.client.ResolveSpace(ctx, ref)
	if err != nil {
		return err
	}
	plan := spacePlan{
		Action: "delete", ID: s.ID, Slug: s.Slug,
		Impact: fmt.Sprintf("Permanently delete %s (%d), its apps and data immediately, without a refund.", s.Slug, s.ID),
	}
	return f.apply(a, plan, func() error {
		if err := a.client.DeleteSpace(ctx, s.ID); err != nil {
			return fmt.Errorf("%w. Check nan spaces ls before retrying deletion", err)
		}
		if a.p.JSONMode() {
			return a.p.JSON(struct {
				ID      int64  `json:"id"`
				Slug    string `json:"slug"`
				Deleted bool   `json:"deleted"`
			}{s.ID, s.Slug, true})
		}
		a.p.Success("Deleted %s (%d). Check the subscription in Settings > Billing.", s.Slug, s.ID)
		return nil
	})
}
