# Marketplace services

Use `nan auth login` to sign in. Marketplace commands use your saved session,
even when `NAN_TOKEN` is set. Use `nan auth status` to check the session.

## Browse the catalog

```bash
nan marketplace ls
nan marketplace ls --space demo
nan marketplace installed --space demo
```

`ls` reads the live catalog. Each row gives the service kind, version and
recommended and minimum resources in CPU, memory and storage order. Pass
`--space` with a slug or numeric ID to include the remaining capacity if
available. An unavailable estimate means the platform could not report
capacity. A zero means the Space has none of that resource left.

`installed` lists the services already in one Space, including each
service's ID, name, status and access mode. Use the portal for connection
details. The CLI omits connection secrets even with `--json`.

## Preview and install

First choose an active Space and a service kind. For example, to add
PostgreSQL with pgvector to the Space named `demo`, preview the resources
and then confirm at the prompt.

```bash
nan marketplace install postgres --space demo --name db --dry-run
nan marketplace install postgres --space demo --name db
nan marketplace installed --space demo
```

`postgres` is shorthand for `postgres-pgvector`. The service name defaults
to the kind as typed. To install multiple instances, give each one a
different `--name`. Use 1 to 40 lowercase letters, digits or hyphens,
starting with a letter and ending with a letter or digit.

The current catalog supplies the defaults. Override CPU in whole cores or
millicores and memory or storage in whole Mi or Gi. Preview other services
with their own settings.

```bash
nan marketplace install qdrant --space demo --name vectors --storage 2Gi --dry-run
nan marketplace install chromadb --space demo --cpu 500m --memory 1Gi --dry-run
nan marketplace install mongodb --space demo --dry-run
```

A preview reads the Space, the current catalog and installed services.
It checks names, access settings and known resource bounds. It reserves
nothing. The platform checks the full quota at install time. If installation
is interrupted or fails, check `nan marketplace installed --space demo`
before retrying. An accepted request can take time to become ready.

## Access and scripts

Services are private by default. Only use `--public` when you intend to
request internet access for an eligible HTTP service. Check the public
access column in `nan marketplace ls`. The CLI installs PostgreSQL and
MongoDB privately. For an existing PostgreSQL service, the access switch
refers to an SSH tunnel.

For scripts, add `--json` and check the exit code before reading stdout.
A preview returns `dry_run`, `spaceId`, `space` and the proposed `request`.
A real install returns the service metadata and requires `--yes` with
`--json` or outside an interactive terminal.

```bash
nan marketplace install qdrant --space demo --dry-run --json
# After reviewing the settings
nan marketplace install qdrant --space demo --yes --json
```

The catalog's JSON retains the platform's `supportsPublic` field. The
`--public` option also requires `protocol` to be `http`. For PostgreSQL,
`exposePublic` in the installed list refers to SSH tunnel access.
