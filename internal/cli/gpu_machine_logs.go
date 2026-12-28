package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

const machineLogLimit = 64 << 10

// A snapshot holds at most the last 64 KiB of ordinary stdout. The offset is
// the absolute position of its first byte, so successive polls can send only
// what is new even after the ring buffer starts discarding old bytes.
type machineLogTail struct {
	MachineID string  `json:"machine_id"`
	Offset    *int64  `json:"offset"`
	Data      *string `json:"data_base64"`
	SHA256    string  `json:"sha256"`
}

type machineLogChunk struct {
	SHA256  string
	Data    []byte
	Skipped int64
	Offset  int64
}

var errMachineLogsDone = errors.New("machine logs finished")

func machineLogSnapshot(ctx context.Context, a *app, id string) (machineLogChunk, error) {
	var tail machineLogTail
	if err := a.client.GPU(ctx, http.MethodGet, machinePath+"/"+id+"/logs", nil, &tail); err != nil {
		if errors.Is(err, api.ErrInvalidGPUResponse) {
			return machineLogChunk{}, gpuProblem("invalid_response", "could not verify the machine log metadata", nil)
		}
		return machineLogChunk{}, err
	}
	invalid := gpuProblem("invalid_response", "could not verify the machine log metadata", nil)
	if tail.MachineID != id || tail.Offset == nil || *tail.Offset < 0 || *tail.Offset > math.MaxInt64-machineLogLimit || tail.Data == nil ||
		!gpuIsolatedSHA.MatchString(tail.SHA256) || len(*tail.Data) > base64.StdEncoding.EncodedLen(machineLogLimit) {
		return machineLogChunk{}, invalid
	}
	data, err := base64.StdEncoding.DecodeString(*tail.Data)
	if err != nil || len(data) > machineLogLimit || base64.StdEncoding.EncodeToString(data) != *tail.Data {
		return machineLogChunk{}, invalid
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != tail.SHA256 {
		return machineLogChunk{}, invalid
	}
	// A nonzero offset means 64 KiB were already discarded, so the snapshot
	// must be full. Anything shorter would silently lose bytes.
	if *tail.Offset > 0 && len(data) != machineLogLimit {
		return machineLogChunk{}, invalid
	}
	return machineLogChunk{Offset: *tail.Offset, Data: data, SHA256: tail.SHA256}, nil
}

// machineLogDelta returns the bytes appended since the previous snapshot and
// how many bytes the server had already discarded. The offset advances
// monotonically; an offset past the previous end is a gap and an offset
// behind it is a partial overlap.
func machineLogDelta(next *int64, started *bool, offset int64, data []byte) (int64, []byte) {
	if !*started {
		*started = true
		*next = offset + int64(len(data))
		// A nonzero offset on the first snapshot means the ring buffer
		// already discarded earlier bytes.
		return offset, data
	}
	start := *next - offset
	if start < 0 {
		*next = offset + int64(len(data))
		return -start, data
	}
	if start >= int64(len(data)) {
		*next = max(*next, offset+int64(len(data)))
		return 0, nil
	}
	*next = offset + int64(len(data))
	return 0, data[start:]
}

func followMachineLogs(ctx context.Context, interval time.Duration, poll func(context.Context) (machineLogChunk, error), emit func(machineLogChunk) error) error {
	var next int64
	var started bool
	for {
		chunk, err := poll(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if gpuFailure(err).Code == "machine_not_ready" {
				return errMachineLogsDone
			}
			return err
		}
		skipped, data := machineLogDelta(&next, &started, chunk.Offset, chunk.Data)
		chunk.Skipped = skipped
		chunk.Data = data
		if err := emit(chunk); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func (g gpuCommands) machineLogs() *cobra.Command {
	var out string
	var follow bool
	var interval int
	cmd := g.command("logs MACHINE_ID", "Show or save verified machine stdout", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if interval < 2 {
			return gpuInvalid("set --interval to at least 2 seconds")
		}
		id := args[0]
		var total int
		emit := func(chunk machineLogChunk) error {
			if chunk.Skipped > 0 && !a.p.JSONMode() {
				a.p.Line(fmt.Sprintf("[... %d bytes skipped ...]", chunk.Skipped))
			}
			if a.p.JSONMode() {
				return a.p.JSON(map[string]any{
					"machine_id": id, "offset": chunk.Offset, "output_bytes": len(chunk.Data),
					"skipped_bytes": chunk.Skipped, "sha256": chunk.SHA256,
				})
			}
			if len(chunk.Data) == 0 {
				return nil
			}
			total += len(chunk.Data)
			a.p.Block(runs.Sanitize(string(chunk.Data)))
			if !follow && chunk.Data[len(chunk.Data)-1] != '\n' {
				a.p.Blank()
			}
			return nil
		}
		if out == "" {
			poll := func(ctx context.Context) (machineLogChunk, error) { return machineLogSnapshot(ctx, a, id) }
			if !follow {
				chunk, err := poll(c.Context())
				if err != nil {
					return err
				}
				return emit(chunk)
			}
			err := followMachineLogs(c.Context(), time.Duration(interval)*time.Second, poll, emit)
			if errors.Is(err, errMachineLogsDone) {
				if !a.p.JSONMode() {
					a.p.Note("Machine %s is no longer ready. Logs are final.", id)
				}
				return nil
			}
			return err
		}
		err := gpuSave(out, func(f *os.File) error {
			if err := f.Chmod(0o600); err != nil {
				return gpuProblem("logs_not_saved", "could not save the logs to the requested new file", nil)
			}
			write := func(chunk machineLogChunk) error {
				if chunk.Skipped > 0 && !a.p.JSONMode() {
					a.p.Line(fmt.Sprintf("[... %d bytes skipped ...]", chunk.Skipped))
				}
				if len(chunk.Data) > 0 {
					n, err := f.Write(chunk.Data)
					if err != nil || n != len(chunk.Data) {
						return gpuProblem("logs_not_saved", "could not save the logs to the requested new file", nil)
					}
					total += n
				}
				if a.p.JSONMode() {
					return a.p.JSON(map[string]any{
						"machine_id": id, "offset": chunk.Offset, "output_bytes": len(chunk.Data),
						"skipped_bytes": chunk.Skipped, "sha256": chunk.SHA256,
					})
				}
				return nil
			}
			poll := func(ctx context.Context) (machineLogChunk, error) { return machineLogSnapshot(ctx, a, id) }
			if !follow {
				chunk, err := poll(c.Context())
				if err != nil {
					return err
				}
				return write(chunk)
			}
			err := followMachineLogs(c.Context(), time.Duration(interval)*time.Second, poll, write)
			if errors.Is(err, errMachineLogsDone) {
				if !a.p.JSONMode() {
					a.p.Note("Machine %s is no longer ready. Logs are final.", id)
				}
				return nil
			}
			return err
		})
		if err != nil {
			return err
		}
		if !a.p.JSONMode() {
			a.p.Success("Saved %d verified log bytes from machine %s", total, id)
			a.p.Note("Treat the saved file as untrusted bytes. It was not executed or printed.")
		}
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "save the raw verified bytes to a new private file instead of printing them")
	cmd.Flags().BoolVar(&follow, "follow", false, "poll for new bytes until the machine leaves ready or Ctrl+C")
	cmd.Flags().IntVar(&interval, "interval", 5, "seconds between --follow polls (at least 2)")
	cmd.Long = `Read up to the last 65536 bytes of ordinary stdout from one machine.
An empty snapshot is valid. The CLI verifies the machine UUID, byte offset,
canonical base64, size and lowercase SHA-256 digest before using any bytes.
Without --out, control sequences and invalid UTF-8 are sanitized before
printing. With --out, the raw verified bytes go to a new private file (0600)
and are never printed. --follow polls every --interval seconds and prints
only newly appended bytes; when the ring buffer discards data it prints a
[... N bytes skipped ...] marker. Follow stops cleanly when the machine leaves
ready (409 machine_not_ready) or on Ctrl+C. With --json, each snapshot emits
machine_id, offset, output_bytes, skipped_bytes and sha256 instead of data.`
	cmd.Example = "  nan gpu machines logs MACHINE_ID --follow\n  nan gpu machines logs MACHINE_ID --out logs.untrusted --json"
	return cmd
}
