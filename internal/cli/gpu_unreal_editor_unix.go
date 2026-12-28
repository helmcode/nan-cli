//go:build unix

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// Pass only the local desktop and system settings needed by the editor.
// In particular, never forward the caller's API keys or session tokens.
func runUnrealEditor(ctx context.Context, argv []string, timeout time.Duration) error {
	// Respect nohup while still cleaning up on ordinary terminal closure.
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(ctx, signals...)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: trusted absolute editor path, validated asset arguments, explicit opt-in.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Dir = filepath.Dir(argv[0])
	cmd.Env = []string{}
	for _, k := range []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "DISPLAY", "XDG_RUNTIME_DIR", "WAYLAND_DISPLAY"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	// Keep arbitrary project logs off both CLI output streams.
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return gpuProblem("editor_timeout", "local editor timed out, check Saved/Logs", ctx.Err())
	}
	if ctx.Err() != nil {
		return gpuProblem("editor_cancelled", "local editor cancelled", ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return gpuProblem("editor_failed", fmt.Sprintf("Unreal Editor exited with code %d. Check the project's Saved/Logs directory", exit.ExitCode()), nil)
	}
	if err != nil {
		return gpuProblem("editor_failed", "cannot start the selected Unreal Editor executable", nil)
	}
	return nil
}
