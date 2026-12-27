# Manage workspaces

A workspace is a remote machine for your tools and agents. With a saved
session from `nan auth login`, list your workspaces and inspect one by its
exact name or UUID. Use the UUID if the name is ambiguous.

```bash
nan workspaces ls
nan workspaces show dev --json
```

The default account is the one signed in, even with `NAN_TOKEN` set.
Only `ls` and `show` also accept `--use-token` to read `NAN_TOKEN`, or
`--token-file PATH` for a file only you can read. Use a platform token
with `workspaces:read` or a member API key. Keep credentials out of
command arguments and logs.

## Create a workspace

Use your own OpenSSH public key file and replace `MODEL_ID` with a model
available on your plan. Names are 1–20 lowercase letters, digits or hyphens
and start with a letter or digit.

```bash
nan workspaces create dev --ssh-key ~/.ssh/id_ed25519.pub --model MODEL_ID --dry-run
nan workspaces create dev --ssh-key ~/.ssh/id_ed25519.pub --model MODEL_ID
nan workspaces show dev
```

The CLI checks one public key using `ssh-keygen`, drops its comment and
shows its fingerprint. Never supply a private key. The default agent is
Pi. Use `--agent pi_gentle` for Pi with Gentle Shell, `--agent hermes`
for Hermes, or `--agent pi,hermes` to install both with the same model.
For a compute-only account, replace `--model MODEL_ID` with `--keyless`.
You still need your SSH public key.

NaN selects the largest available paid slot you already have, then the
included workspace if eligible. The preview checks the current allocation.
It does not buy or reserve a slot. The platform checks availability again
on submission and validates the model and key then. If the connection
drops, check `nan workspaces ls` before retrying.

## Connect and run commands

Wait for the workspace to reach `running`. The CLI uses local OpenSSH
with your SSH configuration and the key matching a registered public key.
Verify the host fingerprint before trusting it on your first connection.

```bash
nan workspaces ssh dev --dry-run
nan workspaces ssh dev
nan workspaces exec dev -- "git status"
nan workspaces exec dev --yes --json -- git log -1
nan workspaces logs dev
```

Interactive SSH requires a terminal. With `--json` or `--dry-run`, the SSH
command prints connection details and opens no connection. SSH uses
`ssh.nan.builders` on port 30222. Agent, X11 and port forwarding are disabled.

For `exec`, put CLI options before `--`. One argument after it is shell code
on the workspace and cannot start with a hyphen. Multiple arguments
are quoted individually. Never pass
secrets in a command line. A preview identifies the destination without
printing the supplied command. Execution requires a trusted host and a key
that works without prompting. Standard input is closed.

The CLI collects up to 4 MiB each of standard output and standard error,
then exits with the SSH exit code. Code 255 can also indicate a connection
failure. JSON output includes `exit_code`, `stdout`, `stderr` and `truncated`.
Treat command output and logs as potentially sensitive. `logs` follows
system output until the stream ends or you press Ctrl-C. With `--json`
it emits one JSON Lines record per chunk with a `message` field.

## Restart and remove

```bash
nan workspaces restart dev --dry-run
nan workspaces rm dev --dry-run --json
```

Restart interrupts running processes. **Deleting a workspace permanently
removes its data and backups, cancels runs and disables its automations.**
Copy out anything you need first. Review any paid slot separately in the
portal.

Creation, restart, removal and remote execution accept `--dry-run`.
Previews can read account state. To proceed, omit that flag and confirm at
the prompt. With `--json` or outside an interactive terminal, explicitly
pass `--yes` after reviewing the target. For automation, prefer the UUID.
