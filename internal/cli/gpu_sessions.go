package cli

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

const gpuSessionPath = machinePath + "/sessions"

const quickIdleSeconds = 600

type gpuSessionProfile struct {
	QuickIdleSeconds int      `json:"quick_idle_seconds,omitempty"`
	Version          int      `json:"version"`
	Available        *bool    `json:"available"`
	Runtimes         []string `json:"runtimes"`
	SnapshotBytes    int64    `json:"snapshot_bytes"`
	RetentionDays    int      `json:"retention_days"`
	IdleSeconds      int      `json:"idle_seconds"`
	Reserve          int      `json:"capture_reserve_seconds"`
}

func (s gpuSessionProfile) valid() bool {
	return s.Version == 1 && s.Available != nil && (slices.Equal(s.Runtimes, []string{machineRuntime}) || slices.Equal(s.Runtimes, []string{machineRuntime, machineBlenderRuntime})) &&
		s.SnapshotBytes == machineMaxCheckpoint && s.RetentionDays == 30 && s.IdleSeconds == 900 && (s.QuickIdleSeconds == 0 || s.QuickIdleSeconds == quickIdleSeconds) && s.Reserve == 840
}

func (g gpuCommands) machineSessions() *cobra.Command {
	cmd := &cobra.Command{Use: "sessions", Short: "Run successive isolated commands on one GPU with a shared project", Long: `Upload a reviewed project with machines upload. Quote and approve each
rental separately. Use the stable session ID to resume or remove a snapshot.
Use the rental ID for commands, results, downloads and shutdown.
Idle time is billable. New rentals attempt to pause after 10 minutes idle.
Commands share scratch space. Pause saves /tmp/project only, up to
128 MiB for 30 days against your private quota and releases the GPU.
Check warnings and settlement before leaving a rental unattended.
` + machineWarning}
	cmd.AddCommand(g.sessionQuote(), g.sessionStart(), g.sessionDownload())
	cmd.AddCommand(g.sessionViews()...)
	cmd.AddCommand(g.sessionActions()...)
	cmd.AddCommand(g.sessionExpiry()...)
	return cmd
}

func (g gpuCommands) sessionQuote() *cobra.Command {
	var req struct {
		machineQuoteFilters
		Project string `json:"project_id,omitempty"`
		Resume  string `json:"resume_id,omitempty"`
		Runtime string `json:"runtime"`
		Minutes int    `json:"minutes"`
	}
	cmd := g.command("quote", "Price a new rental or resume without reserving funds", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		if (req.Project == "") == (req.Resume == "") || (req.Project != "" && !validGPUID(req.Project)) || (req.Resume != "" && !validGPUID(req.Resume)) {
			return gpuInvalid("pass --project PROJECT_ID or --resume SESSION_ID")
		}
		req.Project, req.Resume = strings.ToLower(req.Project), strings.ToLower(req.Resume)
		if req.Runtime != machineRuntime && req.Runtime != machineBlenderRuntime {
			return gpuInvalid("choose pytorch-v1 or blender-4.5-v1 from machines capabilities")
		}
		if req.Minutes < 16 || req.Minutes > 480 {
			return gpuInvalid("choose --minutes between 16 and 480, including staging and snapshot time")
		}
		if _, err := req.capabilities(c, a, false); err != nil {
			return err
		}
		var q struct {
			machineQuote
			Session string `json:"session_id"`
		}
		if err := a.machineRequest(c.Context(), http.MethodPost, gpuSessionPath+"/quote", req, &q); err != nil {
			var refusal *api.Error
			if errors.As(err, &refusal) && refusal.GPUCode == "minutes_too_short" && refusal.GPUMinMinutes <= req.Minutes {
				return machineInvalid()
			}
			return err
		}
		if !req.matches(q.machineQuote) || !q.validHold() || !validGPUID(q.Session) || !validGPUID(q.QuoteID) || q.Runtime != req.Runtime || q.Minutes != req.Minutes || !machineLabel(q.GPU) || !machineLabel(q.Region) || !machineTime(q.ExpiresAt) || !gpuIsolatedSHA.MatchString(q.SHA256) || q.CollectionSeconds != 840 || q.Storage != "" || q.EditorSHA256 != "" ||
			(req.Resume == "" && q.CheckpointSHA256 != "") || (req.Resume != "" && (q.Session != req.Resume || !gpuIsolatedSHA.MatchString(q.CheckpointSHA256))) {
			return machineInvalid()
		}
		if a.p.JSONMode() {
			return a.p.JSON(q)
		}
		a.p.Line(fmt.Sprintf("Session %s  quote %s  %s  %s  %s", q.Session, q.QuoteID, q.Runtime, q.GPU, q.Region))
		a.p.Line("Project SHA-256 " + q.SHA256)
		if req.Resume != "" {
			a.p.Line("Resume snapshot SHA-256 " + q.CheckpointSHA256)
		}
		a.p.Line(fmt.Sprintf("%d min  hourly %s  maximum %s (%d EUR micros)  expires %s", q.Minutes, gpuEUR(q.HourlyMicros), gpuEUR(q.MaxMicros), q.MaxMicros, q.ExpiresAt))
		a.p.Note("New commands close 850 seconds before the deadline. New rentals attempt to pause after 10 minutes of billable idle time. Each resume uses the original session limit. %s", machineWarning)
		return nil
	})
	req.flags(cmd)
	cmd.Flags().StringVar(&req.Project, "project", "", "uploaded project UUID for a new session")
	cmd.Flags().StringVar(&req.Resume, "resume", "", "session UUID for the latest saved workspace")
	cmd.Flags().StringVar(&req.Runtime, "runtime", machineRuntime, "pytorch-v1 or blender-4.5-v1. Repeat the original runtime on resume")
	cmd.Flags().IntVar(&req.Minutes, "minutes", 0, "required service window including transfers and capture (16 to 480)")
	return cmd
}

