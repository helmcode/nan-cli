package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const (
	sessionScriptLimit = 64 << 10
	sessionLogLimit    = 256 << 10
)

// Shell scripts commonly assign unquoted values. Scan these in addition to
// the generic bundle and Machine credential patterns.
var sessionSecretAssignment = regexp.MustCompile(`(?im)(?:^|[\s;])\w*(?:token|secret|password|passwd|api_?key|access_?key)\s*=\s*[^\s;$]`)

func readSessionScript(path string) (string, error) {
	invalid := gpuInvalid("use --file with a private regular UTF-8 shell script up to 64 KiB, without links or credentials. On Unix run chmod 600 on the file")
	if !machinePathSafe(filepath.Base(path)) || !safeBundlePath(path) {
		return "", invalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > sessionScriptLimit {
		return "", invalid
	}
	f, err := os.Open(path) //nolint:gosec // G304: the caller selects a reviewed script. Check identity and scan exactly the bytes to send.
	if err != nil {
		return "", invalid
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || !volumeSingleLink(f, actual) || runtime.GOOS != "windows" && actual.Mode().Perm()&0o077 != 0 {
		return "", invalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, sessionScriptLimit+1))
	defer clear(raw)
	if err != nil || int64(len(raw)) != info.Size() || !utf8.Valid(raw) || len(bytes.TrimSpace(raw)) == 0 || bytes.IndexByte(raw, 0) >= 0 {
		return "", invalid
	}
	if bundleSecret(raw) || machineHasSecret(raw) || sessionSecretAssignment.Match(raw) {
		return "", gpuProblem("possible_secret", "possible credentials in command file. Nothing sent. Remove secrets and review the script", nil)
	}
	return string(raw), nil
}

func (g gpuCommands) sessionActions() []*cobra.Command {
	var path, execID, cancelID string
	var discard bool
	exec := g.command("exec RENTAL_ID", "Queue a reviewed shell script from a private file", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !validGPUID(execID) {
			return gpuInvalid("provide a fresh nonzero UUID in --id and reuse it only to retry this same command")
		}
		script, err := readSessionScript(path)
		if err != nil {
			return err
		}
		id := strings.ToLower(execID)
		return postSessionAction(a, c, args[0], id, map[string]string{"id": id, "command": script})
	})
	exec.Flags().StringVar(&execID, "id", "", "required fresh command UUID. Keep it to check the outcome")
	exec.Flags().StringVar(&path, "file", "", "required private script file, up to 64 KiB")
	exec.Long = `Submit one UTF-8 shell script for isolated execution in /tmp/project.
Review the script before sending it to the external GPU host. Never include
credentials. Scans are best effort. Use chmod 600 on Unix or a private folder
on Windows. Keep files in /tmp/project to include them in a pause.
Keep the command UUID. If the reply is lost, use result with the same --id
before retrying. Reuse that UUID and identical script for a retry.`
	cancel := g.command("cancel RENTAL_ID", "Request cancellation of one command without releasing the GPU", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !validGPUID(cancelID) {
			return gpuInvalid("set --id to the command UUID used with exec")
		}
		id := strings.ToLower(cancelID)
		return postSessionAction(a, c, args[0], id, map[string]string{"id": id})
	})
	cancel.Flags().StringVar(&cancelID, "id", "", "required command UUID from exec")
	pause := g.command("pause RENTAL_ID", "Request a snapshot and release after the current command finishes", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		return postSessionAction(a, c, args[0], "", struct{}{})
	})
	stop := g.command("stop RENTAL_ID", "Request release and discard changes since the last saved snapshot", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !discard {
			return gpuInvalid("stop requires --discard-unsaved. Use pause to save your work before release")
		}
		return postSessionAction(a, c, args[0], "", map[string]bool{"discard_unsaved": true})
	})
	stop.Flags().BoolVar(&discard, "discard-unsaved", false, "required confirmation that unsaved work can be lost")
	return []*cobra.Command{exec, cancel, pause, stop, g.sessionResultCommand()}
}

func postSessionAction(a *app, c *cobra.Command, rental, id string, body any) error {
	rental = strings.ToLower(rental)
	verb := c.Name()
	var reply struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	err := a.client.GPU(c.Context(), http.MethodPost, gpuSessionPath+"/"+rental+"/"+verb, body, &reply)
	if err != nil && !gpuOutcomeUnknown(err) {
		return err
	}
	expected := ""
	if verb == "exec" {
		expected = id
	}
	hint := "Check nan gpu machines sessions get " + rental + " for warnings and confirmed release. Billing may continue."
	if id != "" {
		hint = "Check nan gpu machines sessions result " + rental + " --id " + id + ". The GPU remains billable."
	}
	if err != nil || !reply.OK || reply.ID != expected {
		if verb == "exec" {
			hint += " Only retry with the same UUID and script."
		}
		return gpuProblem("session_action_unknown", "Could not confirm "+verb+". "+hint, nil)
	}
	if a.p.JSONMode() {
		result := map[string]any{"ok": true, "rental_id": rental, "action": verb}
		if id != "" {
			result["id"] = id
		}
		return a.p.JSON(result)
	}
	a.p.Success("Request accepted for %s on rental %s.", verb, rental)
	a.p.Note("%s", hint)
	return nil
}

