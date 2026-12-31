package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

const (
	machinePath             = "/machines"
	machineRuntime          = "pytorch-v1"
	machineBlenderRuntime   = "blender-4.5-v1"
	machineUnrealRuntime    = "unreal-linux-v1"
	machineEditorRuntime    = "unreal-editor-linux-v1"
	machineXLargeStorage    = "xlarge-v1"
	machineLargeStorage     = "large-v1"
	machineMediumStorage    = "medium-v1"
	machineExtraReserve     = 180 + 30 + 60
	editorExtraReserve      = 180 + 30 + 3600
	editorMinMinutes        = (6516 + 8 + editorExtraReserve + 59) / 60
	machineMaxBytes         = 512 << 20
	machineMaxCheckpoint    = 128 << 20
	machineXLargeCheckpoint = 2 << 30
	machineWarning          = "External GPU hosts can read your code, data and results. Upload only reviewed, non-sensitive files."
)

type machineStorageProfile struct {
	Storage              string   `json:"storage"`
	Runtimes             []string `json:"runtimes"`
	ProjectBytes         int64    `json:"project_bytes"`
	OutputBytes          int64    `json:"output_bytes"`
	CheckpointBytes      int64    `json:"checkpoint_bytes"`
	ScratchBytes         int64    `json:"scratch_bytes"`
	CheckpointTotalBytes int64    `json:"checkpoint_total_bytes"`
	CollectionSeconds    int      `json:"collection_seconds"`
	// Additive profile details. Legacy profiles omit them.
	DatasetBytes          int64    `json:"dataset_bytes,omitempty"`
	GPUCounts             []int    `json:"gpu_counts,omitempty"`
	GPUModels             []string `json:"gpu_models,omitempty"`
	LogsSupported         bool     `json:"logs_supported,omitempty"`
	CompileCacheSupported bool     `json:"compile_cache_supported,omitempty"`
}

func validateMachineStorage(c *cobra.Command, storage string) error {
	switch storage {
	case machineMediumStorage, machineLargeStorage, machineXLargeStorage:
		return nil
	}
	if c.Flags().Changed("storage") {
		return gpuInvalid("use --storage medium-v1, --storage large-v1 or --storage xlarge-v1, or omit --storage for the default limits")
	}
	return nil
}

// These ceilings apply even after eligibility changes. Listing and downloading
// past runs must not require access to the profile for a new rental.
func machineFileLimits(storage string) (output, checkpoint int64) {
	switch storage {
	case "":
		return machineMaxBytes, machineMaxCheckpoint
	case machineMediumStorage:
		return 1 << 30, 256 << 20
	case machineLargeStorage:
		return api.GPUMachineLargeBytes, 1 << 30
	case machineXLargeStorage:
		return api.GPUMachineLargeBytes, machineXLargeCheckpoint
	default:
		return 0, 0
	}
}

func (s *machineStorageProfile) valid(maxMinutes int) bool {
	if s == nil {
		return true
	}
	output, checkpoint := machineFileLimits(s.Storage)
	if s.ProjectBytes <= machineMaxBytes || s.ProjectBytes > api.GPUMachineLargeBytes ||
		s.OutputBytes <= machineMaxBytes || s.OutputBytes > output || s.CheckpointBytes <= machineMaxCheckpoint || s.CheckpointBytes > checkpoint ||
		s.ScratchBytes < s.ProjectBytes+s.OutputBytes+s.CheckpointBytes || s.ScratchBytes > 64<<30 ||
		s.CheckpointTotalBytes < s.CheckpointBytes || s.CheckpointTotalBytes > 64<<30 ||
		s.CollectionSeconds < 780 || s.CollectionSeconds > maxMinutes*60-machineExtraReserve-8 ||
		len(s.Runtimes) == 0 || len(s.Runtimes) > 3 ||
		s.DatasetBytes != 0 && (s.DatasetBytes <= machineMaxBytes || s.DatasetBytes > api.GPUMachineDatasetBytes) ||
		len(s.GPUModels) > 24 {
		return false
	}
	for i, rt := range s.Runtimes {
		if (rt != machineRuntime && rt != machineBlenderRuntime && rt != machineUnrealRuntime) || slices.Contains(s.Runtimes[:i], rt) {
			return false
		}
	}
	if s.GPUCounts != nil && !slices.Contains(s.GPUCounts, 1) {
		return false
	}
	for i, count := range s.GPUCounts {
		if !slices.Contains([]int{1, 2, 4}, count) || slices.Contains(s.GPUCounts[:i], count) {
			return false
		}
	}
	for i, model := range s.GPUModels {
		if !machineLabel(model) || slices.Contains(s.GPUModels[:i], model) {
			return false
		}
	}
	return true
}

// Keep the editor out of the v1 runtime arrays. Older clients cap them at
// three entries and would reject even ordinary Machine operations.
type machineEditorProfile struct {
	Runtime string `json:"runtime"`
	Storage string `json:"storage"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

type machineCapabilities struct {
	FarmRuntime      string                 `json:"blender_farm_runtime,omitempty"`
	QuoteFilters     bool                   `json:"quote_filters,omitempty"`
	AlternateHost    bool                   `json:"alternate_host,omitempty"`
	Sessions         *gpuSessionProfile     `json:"sessions,omitempty"`
	VolumeStorage    *volumeProfile         `json:"volume_storage,omitempty"`
	Editor           *machineEditorProfile  `json:"unreal_editor,omitempty"`
	MaxActiveRentals *int                   `json:"max_active_rentals,omitempty"`
	MediumStorage    *machineStorageProfile `json:"medium_storage,omitempty"`
	LargeStorage     *machineStorageProfile `json:"large_storage,omitempty"`
	XLargeStorage    *machineStorageProfile `json:"xlarge_storage,omitempty"`
	Version          int                    `json:"version"`
	Available        *bool                  `json:"available"`
	Runtime          string                 `json:"runtime"`
	Runtimes         []string               `json:"runtimes,omitempty"`
	MinMinutes       int                    `json:"min_minutes"`
	MaxMinutes       int                    `json:"max_minutes"`
	PartBytes        int                    `json:"part_bytes"`
	ProjectBytes     int                    `json:"project_bytes"`
	OutputBytes      int                    `json:"output_bytes"`
	CheckpointBytes  int                    `json:"checkpoint_bytes"`
}

type machineFile struct {
	SavedAt   string `json:"saved_at,omitempty"`
	ID        string `json:"id"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	ExpiresAt string `json:"expires_at"`
}

