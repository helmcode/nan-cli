package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

type workspaceCreateOptions struct {
	workspaceOptions
	key, model, agents string
	keyless            bool
}

func workspaceCreate(get func() *app) *cobra.Command {
	var o workspaceCreateOptions
	c := &cobra.Command{
		Use: "create NAME", Short: "Create a workspace with your SSH public key and selected agents",
		Long: `Provide one OpenSSH public key file (checked with ssh-keygen) and a model
ID from your NaN plan. Use --keyless only for compute-only accounts.
NaN chooses the largest available paid slot first, then the included
workspace if eligible. Preview the current allocation with --dry-run.
This does not reserve a slot or buy one. Availability can change.`,
		Example: `  nan workspaces create dev --ssh-key ~/.ssh/id_ed25519.pub --model MODEL_ID --dry-run
  nan workspaces create dev --ssh-key ~/.ssh/id_ed25519.pub --model MODEL_ID --agent pi,hermes
  nan workspaces create worker --ssh-key ./worker.pub --keyless --yes --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return o.run(cmd.Context(), get(), args[0]) },
	}
	f := c.Flags()
	o.bind(c)
	f.StringVar(&o.key, "ssh-key", "", "Path to one OpenSSH public key file (required)")
	f.StringVar(&o.model, "model", "", "NaN model ID for the selected agents")
	f.StringVar(&o.agents, "agent", "pi", "pi, pi_gentle or hermes (combine Pi and Hermes with a comma)")
	f.BoolVar(&o.keyless, "keyless", false, "Omit the model for a compute-only account")
	return c
}

var workspaceModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

func (o workspaceCreateOptions) run(ctx context.Context, a *app, name string) error {
	if err := cloudSession(a); err != nil {
		return err
	}
	if !api.ValidWorkspaceName(name) {
		return usageErrorf("use 1-20 lowercase letters, digits or hyphens starting with a letter or digit")
	}
	if o.keyless && o.model != "" || !o.keyless && !workspaceModel.MatchString(o.model) {
		return usageErrorf("provide --model MODEL_ID or --keyless for a compute-only account")
	}
	req := api.CreateWorkspace{Name: name, Configs: make(map[string]api.WorkspaceAgent)}
	for agent := range strings.SplitSeq(o.agents, ",") {
		gentle := agent == "pi_gentle"
		if gentle {
			agent = "pi"
		}
		if agent != "pi" && agent != "hermes" {
			return usageErrorf("choose pi, pi_gentle or hermes with --agent")
		}
		if _, ok := req.Configs[agent]; ok {
			return usageErrorf("select each agent once, choosing either pi or pi_gentle")
		}
		req.Agents = append(req.Agents, agent)
		req.Configs[agent] = api.WorkspaceAgent{Model: o.model, GentleShell: gentle}
	}
	key, fingerprint, err := workspacePublicKey(ctx, o.key)
	if err != nil {
		return err
	}
	req.PublicKey = key
	allocation, err := a.client.WorkspacePreview(ctx)
	if err != nil {
		return err
	}
	model := o.model
	if o.keyless {
		model = "no model"
	}
	action := fmt.Sprintf("Create %s using %s (%s), %s, %s and SSH key %s", name, allocation.Tier, allocation.Source, o.agents, model, fingerprint)
	if o.dry {
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"dry_run": true, "name": name, "allocation": allocation, "agent_selection": req.Agents, "agent_configs": req.Configs, "ssh_fingerprint": fingerprint})
		}
		a.p.Line("Preview: " + action + ". No slot reserved.")
		return nil
	}
	if err := cloudConfirm(a, o.yes, action+"?"); err != nil {
		return err
	}
	ws, err := a.client.CreateWorkspace(ctx, req)
	if err != nil {
		return err
	}
	return printWorkspace(a.p, ws)
}

var (
	workspaceKeyLine     = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh.com|sk-ecdsa-sha2-nistp256@openssh.com) ([A-Za-z0-9+/]+={0,2})( [^\x00-\x1f\x7f]*)?$`)
	workspaceFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

// Send only a validated public record. The local comment can identify the
// user or the machine and is not needed to authorize the key.
func workspacePublicKey(ctx context.Context, file string) (string, string, error) {
	data, err := readGPURegularFile(file, 16<<10)
	if err != nil {
		return "", "", usageErrorf("--ssh-key requires a readable regular file with one SSH public key")
	}
	line := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	parts := workspaceKeyLine.FindStringSubmatch(line)
	if parts == nil {
		return "", "", usageErrorf("use a single OpenSSH public key (.pub), never a private key or authorized_keys options")
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(parts[3]); err != nil {
		return "", "", usageErrorf("invalid SSH public key encoding")
	}
	key := parts[1] + " " + parts[3]
	limited, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(limited, "ssh-keygen", "-l", "-E", "sha256", "-f", "-")
	cmd.Stdin = strings.NewReader(key + "\n")
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", "", errors.New("install OpenSSH to validate the public key with ssh-keygen")
	}
	fields := strings.Fields(string(out))
	if err != nil || len(fields) < 2 || !workspaceFingerprint.MatchString(fields[1]) {
		return "", "", errors.New("ssh-keygen could not verify the public key, check your .pub file")
	}
	return key, fields[1], nil
}