type sessionResult struct {
	RentalID   string  `json:"rental_id"`
	ID         string  `json:"id"`
	State      string  `json:"state"`
	Reason     string  `json:"reason,omitempty"`
	ExitCode   *int    `json:"exit_code,omitempty"`
	Skipped    *bool   `json:"skipped"`
	Truncated  *bool   `json:"truncated"`
	LogExpired *bool   `json:"log_expired"`
	LogBase64  *string `json:"log_base64,omitempty"`
}

func (r sessionResult) finished() bool {
	return r.State == "succeeded" || r.State == "failed" || r.State == "cancelled"
}

// Mirror the guest's command receipt contract. Unknown means the rental
// ended without a final receipt. It cannot certify success or an empty log.
func (r sessionResult) valid(rental, id string) bool {
	if r.RentalID != rental || r.ID != id || r.Skipped == nil || r.Truncated == nil || r.LogExpired == nil || r.LogBase64 == nil {
		return false
	}
	if *r.LogExpired && *r.LogBase64 != "" || *r.Skipped && (r.State != "cancelled" || *r.LogBase64 != "") || *r.Truncated && r.ExitCode == nil {
		return false
	}
	switch r.State {
	case "queued", "sent", "running", "unknown":
		return r.Reason == "" && r.ExitCode == nil && !*r.LogExpired && *r.LogBase64 == ""
	case "cancelled":
		return r.Reason == "" && r.ExitCode == nil
	case "failed":
		if r.ExitCode == nil {
			return r.Reason == "time_limit" || r.Reason == "memory_limit" || r.Reason == "deadline"
		}
		return r.Reason == "" && *r.ExitCode >= -64 && *r.ExitCode <= 255 && *r.ExitCode != 0
	case "succeeded":
		return r.Reason == "" && r.ExitCode != nil && *r.ExitCode == 0
	}
	return false
}

func (g gpuCommands) sessionResultCommand() *cobra.Command {
	var id, out string
	var wait bool
	var timeout time.Duration
	cmd := g.command("result RENTAL_ID", "Check a command and optionally save its untrusted log", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !validGPUID(id) {
			return gpuInvalid("set --id to the command UUID used with exec")
		}
		if timeout <= 0 || !wait && c.Flags().Changed("timeout") {
			return gpuInvalid("use --wait with a positive local --timeout")
		}
		if c.Flags().Changed("out") && (out == "" || out == "-") {
			return gpuInvalid("--out must name a new private file")
		}
		rental, command := strings.ToLower(args[0]), strings.ToLower(id)
		var result sessionResult
		poll := func(ctx context.Context) (bool, error) {
			var next sessionResult
			if err := a.client.GPU(ctx, http.MethodGet, gpuSessionPath+"/"+rental+"/commands/"+command, nil, &next); err != nil {
				return false, err
			}
			if !next.valid(rental, command) {
				return false, machineInvalid()
			}
			result = next
			return next.finished() || next.State == "unknown", nil
		}
		if wait {
			ctx, cancel := context.WithTimeout(c.Context(), timeout)
			defer cancel()
			if err := pollSession(ctx, rental, 5*time.Second, poll); err != nil {
				return err
			}
		} else if _, err := poll(c.Context()); err != nil {
			return err
		}
		return result.show(a.p, out)
	})
	cmd.Flags().StringVar(&id, "id", "", "required command UUID from exec")
	cmd.Flags().BoolVar(&wait, "wait", false, "poll until a final result or an unknown outcome")
	cmd.Flags().DurationVar(&timeout, "timeout", 9*time.Hour, "local limit for --wait, for example 30m")
	cmd.Flags().StringVar(&out, "out", "", "save the log as raw bytes in a new private file")
	cmd.Long = `Read the command state without changing the rental. Check state and exit_code
even on a successful query. Ending a local wait leaves the command running.
An unknown state means the outcome is uncertain. Check your files before
submitting further commands. The first 256 KiB of output may be available.
Treat logs as untrusted. Use --json to access log_base64 or --out to save
raw bytes to a new private file and omit the log from JSON.`
	return cmd
}

func (r sessionResult) show(p *Printer, out string) error {
	encoded := *r.LogBase64
	if len(encoded) > base64.StdEncoding.EncodedLen(sessionLogLimit) {
		return machineInvalid()
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	defer clear(raw)
	if err != nil || len(raw) > sessionLogLimit || base64.StdEncoding.EncodeToString(raw) != encoded {
		return machineInvalid()
	}
	if out != "" {
		if !r.finished() || *r.LogExpired {
			return gpuProblem("log_unavailable", "a retained final log is required for --out. Check result without --out for the current state", nil)
		}
		if err := gpuSave(out, func(f *os.File) error { _, err := f.Write(raw); return err }); err != nil {
			return err
		}
		r.LogBase64 = nil
	}
	if p.JSONMode() {
		return p.JSON(r)
	}
	p.Line(fmt.Sprintf("Command %s  %s", r.ID, r.State))
	if r.ExitCode != nil {
		p.Note("Exit code %d.", *r.ExitCode)
	}
	if r.Reason != "" {
		p.Note("Reason %s.", r.Reason)
	}
	if *r.Skipped {
		p.Note("Cancelled before execution.")
	}
	if *r.Truncated {
		p.Warn("The retained log is truncated.")
	}
	switch {
	case r.State == "unknown":
		p.Warn("Outcome uncertain. Check your files before submitting further commands.")
	case *r.LogExpired:
		p.Note("The log is no longer available.")
	case out != "":
		p.Note("Saved %d untrusted bytes to the requested file.", len(raw))
	case r.finished():
		p.Note("Use --out to save %d untrusted bytes.", len(raw))
	}
	return nil
}
