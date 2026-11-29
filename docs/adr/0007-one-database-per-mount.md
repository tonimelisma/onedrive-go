# 0007. One SQLite state database per mount

- Status: accepted
- Date: 2026-11-28
- Recorded from: [data-model.md](../design/data-model.md)

## Context and problem

A user can sync several drives and shared-folder shortcuts at once, each with its own lifecycle (pause, reset, remove). State that several mounts share has to be locked, migrated and reset together.

## Decision drivers

- per-mount isolation of failure and reset
- a narrow schema
- simple locking

## Considered options

### One database per runtime mount

- Good: reset, purge and corruption stay with one mount; no cross-mount locks
- Bad: more files in the data directory
- Failure modes: a stale file left by a removed mount, handled by purge

### One shared database for all drives

- Good: one file
- Bad: every reset and migration touches every drive; one corruption stops all
- Failure modes: one bad drive stops all sync

## Decision

Each runtime mount owns one SQLite state database. Configured drives compile into standalone mounts before reaching the engine, and managed child mounts get their own stores.

## Consequences

Commands that change one drive's state take that drive's locks only. Cross-mount reporting reads each store separately.

## Confirmation

[data-model.md](../design/data-model.md), "One Database Per Mount", and the tests its Verified By table names; `drive reset-sync-state` tests (R-6.3.9).

## Retirement proof

A feature that needs a transaction across mounts, with no other design.

## Reversal plan

Merge the stores in a new store generation keyed by mount; a migration plus locking work.
