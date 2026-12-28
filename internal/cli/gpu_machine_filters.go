package cli

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/spf13/cobra"
)

type machineQuoteFilters struct {
	GPU    string `json:"gpu,omitempty"`
	Region string `json:"region,omitempty"`
}

const (
	machineGPUHelp    = "Exact model, RTX 3090 or RTX 4090"
	machineRegionHelp = "Exact region, Africa, Asia, Europe, Latam, North America or Oceania"
)

func machineRegion(region string) bool {
	return slices.Contains([]string{"Africa", "Asia", "Europe", "Latam", "North America", "Oceania"}, region)
}

func machineGPU(gpu string) bool {
	return gpu == "RTX 3090" || gpu == "RTX 4090"
}

func (f *machineQuoteFilters) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.GPU, "gpu", "", machineGPUHelp)
	cmd.Flags().StringVar(&f.Region, "region", "", machineRegionHelp)
}

// A manual quote must never silently drop an explicit filter. Reuse this
// preflight for storage profiles, keeping legacy quotes free of extra calls.
func (f machineQuoteFilters) capabilities(c *cobra.Command, a *app, storage bool) (machineCapabilities, error) {
	if storage {
		return f.capabilitiesForStorage(c, a, "storage")
	}
	return f.capabilitiesForStorage(c, a, "")
}

func (f machineQuoteFilters) capabilitiesForStorage(c *cobra.Command, a *app, storage string) (machineCapabilities, error) {
	if c.Flags().Changed("gpu") && storage != machineXLargeStorage && !machineGPU(f.GPU) {
		return machineCapabilities{}, gpuInvalid("use --gpu with RTX 3090 or RTX 4090")
	}
	if c.Flags().Changed("region") && !machineRegion(f.Region) {
		return machineCapabilities{}, gpuInvalid("use --region with Africa, Asia, Europe, Latam, North America or Oceania")
	}
	filtered := f.GPU != "" || f.Region != ""
	if !filtered && storage == "" {
		return machineCapabilities{}, nil
	}
	caps, err := gpuMachineCaps(c.Context(), a)
	if err != nil {
		return machineCapabilities{}, err
	}
	if filtered && !*caps.Available {
		return machineCapabilities{}, gpuProblem("machines_unavailable", "GPU Machines unavailable. Check nan gpu machines capabilities", nil)
	}
	if (f.Region != "" || (f.GPU != "" && storage != machineXLargeStorage)) && !caps.QuoteFilters {
		return machineCapabilities{}, gpuProblem("quote_filters_unavailable", "this server does not support filtered quotes. Check nan gpu machines capabilities", nil)
	}
	return caps, nil
}

func (f machineQuoteFilters) matches(q machineQuote) bool {
	return (f.GPU == "" || q.GPU == f.GPU) && (f.Region == "" || q.Region == f.Region)
}

// Never accept duplicate keys in capabilities, billing terms or purchase receipts.
func (a *app) machineRequest(ctx context.Context, method, path string, body, target any) error {
	var raw json.RawMessage
	if err := a.client.GPU(ctx, method, path, body, &raw); err != nil {
		return err
	}
	if !decodeGPUJSON(raw, target, true, false) {
		return machineInvalid()
	}
	return nil
}
