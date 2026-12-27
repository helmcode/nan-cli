package cli

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

type marketplaceOptions struct {
	space, name          string
	resources            api.MarketplaceResources
	public, preview, yes bool
}

func newMarketplaceInstallCmd(get func() *app) *cobra.Command {
	var o marketplaceOptions
	cmd := &cobra.Command{
		Use: "install KIND", Short: "Install a service in an active Space", Args: cobra.ExactArgs(1),
		Long: `Choose a kind from nan marketplace ls. Use postgres for PostgreSQL with
pgvector. The current catalog supplies the default CPU, memory and storage.

Preview with --dry-run. This reads the Space, catalog and installed
services. Installation still depends on available quota at request time.
Installations are private unless you request --public for an eligible HTTP
service. Confirm the settings at the prompt or pass --yes. A real install
with --json or without an interactive terminal requires --yes.`,
		Example: `  nan marketplace install postgres --space demo --dry-run
  nan marketplace install qdrant --space demo --name vectors --storage 2Gi
  nan marketplace install chromadb --space demo --yes --json`,
		RunE: func(c *cobra.Command, args []string) error {
			for _, name := range []string{"name", "cpu", "memory", "storage"} {
				if f := c.Flags().Lookup(name); f.Changed && f.Value.String() == "" {
					return usageErrorf("--%s cannot be empty", name)
				}
			}
			return o.run(c.Context(), get(), args[0])
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.space, "space", "", "required Space slug or ID")
	f.StringVar(&o.name, "name", "", "unique service name in this Space (defaults to KIND as typed)")
	f.StringVar(&o.resources.CPU, "cpu", "", "whole cores or millicores, e.g. 1 or 500m")
	f.StringVar(&o.resources.Memory, "memory", "", "memory in Mi or Gi, e.g. 512Mi")
	f.StringVar(&o.resources.Storage, "storage", "", "persistent storage in Mi or Gi, e.g. 2Gi")
	f.BoolVar(&o.public, "public", false, "request internet access for an eligible HTTP service")
	f.BoolVar(&o.preview, "dry-run", false, "check settings without installing")
	f.BoolVar(&o.yes, "yes", false, "confirm installation with the selected resources and access")
	return cmd
}

var marketplaceName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

func (o marketplaceOptions) run(ctx context.Context, a *app, kind string) error {
	if err := cloudSession(a); err != nil {
		return err
	}
	if o.name == "" {
		o.name = kind
	}
	if !marketplaceName.MatchString(o.name) {
		return usageErrorf("--name must start with a lowercase letter, end with a letter or digit and use 1 to 40 lowercase letters, digits or hyphens")
	}
	if kind == "postgres" {
		kind = "postgres-pgvector"
	}
	space, err := marketplaceSpaceRef(ctx, a, o.space)
	if err != nil {
		return err
	}
	if space.Status != "active" {
		return usageErrorf("choose an active Space with --space")
	}
	catalog, err := a.client.MarketplaceCatalog(ctx, space.ID)
	if err != nil {
		return err
	}
	var entry api.MarketplaceEntry
	for _, e := range catalog {
		if e.Kind == kind {
			if entry.Kind != "" {
				return fmt.Errorf("duplicate service in the Marketplace catalog")
			}
			entry = e
		}
	}
	if !marketplaceName.MatchString(entry.Kind) {
		return usageErrorf("unknown service, choose a kind from nan marketplace ls")
	}
	access := "private"
	if o.public {
		if !marketplacePublic(entry) {
			return usageErrorf("--public requires an eligible HTTP service, omit it for private access")
		}
		access = "public (internet)"
	}
	resources, err := marketplaceResources(entry, o.resources)
	if err != nil {
		return err
	}
	installed, err := a.client.MarketplaceInstalled(ctx, space.ID)
	if err != nil {
		return err
	}
	for _, s := range installed {
		if s.Name == o.name {
			return usageErrorf("service name already in use in this Space, choose another with --name")
		}
	}
	request := api.MarketplaceInstall{Kind: kind, Name: o.name, MarketplaceResources: resources, ExposePublic: o.public}
	label := kind
	if kind != o.name {
		label += " as " + o.name
	}
	summary := fmt.Sprintf("%s in Space %s (ID %d), %s CPU, %s memory, %s storage, %s", label, space.Slug, space.ID, resources.CPU, resources.Memory, resources.Storage, access)
	if o.preview {
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"dry_run": true, "spaceId": space.ID, "space": space.Slug, "request": request})
		}
		a.p.Line("Would install " + summary)
		a.p.Note("Nothing installed (--dry-run). The platform checks quota at install time.")
		return nil
	}
	if err := cloudConfirm(a, o.yes, "Install "+summary+"?"); err != nil {
		return err
	}
	check := "nan marketplace installed --space " + space.Slug
	service, err := a.client.InstallMarketplaceService(ctx, space.ID, request)
	if err != nil {
		return fmt.Errorf("%w. Before retrying, check the service with %s", err, check)
	}
	if a.p.JSONMode() {
		return a.p.JSON(service)
	}
	a.p.Success("Installation requested for %s (ID %d) in %s, %s", o.name, service.ID, space.Slug, access)
	a.p.Note("Check status with %s", check)
	return nil
}

