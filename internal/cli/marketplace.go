package cli

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/ui"
)

func newMarketplaceCmd(get func() *app) *cobra.Command {
	cmd := &cobra.Command{
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 0 {
				return usageErrorf("choose a subcommand from nan marketplace --help")
			}
			return cmd.Help()
		},
		Use: "marketplace", Short: "Browse and install services in your Spaces",
		Long: `Browse available services, preview an install and check its status.
Use your session from nan auth login. Installations use Space resources
and are private by default.`,
		Example: `  nan marketplace ls
  nan marketplace ls --space demo
  nan marketplace install postgres --space demo --dry-run
  nan marketplace installed --space demo`,
	}
	var ref string
	ls := &cobra.Command{
		Use: "ls", Short: "List service kinds, recommended resources and minimums", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			a := get()
			if err := cloudSession(a); err != nil {
				return err
			}
			var space api.SpaceRef
			if c.Flags().Changed("space") {
				var err error
				space, err = marketplaceSpaceRef(c.Context(), a, ref)
				if err != nil {
					return err
				}
			}
			entries, err := a.client.MarketplaceCatalog(c.Context(), space.ID)
			if err != nil {
				return err
			}
			return printMarketplaceCatalog(a.p, entries, space)
		},
	}
	ls.Flags().StringVar(&ref, "space", "", "also show available capacity for this Space slug or ID")
	var installedRef string
	installed := &cobra.Command{
		Use: "installed", Short: "List services and their status in one Space", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			a := get()
			if err := cloudSession(a); err != nil {
				return err
			}
			space, err := marketplaceSpaceRef(c.Context(), a, installedRef)
			if err != nil {
				return err
			}
			services, err := a.client.MarketplaceInstalled(c.Context(), space.ID)
			if err != nil {
				return err
			}
			if a.p.JSONMode() {
				return a.p.JSON(services)
			}
			table := ui.Table{Columns: []ui.Column{{Title: "ID"}, {Title: "Name"}, {Title: "Kind"}, {Title: "Version", DropBelow: 1}, {Title: "Status"}, {Title: "Access"}}}
			for _, s := range services {
				access := "private"
				if *s.ExposePublic {
					access = "public"
					if s.Kind == "postgres-pgvector" {
						access = "SSH tunnel"
					}
				}
				table.Rows = append(table.Rows, []string{strconv.FormatInt(s.ID, 10), marketplaceCell(s.Name), marketplaceCell(s.Kind), marketplaceCell(s.Version), marketplaceCell(s.Status), access})
			}
			a.p.Table(table, "No Marketplace services in this Space. Browse the catalog with nan marketplace ls.")
			return nil
		},
	}
	installed.Flags().StringVar(&installedRef, "space", "", "required Space slug or ID")
	cmd.AddCommand(ls, installed, newMarketplaceInstallCmd(get))
	return guardCloudFlags(cmd)
}

func marketplaceSpaceRef(ctx context.Context, a *app, ref string) (api.SpaceRef, error) {
	if ref == "" {
		return api.SpaceRef{}, usageErrorf("choose a Space with --space SLUG or --space ID")
	}
	return a.client.ResolveSpace(ctx, ref)
}

func marketplaceCell(s string) string { return runs.Truncate(runs.SanitizeLine(s), 64) }

func marketplaceSize(r api.MarketplaceResources) string {
	if r.CPU == "" && r.Memory == "" && r.Storage == "" {
		return "unavailable"
	}
	return marketplaceCell(fmt.Sprintf("%s / %s / %s", r.CPU, r.Memory, r.Storage))
}

func marketplacePublic(entry api.MarketplaceEntry) bool {
	// PostgreSQL uses the same wire flag for SSH tunnel access.
	return entry.SupportsPublic && entry.Protocol == "http" && entry.Kind != "postgres-pgvector"
}

func printMarketplaceCatalog(p *Printer, entries []api.MarketplaceEntry, space api.SpaceRef) error {
	if p.JSONMode() {
		return p.JSON(entries)
	}
	if len(entries) == 0 {
		p.Line("No Marketplace services available.")
		return nil
	}
	p.Line("Resources in order of CPU / memory / storage")
	if space.ID != 0 {
		p.Line(fmt.Sprintf("Free capacity in %s (ID %d)  %s", space.Slug, space.ID, marketplaceSize(entries[0].Bounds.Max)))
	}
	table := ui.Table{Columns: []ui.Column{{Title: "Kind"}, {Title: "Version", DropBelow: 2}, {Title: "Default"}, {Title: "Minimum"}, {Title: "Public", DropBelow: 1}}}
	for _, e := range entries {
		allowed := "no"
		if marketplacePublic(e) {
			allowed = "yes"
		}
		table.Rows = append(table.Rows, []string{marketplaceCell(e.Kind), marketplaceCell(e.DefaultVersion), marketplaceSize(e.Defaults), marketplaceSize(e.Bounds.Min), allowed})
	}
	p.Table(table, "")
	p.Note("Preview an install with nan marketplace install KIND --space SLUG --dry-run")
	return nil
}
