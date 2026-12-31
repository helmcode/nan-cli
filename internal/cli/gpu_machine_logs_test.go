package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

// A follow of a rental that has not started yet must wait instead of
// reporting final logs, then stop once the machine can no longer append.
func TestGPUMachineLogsFollowWaitsForStartup(t *testing.T) {
	states := []string{"queued", "provisioning", "stopped"}
	status := 0
	calls := 0
	var sent int64
	var waited []string
	var out bytes.Buffer
	err := followMachineLogs(t.Context(), machineLogFollow{
		Interval: time.Millisecond,
		Poll: func(context.Context) (machineLogChunk, error) {
			calls++
			switch calls {
			case 3, 4:
				data := []byte(fmt.Sprintf("step%d\n", calls))
				chunk := machineLogChunk{Offset: sent, Data: data}
				sent += int64(len(data))
				return chunk, nil
			}
			return machineLogChunk{}, gpuProblem("machine_not_ready", "not ready", nil)
		},
		Status: func(context.Context) (string, error) {
			if status >= len(states) {
				return "", errors.New("unexpected status read")
			}
			state := states[status]
			status++
			return state, nil
		},
		Waiting: func(state string) { waited = append(waited, state) },
		Emit: func(chunk machineLogChunk) error {
			_, _ = out.Write(chunk.Data)
			return nil
		},
	})
	if !errors.Is(err, errMachineLogsDone) {
		t.Fatalf("expected a clean stop once the machine stopped: %v", err)
	}
	if calls != 5 || status != 3 {
		t.Fatalf("polls %d status reads %d", calls, status)
	}
	if fmt.Sprint(waited) != "[queued]" {
		t.Fatalf("expected one startup note, got %v", waited)
	}
	if out.String() != "step3\nstep4\n" {
		t.Fatalf("captured %q", out.String())
	}
}

// A transient 429 or 503 must not end a follow, and any successful poll
// resets the consecutive failure count.
func TestGPUMachineLogsFollowRetriesTransient(t *testing.T) {
	var calls int
	var sent int64
	var out bytes.Buffer
	transient := func(status int) error { return &api.Error{Status: status, GPUCode: "unavailable"} }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := followMachineLogs(ctx, machineLogFollow{
		Interval: time.Millisecond,
		Poll: func(context.Context) (machineLogChunk, error) {
			calls++
			switch calls {
			case 1, 2, 4, 5, 6, 8:
				return machineLogChunk{}, transient(http.StatusServiceUnavailable)
			case 10:
				cancel()
				return machineLogChunk{}, nil
			}
			data := []byte(fmt.Sprint(calls))
			chunk := machineLogChunk{Offset: sent, Data: data}
			sent += int64(len(data))
			return chunk, nil
		},
		Status:  func(context.Context) (string, error) { return "ready", nil },
		Waiting: func(string) {},
		Emit: func(chunk machineLogChunk) error {
			_, _ = out.Write(chunk.Data)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("a retryable failure ended the follow: %v", err)
	}
	if calls != 10 {
		t.Fatalf("expected every poll to reach 10, got %d", calls)
	}
	if out.String() != "379" {
		t.Fatalf("captured %q", out.String())
	}
}

// Three consecutive failures are reported instead of retried forever.
func TestGPUMachineLogsFollowGivesUp(t *testing.T) {
	var calls int
	err := followMachineLogs(t.Context(), machineLogFollow{
		Interval: time.Millisecond,
		Poll: func(context.Context) (machineLogChunk, error) {
			calls++
			if calls == 1 {
				return machineLogChunk{Offset: 0, Data: []byte("a")}, nil
			}
			return machineLogChunk{}, &api.Error{Status: http.StatusTooManyRequests, GPUCode: "rate_limited"}
		},
		Status:  func(context.Context) (string, error) { return "ready", nil },
		Waiting: func(string) {},
		Emit:    func(machineLogChunk) error { return nil },
	})
	if err == nil || gpuFailure(err).Status != http.StatusTooManyRequests {
		t.Fatalf("expected the last failure to be reported: %v", err)
	}
	if calls != 5 {
		t.Fatalf("expected one success and four failures, got %d polls", calls)
	}
}

// --out must keep the bytes already verified when a later poll fails.
func TestGPUMachineLogsOutKeepsPartialFollow(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "logs")
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/logs") && calls.Add(1) == 1 {
			_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("kept\n")))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}, "machines", "logs", gpuID, "--follow", "--interval", "2", "--out", outPath)
	if err == nil {
		t.Fatalf("expected the permanent failure to be reported: %s", out)
	}
	if !strings.Contains(out, "Kept 5 verified log bytes in --out before the failure") {
		t.Errorf("partial output not reported: %q", out)
	}
	saved, readErr := os.ReadFile(outPath)
	if readErr != nil || string(saved) != "kept\n" {
		t.Fatalf("saved %q %v", saved, readErr)
	}
}