type machineRun struct {
	BootstrapSlotReleased bool         `json:"bootstrap_slot_released,omitempty"`
	Storage               string       `json:"storage,omitempty"`
	CheckpointLimited     *bool        `json:"checkpoint_limited,omitempty"`
	DatasetID             string       `json:"dataset_id,omitempty"`
	DatasetSHA256         string       `json:"dataset_sha256,omitempty"`
	CompileCache          *bool        `json:"compile_cache,omitempty"`
	LogsAvailable         *bool        `json:"logs_available,omitempty"`
	GPUCount              int          `json:"gpu_count,omitempty"`
	VRAMGB                int          `json:"vram_gb,omitempty"`
	ID                    string       `json:"id"`
	QuoteID               string       `json:"quote_id"`
	ProjectID             string       `json:"project_id"`
	SHA256                string       `json:"sha256"`
	Status                string       `json:"status"`
	Phase                 string       `json:"phase"`
	FailureCode           string       `json:"failure_code"`
	CostMicros            int64        `json:"cost_micros"`
	MaxMicros             int64        `json:"max_micros"`
	Minutes               int          `json:"minutes"`
	GPU                   string       `json:"gpu"`
	Region                string       `json:"region"`
	Deadline              string       `json:"deadline,omitempty"`
	BillingStartedAt      *string      `json:"billing_started_at,omitempty"`
	ReadyAt               *string      `json:"ready_at,omitempty"`
	BillingEndedAt        string       `json:"billing_ended_at,omitempty"`
	Output                *machineFile `json:"output,omitempty"`
	Checkpoint            *machineFile `json:"checkpoint,omitempty"`
}

type machineQuote struct {
	EditorSHA256      string `json:"editor_sha256,omitempty"`
	Storage           string `json:"storage,omitempty"`
	QuoteID           string `json:"quote_id"`
	Runtime           string `json:"runtime"`
	SHA256            string `json:"sha256"`
	Minutes           int    `json:"minutes"`
	CollectionSeconds int    `json:"collection_seconds"`
	GPU               string `json:"gpu"`
	Region            string `json:"region"`
	HourlyMicros      int64  `json:"hourly_micros"`
	MaxMicros         int64  `json:"max_micros"`
	ExpiresAt         string `json:"expires_at"`
	CheckpointSHA256  string `json:"checkpoint_sha256,omitempty"`
	DatasetSHA256     string `json:"dataset_sha256,omitempty"`
	CompileCache      *bool  `json:"compile_cache,omitempty"`
	GPUCount          int    `json:"gpu_count,omitempty"`
	VRAMGB            int    `json:"vram_gb,omitempty"`
}

func machineInvalid() error {
	return gpuProblem("invalid_response", "could not verify the GPU Machines response", nil)
}

