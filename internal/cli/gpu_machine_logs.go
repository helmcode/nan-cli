package cli

import (
	"bytes"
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
	"unicode/utf8"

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

// A follow reads the log ring buffer until the rental stops. Status tells a
// machine that is still starting apart from one that can no longer serve
// logs, so a queued or provisioning rental is waited for instead of being
// reported as finished.
type machineLogFollow struct {
	Interval time.Duration
	Poll     func(context.Context) (machineLogChunk, error)
	Status   func(context.Context) (string, error)
	Waiting  func(string)
	Emit     func(machineLogChunk) error
}

func followMachineLogs(ctx context.Context, f machineLogFollow) error {
	const maxRetries = 3
	var next int64
	var started, noted bool
	retries := 0
	for {
		chunk, err := f.Poll(ctx)
		if ctx.Err() != nil {
			// Context cancellation ends follow cleanly; err is from the canceled poll.
			return nil //nolint:nilerr
		}
		delay := f.Interval
		if err != nil {
			if gpuFailure(err).Code == "machine_not_ready" {
				state, stateErr := f.Status(ctx)
				if ctx.Err() != nil {
					return nil //nolint:nilerr
				}
				switch {
				case stateErr == nil && (state == "stopping" || state == "stopped" || state == "failed"):
					// The rental can no longer append output.
					return errMachineLogsDone
				case stateErr == nil:
					// queued, provisioning or a ready race: keep polling.
					if !noted {
						f.Waiting(state)
						noted = true
					}
					retries = 0
					if !machineLogSleep(ctx, delay) {
						return nil
					}
					continue
				default:
					err = stateErr
				}
			}
			// A single 429, 503 or dropped connection must not end a follow.
			if !api.MachineReadTransient(err) || retries >= maxRetries {
				return err
			}
			delay = min(delay<<retries, 40*time.Second)
			retries++
		} else {
			retries = 0
			skipped, data := machineLogDelta(&next, &started, chunk.Offset, chunk.Data)
			chunk.Skipped = skipped
			chunk.Data = data
			if err := f.Emit(chunk); err != nil {
				return err
			}
		}
		if !machineLogSleep(ctx, delay) {
			return nil
		}
	}
}

func machineLogSleep(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

// machineLogText normalizes the bare carriage returns that progress bars use
// before sanitizing, so each update starts on its own line.
func machineLogText(data []byte) string {
	if bytes.IndexByte(data, '\r') >= 0 {
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	}
	return runs.Sanitize(string(data))
}

// machineLogCarry holds back up to three trailing bytes of an incomplete
// UTF-8 sequence so the next poll can complete it. Sanitizing would otherwise
// print one replacement character per half of a split character.
func machineLogCarry(pending *[]byte, data []byte) []byte {
	if len(*pending) > 0 {
		data = append(*pending, data...)
		*pending = nil
	}
	for i := len(data) - 1; i >= 0 && len(data)-i <= utf8.UTFMax-1; i-- {
		b := data[i]
		if b < utf8.RuneSelf {
			return data
		}
		if b&0xc0 == 0x80 {
			continue
		}
		size := 0
		switch {
		case b&0xf8 == 0xf0:
			size = 4
		case b&0xf0 == 0xe0:
			size = 3
		case b&0xe0 == 0xc0:
			size = 2
		}
		if size == 0 || len(data)-i >= size {
			return data
		}
		*pending = append([]byte(nil), data[i:]...)
		return data[:i]
	}
	return data
}

func (g gpuCommands) machineLogs() *cobra.Command {
	var out string
	var follow bool
	var interval int
	cmd := g.command("logs MACHINE_ID", "Show or save verified machine output", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if interval < 2 {
			return gpuInvalid("set --interval to at least 2 seconds")
		}
		id := args[0]
		var total int
		var pending []byte
		// snapshot reports what one verified read contains. It never prints
		// the bytes themselves, so both output modes share it.
		snapshot := func(chunk machineLogChunk) error {
			if chunk.Skipped > 0 && !a.p.JSONMode() {
				a.p.Line(fmt.Sprintf("[... %d bytes skipped ...]", chunk.Skipped))
			}
			if !a.p.JSONMode() {
				return nil
			}
			return a.p.JSON(map[string]any{
				"machine_id": id, "offset": chunk.Offset, "output_bytes": len(chunk.Data),
				"skipped_bytes": chunk.Skipped, "sha256": chunk.SHA256,
			})
		}
		status := func(ctx context.Context) (string, error) {
			m, err := machineRead(ctx, a, id, false)
			return m.Status, err
		}
		waiting := func(state string) {
			if !a.p.JSONMode() {
				a.p.Note("Waiting for machine to become ready. Current status: %s. Ctrl+C ends the local follow only.", state)
			}
		}
		poll := func(ctx context.Context) (machineLogChunk, error) { return machineLogSnapshot(ctx, a, id) }
		followLogs := func(emit func(machineLogChunk) error) error {
			err := followMachineLogs(c.Context(), machineLogFollow{
				Interval: time.Duration(interval) * time.Second,
				Poll:     poll,
				Status:   status,
				Waiting:  waiting,
				Emit:     emit,
			})
			if errors.Is(err, errMachineLogsDone) {
				if !a.p.JSONMode() {
					a.p.Note("Machine %s is no longer ready. Logs are final.", id)
				}
				return nil
			}
			return err
		}
		renderChunk := func(chunk machineLogChunk) error {
			if err := snapshot(chunk); err != nil {
				return err
			}
			if a.p.JSONMode() || len(chunk.Data) == 0 {
				return nil
			}
			data := chunk.Data
			if follow {
				if data = machineLogCarry(&pending, data); len(data) == 0 {
					return nil
				}
			}
			a.p.Block(machineLogText(data))
			if !follow && chunk.Data[len(chunk.Data)-1] != '\n' {
				a.p.Blank()
			}
			return nil
		}
		if out == "" {
			if !follow {
				chunk, err := poll(c.Context())
				if err != nil {
					return err
				}
				return renderChunk(chunk)
			}
			err := followLogs(renderChunk)
			if len(pending) > 0 && !a.p.JSONMode() {
				a.p.Block(machineLogText(pending))
			}
			return err
		}
		var partial bool
		err := gpuSaveKeep(out, func(f *os.File) (bool, error) {
			if err := f.Chmod(0o600); err != nil {
				return false, gpuProblem("logs_not_saved", "could not save the logs to the requested new file", nil)
			}
			write := func(chunk machineLogChunk) error {
				if err := snapshot(chunk); err != nil {
					return err
				}
				if len(chunk.Data) == 0 {
					return nil
				}
				n, err := f.Write(chunk.Data)
				if err != nil || n != len(chunk.Data) {
					return gpuProblem("logs_not_saved", "could not save the logs to the requested new file", nil)
				}
				total += n
				return nil
			}
			if !follow {
				chunk, err := poll(c.Context())
				if err != nil {
					return false, err
				}
				return false, write(chunk)
			}
			if err := followLogs(write); err != nil {
				// Keep the verified bytes already captured instead of deleting
				// hours of output because one later poll failed.
				partial = total > 0
				return partial, err
			}
			return false, nil
		})
		if err != nil {
			if partial {
				a.p.Warn("Kept %d verified log bytes in --out before the failure.", total)
			}
			return err
		}
		if !a.p.JSONMode() {
			a.p.Success("Saved %d verified log bytes from machine %s", total, id)
			a.p.Note("Treat the saved file as untrusted bytes. It was not executed or printed.")
		}
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "save the raw verified bytes to a new private file instead of printing them")
	cmd.Flags().BoolVar(&follow, "follow", false, "poll while the machine starts or runs, until it stops or Ctrl+C")
	cmd.Flags().IntVar(&interval, "interval", 5, "seconds between --follow polls (at least 2)")
	cmd.Long = `Read up to the last 65536 bytes of merged stdout and stderr, including
Python tracebacks, while the machine is ready. Never print secrets or private
values to stdout or stderr: the ring buffer keeps them for the whole rental.
An empty snapshot is valid. The CLI verifies the machine UUID, byte offset,
canonical base64, size and lowercase SHA-256 digest before using any bytes.
Without --out, line endings are normalized, control sequences and invalid
UTF-8 are sanitized before printing. With --out, the raw verified bytes go to
a new private file (0600) and are never printed. --follow polls every
--interval seconds and prints only newly appended bytes; when the ring buffer
discards data it prints a [... N bytes skipped ...] marker. Follow waits while
the machine is queued or provisioning, retries transient read failures up to
three times, and stops cleanly once the rental is stopping, stopped or failed,
or on Ctrl+C. With --follow --out, bytes verified before a permanent failure
or Ctrl+C are kept in the file. With --json, each snapshot emits machine_id,
offset, output_bytes, skipped_bytes and sha256 instead of data.`
	cmd.Example = "  nan gpu machines logs MACHINE_ID --follow\n  nan gpu machines logs MACHINE_ID --out logs.untrusted --json"
	return cmd
}
