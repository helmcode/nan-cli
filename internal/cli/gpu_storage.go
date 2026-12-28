package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const storageHelp = `Use nan gpu storage status to check quota and nan gpu storage ls to see
files, expiry dates and protection reasons. Protected files cannot be removed.

rm previews one file. clean previews eligible artifacts and inputs used by
finished jobs across your account. It skips checkpoints, unused inputs and
protected files. Save results and any files you may need again first.

Deletion is irreversible. Review the preview before repeating the same
command with --confirm TOKEN. Quota is released immediately and stored
objects are purged in the background. Job history is preserved.`

func (g gpuCommands) storage() *cobra.Command {
	cmd := &cobra.Command{Use: "storage", Short: "Inspect GPU file quotas and preview or remove stored files", Long: storageHelp}
	status := g.command("status", "Show storage usage, reservations and upload limits", cobra.NoArgs, gpuStorageStatus)
	list := g.command("ls", "List stored files with expiry dates and protection reasons", cobra.NoArgs, gpuStorageList)
	rm := g.command("rm FILE_ID", "Preview removal of one unprotected file", gpuIDArg, gpuStorageRemove)
	clean := g.command("clean", "Preview cleanup of eligible files from finished runs", cobra.NoArgs, gpuStorageRemove)
	for _, c := range []*cobra.Command{rm, clean} {
		c.Long = c.Short + ".\n\n" + storageHelp
		c.Flags().Bool("dry-run", false, "preview the selection without deleting anything (default)")
		c.Flags().StringArray("confirm", nil, "delete the previewed files using its confirmation token")
	}
	cmd.AddCommand(status, list, rm, clean)
	return cmd
}

type gpuStorageUsage struct {
	Used            *int64 `json:"used_bytes"`
	Reserved        *int64 `json:"reserved_bytes"`
	Available       *int64 `json:"available_bytes"`
	Limit           *int64 `json:"limit_bytes"`
	Files           *int64 `json:"files"`
	ReservedFiles   *int64 `json:"reserved_files"`
	LimitFiles      *int64 `json:"limit_files"`
	Inputs          *int64 `json:"inputs"`
	LimitInputs     *int64 `json:"limit_inputs"`
	InputBytes      *int64 `json:"input_bytes"`
	InputLimit      *int64 `json:"input_limit_bytes"`
	Slot            *int64 `json:"slot_bytes"`
	Incomplete      *int64 `json:"incomplete"`
	LimitIncomplete *int64 `json:"limit_incomplete"`
}

func (s gpuStorageUsage) valid() bool {
	for _, n := range []*int64{s.Used, s.Reserved, s.Available, s.Files, s.ReservedFiles, s.Inputs, s.InputBytes, s.Incomplete} {
		if n == nil || *n < 0 {
			return false
		}
	}
	for _, n := range []*int64{s.Limit, s.LimitFiles, s.LimitInputs, s.InputLimit, s.Slot, s.LimitIncomplete} {
		if n == nil || *n <= 0 {
			return false
		}
	}
	// Preserve visibility if the account is over quota after a limit change.
	return *s.Available == max(0, max(0, *s.Limit-*s.Used)-*s.Reserved) && *s.Inputs <= *s.Files && *s.Incomplete <= *s.Files
}

func invalidStorageResponse() error {
	return gpuProblem("invalid_storage_response", "could not verify GPU storage information. Check nan gpu storage status and nan gpu storage ls", nil)
}

