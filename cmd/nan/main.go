// Command nan is the nan.builders CLI.
//
// Thin on purpose: wiring and exit codes live here, and everything else lives
// in internal/ where it can be tested without a terminal.
package main

import (
	"context"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"charm.land/fang/v2"
	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/build"
	"github.com/helmcode/nan-cli/internal/cli"
	"github.com/helmcode/nan-cli/internal/telemetry"
)

// signInWait bounds how long exiting waits for a sign-in's telemetry.
const signInWait = 2 * time.Second

func main() {
	// os.Exit does not run deferred functions, so the exit code is decided
	// in run() and spent here.
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	start := time.Now()
	// SIGTERM cancels whatever is in flight. Ctrl-C is deliberately NOT
	// taken here: `nan run` owns it while it follows a run - the first one
	// detaches and leaves the run going, a second cancels it - and a context
	// cancelled underneath it would cut the stream before it could decide.
	// Every other command keeps Ctrl-C's ordinary meaning, and the dashboard
	// reads it as a key.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()

	// Telemetry sends what earlier commands queued beside this one and
	// queues this one's events at the end: the command never waits on it.
	// Shell completion is left out entirely (see completing).
	root := cli.NewRootCmd()
	root.SetArgs(args)
	target, _, _ := root.Find(args)
	report := !completing(args) && !quiet(args) && !preview(target, args) && !cli.LocalOnly(target)
	rec := &telemetry.Recorder{}
	if report {
		rec = telemetry.Start(ctx, start)
	}

	err := fang.Execute(ctx, root,
		fang.WithVersion(build.Version),
		fang.WithColorSchemeFunc(cli.ColorScheme),
		fang.WithErrorHandler(cli.CommandErrorHandler(root, args)),
	)
	cmd, _, findErr := root.Find(args)
	code := 0
	if err != nil {
		code = cli.ExitCode(cmd, err)
		reportError(rec, err, code)
	}
	if findErr != nil {
		cmd = nil // an unknown command is reported as "unknown", not as nan
	}
	if report {
		rec.CommandRun(cli.CommandName(cmd), code, time.Since(start))
		rec.Finish()
	}
	// A sign-in's send is the one telemetry the process waits for, so the
	// install is linked to the member before the shell gets the prompt back.
	// Returns at once when nothing is pending.
	telemetry.Wait(signInWait)
	return code
}

// reportError records the error a command ended with, unless it was silent:
// an error with nothing to print (--detach, a Ctrl-C that left a run going)
// was never shown to the member.
func reportError(rec *telemetry.Recorder, err error, code int) {
	if !cli.Silent(err) {
		rec.ErrorShown(cli.ErrorKind(err, code))
	}
}

// completing reports whether args are a shell asking cobra's hidden
// completion commands for suggestions, which it does on every TAB once the
// member installed `nan completion <shell>`. That is the shell, not the
// member running the CLI, so it is not reported.
func completing(args []string) bool {
	return len(args) > 0 &&
		(args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd)
}

// A resource preview can read live state, but must not enqueue telemetry.
// Cobra has located the target at this point and has not parsed its flags.
func preview(target *cobra.Command, args []string) bool {
	if target == nil || target.Flags().Lookup("dry-run") == nil {
		return false
	}
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, value, explicit := strings.Cut(arg, "=")
		if name == "--dry-run" {
			enabled, _ := strconv.ParseBool(value)
			if !explicit || enabled {
				return true
			}
		}
	}
	return false
}

// valueFlags are the flags on the way to setup and auth that take their
// value as the next argument, so that value is not read as a command or a
// flag.
var valueFlags = map[string]bool{"--key": true, "--tool": true, "--token-file": true}

// quiet reports whether args are a command that must leave nothing behind:
// any help, a `nan setup` preview (--dry-run) or one aimed at a single tool (--tool),
// and `nan auth status --json`. Telemetry starts before the command is
// parsed and writes install_id and its queue, so these are recognised from
// the arguments alone, the way completing is. Targeted setup is left out
// whatever its outcome, because whether it succeeds is not known when
// telemetry starts.
func quiet(args []string) bool {
	var path []string
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			path = append(path, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			path = append(path, a)
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		if !hasValue && valueFlags[name] && i+1 < len(args) {
			i++
			value, hasValue = args[i], true
		}
		if !hasValue {
			value = "true"
		}
		flags[name] = value
	}
	on := func(name string) bool {
		v, ok := flags[name]
		if !ok {
			return false
		}
		b, err := strconv.ParseBool(v)
		return err == nil && b
	}
	switch {
	case on("--help"), on("-h"), len(path) > 0 && path[0] == "help":
		return true
	case len(path) == 1 && path[0] == "setup":
		_, tool := flags["--tool"]
		return tool || on("--dry-run")
	case len(path) == 2 && path[0] == "auth" && path[1] == "status":
		return on("--json")
	}
	return false
}