// Ctrl+C during a follow saves what was captured instead of nothing.
func TestGPUMachineLogsOutKeepsInterruptedFollow(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "logs")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	out, err := runGPUContext(ctx, t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("kept\n")))
	}, "machines", "logs", gpuID, "--follow", "--interval", "2", "--out", outPath)
	if err != nil || !strings.Contains(out, "Saved 5 verified log bytes") {
		t.Fatalf("interrupted follow %q %v", out, err)
	}
	saved, readErr := os.ReadFile(outPath)
	if readErr != nil || string(saved) != "kept\n" {
		t.Fatalf("saved %q %v", saved, readErr)
	}
}

func TestGPUMachineLogText(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"crlf", "one\r\ntwo\r\n", "one\ntwo\n"},
		{"progress", "10%\r20%\r100%", "10%\n20%\n100%"},
		{"escape", "red\x1b[31m\n", "red\n"},
		{"plain", "one\ntwo", "one\ntwo"},
	} {
		if got := machineLogText([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestGPUMachineLogCarry(t *testing.T) {
	var pending []byte
	if got := machineLogCarry(&pending, []byte("caf\xc3")); string(got) != "caf" || len(pending) != 1 {
		t.Fatalf("split two-byte rune: %q %q", got, pending)
	}
	if got := machineLogCarry(&pending, []byte("\xa9 ok\n")); string(got) != "é ok\n" || len(pending) != 0 {
		t.Fatalf("completed two-byte rune: %q %q", got, pending)
	}
	if got := machineLogCarry(&pending, []byte("ascii\n")); string(got) != "ascii\n" || len(pending) != 0 {
		t.Fatalf("ascii must never wait: %q %q", got, pending)
	}
	if got := machineLogCarry(&pending, []byte("x\xf0\x9f")); string(got) != "x" || len(pending) != 2 {
		t.Fatalf("split four-byte rune: %q %q", got, pending)
	}
	if got := machineLogCarry(&pending, []byte("\x98\x80y")); string(got) != "😀y" || len(pending) != 0 {
		t.Fatalf("completed four-byte rune: %q %q", got, pending)
	}
}

// Sanitized text keeps a character whole across polls and starts progress
// updates on their own lines.
func TestGPUMachineLogsFollowNeutralizesLineEndings(t *testing.T) {
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/logs") {
			_, _ = io.WriteString(w, strings.Replace(machineJSON, `"status":"ready"`, `"status":"stopped"`, 1))
			return
		}
		switch calls.Add(1) {
		case 1:
			_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("caf\xc3")))
		case 2:
			// The ring buffer keeps its offset until it wraps, so the second
			// snapshot repeats the earlier bytes and appends the completion.
			_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("caf\xc3\xa9\r\n10%\r100%")))
		default:
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"machine_not_ready"}`)
		}
	}, "machines", "logs", gpuID, "--follow", "--interval", "2")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"café", "10%\n100%"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "\uFFFD") || strings.Contains(out, "\r") {
		t.Errorf("split character or carriage return in %q", out)
	}
}

// --out keeps raw bytes: no normalization and no carry between polls.
func TestGPUMachineLogsOutKeepsRawBytes(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "logs")
	data := []byte("one\r\ntwo\rthree\n")
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, logReply(gpuID, 0, data))
	}, "machines", "logs", gpuID, "--out", outPath)
	if err != nil || strings.Contains(out, "one") {
		t.Fatalf("out %q %v", out, err)
	}
	if saved, err := os.ReadFile(outPath); err != nil || !bytes.Equal(saved, data) {
		t.Fatalf("saved %q %v", saved, err)
	}
}
