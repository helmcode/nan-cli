package cli

import (
	"math"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

const isolatedLogLimit = 64 << 10

type isolatedLogTail struct {
	JobID  string  `json:"job_id"`
	Offset *int64  `json:"offset"`
	Data   *string `json:"data_base64"`
	SHA256 string  `json:"sha256"`
}

func (g gpuCommands) isolatedLogs() *cobra.Command {
	var out string
	cmd := g.command("logs JOB_ID", "Save the latest isolated program stdout to a new private file", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var tail isolatedLogTail
		var size int
		err := gpuSave(out, func(f *os.File) error {
			path := gpuIsolatedListPath + "/" + args[0] + "/logs"
			if err := a.client.GPU(c.Context(), http.MethodGet, path, nil, &tail); err != nil {
				return gpuIsolatedError(err)
			}
			// The root ID can resolve to a replacement with a different job ID.
			if !validGPUID(tail.JobID) || tail.Offset == nil || *tail.Offset < 0 || *tail.Offset > math.MaxInt64-isolatedLogLimit {
				return gpuProblem("invalid_response", "could not verify the isolated log metadata", nil)
			}
			var err error
			size, err = saveIsolatedBytes(f, tail.Data, tail.SHA256, isolatedLogLimit)
			if err == nil && *tail.Offset > 0 && size != isolatedLogLimit {
				return gpuProblem("invalid_response", "could not verify the isolated log range", nil)
			}
			return err
		})
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"job_id": tail.JobID, "offset": *tail.Offset, "output_bytes": size, "sha256": tail.SHA256})
		}
		a.p.Success("Saved %d untrusted stdout bytes from job %s at offset %d", size, tail.JobID, *tail.Offset)
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "required new file for the verified stdout bytes")
	cmd.Long = `Save the last 65536 bytes of ordinary stdout to a new private file (0600).
An empty snapshot is valid. The CLI verifies the job UUID, byte offset,
canonical base64, size and lowercase SHA-256 digest. It never prints or
executes log data or overwrites an existing file. Treat the file as untrusted.
Use the root job ID (program_id in isolated get) to follow replacements,
or a specific rental ID for one VM.
Use --json for job_id, starting byte offset, output_bytes and sha256.
Offsets apply only to the returned job_id and reset on replacement.`
	cmd.Example = "  nan gpu jobs isolated logs JOB_ID --out stdout.untrusted --json"
	return cmd
}