func gpuStorageStatus(a *app, c *cobra.Command, _ []string) error {
	var raw json.RawMessage
	if err := a.client.GPU(c.Context(), http.MethodGet, "/storage/status", nil, &raw); err != nil {
		return err
	}
	var s gpuStorageUsage
	if !decodeGPUJSON(raw, &s, true, false) || !s.valid() {
		return invalidStorageResponse()
	}
	if a.p.JSONMode() {
		return a.p.JSON(s)
	}
	a.p.Line(fmt.Sprintf("Storage   used %s   reserved %s   available %s   limit %s", machineBytes(*s.Used), machineBytes(*s.Reserved), machineBytes(*s.Available), machineBytes(*s.Limit)))
	a.p.Line(fmt.Sprintf("Files %d/%d   reserved files %d   inputs %d/%d   incomplete uploads %d/%d", *s.Files, *s.LimitFiles, *s.ReservedFiles, *s.Inputs, *s.LimitInputs, *s.Incomplete, *s.LimitIncomplete))
	a.p.Line(fmt.Sprintf("Weighted inputs %s of %s   per slot %s", machineBytes(*s.InputBytes), machineBytes(*s.InputLimit), machineBytes(*s.Slot)))
	a.p.Note("Datasets and programs use one slot each. Projects share slots by size, up to one slot each.")
	a.p.Note("Dataset uploads leave room for active jobs. Up to three projects larger than one slot can be stored.")
	a.p.Note("Inspect files and protection reasons with nan gpu storage ls.")
	return nil
}

type gpuStorageFile struct {
	ID        string     `json:"id"`
	Job       string     `json:"job_id,omitempty"`
	Kind      string     `json:"kind"`
	Size      *int64     `json:"size_bytes"`
	Complete  *bool      `json:"complete"`
	Created   time.Time  `json:"created_at"`
	Expires   *time.Time `json:"expires_at"`
	Reason    string     `json:"protected_reason,omitempty"`
	Cleanable *bool      `json:"cleanable"`
}

func (f gpuStorageFile) valid() bool {
	switch f.Kind {
	case "dataset", "project", "program", "artifact", "checkpoint":
	default:
		return false
	}
	switch f.Reason {
	case "", "active_job", "active_quote", "recovery", "active_plan", "incomplete", "in_use":
	default:
		return false
	}
	return validGPUID(f.ID) && (f.Job == "" || validGPUID(f.Job)) && f.Size != nil && *f.Size >= 0 && !f.Created.IsZero() && (f.Expires == nil || f.Expires.After(f.Created)) &&
		f.Complete != nil && f.Cleanable != nil && (*f.Complete || f.Reason != "") && (!*f.Cleanable || f.Reason == "" && f.Kind != "checkpoint")
}

func validStorageFiles(files []gpuStorageFile) bool {
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		id := strings.ToLower(f.ID)
		if !f.valid() || seen[id] {
			return false
		}
		seen[id] = true
	}
	return files != nil
}

func printStorageFiles(p *Printer, files []gpuStorageFile) {
	for _, f := range files {
		state := "manual rm only"
		switch {
		case f.Reason != "":
			state = "protected (" + f.Reason + ")"
		case *f.Cleanable:
			state = "cleanable"
		}
		p.Line(fmt.Sprintf("%s   %s   %s   %s", f.ID, f.Kind, machineBytes(*f.Size), state))
		expiry := "no known expiry"
		if f.Expires != nil {
			expiry = "expires " + f.Expires.UTC().Format(time.RFC3339Nano)
		}
		p.Note("Created %s   %s", f.Created.UTC().Format(time.RFC3339Nano), expiry)
		if f.Job != "" {
			p.Note("Job %s", f.Job)
		}
	}
}

func gpuStorageList(a *app, c *cobra.Command, _ []string) error {
	var raw json.RawMessage
	if err := a.client.GPU(c.Context(), http.MethodGet, "/storage/files", nil, &raw); err != nil {
		return err
	}
	var list struct {
		Files []gpuStorageFile `json:"files"`
	}
	if !decodeGPUJSON(raw, &list, true, false) || !validStorageFiles(list.Files) {
		return invalidStorageResponse()
	}
	if a.p.JSONMode() {
		return a.p.JSON(list)
	}
	if len(list.Files) == 0 {
		a.p.Line("No stored files.")
		return nil
	}
	printStorageFiles(a.p, list.Files)
	a.p.Note("Preview with nan gpu storage rm FILE_ID or nan gpu storage clean. Protected files cannot be removed.")
	return nil
}

type gpuStorageReceipt struct {
	DryRun       *bool            `json:"dry_run"`
	Files        []gpuStorageFile `json:"files"`
	Count        *int             `json:"count"`
	Bytes        *int64           `json:"bytes"`
	Confirmation string           `json:"confirmation,omitempty"`
}

