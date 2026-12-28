//go:build unix

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestUnrealHangup(t *testing.T) {
	// Deliver SIGHUP only to a disposable child test runner.
	if path := os.Getenv("NAN_TEST_HUP_MARKER"); path != "" {
		if os.Getenv("NAN_TEST_NOHUP") == "1" {
			signal.Ignore(syscall.SIGHUP)
			err := runUnrealEditor(t.Context(), []string{"/bin/sh", "-c", `kill -HUP "$PPID"; sleep 0.3`}, 5*time.Second)
			if err != nil {
				t.Fatalf("nohup interrupted: %v", err)
			}
			return
		}
		signal.Reset(syscall.SIGHUP)
		err := runUnrealEditor(t.Context(), []string{"/bin/sh", "-c", `kill -HUP "$PPID"; sleep 1; : > "$1"`, "fixture", path}, 5*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected hangup cancellation, got %v", err)
		}
		return
	}
	name := filepath.Join(t.TempDir(), "orphan")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestUnrealHangup$")
	cmd.Env = append(os.Environ(), "NAN_TEST_HUP_MARKER="+name)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v %s", err, b)
	}
	cmd = exec.CommandContext(t.Context(), exe, "-test.run=^TestUnrealHangup$")
	cmd.Env = append(os.Environ(), "NAN_TEST_HUP_MARKER="+name, "NAN_TEST_NOHUP=1")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v %s", err, b)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Error("editor still running after hangup")
	}
}
