package cli

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const sessionSnapshotPath = machinePath + "/session-snapshots"

// Only these fields can reach the terminal or JSON. Version identifies a
// publication, even when two snapshots have identical file contents.
type sessionSnapshotEntry struct {
	SessionID string `json:"session_id"`
	Version   string `json:"version"`
	Bytes     int64  `json:"bytes"`
	ExpiresAt string `json:"expires_at"`
	Removable *bool  `json:"removable"`
}

func validSnapshotRef(id, version string) bool {
	return validGPUID(id) && strings.ToLower(id) == id && gpuIsolatedSHA.MatchString(version)
}

func (g gpuCommands) sessionExpiry() []*cobra.Command {
	list := g.command("snapshots", "List your latest unexpired session snapshots without renting a GPU", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var reply struct {
			Snapshots []sessionSnapshotEntry `json:"snapshots"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, sessionSnapshotPath, nil, &reply); err != nil {
			return err
		}
		if reply.Snapshots == nil || len(reply.Snapshots) > 128 {
			return machineInvalid()
		}
		seen := make(map[string]bool, len(reply.Snapshots))
		for _, s := range reply.Snapshots {
			if !validSnapshotRef(s.SessionID, s.Version) || seen[s.SessionID] || s.Bytes <= 0 || s.Bytes > machineMaxCheckpoint || !machineOptionalTime(&s.ExpiresAt) || s.Removable == nil {
				return machineInvalid()
			}
			seen[s.SessionID] = true
		}
		if a.p.JSONMode() {
			return a.p.JSON(reply)
		}
		if len(reply.Snapshots) == 0 {
			a.p.Note("No unexpired session snapshots.")
		}
		for _, s := range reply.Snapshots {
			status := "awaiting rental settlement"
			if *s.Removable {
				status = "removable"
			}
			a.p.Line(fmt.Sprintf("Session %s  %d bytes  expires %s  %s", s.SessionID, s.Bytes, s.ExpiresAt, status))
			a.p.Note("Version %s", s.Version)
		}
		return nil
	})

	var confirmations []string
	remove := g.command("delete-snapshot SESSION_ID", "Permanently expire one saved session snapshot after rental settlement", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		id := args[0]
		if len(confirmations) != 1 || !validSnapshotRef(id, confirmations[0]) {
			return gpuInvalid("use the exact lowercase SESSION_ID and --confirm VERSION from nan gpu machines sessions snapshots")
		}
		version := confirmations[0]
		var reply struct {
			SessionID string `json:"session_id"`
			Version   string `json:"version"`
			Bytes     int64  `json:"bytes"`
			Expired   bool   `json:"expired"`
		}
		err := a.client.GPU(c.Context(), http.MethodDelete, sessionSnapshotPath+"/"+id+"/"+version, nil, &reply)
		if err != nil && !gpuOutcomeUnknown(err) {
			return err
		}
		if err != nil || !reply.Expired || reply.SessionID != id || reply.Version != version || reply.Bytes <= 0 || reply.Bytes > machineMaxCheckpoint {
			return gpuProblem("snapshot_delete_outcome_unknown", "Could not confirm snapshot deletion. Check nan gpu machines sessions snapshots before retrying. Do not retry against a different version.", nil)
		}
		if a.p.JSONMode() {
			return a.p.JSON(reply)
		}
		a.p.Success("Expired the snapshot for session %s (%d bytes).", id, reply.Bytes)
		return nil
	})
	remove.Flags().StringArrayVar(&confirmations, "confirm", nil, "required exact `VERSION` from nan gpu machines sessions snapshots")
	remove.Long = `Permanently remove the session's saved copy. You will lose the ability to
download or resume it. Download any files you need first. Use the session ID
and version from nan gpu machines sessions snapshots after settlement.
A new save changes the version even when the files are identical.`
	return []*cobra.Command{list, remove}
}