func (g gpuCommands) sessionStart() *cobra.Command {
	var maxText, limitText string
	var alternate bool
	cmd := g.command("start QUOTE_ID", "Approve a paid rental and the cumulative session ceiling", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		quoteID := strings.ToLower(args[0])
		maxCost, err := gpuIsolatedMicros(maxText)
		if err != nil {
			return err
		}
		limit, err := strconv.ParseInt(limitText, 10, 64)
		if err != nil || !gpuIsolatedMaxMicros.MatchString(limitText) || limit < maxCost || limit > 1_000_000_000_000 {
			return gpuInvalid("set --limit-micros to the total session ceiling covering --max-micros, up to 1000000000000")
		}
		req := machineStartRequest{QuoteID: quoteID, MaxMicros: maxCost, LimitMicros: limit, IdleSeconds: quickIdleSeconds, AlternateHost: alternate}
		if err := req.checkSupport(c.Context(), a); err != nil {
			return err
		}
		var v struct {
			IdleSeconds int    `json:"idle_seconds"`
			Quote       string `json:"quote_id"`
			Session     string `json:"session_id"`
			Rental      string `json:"rental_id"`
			Max         int64  `json:"max_micros"`
			Limit       int64  `json:"limit_micros"`
		}
		err = a.client.GPU(c.Context(), http.MethodPost, gpuSessionPath+"/start", req, &v)
		if err != nil && !gpuOutcomeUnknown(err) {
			return err
		}
		if err != nil || v.Quote != quoteID || !validGPUID(v.Session) || !validGPUID(v.Rental) || v.Rental == v.Session || v.Max <= 0 || v.Max > maxCost || v.Limit != limit || v.IdleSeconds != req.IdleSeconds {
			return gpuProblem("start_outcome_unknown", "check nan gpu machines sessions list for quote "+quoteID+" before retrying. Only replay this quote with both original limits and the original start options", nil)
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		a.p.Line(fmt.Sprintf("Session %s  rental %s  maximum %d EUR micros  cumulative limit %d EUR micros", v.Session, v.Rental, v.Max, v.Limit))
		a.p.Note("Check nan gpu machines sessions get %s before submitting work. A pause is attempted after 10 minutes of billable idle time.", v.Rental)
		return nil
	})
	cmd.Long = `Start a new rental or resume with a new quote. Each rental attempts to pause after
10 minutes idle or near the deadline. Idle time and saving can be billed until release.`
	cmd.Flags().BoolVar(&alternate, "alternate-host", false, alternateHostHelp)
	cmd.Flags().StringVar(&maxText, "max-micros", "", "required authorized maximum for this rental in EUR micros")
	cmd.Flags().StringVar(&limitText, "limit-micros", "", "required lifetime session ceiling in EUR micros. Repeat unchanged on resume")
	return cmd
}
