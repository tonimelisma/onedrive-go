# Architecture

How onedrive-go is built and why, in one page. Each module's full design is in its
`docs/design/<module>.md`, which names the files it governs; the decisions behind the structure
are the [ADRs](adr/README.md). [System architecture](design/system.md) has the full package list
and dependency rules.

## Components

- **CLI** (`internal/cli`, `main.go`): the Cobra command tree. It owns every byte written to
  stdout and stderr and composes the other packages for one invocation
  ([cli.md](design/cli.md)).
- **Config and identity** (`internal/config`, `internal/driveid`, `internal/tokenfile`): flat TOML
  config edited as text, the managed `catalog.json` inventory, drive identifiers and token files
  ([config.md](design/config.md), [drive-identity.md](design/drive-identity.md);
  [ADR 0017](adr/0017-config-flat-toml-text-edits.md),
  [ADR 0018](adr/0018-driveid-leaf-and-config-owned-resolution.md),
  [ADR 0026](adr/0026-accounts-have-a-permanent-id.md)).
- **Graph I/O** (`internal/graph`, `internal/graphtransport`, `internal/retry`): the Microsoft
  Graph client, HTTP transport profiles, and the retry policy
  ([graph-client.md](design/graph-client.md), [retry.md](design/retry.md)).
- **Drive operations** (`internal/driveops`, `pkg/quickxorhash`): authenticated sessions,
  uploads, downloads and hashing for the file commands and for sync
  ([drive-transfers.md](design/drive-transfers.md);
  [ADR 0019](adr/0019-transfer-stall-deadlines.md)).
- **Sync control plane** (`internal/multisync`, `internal/synccontrol`): which mounts run, reload,
  pause, and the control socket the CLI talks to
  ([sync-control-plane.md](design/sync-control-plane.md);
  [ADR 0014](adr/0014-control-plane-separate-from-runtime.md)).
- **Sync engine** (`internal/sync` and its packages): one mount's sync, split by authority into
  vocabulary (`syncdomain`), the store (`syncstore`), shortcuts (`syncshortcut`), and four private
  packages wired only by the engine: observation (`syncobserve`), planning (`syncplan`), execution
  (`syncexec`), and scheduling (`syncsched`: which planned actions are ready, held or waiting for a
  retry, and how many run at once)
  ([sync-engine.md](design/sync-engine.md); [ADR 0015](adr/0015-sync-split-by-authority.md)).
  A decision by item (`syncdecide`, [sync-decision.md](design/sync-decision.md)) is built and tested
  beside the planner; the engine does not run it.
- **Root-bound filesystem capabilities** (`internal/synctree`, `internal/fsroot`,
  `internal/localpath`): every write the client makes goes through a capability bound to its root
  ([system.md](design/system.md); [ADR 0010](adr/0010-functional-core-imperative-shell.md)).
- **Repository tooling** (`cmd/devtool`, `internal/devtool`): verification profiles, repository
  rules, DoD stages, the nightly report and benchmarks
  ([ADR 0001](adr/0001-go-static-binaries-and-devtool.md)).

## Data

- The local tree and OneDrive are the truth. Each mount has one SQLite state database that holds
  the prior synced agreement (`baseline`), the current local and remote snapshots, observation
  resume metadata, current problems, delayed work and blocker timing, and never an executable plan
  ([data-model.md](design/data-model.md), [sync-store.md](design/sync-store.md);
  [ADR 0006](adr/0006-state-db-is-a-cache.md), [ADR 0007](adr/0007-one-database-per-mount.md)).
- A file's identity is its content hash; the baseline keeps a hash for each side
  ([ADR 0004](adr/0004-content-hash-file-identity.md),
  [ADR 0005](adr/0005-per-side-hash-baselines.md)).
- Config, catalog and token files are written atomically, like every file that matters
  ([ADR 0003](adr/0003-atomic-file-writes.md)).

## Flows

- **File commands** (`ls`, `get`, `put`, `mv`, `rm`): CLI, then a drive session, then Graph.
- **Sync pass**: the observers refresh `local_state` and `remote_state`; SQLite computes the
  comparison with `baseline`; the Go decision table decides per path; the executor runs the
  actionable set and publishes the new baseline
  ([sync-observation.md](design/sync-observation.md), [sync-planning.md](design/sync-planning.md),
  [sync-execution.md](design/sync-execution.md);
  [ADR 0011](adr/0011-sqlite-diff-go-decides.md), [ADR 0012](adr/0012-path-keyed-planner.md)).
- **Watch**: the same path, kept running; filesystem events and remote change notifications wake
  replans through a dirty buffer that only schedules
  ([ADR 0013](adr/0013-watch-primary-runtime.md)).
- **Release**: every green push to `main` is tagged, built, attested and published by
  `release.yml` ([ADR 0009](adr/0009-every-merge-is-released.md)).

## Failure handling

- Nothing the sync has not seen synced is deleted or overwritten; an unresolved disagreement
  becomes a conflict copy ([ADR 0002](adr/0002-never-lose-user-data.md),
  [safety.md](safety.md)).
- A failure is isolated to the smallest safe scope: command, drive, observer, item or block scope
  ([degraded-mode.md](design/degraded-mode.md)). A panic fails one mount, never the process.
- Errors are translated once, at the boundary that understands them
  ([error-model.md](design/error-model.md);
  [ADR 0016](adr/0016-boundary-owned-error-translation.md)).
- Live behavior is tested only in CI against test accounts kept in Key Vault
  ([ADR 0020](adr/0020-live-tests-in-ci-only.md)).
