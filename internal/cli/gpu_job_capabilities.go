package cli

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

type gpuJobCapabilities struct {
	Version int                    `json:"version"`
	Managed gpuManagedCapabilities `json:"managed"`
	Python  gpuRuntimeCapability   `json:"python"`
	Docker  gpuRuntimeCapability   `json:"docker"`
}

type gpuManagedCapabilities struct {
	Available bool     `json:"available"`
	Kinds     []string `json:"kinds"`
	Spot      bool     `json:"spot"`
	OnDemand  bool     `json:"on_demand"`
}

type gpuRuntimeCapability struct {
	Available    bool   `json:"available"`
	Reason       string `json:"reason"`
	hasAvailable bool
	hasReason    bool
}

func (r *gpuRuntimeCapability) UnmarshalJSON(data []byte) error {
	var wire struct {
		Available *bool   `json:"available"`
		Reason    *string `json:"reason"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	r.Available = wire.Available != nil && *wire.Available
	r.Reason = ""
	if wire.Reason != nil {
		r.Reason = *wire.Reason
	}
	r.hasAvailable = wire.Available != nil
	r.hasReason = wire.Reason != nil
	return nil
}

func (r gpuRuntimeCapability) valid() bool {
	if !r.hasAvailable || !r.hasReason {
		return false
	}
	if r.Available {
		return r.Reason == ""
	}
	return gpuCapabilityReasons[r.Reason] != ""
}

var gpuJobKinds = map[string]bool{
	"train": true, "finetune": true, "simulation": true,
	"abliterate": true, "quantize": true, "tensor": true,
}

var gpuCapabilityReasons = map[string]string{
	"isolation_unavailable": "job isolation is unavailable",
}

func (c gpuJobCapabilities) valid() bool {
	if c.Version != 1 || c.Managed.Kinds == nil {
		return false
	}
	seen := make(map[string]bool, len(c.Managed.Kinds))
	for _, kind := range c.Managed.Kinds {
		if !gpuJobKinds[kind] || seen[kind] {
			return false
		}
		seen[kind] = true
	}
	if c.Managed.Available != (len(c.Managed.Kinds) > 0) ||
		c.Managed.Available != (c.Managed.Spot || c.Managed.OnDemand) {
		return false
	}
	for _, runtime := range []gpuRuntimeCapability{c.Python, c.Docker} {
		if !runtime.valid() {
			return false
		}
	}
	return true
}

func (c gpuJobCapabilities) status(runtime gpuRuntimeCapability) string {
	if runtime.Available {
		return "available"
	}
	return "unavailable: " + runtime.Reason + " (" + gpuCapabilityReasons[runtime.Reason] + ")"
}

func (g gpuCommands) jobCapabilities() *cobra.Command {
	cmd := g.command("capabilities", "Show supported job modes and offline tools without uploading or reserving", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result gpuJobCapabilities
		if err := a.client.GPU(c.Context(), http.MethodGet, "/jobs/capabilities", nil, &result); err != nil {
			return err
		}
		if !result.valid() {
			return gpuProblem("invalid_response", "could not verify the GPU job capabilities response", nil)
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		managed, modes := "unavailable", "none"
		if result.Managed.Available {
			managed, modes = "available", strings.Join(result.Managed.Kinds, ", ")
		}
		var rental []string
		if result.Managed.Spot {
			rental = append(rental, "spot")
		}
		if result.Managed.OnDemand {
			rental = append(rental, "on-demand")
		}
		if len(rental) == 0 {
			rental = []string{"none"}
		}
		a.p.KV([][2]string{
			{"Managed jobs", managed},
			{"Modes", modes},
			{"Rental modes", strings.Join(rental, ", ")},
			{"Custom Python", result.status(result.Python)},
			{"Custom Docker", result.status(result.Docker)},
		})
		if !result.Managed.Available {
			a.p.Note("No managed job modes are reported as available. Do not upload data or launch a job.")
		}
		if !result.Python.Available || !result.Docker.Available {
			a.p.Note("Unavailable runtimes cannot run hosted jobs. Offline checks do not upload files, reserve credit or launch a job.")
		}
		a.p.Line("Offline commands:")
		a.p.Line("  nan gpu jobs check-tensor MAIN.py")
		a.p.Line("  nan gpu jobs prepare-python MAIN.py --out bundle.json")
		a.p.Line("  nan gpu jobs check-image DIRECTORY --digest sha256:HEX")
		a.p.Line("Fetch and verify a pinned app-v1 image locally before uploading")
		a.p.Line("  nan gpu jobs pull-image REGISTRY/OWNER/IMAGE@sha256:HEX --out DIRECTORY")
		a.p.Line("Review a script from Hugging Face before requesting an isolated quote")
		a.p.Line("  nan gpu jobs prepare-hf OWNER/REPO --revision SHA --file MAIN.py")
		a.p.Line("Isolated commands:")
		a.p.Line("  nan gpu jobs isolated quote --python BUNDLE.json")
		a.p.Line("  nan gpu jobs isolated quote --image DIRECTORY --digest sha256:HEX")
		a.p.Line("  nan gpu jobs isolated start QUOTE_ID --max-micros N")
		a.p.Line("  nan gpu jobs isolated quote --help   review background and HTTP program terms")
		a.p.Line("  nan gpu jobs isolated list")
		a.p.Line("  nan gpu jobs isolated get JOB_ID")
		a.p.Line("  nan gpu jobs isolated stop JOB_ID")
		a.p.Line("  nan gpu jobs isolated output JOB_ID --out NEW_FILE")
		a.p.Note("Supported modes only. This report does not guarantee live inventory, budget or model eligibility.")
		a.p.Note("Read-only: nothing was uploaded, reserved or launched.")
		return nil
	})
	cmd.Long = `Report the GPU job modes supported by this account and whether custom
Python or Docker execution is available. This read-only check does not upload
files, reserve credit or launch a job. It reports supported modes only and does
not guarantee live inventory, budget or model eligibility.

Offline commands work without uploading or renting:
  nan gpu jobs check-tensor MAIN.py      check a local PyTorch calculation
  nan gpu jobs prepare-python MAIN.py --out bundle.json    prepare a private local bundle
  nan gpu jobs check-image DIRECTORY --digest sha256:HEX         check a local image definition

Download one pinned Hugging Face script for local review
  nan gpu jobs prepare-hf OWNER/REPO --revision SHA --file MAIN.py

Isolated commands run one reviewed program when its runtime is available:
  nan gpu jobs isolated quote --python BUNDLE.json
  nan gpu jobs isolated quote --image DIRECTORY --digest sha256:HEX
  nan gpu jobs isolated start QUOTE_ID --max-micros N
  nan gpu jobs isolated list | get | stop | output | request
  nan gpu jobs isolated quote --help   review background and HTTP program terms`
	cmd.Example = "  nan gpu jobs capabilities\n  nan gpu jobs capabilities --json"
	return cmd
}
