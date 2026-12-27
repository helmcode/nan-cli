# Deploying and managing apps

Use `nan auth login` on your own computer, connect GitHub in the
[NaN portal](https://cloud.nan.builders/spaces), and choose an active Space.
These commands use your signed-in session. An inference key or platform
token alone cannot manage apps.

## Create an app

From a trusted GitHub checkout, preview the deployment first.

```sh
nan deploy --space demo --dry-run
nan deploy --space demo
```

The CLI reads the GitHub origin and the current branch from Git. NaN builds
the pushed source from GitHub. It never uploads your working directory or
pushes local commits. If the origin contains credentials or HEAD is detached,
supply the repository and branch explicitly.

```sh
nan deploy --space demo --repo example/web --branch main --name api \
  --context services/api --dockerfile Dockerfile --port 8080 \
  --cpu 250m --memory 512Mi --dry-run --json
```

With `--repo`, the branch defaults to `main`. The app name defaults to the
lowercase repository name. Use `--name` for a different name. Names start
with a lowercase letter, allow lowercase letters, digits and hyphens, and
end in a letter or digit. The limit is 40 characters. The suffix `-build`
is reserved. Choose a fresh name in this Space to avoid inheriting
environment variables from an app you removed earlier.

- Apps have a **public HTTP address** by default. Choose `--worker` for a
  background process with no public endpoint.
- `--context` is relative to the repository root and defaults to `.`.
  `--dockerfile` is relative to that directory. The default is `Dockerfile`.
- `--port` defaults to 3000. Use `--replicas` for one to three copies.
  `--cpu` and `--memory` apply per replica. `--storage 1Gi` requests a
  persistent disk mounted at `/data`.
- `--auto-deploy` deploys pushes to a branch. Match the exact spelling and
  capitalization of the GitHub owner, repository and branch. Verification
  covers the first 100 repositories and first 100 branches returned by
  GitHub. Omit this flag to deploy manually or use a tag.

A preview checks the Space, app name, linked GitHub installation, and
whether NaN can read the pushed branch or tag. It also checks for the
default Dockerfile. An explicit `--dockerfile` lets you supply a custom
path even if GitHub does not suggest it. Verify this path yourself.
A preview does not run the build or reserve Space capacity. JSON previews
include `dry_run: true`.

Every change accepts `--dry-run`. To apply a change, omit that flag
and confirm the prompt. With `--json` or outside a terminal, add `--yes`
only after reviewing the target. For automation, prefer numeric app IDs.

## Check the build and manage the app

```sh
nan apps ls --space demo
nan apps show api --space demo --json
nan apps builds api
nan apps logs api --build 42
nan apps logs api
```

Replace `42` with an ID from `nan apps builds`. Each command accepts
an app name or numeric ID and an optional `--space` slug or ID. If a
name matches multiple Spaces, specify a Space or use the app ID.

A successful create registers the app. Check its first build before
expecting it to serve traffic. `nan apps show` prints the expected NaN
address of exposed apps, without probing it. Member apps currently have
no custom domain assignment command.

With `--json`, successful commands print one JSON document. Logs stream
JSON Lines with one `message` per record until the stream ends or you
press Ctrl-C. Application and build logs can contain sensitive data.

```sh
nan deploy api --space demo --dry-run
nan apps restart api --space demo --dry-run
nan apps rm api --space demo --dry-run
```

Passing an existing app to `nan deploy` rebuilds its saved GitHub ref
using its saved settings. `nan apps restart` reuses the current image.
**Removing an app deletes its persistent disk. Environment variables can
survive deletion and be inherited by a new app with the same name.**
Before deleting, inspect and remove variables in both scopes. For example,
use `nan apps env rm api MODE` and `nan apps env rm api PUBLIC_MODE --scope build`.
If the connection drops during a change, inspect the app and builds before
retrying.

## Environment variables

```sh
nan apps env list api
nan apps env set api MODE --value-file ./mode.txt
printf '%s' production | nan apps env set api MODE --value-stdin --yes
nan apps env rm api MODE --dry-run
nan apps restart api
```

Listing shows names only. Setting a variable overwrites that one value.
Read values from a private file or pipe. The CLI accepts up to 16 KiB
of nonempty UTF-8 text and removes one trailing newline. A preview skips
reading the value. Restart the app to apply runtime changes.
The CLI refuses to set runtime variables on legacy names ending in `-build`.
It also checks for conflicting legacy names before deployments or changes
to build variables. If a conflict is reported, contact support before
reusing a name or changing variables. Automatic builds triggered outside
the CLI do not run these checks.

Build variables can appear in the built image. Use **only public values**,
acknowledge this with `--public` when setting one, then rebuild the app.

```sh
nan apps env list api --scope build
nan apps env set api PUBLIC_MODE --scope build --public --value-file ./mode.txt
nan deploy api
```