func marketplaceResources(e api.MarketplaceEntry, r api.MarketplaceResources) (api.MarketplaceResources, error) {
	for _, d := range []struct {
		name               string
		value              *string
		fallback, min, max string
	}{
		{"cpu", &r.CPU, e.Defaults.CPU, e.Bounds.Min.CPU, e.Bounds.Max.CPU},
		{"memory", &r.Memory, e.Defaults.Memory, e.Bounds.Min.Memory, e.Bounds.Max.Memory},
		{"storage", &r.Storage, e.Defaults.Storage, e.Bounds.Min.Storage, e.Bounds.Max.Storage},
	} {
		if *d.value == "" {
			*d.value = d.fallback
		}
		value, ok := marketplaceAmount(*d.value, d.name == "cpu", false)
		if !ok || value == 0 {
			return r, usageErrorf("invalid --%s, see nan marketplace install --help for units", d.name)
		}
		minimum, minOK := marketplaceAmount(d.min, d.name == "cpu", true)
		maximum, maxOK := marketplaceAmount(d.max, d.name == "cpu", true)
		if d.min != "" && !minOK || d.max != "" && !maxOK {
			return r, fmt.Errorf("could not read the catalog's %s limit", d.name)
		}
		if minOK && value < minimum {
			return r, usageErrorf("--%s %s is below the minimum of %s", d.name, *d.value, d.min)
		}
		if maxOK && value > maximum {
			return r, usageErrorf("--%s %s exceeds the %s available in this Space", d.name, *d.value, d.max)
		}
	}
	return r, nil
}

// Compare the CLI's supported sizes exactly in millicores or bytes. A
// Space's remaining quota can also arrive as zero, raw bytes or Ki.
var marketplaceAmountPattern = regexp.MustCompile(`^([0-9]{1,19})(m|Ki|Mi|Gi)?$`)

func marketplaceAmount(raw string, cpu, bound bool) (int64, bool) {
	p := marketplaceAmountPattern.FindStringSubmatch(raw)
	if p == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil {
		return 0, false
	}
	var factor int64
	if cpu {
		factor = map[string]int64{"m": 1, "": 1000}[p[2]]
	} else {
		factor = map[string]int64{"Mi": 1 << 20, "Gi": 1 << 30}[p[2]]
		if bound && p[2] == "" {
			factor = 1
		}
		if bound && p[2] == "Ki" {
			factor = 1 << 10
		}
	}
	if factor == 0 || n > math.MaxInt64/factor {
		return 0, false
	}
	return n * factor, true
}