func (r gpuStorageReceipt) valid(id string, preview bool) bool {
	if r.DryRun == nil || *r.DryRun != preview || r.Count == nil || *r.Count != len(r.Files) || r.Bytes == nil || *r.Bytes < 0 || !validStorageFiles(r.Files) {
		return false
	}
	if id != "" && (*r.Count != 1 || !strings.EqualFold(id, r.Files[0].ID)) {
		return false
	}
	remaining := *r.Bytes
	for _, f := range r.Files {
		if f.Reason != "" || !*f.Complete || id == "" && !*f.Cleanable || *f.Size > remaining {
			return false
		}
		remaining -= *f.Size
	}
	if remaining != 0 {
		return false
	}
	if preview && *r.Count > 0 {
		return gpuIsolatedSHA.MatchString(r.Confirmation)
	}
	return r.Confirmation == "" && (preview || *r.Count > 0)
}

func storageUnknown(err error) error {
	const message = "deletion outcome unknown. Check nan gpu storage ls before taking further action. Do not retry automatically"
	// Preserve only the HTTP status, never a transport error or response text.
	return &gpuReportedError{diagnostic: gpuDiagnostic{Code: "storage_outcome_unknown", Message: message, Status: gpuFailure(err).Status}, cause: errors.New(message)}
}

func gpuStorageRemove(a *app, c *cobra.Command, args []string) error {
	dry, _ := c.Flags().GetBool("dry-run")
	tokens, _ := c.Flags().GetStringArray("confirm")
	preview := !c.Flags().Changed("confirm")
	if c.Flags().Changed("dry-run") && (!dry || !preview) {
		return gpuInvalid("use --dry-run alone for a preview or --confirm TOKEN to delete")
	}
	body := map[string]any{"dry_run": preview}
	if !preview {
		if len(tokens) != 1 || !gpuIsolatedSHA.MatchString(tokens[0]) {
			return gpuInvalid("provide one 64-character lowercase hexadecimal --confirm token from the preview")
		}
		body["confirm"] = tokens[0]
	}
	command := "nan gpu storage " + c.Name()
	var id string
	if len(args) == 1 {
		id = strings.ToLower(args[0])
		body["id"] = id
		command += " " + id
	}
	var raw json.RawMessage
	if err := a.client.GPU(c.Context(), http.MethodPost, "/storage/"+c.Name(), body, &raw); err != nil {
		if !preview && gpuOutcomeUnknown(err) {
			return storageUnknown(err)
		}
		return err
	}
	var r gpuStorageReceipt
	if !decodeGPUJSON(raw, &r, true, false) || !r.valid(id, preview) {
		if !preview || r.DryRun != nil && !*r.DryRun {
			return storageUnknown(nil)
		}
		return invalidStorageResponse()
	}
	if a.p.JSONMode() {
		return a.p.JSON(r)
	}
	if *r.Count == 0 {
		a.p.Line("Nothing to clean. No files deleted.")
		return nil
	}
	if preview {
		a.p.Line(fmt.Sprintf("Preview   %d file(s)   %s   no changes made", *r.Count, machineBytes(*r.Bytes)))
		if id == "" {
			a.p.Warn("This selection covers finished runs across your account.")
		}
		if id != "" && r.Files[0].Kind == "checkpoint" {
			a.p.Warn("Removing this checkpoint can prevent recovery.")
		}
		printStorageFiles(a.p, r.Files)
		a.p.Warn("Deletion is irreversible. Save results and other files you need first.")
		a.p.Note("Quota is released immediately. Files are purged in the background. To delete exactly this selection, run")
		a.p.Line(command + " --confirm " + r.Confirmation)
	} else {
		a.p.Success("Deleted %d file(s) (%s). Storage quota is released immediately. Files are purged in the background.", *r.Count, machineBytes(*r.Bytes))
		for _, f := range r.Files {
			a.p.Line(f.ID)
		}
	}
	return nil
}
