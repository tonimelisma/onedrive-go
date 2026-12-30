# Docs

A map of every doc, one line each, saying what question it answers.

## Engineering record

- [Requirements](requirements.md): platforms, non-goals, the capability map and the status
  legend. Each capability's requirements are in its own file:
  [R-1 file operations](requirements-file-operations.md), [R-2 sync](requirements-sync.md),
  [R-3 drive management](requirements-drive-management.md),
  [R-4 configuration](requirements-configuration.md), [R-5 transfers](requirements-transfers.md),
  [R-6 non-functional](requirements-non-functional.md),
  [R-7 live interfaces](requirements-interfaces.md) (planned).
- [Architecture](architecture.md): the components, data, flows and failure handling on one page,
  linking the design doc and the ADR behind each.
- [Decisions](adr/README.md): one ADR per decision that shapes the code (MADR 4, with
  Confirmation, Retirement proof and Reversal plan); superseded ones are kept.
- [Lessons](lessons.md): rules learned the hard way and open problems, each with its issue;
  bounded, pruned when resolved.

### Design, one doc per module (each starts with `GOVERNS:`)

- [System architecture](design/system.md): package boundaries, dependency rules, the
  verification policy, releases.
- [CLI](design/cli.md): commands, output, logging, the control-socket client.
- [Configuration](design/config.md): the config file, its fields and how it is written.
- [Drive identity](design/drive-identity.md): drive IDs, accounts, catalog, root rebinding.
- [Drive transfers](design/drive-transfers.md): uploads, downloads, hashes.
- [Graph client](design/graph-client.md): Microsoft Graph I/O, auth, tokens.
- [Retry](design/retry.md): retry and backoff policy.
- [Error model](design/error-model.md): error classes and how they cross boundaries.
- [Degraded mode](design/degraded-mode.md): how a failure is isolated to the smallest safe scope.
- [Data model](design/data-model.md): the state database schema.
- [Threat model](design/threat-model.md): what is protected and from whom.
- [Performance benchmarking](design/performance-benchmarking.md): `devtool bench` and
  `status --perf`.
- Sync, by authority: [engine](design/sync-engine.md), [domain](design/sync-domain.md),
  [observation](design/sync-observation.md), [decision](design/sync-decision.md),
  [execution](design/sync-execution.md), [store](design/sync-store.md),
  [shortcuts](design/sync-shortcut.md), [control plane](design/sync-control-plane.md).

### Reference

- [Developer onboarding](reference/developer-onboarding.md): where the code is and how to
  work on it.
- [Cloud development](reference/cloud-development.md): the cloud session environment.
- [Graph API quirks](reference/graph-api-quirks.md): what Graph really does.
- [Live incidents](reference/live-incidents.md),
  [live recurring families](reference/live-recurring-families.md) and
  [live probes](reference/live-probes.md): live CI failures, their diagnosis, and direct Graph probes.
- [OneDrive sync behavior](reference/onedrive-sync-behavior.md),
  [OneDrive filtering](reference/onedrive-filtering.md) and
  [OneDrive glossary](reference/onedrive-glossary.md): the service's model and vocabulary.
- [CLI output guidelines](reference/cli-output-guidelines.md): how output is worded.
- [Sync ecosystem](reference/sync-ecosystem.md): how other clients work.

### Research

Dated records of analyses and measurements: what was found then, not current behavior.

- [Output by user journey](research/2026-10-23-output-by-user-journey.md) (2026-10-23): what this
  client and abraunegg/onedrive print, journey by journey.
- [Rearchitecture candidates](research/2026-10-25-rearchitecture-candidates.md) (2026-10-25): structural
  changes that would rule out whole defect classes, and what became of each.
- [Mutation checks](research/2026-10-31-mutation-checks.md) (2026-10-31): whether each data-safety
  invariant's tests can see it.
- [Graph throttling](research/2026-11-01-graph-throttling.md) (2026-11-01): limits, prior art and
  theory behind the pace of a drive.
- [Planner and store at drive scale](research/2026-11-01-planner-and-store-at-drive-scale.md)
  (2026-11-01): plan, scan, commit and publication costs at 140k–154k items.
- [Splitting internal/sync](research/2026-11-10-sync-split.md) (2026-11-10): why and how the
  package was split, and the engine findings behind it.
- [Multi-agent work and context](research/2026-11-16-multi-agent-work.md) (2026-11-16): context
  budgets and how builders and reviewers were briefed.
- [Test suite and CI profile](research/2026-11-20-test-suite-and-ci-profile.md) (2026-11-20):
  where test and CI time goes.
- [Dispatch without scanning](research/2026-12-21-dispatch-without-scanning.md) (2026-12-21):
  a first sync's dispatch cost, measured on one runner against main.
- [Store commit costs at drive scale](research/2026-12-21-store-commit-costs.md) (2026-12-21): why
  path prefixes became index ranges and batched commits and prepared statements were not taken.
- [The Linux speed baseline](research/2026-12-24-linux-baseline.md) (2026-12-24): every benchmark
  scenario on GitHub's Linux runners, against the targets of R-6.1.
- [What identifies a mounted disk](research/2026-12-28-what-identifies-a-mounted-disk.md)
  (2026-12-28): what inode, birth time, device number, filesystem ID and mount ID say of a disk
  that is unmounted, mounted again or covered, measured on Linux
- [One pace per drive](research/2026-12-27-one-pace-per-drive.md) (2026-12-27): two slow starts
  against one, simulated against a throttled drive.
- [One path per folder](research/2026-12-28-one-path-per-folder.md) (2026-12-28): why a folder
  that followed links lead to is still synced at each of its paths.

## User documentation

- [Configuration](configuration.md), [safety](safety.md), [scripting](scripting.md),
  [running as a service](running-as-a-service.md), [troubleshooting](troubleshooting.md),
  [limitations](limitations.md), [FAQ](faq.md) and
  [comparison with other clients](comparison.md).

## Old paths

The engineering record lived under `spec/` until it moved here. A path cited in an issue, a
commit or an old PR maps as follows; requirement IDs did not change.

| Old path | New path |
| --- | --- |
| `spec/requirements/index.md` | `docs/requirements.md` |
| `spec/requirements/<area>.md` | `docs/requirements-<area>.md` |
| `spec/design/<module>.md` | `docs/design/<module>.md` |
| `spec/reference/<topic>.md` | `docs/reference/<topic>.md` |
| `spec/lessons.md` | `docs/lessons.md` |
