# nan

CLI for [nan.builders](https://nan.builders): manage your account, follow your usage and credits, run agents, and configure AI coding tools to use the NaN API.

## Install

```bash
curl -fsSL https://nan.builders/install | bash
```

By default installs to `$HOME/.local/bin`, which is per-user and needs no root. Run as root without `INSTALL_DIR` (`curl ... | sudo bash`), it installs machine-wide to `/usr/local/bin` instead. Override with `INSTALL_DIR`:

```bash
curl -fsSL https://nan.builders/install | INSTALL_DIR="$HOME/.nan/bin" bash
```

If `$HOME/.local/bin` is not already on your `PATH`, the installer adds it to the file a new terminal of your shell reads: `~/.zshrc` (or `$ZDOTDIR/.zshrc`) for zsh, `~/.bash_profile` for bash on macOS and `~/.bashrc` on Linux, `config.fish` for fish, `~/.profile` for anything else. Open a new terminal afterwards.

Installed before with the old default, `/usr/local/bin`? That copy is not removed and may keep running instead of the new one. The installer warns about it; remove it with `sudo rm /usr/local/bin/nan`.

A custom `INSTALL_DIR` is a deliberate choice, so the installer never edits a shell profile for it; if the directory is not on your `PATH`, it prints the line to add yourself. To make `nan` available to every user on the machine, pass the system-wide directory (needs root or sudo):

```bash
curl -fsSL https://nan.builders/install | sudo INSTALL_DIR=/usr/local/bin bash
```

`/usr/local/bin` is already on root's `PATH`, so nothing else is needed.

When it is done, the installer tells nan.builders that nan was installed, so
installs that never sign in are counted. The request carries a random install
id, the version, the OS and the architecture, and nothing else: no user data,
no paths, no hostname. The id is kept in `~/.config/nan/install_id`, so a
reinstall or an update is not counted again, and the CLI's own telemetry (see
[Telemetry](#telemetry)) uses the same one. An id that cannot be kept there is
not sent, and the installer writes none into a home directory it does not
own: under `sudo` with your `$HOME`, it sends only an id already kept there,
so a first install that way is not counted. Under `curl | sudo bash` on Linux,
`$HOME` is usually `/root`, which root owns: the installer then creates the id
there, in root's home, and the CLI you run later as yourself keeps its own id
in yours, so that install may not be linked to your sign-in. It waits two
seconds at most and never fails the install. `NAN_TELEMETRY=0` or
`DO_NOT_TRACK=1` turns it off:

```bash
curl -fsSL https://nan.builders/install | NAN_TELEMETRY=0 bash
```

`sudo` drops variables from your environment, so put it after `sudo`:

```bash
curl -fsSL https://nan.builders/install | sudo NAN_TELEMETRY=0 INSTALL_DIR=/usr/local/bin bash
```

On Windows, from PowerShell:

```powershell
irm https://nan.builders/install.ps1 | iex
```

Same work: latest release, the `.zip` for your architecture, checksum verified,
`nan.exe` into `%LOCALAPPDATA%\Programs\nan` and that directory added to your
user `PATH`. Override with `-InstallDir`:

```powershell
& ([scriptblock]::Create((irm https://nan.builders/install.ps1))) -InstallDir "C:\tools"
```

## Verifying a download

Both installers check the archive against `checksums.txt` from the same
release. That catches a download that arrived damaged; it cannot catch a
release that was published by somebody else, because whoever replaces an
archive can replace the checksum beside it.

Every release is signed with [build provenance](https://docs.github.com/actions/security-guides/using-artifact-attestations-to-establish-provenance-for-builds),
which is not something a release you did not build can carry. If you have the
[GitHub CLI](https://cli.github.com), the installers check it for you, and you
can ask about any archive yourself:

```bash
gh attestation verify nan-cli_v0.2.2_linux_amd64.tar.gz --repo helmcode/nan-cli
```

It answers with the workflow, the repository and the commit the binary was
built from.

## Update

```bash
nan update --check          # show whether a newer stable release exists
nan update                  # install it in place
nan update --check --json   # check from an agent or script
```

Available since 0.2.8. On older versions, run the installer once more.
Check `command -v nan` on macOS and Linux or `Get-Command nan` on Windows
to see which copy runs. Verify its version with `nan --version`. Updating preserves your
login and settings. The command replaces only the executable you launched.
On macOS and Linux, the directory must be writable by you and must not
allow group or public writes. If you own a personal directory that allows
shared writes, remove those permissions (for example, `chmod go-w ~/.local/bin`
for your own private bin directory). For a system install, ask your administrator
to update the existing copy. If you administer a trusted root-owned installation
at `/usr/local/bin/nan` on version 0.2.8 or later, use `sudo /usr/local/bin/nan update`.

To install a personal copy, run `curl -fsSL https://nan.builders/install | bash`.
Put `$HOME/.local/bin` before the old directory on PATH. In Bash or Zsh, run
`export PATH="$HOME/.local/bin:$PATH"` and keep that order in your shell
profile. In Fish use `fish_add_path --move "$HOME/.local/bin"`.

On Windows the updater uses a hard link on NTFS. If Windows keeps the old
executable locked, the command reports the backup path and retries cleanup
on the next installation. If `nan.exe` is missing after an interruption,
rename the newest verified `.nan-previous-*.bak` backup to `nan.exe`. If the file is locked, close other nan processes
and run `irm https://nan.builders/install.ps1 | iex` from PowerShell.

The updater downloads the archive for your OS and architecture from the
official GitHub release via github.com and its GitHub asset hosts. It verifies the SHA-256 digest from GitHub's public
release metadata before replacing the executable. For an independent build
provenance check, use the verification instructions above.

With `--json`, a successful command prints `current` (the version that started
the command), `latest`, `available` (whether a newer release was found) and
`updated` (whether it was installed). Errors go to stderr as text. Check the exit code before parsing stdout.

## Usage

Run `nan` to open the dashboard:

```
nan
```

On a machine nobody has signed in on, it opens on the sign-in: press enter and your
browser approves it (see below), then your API key for this machine
(skippable), then the offer of a short tour.

Seven areas sit in a row of tabs across the top, always on screen and
numbered. `1`-`7` or `tab`
move between them, `↑/↓` and `enter` pick a row and show what can be done with
it, `/` finds anything by name, `e` opens the setup from anywhere, `s` signs in,
`o` signs out (twice, to confirm), `r` reloads, `t` takes a short tour, `?`
shows every key and `q` quits.

| Area | What it shows |
|---|---|
| **Home** | What needs you (sign in, a missing key, a tool not pointed at NaN, a newer release), new models, and shortcuts |
| **Profile** | Your email (the part before the `@` shortened), your plan, your Discord name if the account is linked, and when the membership ends if it has |
| **Usage** | Tokens over the last 24 hours, 30 days and all time; a chart of the last 30 days; your credits this period (used, left, when they reset, credits bought, what the prompt cache saved); and per model its tokens and, on credits, what it cost |
| **Models** | What your key can call, and your usage of each |
| **Costs** | Estimated cost of that usage on other providers |
| **Harnesses** | Your API key and the coding tools on this machine |
| **About** | Version, links and where the session is kept |

The dashboard and interactive commands show a notice when a newer release
is available. The automatic check uses GitHub's public releases API at most
once a day. Set `NAN_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` to skip automatic
checks. An explicit `nan update` or `nan update --check` still contacts GitHub.

The dashboard needs a terminal of at least 72x20; everything in it is also a
command, for a smaller one or a script:

```bash
nan me                  # your email, plan and membership end
nan metrics usage       # tokens per period, per model and per day, as JSON
```

### Workspaces

Sign in with `nan auth login`, choose a model available on your plan
and preview which workspace slot you would use.

```bash
nan workspaces ls
nan workspaces create dev --ssh-key ~/.ssh/id_ed25519.pub --model MODEL_ID --dry-run
nan workspaces show dev
nan workspaces ssh dev
```

See [Manage workspaces](docs/workspaces.md) for creation, agents, access
from scripts, logs, restarts and permanent removal.

### Setting up your tools

`e` in the dashboard, or `nan setup` on the command line, configures the AI
coding tools on this machine to use the NaN API. Supported tools:

- [OpenCode](https://opencode.ai)
- [Factory AI](https://factory.ai) (`droid`)
- [Pi](https://pi.dev)
- [Codex](https://github.com/openai/codex)
- [Hermes](https://hermes-agent.nousresearch.com/)

Paste your key, tick the tools, and it writes them. Only installed tools are
listed, and only the NaN part of each config is touched: everything else in
those files is left as it was, and unticking a tool takes ours back out. The
key is checked against the cluster before anything is written, so a mistyped
one is caught here rather than as a 401 inside each tool later.

```bash
nan setup                                        # asks, and shows what is installed
echo "$NAN_API_KEY" | nan setup --key - --all    # for a machine with nobody at it
nan setup --tool codex --dry-run                 # preview one tool, change nothing
nan setup --tool codex                           # configure one tool with the saved key
echo "$NAN_API_KEY" | nan setup --key - --tool codex  # or pass the key on stdin
nan setup status                                 # what is configured right now
nan setup remove                                 # take NaN back out of every tool
```

`--tool NAME` (any case) configures only that installed tool and leaves the
other tools and the saved selection as they are. It uses the key already
saved on this machine, or `--key -` to read one from stdin; a key different
from the saved one is refused, since the other tools share it. `--tool` and
`--all` cannot be combined. `--dry-run` works only with `--tool`: it checks
the key with the cluster and shows what would be written, without changing
any file. Never pass the key itself as an argument.

## Spaces

[Manage Spaces](docs/spaces.md) for your apps and services with a signed-in
session. Start with `nan spaces ls` and `nan spaces catalog`. Preview a free
Basic claim with `nan spaces create demo --free --dry-run`. Using `--tier`
starts paid checkout when confirmed.

## Dedicated GPUs

To run a PyTorch or Blender project after you disconnect, see
[GPU Machines](#gpu-machines). You can
[test checkpoint recovery locally](#reproducible-pytorch-project) or
[delegate the preparation to your agent](#delegate-to-an-agent) without
renting a GPU.

### Prepare a Python bundle locally

CLI 0.2.12 and later can package a reviewed script and optional binary input offline.

```bash
nan gpu jobs prepare-python main.py --input input.bin --out job.json --json
```

Omit `--input` for a script without data. Choose a new output file. The CLI returns
`local_only: true`, byte counts and the SHA-256 digest of the exact JSON file. It
does not run Python, contact NaN, authenticate or reserve credit. It checks encoding
and size only. Keep the bundle private because it contains the source and input in
plaintext. The source must be nonempty UTF-8 without NUL and fit in 256 KiB. Input
can contain up to 1 MiB. The encoded bundle must fit in 2 MiB. Check hosted
runtime availability with `nan gpu jobs capabilities`. Keep bundles separate
from the dataset uploader.

### Pull a pinned image for an isolated job

Use a trusted Linux or macOS machine with Python 3.10+ and a private working
directory. Get the digest of **one linux/amd64 manifest** from a trusted source.
Replace `HEX` with its 64 lowercase hex characters. Tags and multi-platform
indexes are rejected.

```bash
nan gpu jobs pull-image ghcr.io/owner/image@sha256:HEX --out ./layout --json
nan gpu jobs check-image ./layout --digest sha256:HEX --json
```

`pull-image` downloads over HTTPS from Docker Hub (`docker.io`), GHCR
(`ghcr.io`) or Quay (`quay.io`). It verifies each digest and writes a new
private `blobs/sha256` layout. `check-image` repeats the checks offline.
Neither command requires a Docker daemon, signs in to NaN, executes the
image or spends credit.

For a private pull, add `--auth-file ./registry.json` to `pull-image`.
Create this file with permissions `0600` and one `auths` entry keyed by
the exact registry name. Use the base64 encoding of `username:read_token`.
Base64 is reversible. Keep the file out of Git and the image.

```json
{"auths":{"ghcr.io":{"auth":"BASE64_OF_USERNAME_COLON_READ_TOKEN"}}}
```

Only the registry's predefined token service receives these credentials.
The CLI requests pull access to the named repository. It sends no
authorization headers to storage redirects or NaN. Credential helpers,
implicit Docker credentials and proxy settings are ignored.

The `app-v1` profile accepts OCI or Docker schema 2 with an explicit manifest
media type and one to four restricted USTAR layers. Keep regular files under
`app/` and use an executable `/app/job` entrypoint without arguments, ports
or volumes. Layers together must fit within 64 MiB stored and 64 MiB
unpacked. The packed Docker application including framing must fit within
**8 MiB** before base64 encoding. Python bundles retain their 2 MiB limit.

Review the source and embedded files before uploading. A verified digest
cannot establish safety or CUDA compatibility. After signing in, run
`nan gpu jobs capabilities --json`. Only if Docker is available and the
owner authorizes uploading the packed application to NaN, request a quote.

```bash
nan gpu jobs isolated quote --image ./layout --digest sha256:HEX --json
```

A quote does not reserve a GPU. Starting requires separate approval of
the spending limits. Use only non-sensitive inputs. Without `--mode`, the
program runs for up to 70 seconds without network access or SSH.

### Prepare a Hugging Face script for an isolated job

Use `nan gpu jobs prepare-hf` for one self-contained Python file from a
Hugging Face model, dataset or Space. Copy the full 40-character commit SHA
from the repository history. Start with a preview.

```bash
nan gpu jobs prepare-hf owner/repo --revision COMMIT_SHA --file jobs/run.py --json
```

The default `--repo-type` is `model`. Choose `dataset` or `space` for the
other [Hub repository types](https://huggingface.co/docs/huggingface_hub/package_reference/hf_api#huggingface_hub.HfApi.repo_info).
For private or gated repositories, obtain read access on Hugging Face, set
`HF_TOKEN` locally through a secret manager and add `--use-hf-token`. The CLI
sends the token only to the Hub. Never put credentials in the script or
input. Preparation contacts Hugging Face to read the pinned file. It requires
no NaN sign-in, executes no Python and uses no GPU credit.

Review the exact source at that revision, its license, and any local input.
The CLI checks for recognizable secrets and rejects sensitive paths. These
checks cannot establish that the code is safe or that it will run. To write
a private local bundle, give `--out` a new file name.

```bash
nan gpu jobs prepare-hf owner/repo --revision COMMIT_SHA --file jobs/run.py \
  --input sample.bin --out job.json --json
```

Only `--out` writes a file. The report includes `source_sha256` for the
downloaded script, `sha256` for the complete bundle, byte counts and
`bundle_written`. Compare both digests across runs with the same input.
Keep the bundle private. It contains the script and optional binary input
using the same format as `prepare-python`.

- Supply one UTF-8 `.py` file up to 256 KiB and optional local input up to
  1 MiB. The encoded bundle must fit within 2 MiB.
- Other repository files, weights and dependencies are excluded. The isolated
  Python runtime provides PyTorch and CUDA, blocks outbound access and SSH,
  and limits output to 1 MiB. Without `--mode`, execution is limited to
  70 seconds. Scripts that need
  runtime downloads or additional packages must be adapted first.
  This workflow does not enable `trust_remote_code` in managed inference.
- Run `nan gpu jobs capabilities` after signing in. **Requesting an isolated
  quote uploads the entire bundle.** Only after reviewing and authorizing
  that transfer, run `nan gpu jobs isolated quote --python job.json --json`.
  Verify the returned bundle digest and spending limits before separately
  approving a paid launch.

### GPU Machines

Use NaN CLI 0.2.33 or later (`nan --version`). Update to 0.2.41 or later
for large storage and packaged Unreal projects. The
[community guide](https://nan.builders/docs/dedicated-gpu-machines)
walks through a complete run, from a local recovery test to the final download.

Use Machines to render a Blender scene, train a model, score batches of
data or run a simulation in blocks. Your project keeps running after you
close the terminal. NaN selects one on-demand RTX 3090 or RTX 4090 from
available inventory. The program has no network access or SSH. An external
host can read the project, checkpoints and results. Keep credentials and
sensitive data out of the project.

#### Delegate to an agent

You can delegate to any agent that can run the CLI in a terminal.
[Set up the nan-gpu skill](https://github.com/helmcode/community-skills#nan-gpu)
in your project and start with an offline request.

> Use nan-gpu to prepare ./experiment for GPU Machines. Split the work into
> batches and save progress after each batch. Write a small CPU test that
> compares an interrupted and resumed run with an uninterrupted one. Pack
> the reviewed files locally and show me the file list, size and digest.
> Do not upload anything or spend credit.

Approve sharing the reviewed archive separately from paying for a rental.
Ask the agent to stop after quoting and show you the GPU, region, time
window, expiry and maximum cost in EUR. Once launched, ask it to remember
the quote and machine IDs, runtime and storage profile. Check the last
confirmed save and collect the result and final cost. A replacement needs fresh approval.

#### Prepare a project offline

On Linux or macOS, collect the files you want to send in a fresh private
directory with a nonempty `main.py` at its root. The [example project](#reproducible-pytorch-project)
includes a recovery test you can run before signing in.

- The program runs from `/tmp/project` with a four-CPU quota, 12 GiB of RAM,
  a limit of 512 tasks and, by default, a 3 GiB writable `/tmp` mount shared by the
  project and results.
  The mount is `noexec`. Python can import your source. Use native
  dependencies already in the runtime image.
- Write a nonempty result to `/tmp/output.bin` (up to 512 MiB by default).
  Standard output and error are discarded. For long runs, implement
  [checkpoints](#recover-progress) before uploading.
- Packing includes all regular files, up to 4,096 entries and, by default,
  512 MiB including archive headers. Each relative path is at most 100 ASCII bytes.
  Use letters, digits and underscores, with dots and hyphens allowed after
  the first character of each component.

For headless Blender 4.5, pack the scene, all its resources and your
reviewed Python scripts together. Your `main.py` can launch the built-in
Blender executable. For example, with `scene.blend` and `render.py` beside it:

```python
import subprocess

subprocess.run([
    "/opt/blender/blender", "--background", "--factory-startup",
    "--disable-autoexec", "--offline-mode", "--threads", "4",
    "--python-exit-code", "1", "scene.blend", "--python", "render.py",
], check=True)
```

In `render.py`, select Cycles with CUDA, verify that a CUDA GPU is
available and stop if it is missing. Test a single frame before a sequence.
Save the result to `/tmp/output.bin`. The runtime has no interactive editor
or automatic checkpointing.

Choose a new archive path outside the project. Packing does not run code
or upload files.

```bash
nan gpu machines pack ./project --out project.tar --json
```

Check `local_only`, `files`, `bytes` and `sha256`. Review the contents of
**every file** in the manifest. The CLI rejects links, hidden files and
some recognizable credentials. These checks cannot identify all private data.

#### Check access, upload and quote

Sign in with `nan auth login` in your own terminal. Online commands use
your CLI session even when `NAN_TOKEN` is set.

```bash
nan gpu machines capabilities --json
```

For new work, require `available=true` and `version=1`. The default runtime
is `pytorch-v1`. For headless Blender, use CLI 0.2.38 or later and check
that `runtimes` includes `blender-4.5-v1`. If it is absent, do not rent a
default machine for a Blender project.

For larger projects, check `medium_storage.runtimes` or
`large_storage.runtimes` for the precise runtime you need. The top-level
`runtimes` list describes the default profile. If the chosen profile or
runtime is absent, stop before upload.

With `available=false`, stay offline for new projects. You can still check
existing rentals, stop them and retrieve unexpired results and checkpoints.
Volume snapshots require separate volume access. Inventory is checked
separately at quote time.

#### Keep a file between rentals

Run `nan gpu machines capabilities --json` and check for `available=true`
and `volume_storage` before pushing. A volume snapshot stores one opaque
file independently of a rental. Pull it locally or stage a reviewed
Machines archive in the cloud. It does not mount a disk, start a GPU, capture
a running program or change the project's upload limit.

Review the entire file and get permission to store it externally. The CLI
screens the filename, label and file bytes for known credential patterns.
It cannot catch every secret or inspect compressed contents. Keep credentials,
private editor installations and sensitive material out. Select a regular
file without links. Use a filename of at most 100 ASCII letters, digits,
underscores, dots or hyphens starting with a letter, digit or underscore.
Choose a label of up to 63 ASCII letters, digits, underscores or hyphens.
Start the label with a letter or digit.
Compute the SHA-256 locally, for example with `shasum -a 256 scene.blend`,
and substitute the reviewed lowercase digest below.

```bash
nan gpu machines volume push scene.blend --name scene_v1 --sha256 REVIEWED_SHA256 --accept-external --json
nan gpu machines volume list --json
nan gpu machines volume get SNAPSHOT_ID --json
```

Record the returned `id`, `sha256`, `bytes` and `expires_at`. Only a
`complete=true` snapshot can be downloaded. Repeating an upload with the
same name, digest and size reuses the unexpired snapshot without renewing
its lifetime. Changing the content creates another version. To continue
an interrupted upload, find its ID with `volume list` and repeat the
original push with `--resume SNAPSHOT_ID`. If authentication expires,
sign in again on the same account.

Keep a local copy and the snapshot ID. Snapshots last 30 days after
completion, but losing volume access prevents retrieval even before
expiry. Unfinished uploads expire after 24 hours of inactivity. Each
member has a separate volume allowance of 100 GiB, with up to 64 GiB
per snapshot, 128 versions and eight unfinished
uploads. Check the service response before assuming space is available.

```bash
nan gpu machines volume pull SNAPSHOT_ID --out restored.blend --resume --json
```

The CLI retries transient part failures up to twice. With `--resume`,
a network interruption, expired session or handled Ctrl+C can leave
completed 8 MiB blocks in private `OUT.ID.part-OFFSET` files next to
the destination. Repeat the same command with `--resume` in the same
trusted directory. On Windows, use a private directory with access
restricted to your account. Files inherit its permissions. Allow space
for both the segments and the complete file. Only a verified file appears
at the requested new path. Existing files are never overwritten. Remove
the segments after verifying success.
On a digest mismatch, investigate the local segments and retry without
`--resume` to fetch every byte again. The CLI never extracts or runs the
download.

To reuse a whole project, run `nan gpu machines pack` first and review
the entire archive. Save that exact tar with `volume push` and keep the
original pack digest independently. With permission to share this project,
stage a fresh project ID entirely in the cloud. Use the reviewed digest
from pack. Do not copy a digest blindly from remote metadata.

```bash
nan gpu machines volume stage SNAPSHOT_ID --sha256 REVIEWED_SHA256 --accept-external --json
```

This works only for canonical Machines archives within the normal project
limit (512 MiB by default or up to 4 GiB with larger profiles). An arbitrary
file such as `scene.blend` must be packed with a launcher before staging.
The server validates the project while copying it. If interrupted, repeat
the stage command with `--resume PROJECT_ID` for the **destination**. Check
`complete=true` and the digest before using the returned project ID to
quote a rental. The staged project has its own 24-hour lifetime. Staging
does not extend the snapshot lifetime or start a machine.

To expire one version or cancel an unfinished upload, review `volume get`
and obtain explicit removal approval for that ID. Repeat the exact ID.

```bash
nan gpu machines volume delete SNAPSHOT_ID --confirm SNAPSHOT_ID --json
```

#### Render independent Blender frames on multiple GPUs

On Linux or macOS, pack textures and fonts into a single Blender 4.5 scene and
make linked data local. Use independent frames with baked simulations. The
launcher uses Cycles CUDA with automatic scripts and the sequencer disabled.
It saves 8-bit RGB PNGs. Keep the directory on a private local disk. Never
copy it to another client to launch the same plan.

```bash
nan gpu machines farm plan studio.blend --first 1 --last 144 --workers 2 --width 1440 --height 810 --samples 64 --minutes 90 --out studio --json
nan gpu status --json
```

Planning works offline. Inspect each archive and the displayed SHA-256 values.
A packed scene can contain confidential paths and assets that a scanner cannot
detect. Each range goes to an external host as a separate medium-v1 project.
Use 1–4 ranges. Each must fit a 256 MiB checkpoint even without compression.
Use fewer frames per worker or reduce the resolution if necessary.

For a render that only needs Blender and the Python standard library,
CLI 0.2.63 or later can prepare a smaller environment without PyTorch.
Add `--lean` when planning to skip the PyTorch image download on each host.

```bash
nan gpu machines capabilities --json
nan gpu machines farm plan studio.blend --lean --first 1 --last 144 --workers 2 --out studio-lean --json
```

Check for `blender_farm_runtime` set to `blender-farm-4.5-v1` and
`blender-4.5-v1` in `medium_storage.runtimes`. The runtime is part
of the plan digest. Use `studio-lean` as the directory for subsequent
commands. Start checks support before uploading, then checks each quote
against the planned runtime. It never switches profiles automatically.
Use CLI 0.2.63 or later for the entire lean farm, including recovery.
`farm resume` keeps the original runtime. Changing it requires a new plan
and approval. Omitting `--lean` keeps the original Blender environment.

Approve the exact plan digest, account, model, region, purchase deadline,
hourly cap and total budget together. The CLI requests the next offer once the previous
Machine reports `bootstrap_slot_released: true` during provisioning, or
when it becomes ready or stops. Setup can overlap across workers. The
signal does not mean the GPU is ready or reserve the next host. Older
servers keep the sequential startup behavior. Servers advertising `quote_filters: true` search for the
approved model and region on every range. Older servers return a global
offer. The CLI checks all limits locally in both cases and stops before
buying a mismatched offer. Planning reserves no capacity. Each purchase
needs a matching live offer. At an hourly cap of 750000 EUR micros, each 90-minute
rental may hold up to 1712500 micros including 47 additional minutes for setup
and release. Two holds need 3425000 micros (€3.425) available. Holds may trigger
automatic card top-ups if enabled. Check this setting before starting.

```bash
nan gpu machines farm start studio --approve PLAN_SHA256 --account EMAIL --gpu "RTX 3090" --region "North America" --max-hourly-micros 750000 --budget-micros 3425000 --buy-before RFC3339_TIME --accept-external --alternate-host --json
nan gpu machines farm status studio --json
nan gpu machines farm wait studio --json
nan gpu machines farm assemble studio --fps 24 --out studio.mp4
```

By default, the budget must cover all workers at the hourly cap. To let
a lower first price leave room for a higher second one, use
`--shared-budget --max-hourly-micros 900000 --budget-micros 3425000`
in place of the two price flags above. For two 90-minute rentals, hourly
rates of 600000 and 900000 require holds of 1370000 and 2055000 micros.
Both fit. The hourly cap still applies to every worker.

With `--shared-budget`, the available balance must cover the smaller of the
total budget and all holds at the hourly cap. Before buying, the CLI estimates
every hold at the first quoted price. If that estimate exceeds the budget,
it starts nothing. This estimate cannot guarantee later prices or capacity.
Each accepted quote consumes its full maximum from the launch budget even
if the rental finishes early. If a later hold exceeds the remainder, the CLI
stops buying and reports `farm_budget_exceeded`. The message shows the
highest affordable hourly price, rounded down to whole EUR micros. The
first estimate assumes equal prices across workers. A later message covers
only the declined range. Use `farm wait` to collect started ranges before
planning the missing frames.

Keep using CLI 0.2.62 or later for a farm started with `--shared-budget`
or `--quote-wait`.
Earlier releases cannot read that purchase journal. Never edit it to downgrade.

If a later quote returns `capacity_busy`, the default is to stop buying.
With explicit approval, add `--quote-wait 30s` to check again every five
seconds for up to 30 seconds per later range. The maximum is two minutes
and `--buy-before` always takes precedence. Running rentals keep billing.
This only repeats busy quote requests. It never retries the first range,
a changed offer, an unavailable listing or a purchase.

Keep the CLI open until launch finishes. The optional alternate host must match
the approved offer. A rejected or ambiguous purchase stops further purchases.
Interrupting the CLI leaves accepted rentals running and billing. Use
`nan gpu machines list` and `nan gpu machines stop MACHINE_ID` if needed.
After a lost response, use farm status to reconcile by quote ID. If the
outcome stays unknown, resolve the rental before any further purchase.

Inspect each range in `parts`. If a result is damaged, `wait` checks the checkpoint and collects the other ranges. For `collection_error`, check local storage and repeat `wait` before paying for missing frames. A range marked `uncertain` can still be billing. Use its `quote_id` to reconcile the purchase. You can collect the other ranges, but `resume` stays blocked until the uncertainty is resolved.

Run wait within 24 hours to download and verify results. Check `complete`
even after a successful wait. With all frames verified, assemble works
offline using FFmpeg with libx264 on your PATH. For incomplete work, once
the previous rentals have settled, prepare just the missing frames locally
from the original scene and verified results.

```bash
nan gpu machines farm resume studio --scene studio.blend --out remaining --workers 2 --json
```

Review this new plan and authorize its cost separately. The new directory
includes copies of verified frames. Status, wait, resume and assemble never
purchase a rental.

#### Larger projects and packaged Unreal builds

Pick the smallest profile that fits your inputs, work files, results and
checkpoints. Use `--storage medium-v1` or `--storage large-v1` on both
`pack` and `quote`. Smaller inputs can still use a larger output allowance.
Packing is offline and grants no access. Check the current limits in
`capabilities`. The archive size includes headers and padding.

The `xlarge-v1` profile adds reusable datasets, a compile cache, up to four
GPUs and a preferred GPU model. Read `xlarge_storage` in `capabilities`
before using any of them. Without that section the account cannot request
this profile yet.

| Per rental | Default | `medium-v1` | `large-v1` | `xlarge-v1` |
| --- | --- | --- | --- | --- |
| Packed project | 512 MiB | 4 GiB | 4 GiB | 4 GiB |
| Output | 512 MiB | 1 GiB | 4 GiB | 4 GiB |
| Each checkpoint | 128 MiB | 256 MiB | 1 GiB | 2 GiB |
| All checkpoint transfers combined | 2 GiB | 4 GiB | 16 GiB | 32 GiB |
| Temporary workspace shared by inputs, work files and results | 3 GiB | 16 GiB | 16 GiB | 32 GiB |
| Reusable dataset staged per rental | - | - | - | 8 GiB |

The `xlarge-v1` collection allowance is 8,564 seconds, so quotes need a
longer window than the other profiles. Check `collection_seconds` in the
quote instead of assuming it.

Allow room for filesystem overhead and for old and new saves to coexist.
Temporary storage disappears with the machine. Only collected files can
be downloaded after release.

```bash
nan gpu machines pack ./project --storage medium-v1 --out project.tar --json
```

With CLI 0.2.46 or later, use the [Unreal guide](examples/gpu-machine-unreal)
to plan Movie Render Queue jobs with a local licensed editor or pack a
trusted packaged Linux build with Vulkan support offline on Linux or macOS. Only upload content
you can share with the external host. The hosted `unreal-linux-v1` runtime
requires `medium-v1` or `large-v1` and runs compiled applications offline.
For local editor runs on macOS, check `~/Library/Logs/PROJECT/PROJECT.log`
or `~/Library/Logs/Unreal Engine/PROJECTEditor/PROJECT.log` if the project
has no `Saved/Logs`. Replace `PROJECT` with the project name.

```bash
nan gpu machines unreal pack Studio.zip --out project.tar --json
```

Use `--mode movie --frames 96 --fps 24` for a single pass in a build with
`-dumpmovie` support. For longer jobs use `--mode sequence --frames 240 --batch-frames 24`
with a project implementing the frame contract. Keep each batch, verify it
with `nan gpu machines unreal verify capture.zip --plan PLAN_SHA256 --json`
using the plan digest from pack, and check continuity before paying for the
next rental. A stopped rental can contain diagnostics without any frames.

#### Render an editable Unreal 5.9 project remotely

Use CLI 0.2.50 or later for this workflow. Remote Movie Render Queue
requires a private installation of your licensed
Unreal Engine 5.9 for Linux x86-64, preconfigured by an operator for your
account. The CLI does not distribute the editor. Run
`nan gpu machines capabilities --json` and check `unreal_editor` before
uploading. Stop if it is missing or its `sha256` differs from the SHA-256
of the exact ZIP staged for your account (original or reduced). The editor
runs headlessly on an external host that
can read both the editor and your project. Confirm permission to share both
before proceeding. This workflow excludes desktop access and C++ builds.

Optionally prepare a smaller private copy of your own Linux x86-64 UE 5.9
archive on Linux or macOS. Allow enough disk space for a second ZIP.

```bash
umask 077
nan gpu machines unreal editor-cache Linux_Unreal_Engine_5.9.0.zip \
  --out editor-mrq.zip --json
```

This offline command copies compressed entries under `Engine/`, skipping
`.debug` and `.sym` files and `.o` files under `Intermediate/Build`. Keep the
original for development. The command checks the layout, editor header
and version. Installation checks the copied files' CRCs. Use the **new**
SHA-256 and size for private provisioning. This step neither uploads the
engine nor grants access. Agree on a deletion deadline before staging.
Reusing a private ZIP saves an upload. Each new VM still installs it.

On Linux or macOS, prepare a trusted asset-only project with
`MovieRenderPipeline` explicitly enabled. Set your map, camera cuts,
sequence and preset in Unreal. Choose one 8-bit PNG sequence in
`{project_dir}/Saved/Renders`, for example `Signal.{frame_number}`,
starting at zero. Set the frame rate, range and resolution in Unreal.
The CLI checks frame count and dimensions. FPS is declared, not measured.

```bash
umask 077
nan gpu machines unreal editor-pack SignalLab/SignalLab.uproject \
  --map /Game/Hall --sequence /Game/Signal.Signal --preset /Game/Film.Film \
  --frames 60 --width 1280 --height 720 --fps 24 --timeout 45m \
  --out hall.tar --json > hall-plan.json
```

This offline command packages the selected descriptor, UTF-8 Config INIs,
Content maps, assets and bulk data, plus a generated launcher and plan.
It skips regular Finder `.DS_Store` files.
Remove project Plugins, Source and embedded credentials, including Android
File Server tokens. Common credential scans can miss sensitive data.
Allow local space for a private snapshot and the archive. Check the
`files` list, assets and generated code before approving any upload.
The project and result each have a 4 GiB limit. Leave room in the 16 GiB
workspace for the project, caches, PNGs and result ZIP.

Keep `hall-plan.json` privately. Use its `sha256` for the project upload
below. Quote the resulting project with the separate Linux editor ZIP
digest and check `editor_sha256` in the quote before approving any charge.

```bash
nan gpu machines quote PROJECT_ID --minutes 240 --storage large-v1 \
  --runtime unreal-editor-linux-v1 --editor-sha256 EDITOR_ZIP_SHA256 --json
```

The engine download uses the 45-minute startup allowance. The 240-minute
example covers project staging, engine extraction, rendering and collection.
The minimum for a fresh editor project ranges from 173 to 241 minutes.
Use at least 241 minutes for a full 4 GiB project. The generated
`editor-pack` launcher creates no checkpoint. If a render fails,
inspect its diagnostics and plan a new rental for the affected shots.
The separate `editor-pack --timeout` timer starts when the
editor launches and includes shader compilation. It defaults to 45 minutes.
For long renders set it explicitly, up to `6h` in whole seconds. A timeout
stops the editor process group. It cannot extend the rental. Reserve time
for transfers and collection because the rental deadline can stop the job
sooner, even before a diagnostic ZIP is saved.

After the run, download the output as `capture.zip`. Use the `plan` field
of `hall-plan.json` for `PLAN_SHA256`. To recover a lost plan, repeat
`editor-pack` with the same CLI and unchanged inputs to a new archive
and confirm its SHA-256 matches the original project.

```bash
nan gpu machines unreal verify capture.zip --plan PLAN_SHA256 --distinct --json
```

Use `--distinct` to reject repeated decoded pixels within this batch even
when PNG metadata differs. Check `verified`, `complete` and the images
themselves. The launcher rejects repeated PNGs within a shot when their
bytes are identical, even without `--distinct`. For a still hold, render
one frame and repeat it in postproduction.

A successful rental can return a diagnostic ZIP with `captured: false`
and a short `engine.log` instead of frames. On failure the launcher checks
the last 64 KiB of console output for known issues and returns only
predefined hints. It discards the raw output. Review the diagnostic
before retrying.

#### Render several Unreal shots in one rental

With CLI 0.2.50 or later, use `--shots shots.json` in place of
`--map`, `--sequence`, `--preset` and `--frames`. List 1–32 shots from the
same project in playback order. Each entry supplies its expected frame
count and either a map, sequence and preset or a saved Movie Render Queue.
For example, save this as `shots.json` (maximum 64 KiB).

```json
{
  "shots": [
    {"map":"/Game/Hall","sequence":"/Game/Signal.Signal","preset":"/Game/Film.Film","frames":60},
    {"queue":"/Game/Detail.Detail","frames":24}
  ]
}
```

```bash
umask 077
nan gpu machines unreal editor-pack SignalLab/SignalLab.uproject \
  --shots shots.json --width 1280 --height 720 --fps 24 --timeout 90m \
  --out shots.tar --json > shots-plan.json
```

Use the same upload, quote and verification steps as for a single shot.
The plan binds the order, arguments and frame counts. Each entry starts a
new editor process with the same installed engine and local derived data
cache (DDC). This can avoid repeating shader compilation within the rental.
Each invocation must produce one PNG sequence starting at zero under
`Saved/Renders`, with the same dimensions and frame rate. The launcher
keeps earlier renders separate and joins the frames into one continuous
sequence, numbered 0–83 in this example. The entire batch shares the
timeout, 4,096-frame ceiling and 4 GiB output budget. Use smaller batches
when retrying all shots would be expensive. A failed shot discards the
whole capture. A diagnostic ZIP, when available, identifies the shot.

Each shot must contain distinct PNGs. Verification with `--distinct`
checks decoded pixels across the entire capture. If you deliberately
repeat a shot, omit that flag and inspect the frames of each shot separately.
For a successful capture, `engine.log` reports editor runtime per shot and
installation time when provided by the host. Treat these as diagnostics,
not billing records.

If you already have a trusted private Linux UE 5.9 ProjectPak, add
`--ddc SignalLab/DerivedDataCache/DDC.ddp` to either packing command.
Only that exact project-relative cache location is supported. Use a
regular file without links. The CLI skips caches by default. It neither
creates the pack nor checks engine compatibility. Its contents can expose
private assets to the host and count toward the 4 GiB project limit.

#### Reusable datasets, multi-GPU and live logs

A dataset is immutable once finished and kept for seven days. Stage it with
`--dataset` instead of packing the same inputs into every project. Pack a
directory offline without `main.py`, or upload any single file such as a
parquet, npy or tar archive. Uploads are hashed locally and sent in 8 MiB
parts. Dataset contents are not scanned for credentials, so review them
before sharing. A quote mounts the dataset **read-only at `/dataset.bin`**,
outside the project, output and checkpoint limits, so unpack or memory-map
it instead of executing from it.

```bash
nan gpu machines datasets pack ./data --out data.tar --json
nan gpu machines datasets upload data.tar --sha256 REVIEWED_SHA256 --accept-external --json
nan gpu machines datasets ls --json
nan gpu machines datasets get DATASET_ID --json
nan gpu machines datasets rm DATASET_ID --json
```

The `--sha256` is the digest printed by `pack` or `shasum -a 256`. The CLI
rejects a mismatch before sending anything. Use the returned `id` as
`DATASET_ID`.

Request an `xlarge-v1` quote with the optional dataset, compile cache,
GPU count and preferred model. `--gpus` accepts 1, 2 or 4 and `--gpu`
names a model from `xlarge_storage.gpu_models`. Availability is not
guaranteed even when `--gpu` is accepted.

```bash
nan gpu machines quote PROJECT_ID --minutes 480 --storage xlarge-v1 --dataset DATASET_ID --compile-cache --gpus 2 --gpu "RTX 4090" --json
```

Datasets, compile cache and more than one GPU require `--storage xlarge-v1`.
The quote echoes `dataset_sha256`, `compile_cache` and `gpu_count`. Check
them before approving a start.

Recent **merged stdout and stderr, including Python tracebacks**, is
available while the machine is `ready`. Never print secrets or private
values to stdout or stderr: the ring buffer keeps them for the whole rental.
Without `--out` the CLI normalizes line endings, sanitizes control sequences
and invalid UTF-8, and prints the text. With `--out` it saves the raw
verified bytes to a new private file. `--follow` polls every `--interval`
seconds (at least 2), prints only new bytes and keeps a multi-byte character
whole across polls, with a `[... N bytes skipped ...]` marker when the ring
buffer discards data. It waits while the machine is `queued` or
`provisioning`, retries a transient read failure up to three times, and stops
cleanly once the rental is `stopping`, `stopped` or `failed`, or on Ctrl+C.
Bytes verified before a permanent failure or Ctrl+C are kept in `--out`.

```bash
nan gpu machines logs MACHINE_ID --follow
nan gpu machines logs MACHINE_ID --out logs.untrusted --json
```

#### Upload and price the project

Only after approval to share the complete project with the external host,
replace `REVIEWED_SHA256` with the digest from `pack`.

```bash
nan gpu machines upload project.tar --sha256 REVIEWED_SHA256 --accept-external --json
```

Keep the local plaintext archive private. Upload verifies the reviewed
digest before transfer and requires enough local space for a private copy.
For archives over 512 MiB, `upload` automatically checks the available
profiles before transferring data. Use the same upload command for every
profile. The CLI retries a failed part up to twice on transient errors.
For `upload_interrupted`, repeat the same command with `--resume PROJECT_ID`
from the error hint. If the session expires mid-upload, sign back in to
the same account with `nan auth login`, then use `--resume` with the
`project_id` from the error. The CLI checks the uploaded byte count and
continues at the next 8 MiB part. A completed project lasts 24 hours.
Up to three unexpired projects over 512 MiB can coexist per member,
including incomplete uploads. Keep the project ID and resume interrupted
uploads to avoid using another slot.

Check `complete=true` and that `sha256` matches the reviewed digest. Use
the returned `id` as `PROJECT_ID`. Upload and quote do not rent a GPU.

```bash
nan gpu machines quote PROJECT_ID --minutes 120 --json
```

To narrow the search before the server selects an offer, pass `--gpu`,
`--region` or both. These filters also work on session quotes. Repeat your
filters on each quote, including `--resume`. Use the exact model name
(`RTX 3090` or `RTX 4090`) and region (`Africa`, `Asia`, `Europe`, `Latam`,
`North America` or `Oceania`).

```bash
nan gpu machines quote PROJECT_ID --minutes 120 --gpu "RTX 4090" --region "North America" --json
```

Check for `quote_filters: true` in `nan gpu machines capabilities --json`.
Explicit filters on manual quotes require this capability. If the server
returns `machine_no_match`, the CLI stops without broadening the search.
Check existing rentals before asking for a fresh quote. Changing approved
terms requires new approval.

For Blender, use this command instead. Include the same runtime on
every resume quote. Verify the returned runtime before approving a start.

```bash
nan gpu machines quote PROJECT_ID --minutes 120 --runtime blender-4.5-v1 --json
```

For a larger profile choose one of the following quotes. Check that the
response has the requested `storage` and `runtime`. On resume,
repeat both options. The CLI never switches profiles or runtimes for you.

```bash
nan gpu machines quote PROJECT_ID --minutes 120 --storage medium-v1 --json
nan gpu machines quote PROJECT_ID --minutes 240 --storage large-v1 --runtime blender-4.5-v1 --json
nan gpu machines quote PROJECT_ID --minutes 150 --storage medium-v1 --runtime unreal-linux-v1 --json
```

Verify `sha256`, `gpu`, `region`, `hourly_micros`, `max_micros`, `minutes`
and `expires_at`. Amounts are EUR micros (1,000,000 per EUR). Choose 15 to 480
minutes, respecting the server's `max_minutes` (120 on older versions).
The service window includes staging and a `collection_seconds` allowance
of 780 seconds by default (600 on older servers). An eight-hour window with a
13-minute allowance leaves at most 467 minutes before staging. For new
quotes, the service budgets 8 seconds for each 8 MiB input part, counting
partial project and checkpoint parts separately, plus 30 seconds for
launch and at least 60 seconds of execution (3,600 seconds for the private
editor, including extraction). A full 512 MiB project needs
at least 24 minutes. Including a full 128 MiB checkpoint raises this to
26 minutes. A slow transfer can still exhaust staging time.

The two larger profiles reserve an extra 180 seconds for input verification
and a longer collection window, even for small results. Check the returned
`collection_seconds`. These example minima leave little time to run your
program. Include expected execution time when choosing `--minutes`.

| Profile | Collection | Smallest project | Full 4 GiB project | Full project and full resume checkpoint |
| --- | --- | --- | --- | --- |
| `medium-v1` | 1,908 seconds | 37 min | 105 min | 109 min |
| `large-v1` without the editor | 6,516 seconds | 114 min | 182 min | 199 min |
| `large-v1` with the editor | 6,516 seconds | 173 min | 241 min | 258 min |

The 258-minute minimum applies only to a custom editor job restoring
a full 1 GiB checkpoint alongside a full 4 GiB project.

On HTTP 409 `minutes_too_short`, use the returned `min_minutes` as the
minimum for a **new quote** and obtain fresh approval for the changed
price. The CLI never extends the time automatically.

The maximum hold also covers up to 45 minutes for
startup and 2 minutes for release. Time from confirmed allocation through
failure or release can be billed even if your program never starts. NaN
absorbs costs above the approved maximum.

#### Reuse a GPU between commands

With CLI 0.2.57 or later, check `nan gpu machines capabilities --json`.
Look for `sessions.available=true`, `sessions.quick_idle_seconds=600`
and the runtime in `sessions.runtimes`. If the server lacks the 10-minute
option, this CLI stops before starting a rental. Check access and wait
for the server update.
Use a session to load a project once and run successive shell scripts on
one rented GPU. Commands run one at a time in fresh offline sandboxes.
Commands share temporary files. Only `/tmp/project` is saved on pause.
Shell state, processes and GPU memory do not. The session unpacks the project without running `main.py`.

Pack and upload a reviewed project as described above. Check the workspace
size before renting. A snapshot holds at most **128 MiB** including
metadata and 4,096 entries. A project can fit on the machine and still
be too large to pause. Remove regenerable files before saving. For larger
renders use a regular Machine with the appropriate storage profile.

```bash
nan gpu machines sessions quote --project PROJECT_ID --runtime pytorch-v1 --minutes 60 --json
```

Use `--gpu` and `--region` independently or together to narrow the search
on both new and resumed sessions. Check the project digest, GPU, region,
expiry and maximum cost. For
Blender use `--runtime blender-4.5-v1` on both the initial and resume
quotes. New commands close 850 seconds before the deadline. The final
840 seconds are reserved for snapshot preparation and collection.
Allow time for staging and follow the returned minimum if the quote is
too short. A quote does not reserve funds.

```bash
nan gpu machines sessions start QUOTE_ID --max-micros RENTAL_MAX --limit-micros SESSION_LIMIT --json
nan gpu machines sessions list --json
nan gpu machines sessions wait RENTAL_ID --until idle --json
```

Use whole EUR micros (1,000,000 per EUR). Approve each rental separately.
One approval can cover the reviewed project, external transfer, specified
work, pause and download within the agreed limits. Ask again for new
spending, deletions or a change of scope.
The cumulative session ceiling stays fixed across resumes. Keep the
`session_id` for resume and snapshot removal. Use the current `rental_id`
for commands, status, downloads and shutdown.
For `start_outcome_unknown`, look up the quote in the list and only
retry with that same quote, both original limits and the same start options.
On `start_options_conflict`, check the original rental in
`nan gpu machines sessions list`. Do not launch another rental.

**If a rental reports `allocation_failed`.** NaN could not confirm the
purchase. This applies to Machines, sessions and individual Blender farm
ranges. Keep the rental and quote IDs. Wait for settlement and check the
final cost and release of held funds before requesting a new quote. Never
retry the purchase automatically. Other farm ranges may still be running.
Use `nan gpu machines farm wait DIRECTORY` to collect their results.

**Optional host change.** If the user approves and capabilities include
`alternate_host=true`, add `--alternate-host` to the original
`sessions start` or `machines start` command. If the quoted host disappears
before purchase, NaN can switch immediately to one other host with the
same GPU model, VRAM, region, runtime, storage, duration and quoted rate.
The approved maximum stays fixed. If no host matches, the attempt stops.
There is no waiting list or second purchase attempt. Omit the flag to
require the original host.

**Idle time is billable.** Prepare scripts in advance and keep them
private. For example, to run the uploaded entry point and keep its output
in the shared directory, review the following script before submitting it.
The external host can read both the script and its output. Never send
credentials. Replace COMMAND_UUID with a new UUID from `uuidgen` and save
it with the rental ID.

```bash
printf '%s\n' 'set -eu' 'cd /tmp/project' 'python3 main.py' 'cp /tmp/output.bin result.bin' > run.sh
chmod 600 run.sh
nan gpu machines sessions exec RENTAL_ID --id COMMAND_UUID --file run.sh --json
nan gpu machines sessions result RENTAL_ID --id COMMAND_UUID --wait --out command.log --json
nan gpu machines sessions get RENTAL_ID --json
```

Check the result state and exit code. A new script can now use
`result.bin`. Give each new command a fresh UUID. After a lost reply,
look up the result first. Retry only with identical bytes and the same
UUID. To interrupt one command while keeping the GPU, run the following.

```bash
nan gpu machines sessions cancel RENTAL_ID --id COMMAND_UUID --json
```

Logs are untrusted bytes. Without `--out`, JSON includes `log_base64`.
Up to 256 KiB from each of the latest 16 commands are kept. Records
expire once both settlement and the last write are 24 hours old.
A timeout or Ctrl+C ends the local wait only.

```bash
nan gpu machines sessions pause RENTAL_ID --json
nan gpu machines sessions wait RENTAL_ID --until settled --json
nan gpu machines sessions download RENTAL_ID --out project.nansnap --extract recovered --json
```

Pause waits for the current command. For each new or resumed rental,
the worker attempts a pause after 10 minutes idle or near the deadline.
Older clients use 15 minutes. The capabilities field `sessions.idle_seconds`
describes this legacy default. Check the actual `idle_seconds` on each
rental in `sessions get` or `sessions list`. Check the final state, warnings,
cost and snapshot expiry. Billing can continue during saving and retries.

- For `transfer_failed`, the worker retries automatically and the CLI keeps
  waiting. Check `sessions get` for current progress.
- For `storage_full`, the local wait stops. Check private quota, including
  session bytes and drafts, with `nan gpu machines volume list --json`.
  After freeing space, resume the wait with the command below. The worker
  retries automatically without another pause request.
- For `correction_needed`, inspect `snapshot_failed` in the rental status.
  Submit a corrective script while time remains and request pause again.

```bash
nan gpu machines sessions wait RENTAL_ID --until settled --wait-for-space --json
```

The rental still ends at its limit. Only the last verified snapshot survives
a failed save.

The latest successful snapshot replaces the previous one and lasts
30 days inside the shared 100 GiB quota. Download needs no running GPU.
Use new output paths under a private directory. The optional `--extract`
writes files without executable permissions. Review all recovered files
before use. Keep a local copy.

```bash
nan gpu machines sessions quote --resume SESSION_ID --runtime pytorch-v1 --minutes 60 --json
```

Resume requires more than one hour of snapshot lifetime. For
`session_not_settled`, wait for the last rental to settle first. Verify
the checkpoint digest, then start with the new quote, its approved maximum
and the original cumulative ceiling. Save the new rental ID.

For immediate release **without saving changes**, explicitly confirm
the loss and check settlement afterwards.

```bash
nan gpu machines sessions stop RENTAL_ID --discard-unsaved --json
```

With CLI 0.2.56 or later, list your saved session copies without renting
a GPU. Only the latest unexpired copy of each session appears.

```bash
nan gpu machines sessions snapshots --json
```

To reclaim storage early, wait for `removable: true` after settlement.
Download and verify any files you need first. **Deletion is irreversible.**
You lose both download and resume access. Obtain explicit approval for
the exact session and version from the list before running this command.

```bash
nan gpu machines sessions delete-snapshot SESSION_ID --confirm VERSION --json
```

Quota returns immediately. Physical cleanup runs in the background.
Every save changes the version, even for identical files. On
`snapshot_changed` or an uncertain result, list again. Never substitute
a different version without fresh approval.

#### Start and monitor one rental

With Machines, you can have up to five active rentals in total across
Machines, inference endpoints and jobs, including isolated jobs. Each rental
uses one slot regardless of GPU model. Rentals in `stopping` still count.
Without Machines, the default limit for isolated jobs is one.

Check `max_active_rentals` in `nan gpu machines capabilities --json` for the
account limit. Availability depends on inventory. If you see `endpoint_limit`,
check `nan gpu machines list`, `nan gpu jobs isolated list`, `nan gpu jobs ls`
and `nan gpu status` before requesting another rental.

**Starting spends credit.** After explicit approval, use the quoted
`quote_id` as `QUOTE_ID` and the approved `max_micros` as `APPROVED_MICROS`.
Keep these values so you can reconcile an interrupted request.

```bash
nan gpu machines start QUOTE_ID --max-micros APPROVED_MICROS --json
```

By default this requires the quoted host. To authorize one immediate
switch before purchase within the same terms, check `alternate_host=true`
in capabilities and add `--alternate-host` to the start command above.
See [Reuse a GPU between commands](#reuse-a-gpu-between-commands) for
the matching rules. On `start_options_conflict`, inspect the original
rental with `nan gpu machines list` and stop.

Save the returned `id` as `MACHINE_ID`. If the response is lost or you see
`start_outcome_unknown`, run `list` and look for the matching
`machines[].quote_id`. Only replay the original quote, maximum and host choice.
Starting a different quote can incur a second charge.

```bash
nan gpu machines list --json
nan gpu machines get MACHINE_ID --json
nan gpu machines wait MACHINE_ID --timeout 9h --json
```

The records returned by `start`, `list`, `get`, `wait` and `stop` can include
two optional RFC 3339 timestamps. Billing begins at `billing_started_at`.
At `ready_at` the VM is ready for input staging. Project transfer, program
launch and rendering still follow. To measure VM startup before staging,
parse both timestamps with their time zones and compute
`ready_at - billing_started_at`. For example, 10:00:00 UTC to 10:01:06 UTC
means 66 seconds of startup. Run `nan gpu machines get MACHINE_ID` without
`--json` to see the duration directly.

Older records can omit these fields. A failed startup can incur charges
without ever reaching `ready_at`. Treat the duration as unknown if either
timestamp is missing or they appear in reverse order. Use the final
`cost_micros` to check the actual charge.

You can also monitor progress, costs and file expiry or stop a rental in
[Dedicated GPU](https://cloud.nan.builders/gpu) under GPU Machines.

For unattended work, `wait` polls every 10 seconds. Set a positive local
`--timeout` such as `30m` or `9h`. It returns one JSON record when billing
reconciliation reaches a terminal rental status, including failed rentals.
Require `phase=done` and an `output` manifest before downloading the result.
After a temporary network failure or HTTP 429 or 5xx response, `wait`
retries the read after 10, 20 and 40 seconds, bounded by the local timeout.
It reports checkpoint limits once per local wait. Ctrl+C, a persistent read
failure or `wait_timeout` ends only the local wait. The machine can
continue spending. Check `get` or run `wait` again with the
same ID. Only an explicit `stop` requests immediate cancellation.
During execution the server tolerates a lost machine heartbeat for up to
10 minutes, within the authorized deadline. This is separate from the
CLI connection. If progress appears stale, check the last verified save
and rental status before deciding whether to stop.

Review `failure_code` before retrying or resuming.

| Failure | Check before a new purchase |
| --- | --- |
| `time_limit` | Inspect the last confirmed checkpoint and choose a longer duration or split the work. |
| `memory_limit` | Reduce peak memory usage, for example by lowering batch size. |
| `nonzero_exit` | Reproduce the error locally with a small input and check imports. |
| `output_missing` | Write and close a nonempty `/tmp/output.bin`. |
| `output_too_large` | Keep the result at or below 512 MiB by default, 1 GiB with `medium-v1` or 4 GiB with `large-v1`. |
| `staging_timeout` | Shrink the inputs or allow more time to transfer them. |
| `collection_failed` | The program finished, but the result could not be saved. Check the last confirmed checkpoint. Do not resume automatically. |
| `execution_failed` | Check compatibility with the isolated runtime, imports and temporary disk usage. |

#### Collect the result and final cost

Check `status` until `stopped` or `failed` and verify final
`cost_micros` and `billing_ended_at` if billed. A completed output can be
available before release. Download confirmed files before their
`expires_at` time. The CLI checks byte counts and SHA-256 and saves
untrusted data into new files without opening or executing the contents.

```bash
nan gpu machines output MACHINE_ID --out result.bin --json
```

#### Recover progress

GPU Machines never starts a replacement automatically. Each restart
requires a new `machines quote --resume` and a separately approved
`machines start --max-micros`. The `--recover` option applies only to
continuous programs under `nan gpu jobs isolated`.

Have your program periodically write a complete checkpoint (up to 128 MiB
by default, 256 MiB with `medium-v1` or 1 GiB with `large-v1`) to a
temporary file, close it, then use
`os.replace("/tmp/save.tmp", "/tmp/checkpoint.bin")`. When resuming, read
`/tmp/resume.bin` if present and restore application state. Use a safe
data format. Never deserialize executable code from an untrusted file.
Your program must save all state needed to resume, including any optimizer
or random generator state. The process itself is not restored.

The controller collects at most 128 checkpoints per rental. It stops
earlier if checkpoint data reaches 2 GiB by default, 4 GiB with `medium-v1`
or 16 GiB with `large-v1`. The controller spaces
intermediate saves and reserves room for a final save. If
`checkpoint_limited` is true, the latest local write may exceed the size
limit, be delayed, or fall outside the remaining intermediate budget.
Consult `checkpoint.saved_at` and `checkpoint.sha256`. Only the latest
confirmed checkpoint can be restored. Final collection is not guaranteed
after host loss or cancellation. Checkpoints and results expire 24 hours
after publication.

```bash
nan gpu machines get MACHINE_ID --json
nan gpu machines checkpoint MACHINE_ID --out checkpoint.bin --json
```

Only if you want to cancel immediately, request a stop and verify release.

```bash
nan gpu machines stop MACHINE_ID --json
nan gpu machines get MACHINE_ID --json
```

After a terminal status and with a confirmed unexpired checkpoint, use the
previous machine ID to request a new quote. For Blender, add
`--runtime blender-4.5-v1` to the command below.

```bash
nan gpu machines quote PROJECT_ID --minutes 120 --resume MACHINE_ID --json
```

Cancellation or host loss discards changes after the last confirmed
checkpoint. Use the same project digest, runtime and storage profile.
Both project and checkpoint
must have more than `max(180, minutes + 60)` minutes of validity left at
quote and launch. For an eight-hour rental, both need more than nine
hours left. You can upload the identical project again if necessary.
Confirm the new quote's
`checkpoint_sha256` matches the checkpoint you intend to resume. Obtain
fresh approval before starting the new rental. The previous charge is
separate.

#### Reproducible PyTorch project

The [example project](examples/gpu-machine) counts grid points in a
quarter circle on CUDA. It processes rows in blocks, saves the next row
and count as JSON, and writes the final count and estimate of pi as JSON
to `/tmp/output.bin`. It requires only the runtime's existing PyTorch.
From this repository, run the recovery test with a local PyTorch install.
It interrupts a small CPU run, restores the checkpoint in a fresh directory
and compares the output to an uninterrupted computation.

```bash
python3 -B examples/test_gpu_machine.py
nan gpu machines pack examples/gpu-machine --out geometry.tar --json
```

For a hosted run follow the upload and approval steps above. Choose a
short initial window such as 15 minutes. With the default grid of 32,768
cells per side the expected count is 843,314,812 and the estimate is
3.141592487692833. A fast run can finish before the controller first
collects a checkpoint.

### Long-running isolated programs

A Python bundle or a packed Docker application can run in the background
or serve a private HTTP API. Use the same reviewed inputs and size limits
as a one-shot job. **A quote uploads the bundle to NaN.** Never upload
secrets, private keys or sensitive data. The GPU runs on an external
disposable VM. Programs have no outbound network access or SSH. Package
dependencies in advance. NaN offers no guarantee of physical erasure.

The supervisor rotates ordinary stdout. Only the last 1 MiB remains for
the final result. Use `nan gpu jobs isolated logs` for a live snapshot.
Older supervisors can stop the program after 1 MiB of cumulative stdout.
A ready VM may still be starting the application. Provide a safe
`GET /health` route and check it before sending writes.

Choose `--mode background` for a worker or `--mode http` for a service that
listens on private port 8080. Keep the Docker profile unchanged, including
the `/app/job` entrypoint and no declared ports. A quote requires exactly
one duration choice. Repeat the mode on start. Verify the SHA-256, runtime,
mode, duration, region and price before approving any launch.

**Fixed duration.** Choose 5 to 43200 minutes. The maximum in EUR micros
covers startup, the chosen duration and release. One EUR is 1000000 micros.

```bash
nan gpu jobs isolated quote --python job.json --mode background --minutes 120 --json
nan gpu jobs isolated start QUOTE_ID --mode background --max-micros APPROVED_MICROS
```

**Continuous operation has no total cap by default.** For a lifetime limit
from the first reservation, pass `--max-total-micros` on start. This is
optional for both continuous modes unless you choose `--retry-isolation`.
Enter a positive integer in EUR micros
at least as large as `--max-first-window-micros` and at most 1000000000000.
The limit covers the entire chain, including billable startups even when
they fail, renewals, replacements and release. **You cannot raise or remove
the limit.** After start you can [set or lower it](#limit-total-spending-on-a-continuous-service).

A continuous quote has
`minutes: 0`, `continuous: true` and `timeout_seconds: 0`. Approve the hourly
rate from `hourly_micros` and the initial reservation from `max_micros`
independently. The first hold includes startup, a 15 minute window and
release. Reservations renew every 15 minutes while credit lasts. Check
automatic top-up settings before starting. Omit `--max-micros`.

```bash
nan gpu jobs isolated quote --image ./layout --digest sha256:HEX --mode http --continuous --json
nan gpu jobs isolated start QUOTE_ID --mode http --continuous \
  --max-hourly-micros APPROVED_HOURLY --max-first-window-micros APPROVED_FIRST_HOLD \
  --max-total-micros APPROVED_TOTAL --json
nan gpu jobs isolated get JOB_ID --json
nan gpu budget show PROGRAM_ID --json
```

When requested, `max_total_micros` in the start receipt confirms the
effective limit. Reusing the same quote can return a lower limit if the
budget was tightened. An earlier purchase with no limit or a higher limit
returns `budget_conflict`. Reusing the quote does not change that budget.
If the receipt cannot confirm the requested protection, the CLI reports
`start_outcome_unknown` and billing may continue without the requested cap.
**Do not retry the purchase** after either error. Check `nan gpu jobs isolated list`
and `nan gpu budget show PROGRAM_ID` using the root `program_id` or the original
job ID if absent.

For running programs, `max_micros` reports the current hold and
`first_window_micros` reports the initial reservation. Check `funded_until`
when present. Automatic replacement is off by default. NaN does not replay
requests.

#### Recover a continuous program from a checkpoint

Use `--continuous --recover` on **both** quote and start to authorize up to
three paid replacements after VM loss across the entire chain. This applies to
background and private HTTP programs. Check that the quote reports
`"recovery":"checkpoint"` and review the limits before approving a launch.

```bash
nan gpu jobs isolated quote --python job.json --mode background --continuous --recover --json
nan gpu jobs isolated start QUOTE_ID --mode background --continuous --recover \
  --max-hourly-micros APPROVED_HOURLY --max-first-window-micros APPROVED_FIRST_HOLD
nan gpu jobs isolated get JOB_ID --json
```

Standard recovery needs a confirmed checkpoint, verified release of the old VM,
available credit and eligible capacity. Each replacement stays in the same
broad region and has at least as much VRAM as the original GPU. It has a
new job ID and stays within the original hourly and first hold limits. **Every startup is
billable, including a failed one. There is no total spending cap by default.** A
replacement can repeat work after the last confirmed checkpoint. Design
for duplicate work and keep secrets out of the state.

Have your program read the read-only file `/nan-resume.bin` at startup.
It is empty on the first run. For each checkpoint write one line to
stdout starting with `NAN_CHECKPOINT_V1 ` (including one space), followed by
standard base64 for 1 to 65536 bytes (up to 1 MiB with persistent recovery)
and a newline. Flush the line. In
Python, this example saves the next step every 30 seconds. Replace the
sleep with a repeatable unit of work.

```python
import base64
import time
from pathlib import Path

state = Path("/nan-resume.bin").read_bytes()
first = int(state) if state else 0
for step in range(first, 10):
    time.sleep(30)
    encoded = base64.b64encode(str(step + 1).encode()).decode("ascii")
    print("NAN_CHECKPOINT_V1", encoded, flush=True)
print("complete")
```

Checkpoint lines are separate from regular output. Invalid frames can
end the job with `execution_failed`. The checkpoint stream allows a 1 MiB
burst or one full encoded checkpoint line, whichever is larger. Its budget refills
at 1 MiB per second. Exceeding it ends the program
with `output_limit`. Emit a checkpoint periodically, for example every
30 seconds. NaN collects the latest state roughly every 15 seconds.
Check `checkpoint_at` for confirmation. A line printed just before VM loss
may never have reached NaN. Only the latest confirmed state is restored.

With ordinary `--recover`, a job marked `stopping` and `interrupted` may be
looking for a replacement for up to 15 minutes from the interruption.

To keep searching, pass `--continuous --recover --persistent-recovery`
on **both** quote and start. Verify `"persistent_recovery":true` in both
responses. This also covers a nonzero program exit and a replacement startup
timeout. An unconfirmed creation always ends recovery. By default, a VM
validation failure also ends recovery.
After dispatch, NaN can only resume from a
confirmed checkpoint. For an initial `startup_timeout`, NaN can retry
without a checkpoint only if the database proves the program was never
dispatched anywhere in the chain. NaN may start up to three
paid replacements per rolling 24-hour window. After three, it waits until
the oldest attempt leaves the window. Check `recovery_retry_at` on the
current job for the next retry time, when available. Credit and the original
hourly and first hold limits still apply. **There is no total spending cap by default.**

**Optional retry after a replacement fails validation.** Add
`--retry-isolation` on both quote and start with persistent recovery.
This authorizes another billable startup and requires an explicit lifetime cap
on start. Verify `"retry_isolation":true` in both responses and
`max_total_micros` in the start receipt.

```bash
nan gpu jobs isolated quote --python job.json --mode background --continuous \
  --recover --persistent-recovery --retry-isolation --json
nan gpu jobs isolated start QUOTE_ID --mode background --continuous \
  --recover --persistent-recovery --retry-isolation \
  --max-hourly-micros APPROVED_HOURLY --max-first-window-micros APPROVED_FIRST_HOLD \
  --max-total-micros APPROVED_TOTAL --json
```

Only an automatic replacement with a confirmed purchase and an authenticated
checkpoint qualifies. If it fails with `isolation_unavailable` before it is
ready and before dispatch, NaN can carry that checkpoint to another VM
after verifying release and removing the failed VM's credentials. NaN never
runs the program on the failed VM. An initial VM validation failure or a
missing or invalid replacement checkpoint ends recovery. The same rolling
limit and budget apply to every paid replacement. While the job is
`stopping`, check `recovery_retry_at` and follow `replacement_id`. Do not
start another job to retry the purchase.

Use `nan gpu jobs isolated stop JOB_ID` to cancel the search. If the job
reaches `stopped` or `failed` without a `replacement_id`, recovery has ended
and NaN has discarded any saved checkpoint.

Check `recovery_attempts` with `get` or `list`. For checkpoint recovery,
`program_id` identifies the root job for HTTP and logs. If it is absent,
use the original job ID. Follow `replacement_id` with
`nan gpu jobs isolated get REPLACEMENT_ID` until there is no successor.
Use `previous_id` to go back. Costs and terminal states apply to each
rental separately. Stopping the original job also stops its active
replacement. Verify release of the last rental in the chain.

#### Save recent stdout

```bash
nan gpu jobs isolated logs JOB_ID --out stdout.untrusted --json
```

Use the root job ID to follow replacements or a specific ID for one rental.
This saves the last 65536 bytes of ordinary stdout in a new private file.
An empty snapshot is valid. The CLI validates the UUID, byte range,
base64 and SHA-256 digest and never prints log contents. Treat the bytes as
untrusted. The receipt includes the current `job_id`, starting byte `offset`,
`output_bytes` and `sha256`. Offsets reset when the job ID changes.

#### Call a private HTTP program

Use the original (root) job ID as a stable HTTP target across replacements.
Other job IDs address only that specific rental. Wait for `ready` and probe
`GET /health` before writes. NaN never replays requests. Verify the effect
of an uncertain POST before resubmitting it.

Use a path starting with a single slash, up to 512 ASCII
characters. Only letters, digits, underscores, hyphens and single slashes
are allowed. A POST can include a UTF-8 JSON file up to 256 KiB. Never send
secrets. No public URL, forwarded headers or redirects are needed.

```bash
nan gpu jobs isolated request JOB_ID --method GET --path /health --out health.untrusted
nan gpu jobs isolated request JOB_ID --method POST --path /predict \
  --input request.json --out reply.untrusted --json
```

Each API replica allows 36 requests per minute per member, with a burst of 6.
HTTP calls share that limit with `quote` and `start`. Each replica also
allows up to 2 concurrent HTTP requests per member. Include health checks
when planning your request rate.

The CLI saves up to 1 MiB per HTTP response in a new private file and
prints only metadata. Treat the response as untrusted. Check `status` before
using the file. The program may return a 4xx or 5xx response. The CLI rejects
redirects and never retries automatically. If you see `request_outcome_unknown`,
check the effect before submitting again, especially for a POST.

Use `nan gpu jobs isolated stop JOB_ID` to end the rental. Check
`nan gpu jobs isolated get JOB_ID` and follow any `replacement_id` until
`stopped` or `failed` confirms release of the last job. Startup and release
are billable, including failed starts.

### Managed GPU commands

Start with the [nan-gpu skill](https://github.com/helmcode/community-skills/tree/main/skills/nan-gpu)
for your favorite agent. It helps you compare live prices, prepare training
jobs and follow a deployment through release. [Install it in your project](https://github.com/helmcode/community-skills#nan-gpu)
and sign in from the same environment your agent uses.

```bash
nan auth login
nan gpu status --json
```

Try asking your agent to compare the maximum EUR cost for five minutes of
simulation on Spot and on-demand GPUs, without launching anything. Request a
fresh quote if a price expires. Review the terms before authorizing a launch.

Online GPU commands use the signed-in session even when `NAN_TOKEN` is set. Run
`nan auth login` again if the session expires or its GPU access is revoked.
Manage credit and Hugging Face access in [Dedicated GPU](https://cloud.nan.builders/gpu).
A token with read access to the selected repository is enough. Prefer a
fine-grained token restricted to it. For gated weights, request access or
accept the terms on Hugging Face with the account that owns the token.

### Handling errors in an agent

With `nan gpu ... --json`, read stdout on success. A failed command exits
with code 1 and prints one JSON object to stderr. Branch on `error` and use
`message` for the user. HTTP failures also include `status`.

```json
{"error":"quote_expired","message":"quote expired or changed, request a new quote and review the price","status":409}
```

- For `quote_expired`, obtain a new quote and ask for approval again.
- Capacity errors on inference and job quotes may include up to three
  `alternatives` with `region`, `spot`, `gpu_count` and estimated total
  `hourly_micros` in EUR. Confirm any region or Spot change, then request a
  fresh quote with `--region` and `--spot=true` or `--spot=false`. Nothing
  is reserved. Review the new total and obtain approval before launch.
- On model checks and inference quotes, use the optional `model_issue` and
  `message` to correct the repository or pass an adapter with `--lora`.
- For `launch_outcome_unknown`, billing may already have started. Check
  `nan gpu status --json` or `nan gpu jobs ls --json` before any retry.
- For `key_outcome_unknown`, check `nan gpu keys ls --json`. A key may have
  been issued. For `key_not_saved`, the message identifies the key to revoke.
- For `invalid_arguments` or `invalid_dataset`, correct the inputs first.
  A `gpu_request_failed` or unrecognized error is not permission to retry.
  If stderr is missing or unreadable, treat a purchase as unconfirmed.

### Inference

Compare [inference engines](https://nan.builders/docs/dedicated-gpu#inference-engines)
offline, without signing in or spending credit.

```bash
nan gpu engines
nan gpu engines --json
```

Start with `auto` to let NaN choose a runtime. Choose `vllm` for compatible
safetensors models when you need image input, LoRA or concurrent requests.
Use `llama_cpp` for GGUF on up to 16 GPUs. Try `transformers` for unquantized
safetensors that fit on one GPU. Managed inference never runs custom code
from public, private or gated Hugging Face repositories.

For agents, schema version 1 lists each policy or runtime in `engines`.
A null `max_gpus` means the model, engine and available hardware determine
the limit. Each `example` is an argument array for a live model check.
For `auto`, `settings` lists the common option. Read the entry matching
`inference_engine` on the quote for all settings supported by that runtime.
Use `--context-length` and `--max-sequences` only with `nan gpu quote`.

The `approval_flags` map links the independent quote fields `requires_consent`
and `restricted` to their launch flags. Get user approval for each true field.
The `consent` field describes when launch requires `--accept-unverified`.
For `quote`, check `requires_consent` on the selected offer. For `always`,
obtain explicit approval every time. Restricted weights separately require
permission to share the files with the host and `--accept-restricted`.

Sign in to check a specific repository and fetch live offers.

```bash
nan gpu status
nan gpu check owner/model
nan gpu quote owner/model --minutes 15 --region Europe --json
```

For reproducible inference, pass the same `--revision` to both commands.
Use a full Hugging Face commit SHA with 40 lowercase hexadecimal characters.

```bash
nan gpu check owner/model --revision "$REVISION" --engine vllm --json
nan gpu quote owner/model --revision "$REVISION" --engine vllm --minutes 15 --json
```

The pin applies to the base model. The adapter has its own `lora.revision`.
If the server cannot confirm the selected revision, the CLI rejects the
response before showing offers. Compare `revision` on the selected quote
with the deployment in `nan gpu status --json`. The optional
`inference_capabilities` object describes the API's configured profile.
It may include an engine version or build digest, a tokenizer revision,
chat template hashes, reasoning settings and JSON schema support.
`supported_unverified` means the profile supports the option but the
combination still needs a live test. These fields do not attest the host.
The optional `startup_phase` may be absent once the endpoint is ready.

For Qwen4, `chat_template_sha256` identifies the published file (CRLF) and
`loaded_chat_template_sha256` identifies the text vLLM expects after reading
it (LF). These hashes differ. When a chat response or its first streaming
chunk includes `nan_runtime`, compare each hash with the same field in
`inference_capabilities`. Missing runtime evidence leaves verification open.

A quote reserves no credit. Inspect the GPU, region and expiry. For a fixed
duration, `max_cost_micros` is the maximum total. For continuous inference
it covers the first window only. One EUR is 1,000,000 micros.
Both `check` and `quote` resolve the engine automatically. Repeat the same
selection on both commands. Use `--engine vllm` with `--lora owner/adapter`
for adapters. If `model_issue` is `adapter_only`, check the suggested base and
adapter IDs in `suggested_base_model` and `suggested_lora` when present.
Review the repositories before running the suggested `nan gpu check`.
This never starts a rental. For GGUF, choose a format from `quantizations` with the
`:FORMAT` suffix or `--quantization FORMAT`.

```bash
nan gpu check owner/model-GGUF --json
nan gpu check owner/model-GGUF:Q4_K_M
nan gpu quote owner/model-GGUF --engine llama_cpp --quantization Q4_K_M --minutes 15 --json
nan gpu check owner/model --engine transformers
```

For a private LoRA from one of your completed NaN `finetune` jobs, use the
original base model and `--lora-job` instead of `--lora`. Keep the result
available through startup. NaN checks ownership, artifact expiry and the
training revision, without requiring you to publish the adapter on the Hub.

```bash
nan gpu check owner/model --lora-job JOB_UUID --engine vllm --json
nan gpu quote owner/model --lora-job JOB_UUID --engine vllm --minutes 15 --json
```

Check the adapter revision in `lora.revision` and the usual consent flags
before launch. For paired comparisons choose a single GPU with prefix
caching disabled. A managed job adapter requires `--accept-restricted`.
If the artifact is unavailable, check `nan gpu jobs show JOB_UUID`.

`llama_cpp` and the experimental `transformers` backend serve text with
one sequence and no adapter. Set `--context-length` on a quote to adjust
the token limit. Check `inference_engine`, `quantization` and the final
price before launch. A `quantization_unavailable` error can include
`quantizations` for a new check. A `verified` validation status means
this account generated output with the same model revision and engine.
For `engine_mismatch`, verify the requested model, adapter, engine and format
before requesting another quote. For `unrecognized_engine`, update the CLI
and run the check again.
`compatible` and `experimental` are estimates. Always review
`requires_consent` separately.

**Launch spends GPU credit.** For a fixed duration of 5 to 120 minutes, pass
the quote ID and a maximum total in EUR with up to six decimal places.
Billing includes startup from allocation and release until verified.
Spot can be interrupted. Fixed-duration inference ends without renewal.
For restricted weights or unverified compatibility, review the warnings and
the consent flags in `nan gpu launch --help` before proceeding.

**If a launch times out or returns an unreadable response, billing may have
started.** Run `nan gpu status` for inference or `nan gpu jobs ls` for jobs.
Check for an existing allocation before retrying or requesting a new quote.

```bash
nan gpu launch QUOTE_ID --max-eur 1.25
nan gpu status --json
nan gpu stop DEPLOYMENT_ID
```

To avoid interrupting active inference, stop sending new requests from all
clients and use `nan gpu stop DEPLOYMENT_ID --if-idle`. If requests remain,
the server returns `requests_pending` (HTTP 409). Billing continues. Wait for
those requests to finish and issue the conditional stop again. The CLI
makes one request and never falls back to an unconditional stop.

Check status until the endpoint is ready or the stop is confirmed. Send your
dedicated inference key only to `https://api.nan.builders/dedicated/v1` with
model `dedicated/ENDPOINT_ID`. A key can access your dedicated endpoints.
Creation requires a new file, mode 0600 on Unix. The CLI never prints the key,
even with `--json`. Keep the file outside repositories.

```bash
nan gpu keys ls
nan gpu keys create workstation --out "$HOME/.config/nan/gpu.key"
nan gpu keys revoke KEY_ID
```

### Continuous inference and automatic replacement

Use `--continuous` for on-demand inference only. Omit `--minutes` and
`--spot`. Pin the model revision when reproducibility matters.

```bash
nan gpu quote owner/model --revision "$REVISION" --engine vllm --continuous --json
```

**Continuous inference has no total cap by default.** After launch you can
[limit total spending](#limit-total-spending-on-a-continuous-service).
The reservation renews every
15 minutes while credit lasts. Check your account's automatic top-up settings
before launch. Startup and release are billable for the original GPU and
its replacements, including failed starts. Review both limits on the offer.

- `demand_cap_micros` is the maximum hourly rate, including replacements.
  It equals `hourly_micros` on the quote.
- `first_window_cost_micros` covers the first 15 minutes plus startup and
  release. Later renewals and replacements can cost more in total.

Pass both approved limits in EUR with up to six decimal places. The example
authorizes up to EUR 1.234567 per hour and an initial hold up to EUR 0.700001.
Omit `--max-eur`. Review and supply `--accept-restricted` and
`--accept-unverified` separately when required.

```bash
nan gpu launch QUOTE_ID --continuous --max-hourly-eur 1.234567 --max-first-window-eur 0.700001
nan gpu status --json
nan gpu stop ENDPOINT_ID
```

By default, after an interruption of a ready GPU, NaN can start up to 3 automatic
replacements. The limit resets after 24 hours of uninterrupted ready time.
Recovery can pause if capacity or credit runs out or the limit is reached.

For persistent recovery, add `--persistent-recovery` alongside `--continuous`
to **both** quote and launch. Both responses must confirm
`"persistent_recovery":true`. NaN retries transient failures even during
startup and keeps searching for capacity under the approved hourly ceiling
while credit lasts. An unconfirmed purchase without allocation evidence ends
recovery. After three paid replacements in a rolling 24-hour
window, NaN waits until the oldest attempt leaves that window. Check
`recovery_retry_at` in `nan gpu status --json` for the next retry time
when available. **There is no total spending cap by default.**

Run `nan gpu incidents --json` for up to 100 recent events over 30 days.
Each event includes its UTC time, workload, stable endpoint or program ID
and rental ID. A recovered program has acknowledged the supervisor. Probe
your HTTP health route before sending writes.

Check `status`, `recovering`, `recovery_attempts` and `reservation_expires_at`.
Each allocation can have a different `id` and rate. The same
`dedicated/ENDPOINT_ID` remains in use. NaN does not replay interrupted
requests. Check the outcome before resubmitting them.

Use the stable `endpoint_id` from status to stop renewals and replacements,
including during recovery. Use `--if-idle` to protect pending requests.
Check status until release is confirmed.

### Route dedicated chat traffic and recover responses

With a dedicated account key, send a chat completion to
`POST /dedicated/v1/chat/completions`. Replace A and B below with the
lowercase stable IDs of two separately funded, compatible endpoints.
Both bill while idle. Use the same public model, pinned revision, region
and effective engine settings.

| Model selector | Behavior when both endpoints are healthy |
| --- | --- |
| `dedicated/A+B` | Prefer A and keep B as standby. |
| `dedicated/A+B@balanced` | Prefer the endpoint with fewer active requests. |
| `dedicated/A+B@canary-10` | Send each request to B with 10% probability. |

Use an integer from 0 to 100 for the canary percentage. Either endpoint
can take all traffic on failure. Before stopping A, switch all callers to
B directly or to a new pair with B first. Stopping A disables the old pair.
Use `nan gpu stop A --if-idle` to protect in-flight requests.

For an optional recoverable, non-streaming request, add `nan_request_id`
to the JSON body. Use a fresh lowercase UUIDv7 within one minute of its
creation and keep the request at or below 256 KiB. If disconnected, repeat
the identical bytes with the same account key and ID within ten minutes of
the UUID timestamp. Once admitted, generation can continue after disconnect.
A successful response up to 360 KiB can be retrieved if saved. On
`request_pending`, wait at least a second. If the outcome is unknown or
expired, do not automatically submit a new ID. An interrupted generation
or lost stream cannot be resumed.

### Limit total spending on a continuous service

Use the stable `endpoint_id` from `nan gpu status --json` for inference.
For a continuous background or private HTTP program, use the root
`program_id` from `nan gpu jobs isolated get JOB_ID --json`. If absent, use
the original job ID. A single limit covers the entire replacement chain.

```bash
nan gpu budget show ENDPOINT_ID --json
nan gpu budget set ENDPOINT_ID --max-eur 42.50 --confirm
```

**Once set, a limit can only be lowered.** You cannot remove it or set it
below charges plus outstanding holds. Use 0.000001 to 1000000 EUR with up
to six decimal places. The limit includes past spending, startup, failed
starts and release. The hourly and first hold limits still apply.

In JSON, `limit_micros` of zero means no total cap. Otherwise subtract
`spent_micros` and `held_micros` from `limit_micros` to find the uncommitted
amount. NaN stops renewing or buying replacements when the next hold
would exceed the limit. A budget does not guarantee runtime or cancel an
active reservation. If a change returns `budget_outcome_unknown`, billing
may continue. Run `nan gpu budget show ENDPOINT_ID` before retrying.

### Limit daily or monthly reservations

Use the same stable ID and add `--period daily` or `--period monthly`
to either command. For example, inspect the daily limit with
`nan gpu budget show ENDPOINT_ID --period daily --json`. Set or lower it with
`nan gpu budget set ENDPOINT_ID --period daily --max-eur 20 --confirm`.

The limit covers gross reservations created within the UTC calendar day
or month, including holds from before enrollment. In period receipts
`period` identifies the window, `held_micros` contains that cumulative
amount and `spent_micros` is zero. Releases do not replenish headroom
until the next period. All three limits apply independently. A rollover
does not restart a stopped service. Omit the flag for lifetime accounting.

### Compare a LoRA with its base on one GPU

Use one **ready** single-GPU vLLM LoRA endpoint with prefix caching disabled.
This works with compatible managed and Hub adapters. Use the same private
key file and `cases.jsonl` format as in the two-endpoint example below.
Keep other clients off this rental if you want to measure its cost.

```bash
mkdir -m 700 nan-paired &&
  nan gpu compare --paired ENDPOINT_UUID --key-file "$HOME/.config/nan/gpu.key" \
    --input cases.jsonl --send-messages --out nan-paired/results.jsonl \
    --json > nan-paired/summary.json
```

Use a fresh directory for each run. Each pair sends the same messages
sequentially to `dedicated/ENDPOINT_UUID:base` and `dedicated/ENDPOINT_UUID`.
The CLI checks the listed endpoint once. It sends a fresh comparison UUID on
both chat requests and scores answers locally. Never combine `--paired` with
`--base` or `--variant`. Comparison leaves the rental running and billing.

The summary and rows include `paired`, `comparison_id`, a shared `endpoint_id`
and distinct `selector` values. Each successful arm includes the same rental
ID, vLLM engine, base revision, and the variant name. The adapter arm also
includes its revision. Execution IDs appear only in the per-case report.
For `comparison_evidence_mismatch`, check the endpoint and rental state.
Identity mismatches produce no report. Requests may already have run.
An HTTP 400 or unreadable response after a valid pair preserves the earlier
results. Check `status: stopped` and `stop_reason` (`request_rejected` or
`response_unreadable`). Review the affected row before retrying.

After you finish with the endpoint and release the GPU, check the cost with
your signed-in CLI session. This sends only the rental and comparison IDs
from the local summary.

```bash
nan gpu comparison-cost --summary nan-paired/summary.json --json
```

For `pending`, check again after settlement. For `shared`, activity could
not be attributed exclusively to this run. Only `settled` returns the full
rental total in EUR micros. GPUs bill by time, including startup and release.
The CLI reports rental averages only for a complete run with two valid
responses per case and matching request counts. Each of `average_per_valid`,
`average_per_100_valid` and `average_per_pair` is an exact fraction
(`numerator_micros` divided by `denominator`) or `null` if unavailable.

### Compare two dedicated endpoints

Check `nan gpu status --json` and pick two distinct **ready** endpoint IDs
under the same account. Use a dedicated account key saved by `nan gpu keys
create` in a private file. The comparison never creates a key, buys GPUs or
stops either endpoint. Both rentals keep billing until released.

Save a UTF-8 file named `cases.jsonl` with one JSON object per line. Start with
a small synthetic sample and inspect the messages before sending them.

```jsonl
{"id":"a","task":"math","messages":[{"role":"user","content":"Reply with the result of 2 + 2. Digits only."}],"exact":"4"}
{"id":"b","task":"math","messages":[{"role":"user","content":"Give the sum of 2 and 2 as JSON with a sum field."}],"fields":{"sum":4}}
{"id":"c","messages":[{"role":"user","content":"Quote the title from this heading. Article 1. Scope"}],"citations":["Article 1"],"exclude":["Article 2"]}
```

```bash
nan gpu compare --base BASE_ENDPOINT_UUID --variant VARIANT_ENDPOINT_UUID \
  --key-file "$HOME/.config/nan/gpu.key" --input cases.jsonl --send-messages \
  --max-tokens 512 --timeout 60s --max-duration 30m --max-failures 3 \
  --out results.jsonl --json
```

Only the text messages, endpoint selector and generation settings go to the
dedicated chat API. The CLI checks that the account key lists both endpoints
and sends one pair at a time with temperature zero. A listed endpoint may
still be loading. A 503 stops the comparison. There are no automatic retries.
The duration limit applies to the comparison, never to the rentals.

- Give each case a unique, non-sensitive `id`. Optionally group cases by
  `task`. Use short labels and JSON field names of up to 64 ASCII letters,
  digits, periods, underscores or hyphens, beginning with a letter or digit.
  Use text-only system, user or assistant messages. Keep the file within
  1,024 cases, 128 KiB per line, 256 messages per case and 8 MiB total.
- Scoring runs locally. `exact` includes whitespace. `fields` matches the
  selected top-level JSON fields, preserving types and number spellings.
  `citations` requires all literal substrings. `exclude` forbids each literal
  substring. Matching is case-sensitive. All rules must pass. Omit rules to
  leave the case unscored.
- The summary counts variant wins and losses on valid pairs scored on both
  sides. `by_task` identifies groups by their first input row, starting at 1.
  `usage_samples` counts responses reporting both token counts. Costs and
  effective model, adapter and runtime evidence remain `null` when unknown.
- Check `status` even on exit 0. `complete` means every pair was valid,
  `partial` includes failed pairs, and `stopped` includes a `stop_reason`.
  Empty answers, truncations, network errors and HTTP failures count as
  delivery failures. An incorrect but complete answer is a scoring loss
  only when the base passed. The failure limit counts failed pairs across
  the run. Authentication, availability and rate-limit errors can stop it
  sooner. Limits are 1–8,192 output tokens, 1–10 failed pairs, 1s–2m per
  request and 1s–2h overall. The example uses the defaults.
- Without `--out` the command writes only a summary. With `--out` it creates
  a new private JSONL file with per-rule results, HTTP status, elapsed time
  and observed tokens for each side, including skipped rows after a cutoff.
  Add `--include-answers` to store final answers for your own local evaluator.
  Missing or truncated text, reasoning fields and responses over 64 KiB stay
  out of the answer export. Recognizable inline reasoning or credentials
  trigger `answer_withheld`. Treat answers as sensitive, untrusted text.
  Never execute model output or commit the key, cases or report.

### Import a Hugging Face dataset

Sign in with `nan auth login`. Choose one UTF-8 JSONL file in a dataset
repository and copy the full 40-character commit SHA from its history.
Check the file locally first.

```bash
nan gpu jobs import-hf owner/dataset --revision COMMIT_SHA --file data/train.jsonl --json
```

For a private or gated dataset, get access on Hugging Face first. Set
`HF_TOKEN` locally through your secret manager with read access to that
repository. Add `--use-hf-token` to each command. By default the CLI uses
anonymous Hugging Face access even if the variable is set. Never pass a
token as a command argument.

The CLI checks [dataset metadata](https://huggingface.co/docs/huggingface_hub/package_reference/hf_api#huggingface_hub.HfApi.dataset_info)
before downloading a single file into memory. It verifies the revision,
size and any LFS SHA-256 digest. It never runs dataset code. A successful
preview returns `valid`, `uploaded: false`, `revision`, `rows`, `bytes` and
`sha256`. Review the pinned file and your permission to share its contents
with NaN and the rented GPU before adding `--upload`.

```bash
nan gpu jobs import-hf owner/dataset --revision COMMIT_SHA --file data/train.jsonl --use-hf-token --upload --json
```

The upload sends the validated JSONL file to NaN. The JSON result includes
the preview fields with `uploaded: true` and the dataset `id` to use as
`--data-id`. Compare `revision` and `sha256` with the preview to verify the
source and contents. The Hugging Face credential stays with the Hub.
Neither step starts a job or rents a GPU. The same 8 MiB total and 64 KiB
per line limits as `nan gpu jobs upload` apply. Use one `{"text":"..."}`
per line for up to 100,000 samples or 128–512 distinct
`{"positive":"...","negative":"..."}` pairs. Duplicate JSON keys and
recognizable credentials are rejected. Convert other layouts to this
format before importing.

### Prepare assistant-only training data

Use JSONL conversations like `{"messages":[{"role":"user","content":"2 + 2?"},{"role":"assistant","content":"4"}]}`. Alternate turns, ending with an
assistant answer. Use an optional initial system message except on Gemma.
Choose the matching static layout (`chatml`, `llama3` or `gemma`) and a full
40-character lowercase Hugging Face commit SHA. Use a trusted virtual
environment with `tokenizers==0.22.2` on Python 3.10+ or `tokenizers==1.0.1`
on Python 3.11+. If you see `tokenizer_unavailable`, check the interpreter
used by the CLI with `python3 -I -c 'import tokenizers; print(tokenizers.__version__)'`
and verify the model's tokenizer file at the chosen revision. Version 1.0.1
does not expose token offsets. The CLI rejects ambiguous answer boundaries
during the mask check. You can check the same input with 0.22.2 for native
offsets. Preparation fetches
`tokenizer.json` from the Hub without executing repository code. Use
`--use-hf-token` only for authorized access with an existing local read token.

```bash
nan gpu jobs prepare-chat owner/model --revision COMMIT_SHA --format chatml \
  --input train.jsonl --validation valid.jsonl --sequence-length 512 --json
```

The mask supervises assistant content only. End-of-turn markers receive no
training loss. Test that the adapted model stops correctly on unseen cases.

Preview up to 10,000 training rows and 16 optional validation rows, with
64 KiB per line and 8 MiB total. Inspect the supervised token count and
lengths. Fix duplicates, overlap and invalid masks before continuing. Use
`--out ready.jsonl` to save private plaintext data locally. Upload with
`nan gpu jobs upload ready.jsonl --json` only after authorizing data sharing.
Quote with the same revision and sequence length as the preview.

```bash
nan gpu jobs quote finetune owner/model --revision COMMIT_SHA \
  --data-id DATA_ID --sequence-length 512 --minutes 30 --json
```

`--revision` applies only to new `finetune` jobs. On `revision_mismatch`,
stop and check the commit. Resume keeps the original revision.

### Reclaim GPU storage

Use CLI 0.2.51 or newer to inspect shared job and Machine storage. These commands show metadata or preview a selection without deleting anything.

```sh
nan gpu storage status
nan gpu storage ls --json
nan gpu storage rm FILE_ID --dry-run
nan gpu storage clean --dry-run --json
```

Check available bytes, reserved results, input slots and file limits separately. Use the file ID from `ls`. A job ID identifies a rental and can have several files. Bulk cleanup selects eligible results and inputs used by finished jobs across the account. It skips checkpoints and unused uploads. Active workloads, unexpired unused quotes, active plans, recovery dependencies and incomplete uploads protect files.

Save anything you need first. Removing a checkpoint individually can prevent recovery. After reviewing the exact files and total bytes, repeat the same `rm FILE_ID` or `clean` command with `--confirm TOKEN` using the preview's `confirmation` value in place of `TOKEN`. Omit `--dry-run` when confirming. Deletion is irreversible. It frees quota immediately and purges the stored objects in the background. Job history stays available. If the selection changes, preview again. If the outcome is uncertain, check `ls` before taking any further action and never retry automatically.

### Managed jobs

```bash
nan gpu jobs upload ./train.jsonl --json
nan gpu jobs quote finetune owner/model --minutes 30 --data-id DATA_ID --rank 8
nan gpu jobs quote simulation --minutes 5 --steps 100 --seed 7
```

Only upload data you may share with the rented GPU. Use UTF-8 JSONL without
a BOM, up to 8 MiB total and 64 KiB per line including the newline. Use one `{"text":"..."}` per line for `train` and `finetune`. For
`abliterate`, supply 128 to 512 `{"positive":"...","negative":"..."}`
pairs with unique prompts. `quantize` needs a model only. The Monte Carlo
simulation runs without a model or dataset. See `nan gpu jobs quote --help`
for settings.

For a local llama.cpp export, request a GGUF preset. For a runtime supporting
ModelOpt W4A16_NVFP4, request a weight-only NVFP4 checkpoint. Both require
a compatible dense floating-point Llama, Mistral, Qwen2 or Qwen3 model.
Omitting the flag keeps the custom INT8 layout. Check the full list with
`nan gpu jobs quote --help`. These commands only request prices.

```bash
nan gpu jobs quote quantize HuggingFaceTB/SmolLM2-135M-Instruct --quantization gguf-q4_k_m --minutes 10 --json
nan gpu jobs quote quantize HuggingFaceTB/SmolLM2-135M-Instruct --quantization nvfp4 --minutes 10 --json
nan gpu jobs quote abliterate OWNER/MODEL --adapter --data-id DATA_ID --minutes 60 --json
```

For dynamic block FP8 use `--quantization fp8`. AWQ and GPTQ require
`--quantization awq` or `--quantization gptq` and `--data-id DATA_ID` for
a calibration dataset with 8 to 64 distinct text examples of 2 to 256 tokens
each, 128 to 4096 in total. Check eligibility with a quote. Both produce
compressed-tensors checkpoints with four-bit weights and 16-bit activations.

Use `finetune` with `--base-precision nf4` for QLoRA on compatible dense
floating-point weights. The job packs the frozen base in NF4 and exports
the trained LoRA. The quote still reserves memory conservatively.

With `--adapter`, paired abliteration attempts to produce an attention LoRA.
It requires a supported base and does not guarantee a change in behavior.
A quality gate can reject an artifact after billable allocation. Review
the report independently before use. Uploading, publishing and deploying
are separate actions.

Choose a quote and approve its cost before the paid launch.

```bash
nan gpu jobs launch QUOTE_ID --max-eur 1.25
nan gpu jobs ls
nan gpu jobs show JOB_ID --json
nan gpu jobs download JOB_ID --out result.tar
```

#### Understand a managed job failure

A launch refused with HTTP 409 keeps `error: "quote_expired"`. A job that
failed after launch keeps its original `failure` or `failure_code`. When
available, `failure_reason` adds context to JSON output from `jobs launch`,
`jobs show` and `jobs ls`. Read it on the
deployment or job object, or on the error object in stderr for a refusal.

| Reason | Meaning |
| --- | --- |
| `price_increased` | The GPU price rose after the quote. |
| `capacity_unavailable` | The requested capacity is no longer available. |
| `quote_terms_changed` | The quote terms changed. |
| `offer_changed` | The selected GPU offer changed. |
| `startup_budget_exhausted` | The job used its startup allowance before becoming ready. |
| `allocation_rejected_or_unconfirmed` | NaN could not confirm the allocation. Check for an active rental before proceeding. |

For `price_increased`, the CLI may show a pair of positive retail estimates
in EUR micros. `new_hourly_micros` is the hourly rate and
`new_max_cost_micros` is the estimated maximum total. These figures are for
comparison only. They cannot authorize a launch. The CLI never purchases
another GPU in response to a diagnostic. Check for active allocations,
request a fresh quote and obtain approval before another purchase.

#### Publish a finished model or adapter

To publish one finished model or adapter, use a trusted installation of
Python 3 with `huggingface_hub` available in isolated mode (`python3 -I`).
Configure a separate local `HF_TOKEN` with permission to create private
model repositories and write their contents. Never put it in a command
argument or share it with an agent. The existing read connection is unchanged.

```bash
nan gpu jobs publish JOB_ID --private-repo OWNER/NEW_NAME --confirm --json
```

This command downloads the artifact locally, checks the selected files,
then creates a **new private** model repository in your own account.
It excludes the report, training examples and checkpoints. Only proceed
if your license permits redistribution. Keep visibility private throughout
the transfer. The CLI checks visibility but cannot prevent another session
from changing it. An interruption may leave an incomplete repository.
Verify the returned commit before deploying the model.

Add `--wait` to publish an existing job as soon as its result is available.

```bash
nan gpu jobs publish JOB_ID --wait --private-repo OWNER/NEW_NAME --confirm --json
```

Keep the CLI open. It checks every 15 seconds for up to three hours.
Publication starts only if the archive becomes available in time.
Use the immediate command instead if your agent has a shorter timeout. The limit applies only to waiting.
A failed job, expired session or interrupted wait ends the command.
Canceling the wait leaves the rental unchanged. Once the transfer starts,
an interruption may leave files on the Hub. Check the destination before
retrying. JSON mode emits only the final publication result on stdout.
Without `--wait`, publishing still requires a completed job immediately.


Use `nan gpu jobs stop JOB_ID` to request a final stop. Download when
`job_state` is `done` and `artifact_bytes` is positive. The CLI checks each
part's size and content type and never overwrites or extracts the archive.
Save keys and archives on a filesystem that supports hard links.
After an interruption, wait until the rental's `status` is `failed` or
`stopped`. Inspect `nan gpu jobs show JOB_ID --json` before resuming.
`step` tracks computation. `checkpoint_step` is the last confirmed save,
`checkpoint_lag_steps` is the gap and `restored_step` is where a continuation
actually restarted. Unknown values never imply zero. A save in progress
can fail. Stopping cannot force a new save.

For example, with 1,025 steps computed and 1,017 saved, up to eight steps
may need repeating. When `has_checkpoint` is true and the saved step is
acceptable, request a free quote using the original job kind.

```bash
nan gpu jobs quote finetune --resume-from JOB_ID --min-checkpoint-step 1017 --minutes 15
```

Review `job.resume_step`, `job.resume_file`, `job.resume_fingerprint` and
the maximum price before a separate paid launch. For `checkpoint_too_old`,
review the save status and possible repeated charges. Never add
`--allow-stale-checkpoint` automatically. This explicit opt-in permits a
stale or unverified save, and never lowers an explicit minimum. If the
server reports `checkpoint_already_resumed`, reconcile with
`nan gpu jobs ls` before considering another purchase.
Completed uploads, checkpoints and artifacts normally expire after 24 hours.
To collect a plan's final archive automatically on a connected machine,
run `nan gpu jobs download ROOT_ID --plan --wait --out result.tar`.
Keep the command running in a trusted directory. It checks the root once
a minute while active, stops on a failed read or one hour past the plan deadline and never purchases or
cancels a rental. Interrupting the command leaves the plan running. Run
it again after a disconnect. Without `--wait` it checks once. Only a
completed plan with a finished final job is downloaded. The private file
must be new. It is never extracted. Server retention remains 24 hours.

Long plans can extend encrypted input retention with consent and retire
a replaced checkpoint early after verifying the restore and new progress.
Job inputs need more than three hours remaining at quote and launch.

### Optional automatic job continuations

By default, each rental needs a separate launch. A plan lets the server
buy further segments even after you close the CLI. Agents should obtain
explicit approval for the total, deadline and segment count before enabling
one. Start with a running, original single-GPU `train`, `finetune` or
`simulation` job. A resumed job cannot be a new root.

Inspect the root ID and limits with `nan gpu jobs show ROOT_ID --json`.
For example, to authorize up to three rentals in total for up to €12.50,
set `UNTIL` to a future RFC3339 deadline including the time zone, then run

```bash
nan gpu jobs plan enable ROOT_ID --max-eur 12.50 --max-segments 3 --until "$UNTIL" --confirm
nan gpu jobs plan show ROOT_ID --json
```

The total budget and segment count both include the original rental.
Standard plans allow 2–10 segments of 5–120 minutes each.
`plan.spent_micros` tracks settled charges in millionths of a euro.
Check the current job for ongoing usage. The server accounts for holds,
available credit and the next rental's full maximum. Startup, service and
release must fit before the deadline. The deadline limits new purchases
and does not stop a running job.

Only a timeout or Spot interruption with a healthy, advancing checkpoint
can trigger another purchase. The model, GPU, region, Spot or on-demand
setting and rental minutes stay fixed. Prices may change. Check
`plan.state` and `plan.reason` if capacity, access, files or limits prevent
continuation. A plan does not guarantee completion.

**Long-running plans** allow 11–1008 segments. The deadline must be
within 31 days. Get explicit approval for both the automatic purchases
and input retention before enabling one. For example, with a €100 total
limit, at most 48 rentals and an approved deadline in `UNTIL`, run

```bash
nan gpu jobs plan enable ROOT_ID --max-eur 100 --max-segments 48 --until "$UNTIL" --long-running --retain-input --confirm
```

Both flags are required even for simulations. Omit both for 2–10 rentals.
Enrollment and each confirmed purchase can extend encrypted input
retention to 24 hours from that event, capped at three hours past the
deadline. A later existing expiry is preserved. After a successful restore
and verified progress, the latest checkpoint replaces the previous one.
Check `plan.long_running` and `plan.retain_input` in `plan show --json`.
Both are true for long-running plans and absent for standard plans.
If matching capacity or an exchange rate is unavailable before purchase,
a long plan checks again in up to three minutes while the next rental
still fits before the deadline and the files remain eligible. Waiting
does not extend retention or authorize an additional purchase.

**Cancel future purchases separately from stopping a running job.**
Cancellation also stops future input extensions. It does not erase the
current checkpoint or shorten an existing expiry.

```bash
nan gpu jobs plan cancel ROOT_ID --confirm
nan gpu jobs plan show ROOT_ID --json
```

Use `plan.current_id` as `CURRENT_ID` in `nan gpu jobs show CURRENT_ID`.
If the rental is still running and you want to stop it, use
`nan gpu jobs stop CURRENT_ID` and verify release. Billing can continue
until release. If a change times out or returns `plan_outcome_unknown`,
check `nan gpu jobs plan show ROOT_ID --json` before retrying. Never infer
that a purchase was prevented from a missing response.

## Deploy apps from GitHub

Sign in with `nan auth login`, connect GitHub in the NaN portal, then run
`nan deploy --space demo --dry-run` in a GitHub checkout. Review the
repository, branch and visibility before creating a public app. Use
`nan apps ls` to find an existing app. Automatic deployments require a
branch and exact GitHub names. Choose a fresh app name. Removing an app
deletes its disk but can leave environment variables behind. Remove both
runtime and build variables before deleting the app.

See [Deploying and managing apps](docs/apps.md) for workers, builds, logs,
environment variables and confirmation flags.

## Agent runs

`nan run` starts an agent (Pi, Pi + Gentle Shell or Hermes) in one of your
[workspaces](https://cloud.nan.builders) and streams what it does. The run
happens in the workspace, not on your machine: it keeps going if the command
stops, and its log stays on nan.builders.

```bash
nan run "review PR 42 and write the findings to artifacts/review.md"
nan run --ws develop --cwd /home/nan/projects/api -f task.md
git diff | nan run -
id=$(nan run --detach "upgrade the dependencies")
```

| Flag | Default | |
|---|---|---|
| `--ws NAME` | your only workspace | Workspace to run in. Required when you have more than one. |
| `--agent pi\|pi_gentle\|hermes` | `pi` | Agent to run: `pi_gentle` is Pi with Gentle Shell. The workspace must have it installed. |
| `--model M` | the agent's own | Model for the agent. Required with `--byok-secret`. |
| `--byok-secret NAME` | NaN inference | Run on your own provider key: the name of a provider key secret you saved. See below. |
| `--cwd PATH` | `/home/nan` | Folder in the workspace. |
| `--worktree` / `--no-worktree` | auto | Work on a separate branch, or in the folder itself. See below. |
| `--timeout D` | `30m` | Stop the run after this long, `1m` to `2h`. |
| `--detach` | | Queue the run, print its id and return. |
| `--json` | | Events as JSON lines, then the finished run object. With `--detach`, the run object. |
| `--idempotency-key K` | | Retrying with the same key and request returns the run already created. |
| `-f FILE` | | Read the prompt from a file (`-` for stdin). |
| `--token-file PATH` | | Authenticate with the token on the first line of `PATH`. See [Authentication](#authentication). |

**Git branch.** By default (auto) a run inside a git repository works on its
own branch, `nan-run/<first 8 chars of the run id>`, and commits there. It
never pushes, and your checkout is untouched. Outside a repository it works in
the folder itself. `--worktree` forces a branch (and fails outside a
repository); `--no-worktree` works in the folder even inside a repository.

**Your own provider key (BYOK).** `--byok-secret NAME --model ID` runs the
agent on your own key instead of NaN inference. `NAME` is a secret of kind
`provider_key` you saved with `nan secrets set` or in the portal (Settings > Secrets > Provider key:
Anthropic, OpenAI, Google Gemini or any OpenAI-compatible endpoint), never the
key itself; `ID` is a model your provider serves. Your provider bills the run
and NaN does not meter it. Without a NaN inference plan, an active workspace
of your own is enough. These runs need your `nan auth login` session: a
platform token or an API key cannot start them (a prompt can make the agent
print the key it holds), but can trigger an automation that uses your key.
Hermes cannot use an Anthropic key yet. Docs: <https://nan.builders/docs/runs>.

```bash
nan secrets ls                                               # KIND provider_key, PROVIDER, BASE URL
nan run --byok-secret ANTHROPIC_KEY --model claude-sonnet-4-5 "fix the flaky test"
```

**Queue.** If the workspace is already running as many runs as its size
allows, the run waits as `queued` and starts when one of them ends.

**In the portal** the same settings have other names: Folder is `--cwd`,
Separate branch is `--worktree` / `--no-worktree`, Time limit is `--timeout`,
and Task is the prompt.

While it streams, **Ctrl-C** detaches and leaves the run going, and prints how
to pick it up again. A second Ctrl-C within 2 seconds cancels the run.

`--detach` exits 75 on purpose (the run is still going), so under `set -e`
allow for it:

```bash
id=$(nan run --detach "upgrade the dependencies") || [ $? -eq 75 ]
```

A script that may retry should pass `--idempotency-key`: a retry after a lost
connection then gets the run it already started instead of a second one.

Everything the agent prints is shown with escape sequences and control
characters removed: the output comes from your workspace, and it is not
allowed to drive your terminal.

```bash
nan runs ls [--ws NAME] [--state S] [--limit 20] [--json]   # newest first
nan runs show <id> [--json]                                 # state, result, prompt
nan runs logs <id> [-f] [--after N] [--json]                # -f follows until it ends
nan runs cancel <id> [--json]
nan runs proposal <id> [--diff] [--json]                    # what an automation run proposed
nan runs reject <id> [--reason R]                           # turn the proposal down
```

### Automations, approvals and secrets

From the CLI you can create, change and run automations, manage their
triggers, read their webhook deliveries, see what waits for your approval,
and manage your secrets (values go in, only names and metadata come out):

```bash
nan automations ls [--json]
nan automations show <id|name> [--json]
nan automations create -f automation.yaml                   # YAML or JSON, - for stdin
nan automations edit <id|name> -f changes.yaml              # only the fields in the file change
nan automations enable|disable <id|name>
nan automations rm <id|name> [--yes]
nan automations triggers ls <id|name> [--json]
nan automations triggers add <id|name> -f trigger.yaml [--json]   # webhook URL + secret shown ONCE
nan automations triggers edit <id|name> <trigger-id> -f changes.yaml
nan automations triggers rotate <id|name> <trigger-id> [--url] [--secret] [--no-grace]
                               [--signing-secret-file PATH | --signing-secret-stdin] [--json]
nan automations triggers rm <id|name> <trigger-id> [--yes]
nan automations run <id|name> [--input @payload.json | --input - | --input JSON] [--detach] [--json]
nan automations deliveries <id|name> [--limit 50] [--json]
nan approvals ls [--state pending|approved|rejected|expired|cancelled|auto|all] [--limit 20] [--json]
nan approvals show <run-id> [--diff]                        # same as nan runs proposal
nan secrets ls [--json]
nan secrets show NAME [--json]
nan secrets set NAME (--value-file PATH | --value-stdin) [--kind provider_key --provider P --base-url URL] [--description D]
nan secrets edit NAME [--description D] [--base-url URL]
nan secrets rm NAME [--yes]
```

A secret's value is never an argument (it would stay in your shell history):
it comes from `--value-file` or a pipe into `--value-stdin`, and is never
shown again. A webhook's URL and signing secret are printed once, to stdout,
when the trigger is added or rotated: store them in the sender right away.
A Stripe webhook is the exception: Stripe issues its signing secret, so it
goes in the `-f` file when you add the trigger (pipe the file with `-f -`),
and on rotate you roll it in the Stripe dashboard and pass the new `whsec_`
with `--signing-secret-file` or `--signing-secret-stdin`.

Editing automations and writing secrets do not need the portal when your
account has the CLI write API (`features.write_api`). Two credentials can
do them:

- **Your session** from `nan auth login`, when your account has
  `features.write_api`. Without it, these commands exit 64 and point at
  the portal.
- **A platform token** with the scope of each command: `secrets:read` for
  `nan secrets ls|show`, `secrets:write` for `nan secrets set|edit|rm`,
  `automations:write` for `nan automations create|edit|enable|disable|rm`
  and `nan automations triggers` (plus `automations:read` to find one by
  name). Reading and running automations is described below.

`nan secrets`, `nan notifications` and the automation write commands try,
first match wins: `--token-file PATH`, your session, `NAN_TOKEN`, then a
token saved with `nan auth login --api-token`. This is not the order of
`nan run` (see [Authentication](#authentication)).

Some steps stay in the portal, at <https://cloud.nan.builders>, signed in
through the browser:

- **Approving a proposal.** No CLI credential can approve what an agent
  proposed; `nan runs reject` can turn it down.
- **Adding sensitive scopes to a token** (`secrets:*`, `automations:write`,
  `notifications:*`). Existing tokens keep the scopes they were created with.

API keys (`sk-`) and workspace keys never read or write secrets, never
change automations and never manage notifications. Whoever holds a
credential that can write automations can reach every secret you have (an
automation receives the secrets you assign it), so sign in on your own
machine, not inside a workspace, and give a workspace or CI job a token with
only the scopes it needs. Pass secret values only through a protected
channel (`--value-file` on a private file, or `--value-stdin`), never as an
argument or in a prompt. `rm` commands ask for confirmation on a terminal
and need `--yes` otherwise: an agent should get the person's OK before
deleting, rotating or spending. Longer guides: <https://nan.builders/docs/cli>.

For `nan automations ls|show|run|deliveries` and `nan approvals`, the
credential is picked as for `nan run`. A platform token needs the
`automations:read` scope to list and inspect automations and
`automations:run` to start one.

The text views show workspace and automation names, looked up once per
command; detail views print `name (id)` so the id stays copyable. A token
without `workspaces:read` (or `automations:read`, for automation names in
`nan approvals ls` and `nan runs show`) gets the ids instead, never an error.
`--json` prints the API's objects with ids only, as this version reads them
(a field the platform adds later appears once nan reads it).

### Notifications

Get told in Slack, Microsoft Teams, Discord or your own HTTPS endpoint when an
automation run waits for approval, fails or finishes, when an automation is
disabled, or when a webhook trigger keeps failing:

```bash
nan notifications ls [--json]
nan notifications show <NAME|id> [--json]
nan notifications add NAME --kind slack|teams|discord|https (--url-file PATH | --url-stdin)
                      [--event EVENT]... [--no-events] [--automation <name|id>] [--json]
nan notifications edit <NAME|id> [--name NEW] [--enable | --disable] [--url-file PATH | --url-stdin] [--json]
nan notifications rm <NAME|id> [--yes]
nan notifications test <NAME|id> [--json]                    # exit 1 when not delivered
nan notifications rotate <NAME|id> [--json]                  # https only: new signing secret, shown ONCE
nan notifications deliveries <NAME|id> [--limit 20] [--json]
nan notifications subscriptions <NAME|id> [--set|--add|--remove EVENT[=AUTOMATION]]... [--clear] [--json]
```

A webhook URL is a credential (whoever has it can post to your channel): it
comes from `--url-file` or a pipe into `--url-stdin`, never from the command
line, and NaN never shows it again (only the host and its last characters).
An `https` channel's signing secret is printed once, to stdout (inside the
JSON with `--json`); requests are signed like NaN's inbound webhooks. A
channel turns itself off after 20 failed deliveries in a row: fix the
receiver and turn it back on with `nan notifications edit NAME --enable`.
A platform token needs `notifications:read` to read and
`notifications:write` to change, added in the portal only. Without
notifications on your account, these commands exit 64 and point at the
portal. Docs: <https://nan.builders/docs/notifications>.

### Exit codes

`nan run`, `nan runs logs -f` and `nan automations run` exit with the run's outcome, so a script can
branch on it without parsing text:

| Code | Meaning |
|---|---|
| 0 | succeeded |
| 1 | failed |
| 2 | timed out |
| 3 | cancelled (after a double Ctrl-C the cancel is requested; `nan runs show` has the final state) |
| 4 | the workspace is not set up for it: agent not installed, no inference key, bad configuration |
| 10 | awaiting approval: an automation run whose proposed actions wait for you (`nan runs proposal <id>`, approve in the portal) |
| 64 | usage error (also: more than one workspace and no `--ws`) |
| 65 | not signed in, session expired, or not allowed |
| 69 | nan.builders unavailable, or the stream was lost after retries (the run goes on; the id is printed) |
| 75 | `--detach`, or Ctrl-C: the run was accepted and is still going |

Full reference, including the event types `nan runs logs --json` prints (one
JSON object per line): <https://nan.builders/docs/runs>.

### Authentication

`nan run` and `nan runs` use the first of these they find:

1. **`NAN_TOKEN`**: an environment variable holding a platform token
   (`nan_pat_...`) or an API key (`sk-...`). Read on every command, never
   written to disk.
2. **`--token-file PATH`**: the token on the first line of a file. The file
   must be private (`chmod 600`); one that other users can read or write is
   refused.
3. **A saved token**, from `nan auth login --api-token`.
4. **Your session**, from `nan auth login` (approved in your browser).
5. **A saved API key**, from `nan setup` or the dashboard (or an `sk-...` key saved with
   `nan auth login --api-token`).

This order is for `nan run`, `nan runs`, `nan approvals` and reading or
running automations. `nan secrets`, `nan notifications` and the automation
write commands use their own order and never take an API key (see
[Automations, approvals and secrets](#automations-approvals-and-secrets)). A
run with `--byok-secret` uses only your session.

Create platform tokens in **Settings > Tokens** at
<https://cloud.nan.builders>. A token does only what its scopes allow, per
command: runs, automations, secrets, notifications and listing your
workspaces. It is not an inference key, and `nan me`, `nan metrics`,
`nan gpu` and the dashboard still need `nan auth login`.

**Headless: CI or a server.** Keep the token in your CI's secret store and
expose it as `NAN_TOKEN`. For example, in GitHub Actions:

```yaml
- name: Review the PR with an agent
  env:
    NAN_TOKEN: ${{ secrets.NAN_TOKEN }}
  run: |
    curl -fsSL https://nan.builders/install | bash
    nan run --ws ci --timeout 20m -f .github/review-task.md
```

On a machine you set up once, save the token instead. It is read from stdin
(hidden when you paste it), checked against nan.builders, and stored in
`~/.config/nan/session.json` with mode `0600`:

```bash
nan auth login --api-token              # paste it when asked
nan auth login --api-token < token.txt  # or pipe it in
```

Never put a token on the command line itself: it would end up in your shell
history and in `ps`.

**Signing in.** `nan auth login` and the dashboard sign in through your
browser: nan prints a short code and a page on nan.builders, opens the page,
and finishes when you type the code there and approve. Two-factor
authentication, if your account has it on, is answered in the browser, so
nothing is pasted into the terminal. The code expires after a few minutes, and
ctrl-c cancels. Over SSH, or on Linux without a display, nothing is opened:
open the printed address on any device. Pass `--no-browser` (or set
`NAN_NO_BROWSER=1`) to never open it.

The session this gives the CLI is narrower than a browser session. It can
read, start runs and reject proposals. It can also write secrets and edit
automations when your account has the CLI write API
(`features.write_api`). It never approves a proposal or adds sensitive
scopes to a token: those stay in the portal. A valid membership does not by
itself grant every operation: each depends on the credential type and its
scopes.

The `--email`, `--link` and `--totp` flags of earlier versions were removed;
`nan auth login` with no flags replaces them.

**Checking your credentials.** `nan auth status` reports which credentials
are present, which one some command groups would pick by default, and
whether the saved session is still accepted. It is a limited check: it does
not follow `--token-file` or test token scopes, and it never guarantees that
a command will be allowed. It never prints tokens, keys, cookies or your
email. With `--json`, the output is machine-readable.

```bash
nan auth status
nan auth status --json
```

Look here before signing in. This is the order to follow, by hand or for an
agent working for you (guide: <https://nan.builders/docs/cli-install>):

1. `nan --version`. `nan auth status` and `nan setup --tool NAME --dry-run`
   need v0.2.17 or later. An older nan prints help or an error instead of
   JSON: that says nothing about your session. Update nan first; an agent
   should ask you before installing or updating anything.
2. `nan auth status --json`. What to do with each `session` value:

   | `session` | What to do |
   |---|---|
   | `active` | Nothing: do not sign in again |
   | `unverified` | nan.builders did not confirm it, usually the network. Your session is kept: try again later |
   | `missing`, `expired`, `unreadable` | `nan auth login`, approved by you in your browser |

3. `nan setup --tool codex --dry-run` checks the saved API key and shows what
   would change in that one tool. Without a saved key, copy yours from
   <https://cloud.nan.builders> and save it from your own terminal with
   `nan auth login --api-token`, which hides what you paste.

Never put a key, a token, a sign-in code or a sign-in link in a chat.

| Commands | Credential, first match wins |
|---|---|
| `nan`, `nan me`, `nan metrics`, `nan gpu` | Session only |
| `nan run`, `nan runs`, `nan approvals`, `nan automations ls\|show\|run\|deliveries` | `NAN_TOKEN`, `--token-file`, saved platform token, session, saved API key |
| `nan run --byok-secret` | Session only |
| `nan secrets`, `nan notifications`, automation writes | `--token-file`, session (needs `features.write_api`), `NAN_TOKEN`, saved platform token; never an API key |
| `nan setup` | API key: the saved one, or `--key -` |
| Approving a proposal, adding sensitive token scopes | Portal only, signed in through the browser |

**Pinning an account.** Optional, for a machine where you use more than one
account. With a pin, nan sends your session only while it belongs to that
account. Before each command that uses the session it asks nan.builders whose
session it is, and sends nothing else if it is another account or it cannot
tell. Run `nan config --help` to find out whether your version has it.

```bash
nan config inspect account          # which account your session is, checked now
nan config set account ACCOUNT_ID   # pin it; refused unless it is that account
nan config get account              # the pinned account, without asking anyone
nan config unset account            # remove the pin
```

- The pin is this profile's, in `~/.config/nan/config.json`. Signing out or
  signing in as somebody else does not change it.
- **It covers the session only.** Platform tokens and API keys are separate
  credentials, and a session does not prove whose they are. nan does not check
  them, so `nan setup` and commands that use a token or a key work the same
  with any pin.
- `nan auth login` is not blocked. If you sign in with another account, the
  next command that uses the session is.
- `nan auth status` reports the commands a pin blocks as `unavailable`. It
  never prints an account ID; only `nan config` does.
- It guards against mistakes. It is not a security boundary: whoever can run
  nan as you can change it.

Blocked commands exit as they do for other access problems: in the
[exit codes](#exit-codes) table, 65 is another account, 69 an account that
could not be checked and 4 a pin that could not be read. `nan me` and
`nan metrics` exit 1, and `nan gpu --json` prints `account_mismatch`,
`account_unverified` or `account_pin_unreadable`.

## Marketplace

Use `nan marketplace ls` to browse the current catalog. Preview a private
PostgreSQL service with `nan marketplace install postgres --space demo --dry-run`.
See [Marketplace services](docs/marketplace.md) for sizing, installation,
access settings and status checks.

## Settings

Every command takes `--json` (the platform's answer instead of a rendering of
it, where the command has one) and `--no-color`. `nan completion
bash|zsh|fish|powershell` prints a completion script for your shell.

| Variable | |
|---|---|
| `NAN_TOKEN` | A platform token or API key for `nan run`, `nan runs`, `nan approvals`, `nan automations`, `nan secrets` and `nan notifications` (`nan secrets`, `nan notifications` and automation writes take platform tokens only). See [Authentication](#authentication). |
| `NAN_NO_UPDATE_CHECK=1`, `DO_NOT_TRACK=1` | Disable automatic version checks. Explicit update commands still contact GitHub. |
| `NAN_TELEMETRY=0`, `DO_NOT_TRACK=1` | Send no usage telemetry, from the CLI or from the installer. See [Telemetry](#telemetry). |
| `NO_COLOR` | Print without styling, like `--no-color`. |
| `NAN_API_URL`, `NAN_APP_URL`, `NAN_INFERENCE_URL` | Point nan at another nan.builders, for developing nan itself (https, or http on this machine only). Every call goes there, the sign-in and your session included, so set them only for a server you run. |

Your session and API key are kept in `~/.config/nan/session.json` (mode
`0600`) on every OS. `nan auth logout` ends the session on the platform,
deletes that file and takes the key back out of the tools nan configured. An
[account pin](#authentication) is kept apart, in `~/.config/nan/config.json`,
and signing out leaves it.

### Telemetry

While you are signed in, nan tells nan.builders how it is used, so we can see
how many people use it, which commands they run and where they fail:

- `cli_start`: nan started.
- `command_run`: the command's name (from a fixed list, like `runs ls`;
  anything else is `unknown`), its exit status and how long it took.
- `error_shown`: the kind of error it printed (`not_logged_in`,
  `session_expired`, `unreachable`, `timeout`, `cancelled`, `usage`, `auth`,
  `config`, `unavailable`, `api` or `other`), never its text.

Each batch also carries the install id from `~/.config/nan/install_id`, nan's
version, the OS and its version, and the architecture. Arguments, paths, URLs,
keys, emails, prompts, answers, files and error messages are never sent.
Events wait in `~/.config/nan/telemetry-queue.json` (at most 100) and go out
in the background when the next command starts, so no command waits for
them. Delivery is best effort: a short command can exit before its send
completes, and what it queued is sent by a later command; two nan processes
running at the same moment can also lose each other's queued events. Signing
in sends `cli_start` when the sign-in completes, waiting two seconds at most.
Signed out, nothing is recorded, and neither is your shell asking nan for
completions on TAB. Events are only ever sent with the session they were
recorded under: `nan auth logout`, or signing in as someone else, drops what
was waiting. `NAN_TELEMETRY=0` or `DO_NOT_TRACK=1` turns it off.

## Build from source

Requires Go 1.26.12+ ([mise](https://mise.jdx.dev/) recommended), the version
in `go.mod`, which is where the standard library carries the current security
fixes:

```bash
git clone https://github.com/helmcode/nan-cli
cd nan-cli
go build -o nan ./cmd/nan   # or: just build
./nan
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).