func machineTime(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func machineOptionalTime(stamp *string) bool {
	return stamp == nil || gpuTimestamp.MatchString(*stamp) && machineTime(*stamp)
}

func (f *machineFile) valid(limit int64) bool {
	return f == nil || validGPUID(f.ID) && gpuIsolatedSHA.MatchString(f.SHA256) && f.Bytes > 0 && f.Bytes <= limit && machineTime(f.ExpiresAt) && (f.SavedAt == "" || machineTime(f.SavedAt))
}

func machineLabel(s string) bool {
	return len(s) > 0 && len(s) <= 96 && strings.TrimSpace(runs.SanitizeLine(gpuPublicText("", s))) == s
}

func (m machineRun) valid() bool {
	output, checkpoint := machineFileLimits(m.Storage)
	if output == 0 {
		return false
	}
	return validGPUID(m.ID) && validGPUID(m.ProjectID) && validGPUID(m.QuoteID) && gpuIsolatedSHA.MatchString(m.SHA256) &&
		slices.Contains([]string{"queued", "provisioning", "ready", "stopping", "stopped", "failed"}, m.Status) &&
		slices.Contains([]string{"", "staging", "running", "saving", "done", "failed"}, m.Phase) &&
		(m.FailureCode == "" || gpuFailureCode.MatchString(m.FailureCode) && !gpuCredential.MatchString(m.FailureCode)) &&
		m.CostMicros >= 0 && m.MaxMicros > 0 && m.CostMicros <= m.MaxMicros && m.Minutes >= 15 && m.Minutes <= 480 &&
		machineLabel(m.GPU) && machineLabel(m.Region) && (m.Deadline == "" || machineTime(m.Deadline)) &&
		machineOptionalTime(m.BillingStartedAt) && machineOptionalTime(m.ReadyAt) &&
		(m.BillingEndedAt == "" || machineTime(m.BillingEndedAt)) && m.Output.valid(output) && m.Checkpoint.valid(checkpoint) &&
		m.datasetValid() && (!m.compileCacheEnabled() || m.Storage == machineXLargeStorage) &&
		(m.VRAMGB == 0 || m.Storage == machineXLargeStorage && m.VRAMGB > 0 && m.VRAMGB <= 4096) &&
		slices.Contains([]int{0, 1, 2, 4}, m.GPUCount) && (m.GPUCount < 2 || m.Storage == machineXLargeStorage)
}

const allocationFailureHint = "The GPU purchase was not confirmed. Wait for settlement, then check the cost and confirm that held funds were released before requesting a new quote. Do not retry automatically."

func (m machineRun) datasetValid() bool {
	return m.DatasetID == "" && m.DatasetSHA256 == "" ||
		validGPUID(m.DatasetID) && gpuIsolatedSHA.MatchString(m.DatasetSHA256) && m.Storage == machineXLargeStorage
}

func (m machineRun) compileCacheEnabled() bool { return m.CompileCache != nil && *m.CompileCache }

func (m machineRun) logsEnabled() bool { return m.LogsAvailable != nil && *m.LogsAvailable }

var machineFailureHints = map[string]string{
	"allocation_failed": allocationFailureHint,
	"time_limit":        "Check the last confirmed save and choose a longer duration or split the work.",
	"memory_limit":      "Reduce peak memory use, for example by lowering the batch size.",
	"nonzero_exit":      "Check main.py and its imports with a small local example.",
	"output_missing":    "Write a nonempty /tmp/output.bin and close it before exiting.",
	"output_too_large":  "Reduce /tmp/output.bin to 512 MiB or less.",
	"staging_timeout":   "Reduce input size or allow more time for staging.",
	"collection_failed": "The program finished, but the result could not be saved. Check the last confirmed checkpoint. Do not resume automatically.",
	"execution_failed":  "Check runtime compatibility, imports and temporary disk usage before requesting another rental.",
}

func (m machineRun) limited() bool { return m.CheckpointLimited != nil && *m.CheckpointLimited }

const checkpointLimitWarning = "Checkpoint collection limited. Intermediate saves may be spaced out or exhausted. Only confirmed progress can be restored."

func (m machineRun) render(p *Printer) {
	gpu := m.GPU
	if m.GPUCount > 1 {
		gpu = fmt.Sprintf("%d× %s", m.GPUCount, m.GPU)
	}
	if m.VRAMGB > 0 {
		gpu = fmt.Sprintf("%s (%d GB VRAM)", gpu, m.VRAMGB)
	}
	p.Line(fmt.Sprintf("%s  %s %s  %s  cost %s  max %s  quote %s", m.ID, m.Status, m.Phase, gpu, gpuEUR(m.CostMicros), gpuEUR(m.MaxMicros), m.QuoteID))
	if m.Storage != "" {
		p.Line("Storage: " + m.Storage)
	}
	if m.DatasetID != "" {
		p.Line(fmt.Sprintf("Dataset: %s  SHA-256 %s", m.DatasetID, m.DatasetSHA256))
	}
	if m.compileCacheEnabled() {
		p.Line("Compile cache: enabled")
	}
	if m.FailureCode != "" {
		p.Warn("Failure: %s", m.FailureCode)
		if m.Storage != "" && m.FailureCode == "output_too_large" {
			output, _ := machineFileLimits(m.Storage)
			p.Note("Reduce /tmp/output.bin to %s or less. Check the current profile limits.", machineBytes(output))
		} else if hint := machineFailureHints[m.FailureCode]; hint != "" {
			p.Note("%s", hint)
		}
	}
	if m.Deadline != "" {
		p.Line(fmt.Sprintf("Service deadline: %s", m.Deadline))
	}
	if m.BillingStartedAt != nil {
		p.Line("Billing started: " + *m.BillingStartedAt)
	}
	if m.ReadyAt != nil {
		p.Line("VM ready for staging: " + *m.ReadyAt)
	}
	if m.BillingStartedAt != nil && m.ReadyAt != nil {
		// Both values passed validation. Keep the original precision in JSON.
		started, _ := time.Parse(time.RFC3339, *m.BillingStartedAt)
		ready, _ := time.Parse(time.RFC3339, *m.ReadyAt)
		if !ready.Before(started) {
			p.Line("VM startup before staging: " + ready.Sub(started).String())
		}
	}
	if m.BillingEndedAt != "" {
		p.Line(fmt.Sprintf("Billing ended: %s", m.BillingEndedAt))
	}
	if m.Output != nil {
		p.Line(fmt.Sprintf("Output: %d bytes, expires %s", m.Output.Bytes, m.Output.ExpiresAt))
	}
	if m.Checkpoint != nil {
		p.Line(fmt.Sprintf("Checkpoint: %d bytes, expires %s", m.Checkpoint.Bytes, m.Checkpoint.ExpiresAt))
		if m.Checkpoint.SavedAt != "" {
			p.Line("Saved at " + m.Checkpoint.SavedAt)
		}
	}
	if m.limited() {
		p.Warn("%s", checkpointLimitWarning)
	}
	if m.logsEnabled() {
		p.Note("Check nan gpu machines logs %s --out logs.untrusted for recent stdout and stderr.", m.ID)
	}
}

func (m machineRun) show(p *Printer) error {
	if p.JSONMode() {
		return p.JSON(m)
	}
	m.render(p)
	p.Line(fmt.Sprintf("Project: %s  SHA-256 %s", m.ProjectID, m.SHA256))
	if m.Status != "stopped" && m.Status != "failed" {
		p.Note("Check nan gpu machines get %s until stopped or failed. Closing the CLI does not cancel the rental.", m.ID)
	} else if m.Checkpoint != nil {
		p.Note("Check the failure and verified progress before approving a new rental. A checkpoint restores application data only.")
	}
	return nil
}

func gpuMachineCaps(ctx context.Context, a *app) (machineCapabilities, error) {
	var caps machineCapabilities
	// Decode the optional profile independently. A future quota or schema
	// must disable volume writes without blocking unrelated Machine commands.
	wire := struct {
		*machineCapabilities
		Farm     json.RawMessage `json:"blender_farm_runtime"`
		Volume   json.RawMessage `json:"volume_storage"`
		Sessions json.RawMessage `json:"sessions"`
	}{machineCapabilities: &caps}
	if err := a.machineRequest(ctx, http.MethodGet, machinePath+"/capabilities", nil, &wire); err != nil {
		return caps, err
	}
	var sessions gpuSessionProfile
	if json.Unmarshal(wire.Sessions, &sessions) == nil && sessions.valid() {
		caps.Sessions = &sessions
	}
	var profile volumeProfile
	if len(wire.Volume) > 0 && json.Unmarshal(wire.Volume, &profile) == nil && profile.valid() {
		caps.VolumeStorage = &profile
	}
	// Do not make default commands depend on support for a future storage version.
	if caps.MediumStorage != nil && caps.MediumStorage.Storage != machineMediumStorage {
		caps.MediumStorage = nil
	}
	if caps.LargeStorage != nil && caps.LargeStorage.Storage != machineLargeStorage {
		caps.LargeStorage = nil
	}
	if caps.XLargeStorage != nil && caps.XLargeStorage.Storage != machineXLargeStorage {
		caps.XLargeStorage = nil
	}
	if caps.Version != 1 || caps.Available == nil || caps.Runtime != machineRuntime ||
		(caps.MaxActiveRentals != nil && *caps.MaxActiveRentals < 1) ||
		caps.MinMinutes != 15 || (caps.MaxMinutes != 120 && caps.MaxMinutes != 480) ||
		caps.PartBytes != api.GPUChunkSize || caps.ProjectBytes != machineMaxBytes ||
		caps.OutputBytes != machineMaxBytes || caps.CheckpointBytes != machineMaxCheckpoint ||
		!caps.MediumStorage.valid(caps.MaxMinutes) || !caps.LargeStorage.valid(caps.MaxMinutes) ||
		!caps.XLargeStorage.valid(caps.MaxMinutes) {
		return caps, machineInvalid()
	}
	// Older servers only advertise the default runtime.
	if caps.Runtimes != nil {
		if !slices.Contains(caps.Runtimes, machineRuntime) || len(caps.Runtimes) > 2 ||
			(len(caps.Runtimes) == 2 && !slices.Contains(caps.Runtimes, machineBlenderRuntime)) {
			return caps, machineInvalid()
		}
	}
	if e := caps.Editor; e != nil && (!*caps.Available || caps.MaxMinutes < editorMinMinutes || e.Runtime != machineEditorRuntime || e.Storage != machineLargeStorage || !gpuIsolatedSHA.MatchString(e.SHA256) || e.Bytes <= 0 || e.Bytes > 48<<30 || caps.LargeStorage == nil || !slices.Contains(caps.LargeStorage.Runtimes, machineUnrealRuntime)) {
		return caps, machineInvalid()
	}
	var runtime farmRuntime
	if json.Unmarshal(wire.Farm, &runtime) == nil && runtime == farmLeanRuntime && *caps.Available && caps.MediumStorage != nil && slices.Contains(caps.MediumStorage.Runtimes, machineBlenderRuntime) {
		caps.FarmRuntime = runtime.name()
	}
	return caps, nil
}

func machineBytes(n int64) string {
	if n%(1<<30) == 0 {
		return fmt.Sprintf("%d GiB", n>>30)
	}
	if n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

func (g gpuCommands) machines() *cobra.Command {
	cmd := &cobra.Command{
		Use: "machines", Short: "Run detached GPU projects with downloadable checkpoints",
		Long: `Run main.py on one isolated GPU without network or SSH. Upload a reviewed
project, request a quote and explicitly approve the cost. The job continues
after the CLI disconnects. Checkpoints require support in your program.
Check capabilities before requesting Blender with quote --runtime blender-4.5-v1.
For larger projects use --storage medium-v1 or --storage large-v1 with pack
and quote. Check medium_storage.runtimes or large_storage.runtimes first.
The optional unreal-linux-v1 runtime runs your packaged Linux build
without an interactive editor.
Use --storage xlarge-v1 for reusable datasets, compile cache, up to four GPUs
and a preferred GPU model from xlarge_storage. Pack and upload data with
nan gpu machines datasets, then quote with --dataset ID; the rental mounts it
read-only at /dataset.bin. Read recent merged stdout and stderr with
nan gpu machines logs MACHINE_ID --out logs.untrusted or --follow.
` + machineWarning,
	}
	caps := g.command("capabilities", "Check GPU Machines support without uploading or renting", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		v, err := gpuMachineCaps(c.Context(), a)
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		a.p.Line(fmt.Sprintf("GPU Machines available: %t  %s  %d to %d min", *v.Available, v.Runtime, v.MinMinutes, v.MaxMinutes))
		if *v.Available && v.MaxActiveRentals != nil {
			a.p.Line(fmt.Sprintf("Active rental limit of %d across machines, endpoints and jobs. Rentals still count while stopping.", *v.MaxActiveRentals))
		}
		if v.FarmRuntime != "" {
			a.p.Line("Lean Blender runtime available with farm plan --lean")
		}
		if *v.Available && len(v.Runtimes) > 1 {
			a.p.Line("Available runtimes for quote --runtime: " + strings.Join(v.Runtimes, ", "))
		}
		a.p.Line("Project and output up to 512 MiB each. Checkpoint up to 128 MiB.")
		for _, profile := range []*machineStorageProfile{v.MediumStorage, v.LargeStorage, v.XLargeStorage} {
			if !*v.Available || profile == nil {
				continue
			}
			a.p.Line(fmt.Sprintf("With --storage %s: project %s, output %s, checkpoint %s, scratch %s, cumulative checkpoint transfers %s. Collection allowance: %d seconds.",
				profile.Storage, machineBytes(profile.ProjectBytes), machineBytes(profile.OutputBytes), machineBytes(profile.CheckpointBytes), machineBytes(profile.ScratchBytes), machineBytes(profile.CheckpointTotalBytes), profile.CollectionSeconds))
			a.p.Line("Runtimes with --storage " + profile.Storage + ": " + strings.Join(profile.Runtimes, ", "))
			if profile.DatasetBytes > 0 {
				a.p.Line(fmt.Sprintf("With --storage %s: reusable datasets up to %s each, kept for 7 days.", profile.Storage, machineBytes(profile.DatasetBytes)))
			}
			if len(profile.GPUCounts) > 0 {
				a.p.Line(fmt.Sprintf("GPU counts with --storage %s: %s.", profile.Storage, joinMachineCounts(profile.GPUCounts)))
			}
			if len(profile.GPUModels) > 0 {
				a.p.Line("Preferred GPU models with --storage " + profile.Storage + ": " + strings.Join(profile.GPUModels, ", "))
			}
			if profile.CompileCacheSupported {
				a.p.Line("Compile cache is available with --storage " + profile.Storage + ".")
			}
			if profile.LogsSupported {
				a.p.Line("Live logs: supported while the machine is ready, with nan gpu machines logs.")
			}
			if slices.Contains(profile.Runtimes, machineUnrealRuntime) {
				a.p.Note("unreal-linux-v1 requires an explicit storage profile and your own packaged Linux build. No interactive editor.")
			}
		}
		if profile := v.VolumeStorage; *v.Available && profile != nil {
			a.p.Line(fmt.Sprintf("Volume snapshots up to %s each, %s total, retained for %d days. See nan gpu machines volume --help.", machineBytes(profile.SnapshotBytes), machineBytes(profile.TotalBytes), profile.RetentionDays))
		}
		if v.QuoteFilters {
			a.p.Line("Use --gpu or --region on Machine and session quotes to search matching offers.")
		}
		if v.AlternateHost {
			a.p.Line("Use start --alternate-host to allow one immediate host change before purchase within the quoted terms.")
		}
		if s := v.Sessions; s != nil {
			a.p.Line(fmt.Sprintf("Reusable sessions available: %t  %s  %s snapshots for %d days. See nan gpu machines sessions --help.", *s.Available, strings.Join(s.Runtimes, ", "), machineBytes(s.SnapshotBytes), s.RetentionDays))
			if s.QuickIdleSeconds == quickIdleSeconds {
				a.p.Line("New rentals request a pause after 10 minutes idle. Older rentals may use 15 minutes.")
			} else {
				a.p.Note("This server only advertises 15 minutes idle. Wait for the server update before starting a new session.")
			}
		}
		if e := v.Editor; e != nil {
			a.p.Line(fmt.Sprintf("Private Linux UE 5.9 Editor for offscreen Movie Render Queue (%s). Use --runtime %s --storage %s --editor-sha256 %s", machineBytes(e.Bytes), e.Runtime, e.Storage, e.SHA256))
			a.p.Note("External GPU hosts can read your licensed engine and project. Only submit material you are authorized to share.")
		}
		a.p.Note("Availability does not guarantee capacity. %s", machineWarning)
		return nil
	})
	list := g.command("list", "List machines and their quote IDs to reconcile purchases", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result struct {
			Machines []machineRun `json:"machines"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, machinePath, nil, &result); err != nil {
			return err
		}
		if result.Machines == nil || len(result.Machines) > 50 {
			return machineInvalid()
		}
		for _, m := range result.Machines {
			if !m.valid() {
				return machineInvalid()
			}
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		if len(result.Machines) == 0 {
			a.p.Line("No GPU machines.")
		}
		for _, m := range result.Machines {
			m.render(a.p)
		}
		return nil
	})
	cmd.AddCommand(g.farm(), g.machineSessions(), g.machineVolume(), g.unreal(), caps, g.machinePack(), g.machineUpload(), g.machineDatasets(), g.machineQuoteCommand(), g.machineStart(), list, g.machineInspect(false), g.machineLogs(), g.machineWait(10*time.Second), g.machineInspect(true), g.machineDownload("output"), g.machineDownload("checkpoint"))
	return cmd
}

func joinMachineCounts(counts []int) string {
	parts := make([]string, len(counts))
	for i, count := range counts {
		parts[i] = strconv.Itoa(count)
	}
	return strings.Join(parts, ", ")
}

// Bind the displayed maximum to the approved service duration, the fixed
// startup and release allowances and a single rounding to whole EUR micros.
func (q machineQuote) validHold() bool {
	if q.Minutes < 15 || q.Minutes > 480 || q.HourlyMicros <= 0 {
		return false
	}
	minutes := int64(q.Minutes + 45 + 2)
	return q.HourlyMicros <= (math.MaxInt64-59)/minutes && q.MaxMicros == (q.HourlyMicros*minutes+59)/60
}

type machineQuoteRequest struct {
	machineQuoteFilters
	EditorSHA256 string `json:"editor_sha256,omitempty"`
	Storage      string `json:"storage,omitempty"`
	Runtime      string `json:"runtime,omitempty"`
	ProjectID    string `json:"project_id"`
	Minutes      int    `json:"minutes"`
	ResumeID     string `json:"resume_id,omitempty"`
	DatasetID    string `json:"dataset_id,omitempty"`
	CompileCache bool   `json:"compile_cache,omitempty"`
	GPUCount     int    `json:"gpu_count,omitempty"`
}

func (g gpuCommands) machineQuoteCommand() *cobra.Command {
	var runtime string
	var req machineQuoteRequest
	cmd := g.command("quote PROJECT_ID", "Price a new rental without reserving funds", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if req.Minutes < 15 || req.Minutes > 480 {
			return gpuInvalid("set --minutes between 15 and 480")
		}
		if c.Flags().Changed("resume") && !validGPUID(req.ResumeID) {
			return gpuInvalid("--resume requires a previous machine ID")
		}
		if runtime != machineRuntime && runtime != machineBlenderRuntime && runtime != machineUnrealRuntime && runtime != machineEditorRuntime {
			return gpuInvalid("--runtime must be pytorch-v1, blender-4.5-v1, unreal-linux-v1 or unreal-editor-linux-v1")
		}
		if err := validateMachineStorage(c, req.Storage); err != nil {
			return err
		}
		if runtime == machineEditorRuntime {
			if req.Minutes < editorMinMinutes {
				return gpuInvalid(fmt.Sprintf("editor jobs need at least --minutes %d including extraction and collection. Larger projects may require more time", editorMinMinutes))
			}
			if req.Storage != machineLargeStorage || !gpuIsolatedSHA.MatchString(req.EditorSHA256) {
				return gpuInvalid("unreal-editor-linux-v1 requires --storage large-v1 and --editor-sha256 with the SHA-256 of your licensed Linux editor ZIP")
			}
		} else if c.Flags().Changed("editor-sha256") {
			return gpuInvalid("--editor-sha256 requires --runtime unreal-editor-linux-v1")
		}
		if !slices.Contains([]int{1, 2, 4}, req.GPUCount) {
			return gpuInvalid("--gpus must be 1, 2 or 4")
		}
		if req.GPUCount > 1 && req.Storage != machineXLargeStorage {
			return gpuInvalid("--gpus above 1 requires --storage xlarge-v1")
		}
		if c.Flags().Changed("dataset") && !validGPUID(req.DatasetID) {
			return gpuInvalid("--dataset requires an ID from nan gpu machines datasets ls")
		}
		if req.DatasetID != "" && req.Storage != machineXLargeStorage {
			return gpuInvalid("--dataset requires --storage xlarge-v1")
		}
		if req.CompileCache && req.Storage != machineXLargeStorage {
			return gpuInvalid("--compile-cache requires --storage xlarge-v1")
		}
		if c.Flags().Changed("gpu") {
			req.GPU = strings.TrimSpace(req.GPU)
			if !machineLabel(req.GPU) {
				return gpuInvalid("--gpu must name a GPU model, for example RTX 4090 or H100")
			}
		}
		if runtime == machineUnrealRuntime && req.Storage == "" {
			return gpuInvalid("unreal-linux-v1 requires --storage medium-v1 or --storage large-v1")
		}
		caps, err := req.capabilitiesForStorage(c, a, req.Storage)
		if err != nil {
			return err
		}
		var profile *machineStorageProfile
		if req.Storage != "" {
			profile = caps.LargeStorage
			switch req.Storage {
			case machineMediumStorage:
				profile = caps.MediumStorage
			case machineXLargeStorage:
				profile = caps.XLargeStorage
			}
			if runtime == machineEditorRuntime {
				if caps.Editor == nil || caps.Editor.SHA256 != req.EditorSHA256 {
					return gpuProblem("editor_unavailable", "private editor not configured or ZIP digest mismatch. Check nan gpu machines capabilities", nil)
				}
			} else if !*caps.Available || profile == nil || !slices.Contains(profile.Runtimes, runtime) {
				return gpuProblem("storage_unavailable", req.Storage+" is unavailable for this runtime. Check nan gpu machines capabilities", nil)
			}
			if req.Minutes > caps.MaxMinutes {
				return gpuInvalid(fmt.Sprintf("this server accepts up to %d minutes", caps.MaxMinutes))
			}
			if req.Storage == machineXLargeStorage {
				if len(profile.GPUCounts) > 0 && !slices.Contains(profile.GPUCounts, req.GPUCount) {
					return gpuInvalid(fmt.Sprintf("--gpus %d is unavailable for this account. Use --gpus %s", req.GPUCount, joinMachineCounts(profile.GPUCounts)))
				}
				if req.GPU != "" && len(profile.GPUModels) > 0 && !slices.Contains(profile.GPUModels, req.GPU) {
					return gpuInvalid("--gpu must be one of " + strings.Join(profile.GPUModels, ", "))
				}
				if req.DatasetID != "" && profile.DatasetBytes == 0 {
					return gpuProblem("storage_unavailable", "reusable datasets are unavailable. Check nan gpu machines capabilities", nil)
				}
				if req.CompileCache && !profile.CompileCacheSupported {
					return gpuProblem("storage_unavailable", "compile cache is unavailable. Check nan gpu machines capabilities", nil)
				}
			}
		}
		// Keep the original request shape for default-runtime quotes.
		if runtime != machineRuntime {
			req.Runtime = runtime
		}
		wantGPUs := req.GPUCount
		if wantGPUs == 1 {
			// One GPU is the legacy default, so the field stays omitted.
			req.GPUCount = 0
		}
		req.ProjectID = args[0]
		var q machineQuote
		if err := a.machineRequest(c.Context(), http.MethodPost, machinePath+"/quote", req, &q); err != nil {
			var refusal *api.Error
			if errors.As(err, &refusal) && refusal.GPUCode == "minutes_too_short" && refusal.GPUMinMinutes <= req.Minutes {
				return machineInvalid()
			}
			return err
		}
		collectionOK := q.CollectionSeconds == 600 || q.CollectionSeconds == 780
		if profile != nil {
			// At least one input part plus verification, launch and execution.
			minParts := 1
			if req.ResumeID != "" {
				minParts++
			}
			reserve := machineExtraReserve
			if runtime == machineEditorRuntime {
				reserve = editorExtraReserve
			}
			collectionOK = q.CollectionSeconds == profile.CollectionSeconds && req.Minutes*60 >= profile.CollectionSeconds+minParts*8+reserve
		}
		datasetOK := q.DatasetSHA256 == ""
		if req.DatasetID != "" {
			datasetOK = gpuIsolatedSHA.MatchString(q.DatasetSHA256)
		}
		compileOK := !req.CompileCache && (q.CompileCache == nil || !*q.CompileCache) || req.CompileCache && q.CompileCache != nil && *q.CompileCache
		gpuCountOK := slices.Contains([]int{0, 1, 2, 4}, q.GPUCount) && (q.GPUCount == wantGPUs || wantGPUs == 1 && q.GPUCount == 0)
		vramOK := q.VRAMGB == 0 || req.Storage == machineXLargeStorage && q.VRAMGB > 0 && q.VRAMGB <= 4096
		if !req.matches(q) || q.EditorSHA256 != req.EditorSHA256 || !validGPUID(q.QuoteID) || q.Storage != req.Storage || q.Runtime != runtime || !gpuIsolatedSHA.MatchString(q.SHA256) || q.Minutes != req.Minutes || !collectionOK || !gpuCountOK || !vramOK || !datasetOK || !compileOK || !machineLabel(q.GPU) || !machineLabel(q.Region) || !q.validHold() || !machineTime(q.ExpiresAt) ||
			(req.ResumeID == "" && q.CheckpointSHA256 != "") || (req.ResumeID != "" && !gpuIsolatedSHA.MatchString(q.CheckpointSHA256)) {
			return machineInvalid()
		}
		if a.p.JSONMode() {
			return a.p.JSON(q)
		}
		gpu := q.GPU
		if q.GPUCount > 1 {
			gpu = fmt.Sprintf("%d× %s", q.GPUCount, q.GPU)
		}
		if q.VRAMGB > 0 {
			gpu = fmt.Sprintf("%s (%d GB VRAM)", gpu, q.VRAMGB)
		}
		a.p.Line(fmt.Sprintf("Quote %s  %s  %s  %s  %d min", q.QuoteID, q.Runtime, gpu, q.Region, q.Minutes))
		if q.Storage != "" {
			a.p.Line("Storage: " + q.Storage)
		}
		a.p.Line(fmt.Sprintf("Project SHA-256 %s", q.SHA256))
		if q.EditorSHA256 != "" {
			a.p.Line("Private UE 5.9 Linux ZIP SHA-256 " + q.EditorSHA256)
			a.p.Note("The external GPU host can read the engine and the project. Engine download and shader setup consume rental time. Only proceed for a trusted project with the necessary rights.")
		}
		if q.DatasetSHA256 != "" {
			a.p.Line(fmt.Sprintf("Dataset SHA-256 %s", q.DatasetSHA256))
		}
		if q.CompileCache != nil && *q.CompileCache {
			a.p.Line("Compile cache: enabled")
		}
		if q.CheckpointSHA256 != "" {
			a.p.Line(fmt.Sprintf("Checkpoint SHA-256 %s", q.CheckpointSHA256))
		}
		a.p.Line(fmt.Sprintf("Hourly %s  maximum %s (%d EUR micros)  expires %s", gpuEUR(q.HourlyMicros), gpuEUR(q.MaxMicros), q.MaxMicros, q.ExpiresAt))
		a.p.Line(fmt.Sprintf("At most %d seconds for execution before staging deductions. Service includes %d seconds for collection.", q.Minutes*60-q.CollectionSeconds, q.CollectionSeconds))
		switch {
		case runtime == machineEditorRuntime:
			a.p.Note("Planning reserves 8 seconds per input part plus 180 seconds for verification, 30 seconds of margin and 3,600 seconds for extraction and execution.")
		case profile != nil:
			a.p.Note("Planning reserves 8 seconds per input part plus 180 seconds for verification, 30 seconds of margin and at least 60 seconds for execution.")
		case q.CollectionSeconds == 780:
			a.p.Note("Planning reserves 8 seconds per input part plus 30 seconds of margin and at least 60 seconds for execution.")
		}
		a.p.Note("Maximum hold includes 45 min startup and 2 min release. Time from allocation to failure may be billed. NaN absorbs costs above the maximum.")
		if runtime == machineEditorRuntime {
			a.p.Note("The editor-pack launcher creates no checkpoint. Plan a fresh rental for failed shots.")
		} else {
			a.p.Note("Recovery loses changes after the last confirmed checkpoint.")
		}
		a.p.Note("After approval: nan gpu machines start %s --max-micros %d", q.QuoteID, q.MaxMicros)
		return nil
	})
	req.flags(cmd)
	cmd.Flags().StringVar(&req.Storage, "storage", "", "opt into medium-v1, large-v1 or xlarge-v1 from capabilities. Use the same profile with --resume")
	cmd.Flags().StringVar(&req.EditorSHA256, "editor-sha256", "", "SHA-256 of your private UE 5.9 Linux ZIP, required for unreal-editor-linux-v1")
	cmd.Flags().StringVar(&runtime, "runtime", machineRuntime, "execution environment from capabilities (pytorch-v1, blender-4.5-v1, unreal-linux-v1 or unreal-editor-linux-v1). Packaged Unreal requires medium-v1 or large-v1. Editor requires large-v1. Repeat with --resume")
	cmd.Flags().IntVar(&req.Minutes, "minutes", 0, "required service window including transfers and collection (15 to 480)")
	cmd.Flags().StringVar(&req.ResumeID, "resume", "", "use a verified checkpoint from a stopped or failed machine with the same project digest")
	cmd.Flags().StringVar(&req.DatasetID, "dataset", "", "reusable dataset ID to stage with --storage xlarge-v1")
	cmd.Flags().BoolVar(&req.CompileCache, "compile-cache", false, "enable a temporary compile cache within this rental (starts empty each run)")
	cmd.Flags().IntVar(&req.GPUCount, "gpus", 1, "requested GPU count for --storage xlarge-v1: 1, 2 or 4")
	return cmd
}

const alternateHostHelp = "if the quoted host disappears before purchase, allow one immediate switch with the same GPU, region, runtime, storage, duration and price. No queue or purchase retry"

type machineStartRequest struct {
	QuoteID       string `json:"quote_id"`
	MaxMicros     int64  `json:"max_micros"`
	LimitMicros   int64  `json:"limit_micros,omitempty"`
	IdleSeconds   int    `json:"idle_seconds,omitempty"`
	AlternateHost bool   `json:"alternate_host,omitempty"`
}

func (r machineStartRequest) checkSupport(ctx context.Context, a *app) error {
	if !r.AlternateHost && r.IdleSeconds == 0 {
		return nil
	}
	caps, err := gpuMachineCaps(ctx, a)
	if err != nil {
		return err
	}
	// A replay can recover a rental while admission is closed. Check protocol
	// support here and let the server decide whether this quote can start.
	if r.IdleSeconds != 0 && (caps.Sessions == nil || caps.Sessions.QuickIdleSeconds != r.IdleSeconds) {
		return gpuProblem("quick_idle_unavailable", "no start sent. Check session access and server support for a 10-minute idle pause with nan gpu machines capabilities. Retry after the server update", nil)
	}
	if r.AlternateHost && !caps.AlternateHost {
		return gpuProblem("alternate_host_unavailable", "no start sent. Check nan gpu machines capabilities for --alternate-host support before starting", nil)
	}
	return nil
}

func (g gpuCommands) machineStart() *cobra.Command {
	var alternate bool
	var capText string
	cmd := g.command("start QUOTE_ID", "Start one detached, billable machine with explicit approval", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		limit, err := gpuIsolatedMicros(capText)
		if err != nil {
			return err
		}
		req := machineStartRequest{QuoteID: args[0], MaxMicros: limit, AlternateHost: alternate}
		if err := req.checkSupport(c.Context(), a); err != nil {
			return err
		}
		var m machineRun
		err = a.client.GPU(c.Context(), http.MethodPost, machinePath+"/start", req, &m)
		if err != nil && !gpuOutcomeUnknown(err) {
			return err
		}
		if err != nil || !m.valid() || m.QuoteID != args[0] || m.MaxMicros > limit {
			return gpuProblem("start_outcome_unknown", "check nan gpu machines list for quote "+args[0]+" before retrying. Only replay this same quote, maximum and host choice", nil)
		}
		return m.show(a.p)
	})
	cmd.Flags().BoolVar(&alternate, "alternate-host", false, alternateHostHelp)
	cmd.Flags().StringVar(&capText, "max-micros", "", "required authorized maximum in EUR micros covering startup, service and release")
	return cmd
}

func machineRead(ctx context.Context, a *app, id string, stop bool) (machineRun, error) {
	var m machineRun
	method, path := http.MethodGet, machinePath+"/"+id
	var body any
	if stop {
		method, path, body = http.MethodPost, path+"/stop", struct{}{}
	}
	if err := a.client.GPU(ctx, method, path, body, &m); err != nil {
		return m, err
	}
	if !m.valid() || m.ID != id {
		return m, machineInvalid()
	}
	return m, nil
}

func (g gpuCommands) machineInspect(stop bool) *cobra.Command {
	use, short := "get MACHINE_ID", "Check progress, costs and saved files"
	if stop {
		use, short = "stop MACHINE_ID", "Stop immediately, keeping only confirmed files. Verify release with get"
	}
	return g.command(use, short, gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		m, err := machineRead(c.Context(), a, args[0], stop)
		if stop && gpuOutcomeUnknown(err) {
			return gpuProblem("stop_outcome_unknown", "Stop is unconfirmed and billing may continue. Check nan gpu machines get "+args[0]+" before retrying.", nil)
		}
		if err != nil {
			return err
		}
		return m.show(a.p)
	})
}

// Waiting has no authority to buy, stop or renew a rental. Only the rental
// status proves release. A completed program can still be collecting files.
func waitForMachine(ctx context.Context, id string, interval time.Duration, poll func(context.Context) (machineRun, error)) (machineRun, error) {
	hint := " Ending the wait does not cancel the rental. Check nan gpu machines get " + id + "."
	retries := 0
	for ctx.Err() == nil {
		m, err := poll(ctx)
		if ctx.Err() != nil {
			break
		}
		delay := interval
		switch {
		case err != nil:
			if !api.MachineReadTransient(err) || retries >= 3 {
				d := gpuFailure(err)
				return machineRun{}, gpuProblem(d.Code, strings.TrimSuffix(d.Message, ".")+"."+hint, nil)
			}
			delay = min(interval<<retries, 40*time.Second)
			retries++
		case m.Status == "stopped" || m.Status == "failed":
			return m, nil
		default:
			retries = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return machineRun{}, gpuProblem("wait_timeout", "Local wait timed out."+hint, nil)
	}
	return machineRun{}, gpuProblem("wait_cancelled", "Local wait interrupted."+hint, nil)
}

func (g gpuCommands) machineWait(interval time.Duration) *cobra.Command {
	var timeout time.Duration
	cmd := g.command("wait MACHINE_ID", "Wait for confirmed release without changing the rental", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if timeout <= 0 {
			return gpuInvalid("set an explicit positive local --timeout, for example 30m or 9h")
		}
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		defer cancel()
		var last, lastSave string
		var warned, checkpointWarned bool
		m, err := waitForMachine(ctx, args[0], interval, func(ctx context.Context) (machineRun, error) {
			m, err := machineRead(ctx, a, args[0], false)
			if a.p.JSONMode() || ctx.Err() != nil {
				return m, err
			}
			if err != nil {
				if !warned && api.MachineReadTransient(err) {
					a.p.Warn("Temporary status failure. Retrying up to three reads within your timeout. The rental may still be billed.")
					warned = true
				}
				return m, err
			}
			warned = false
			if m.Status == "stopped" || m.Status == "failed" {
				return m, nil
			}
			if m.limited() && !checkpointWarned {
				a.p.Warn("%s", checkpointLimitWarning)
				checkpointWarned = true
			}
			if m.Checkpoint != nil && m.Checkpoint.SavedAt != "" && m.Checkpoint.SavedAt != lastSave {
				lastSave = m.Checkpoint.SavedAt
				a.p.Note("Confirmed checkpoint saved at %s.", lastSave)
			}
			if last != m.Status+"/"+m.Phase {
				last = m.Status + "/" + m.Phase
				a.p.Note("Rental %s, phase %s. Ctrl+C ends the local wait only.", m.Status, m.Phase)
			}
			return m, err
		})
		if err != nil {
			return err
		}
		if checkpointWarned {
			// Suppress the duplicate in the human summary. JSON skips progress.
			m.CheckpointLimited = nil
		}
		return m.show(a.p)
	})
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "required local wait limit, such as 30m or 9h")
	cmd.Long = `Check the rental every 10 seconds until stopped or failed. A successful wait
returns one machine record, including failed rentals. Check phase, failure_code
and output to determine workload success. Ctrl+C, a local timeout or a read
error leaves the rental unchanged. Temporary connection failures and HTTP
429 or 5xx responses trigger up to three consecutive retries within your timeout.
Use stop separately to cancel the rental.`
	return cmd
}

func (g gpuCommands) machineDownload(kind string) *cobra.Command {
	var out string
	cmd := g.command(kind+" MACHINE_ID", "Verify and save the latest "+kind+" in a new private file", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var file *machineFile
		err := gpuSave(out, func(f *os.File) error {
			m, err := machineRead(c.Context(), a, args[0], false)
			if err != nil {
				return err
			}
			file = m.Output
			if kind == "checkpoint" {
				file = m.Checkpoint
			}
			if file == nil {
				return gpuProblem(kind+"_unavailable", "no confirmed "+kind+" available. Check nan gpu machines get", nil)
			}
			h := sha256.New()
			if err := a.client.GPUMachineFile(c.Context(), m.ID, file.ID, file.Bytes, io.MultiWriter(f, h)); err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != file.SHA256 {
				return gpuProblem("digest_mismatch", "download integrity check failed", nil)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(file)
		}
		a.p.Success("Saved untrusted %s (%d bytes), SHA-256 %s", kind, file.Bytes, file.SHA256)
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "a new private file, never executed or displayed")
	return cmd
}
