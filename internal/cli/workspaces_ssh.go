package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/runs"
)

const workspaceGateway = "ssh.nan.builders"

func workspaceConnect(get func() *app, execute bool) *cobra.Command {
	var o workspaceOptions
	c := &cobra.Command{
		Use: "ssh NAME|UUID", Short: "Open an interactive OpenSSH session",
		Long: `Connect with the private key matching a registered workspace public key.
Uses your local OpenSSH client, SSH config and known hosts. With --json
or --dry-run, print connection details without starting SSH.`,
		Args: cobra.ExactArgs(1),
	}
	if execute {
		c.Use = "exec NAME|UUID -- COMMAND [ARG...]"
		c.Short = "Run a remote command using OpenSSH"
		c.Long = `Put CLI flags before --. One string after -- is remote shell code
and cannot start with a hyphen.
Multiple arguments are quoted individually for the remote shell.
Requires a known host and a key usable without prompting. Run nan workspaces
ssh first to establish trust. Standard input is closed. Capture up to 4 MiB
each of stdout and stderr. With --json, include both and the SSH exit code.`
		c.Example = `  nan workspaces exec dev -- "git status"
  nan workspaces exec dev --yes --json -- git log -1`
		c.Args = func(cmd *cobra.Command, args []string) error {
			if cmd.ArgsLenAtDash() != 1 || len(args) < 2 || strings.TrimSpace(args[1]) == "" {
				return usageErrorf("use nan workspaces exec NAME [--yes] -- COMMAND [ARG...]")
			}
			// Some SSH clients parse options after the destination. A single
			// command is the only argument sent without surrounding quotes.
			if len(args) == 2 && strings.HasPrefix(args[1], "-") {
				return usageErrorf("the remote command cannot start with a hyphen")
			}
			return nil
		}
		o.bind(c)
	} else {
		c.Flags().BoolVar(&o.dry, "dry-run", false, "Print the SSH destination without connecting")
	}
	c.RunE = func(cmd *cobra.Command, args []string) error {
		a := get()
		if err := cloudSession(a); err != nil {
			return err
		}
		ws, err := a.client.ResolveWorkspace(cmd.Context(), args[0], false)
		if err != nil {
			return err
		}
		if ws.Status != "running" {
			return errors.New("workspace is not running, check nan workspaces show")
		}
		return o.connect(cmd.Context(), a, ws, args[1:])
	}
	return c
}

func (o workspaceOptions) connect(ctx context.Context, a *app, ws api.Workspace, command []string) error {
	// Never parse or execute an API-provided command. Only the validated
	// workspace UUID varies in the destination. Keep host verification on.
	dest := ws.ID + "@" + workspaceGateway
	args := []string{"-p", "30222", "-oForwardAgent=no", "-oForwardX11=no", "-oClearAllForwardings=yes", "-oControlPath=none", "-oConnectTimeout=20"}
	interactive := len(command) == 0
	if o.dry || interactive && a.p.JSONMode() {
		action := "ssh"
		if !interactive {
			action = "exec"
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"action": action, "dry_run": true, "name": ws.Name, "workspace_uuid": ws.ID, "host": workspaceGateway, "port": 30222})
		}
		a.p.Line("Preview: " + action + " via ssh -p 30222 " + dest + ". No connection opened.")
		return nil
	}
	if interactive {
		if !a.p.Interactive() || !writeStdinTTY() {
			return usageErrorf("ssh needs an interactive terminal, use nan workspaces exec for scripts")
		}
		args = append(args, "--", dest)
		code, err := startWorkspaceSSH(ctx, args, os.Stdin, os.Stdout, os.Stderr)
		return workspaceExit(code, err)
	}
	if err := cloudConfirm(a, o.yes, fmt.Sprintf("Execute the supplied command in %s (%s)?", ws.Name, ws.ID)); err != nil {
		return err
	}
	remote := command[0]
	if len(command) > 1 {
		quoted := make([]string, len(command))
		for i, value := range command {
			quoted[i] = "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
		}
		remote = strings.Join(quoted, " ")
	}
	args = append(args, "-T", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "--", dest, remote)
	var stdout, stderr workspaceOutput
	code, err := startWorkspaceSSH(ctx, args, nil, &stdout, &stderr)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		if err := a.p.JSON(map[string]any{"exit_code": code, "stdout": stdout.String(), "stderr": stderr.String(), "truncated": stdout.truncated || stderr.truncated}); err != nil {
			return err
		}
	} else {
		if _, err := io.WriteString(a.p.out, runs.Sanitize(stdout.String())); err != nil {
			return err
		}
		if _, err := io.WriteString(a.p.errOut, runs.Sanitize(stderr.String())); err != nil {
			return err
		}
		if stdout.truncated || stderr.truncated {
			_, _ = fmt.Fprintln(a.p.errOut, "Output truncated to 4 MiB per stream. Use interactive SSH for larger output.")
		}
	}
	return workspaceExit(code, nil)
}

type workspaceOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *workspaceOutput) String() string { return w.buf.String() }

// Continue draining the process after the capture limit so it can exit.
func (w *workspaceOutput) Write(p []byte) (int, error) {
	n := min(len(p), (4<<20)-w.buf.Len())
	if n < len(p) {
		w.truncated = true
	}
	_, _ = w.buf.Write(p[:n])
	return len(p), nil
}

func workspaceExit(code int, err error) error {
	if err != nil {
		return err
	}
	if code == 255 {
		return exitf(255, "SSH failed or the command exited 255, check nan workspaces ssh and your registered key")
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

var startWorkspaceSSH = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "ssh", args...) //nolint:gosec // G204: fixed SSH client, options and host. Command arguments follow -- and run remotely.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return 1, ctx.Err()
	}
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() > 0 {
		return status.ExitCode(), nil
	}
	if err != nil {
		return 1, errors.New("could not run ssh, check that OpenSSH is installed")
	}
	return 0, nil
}
