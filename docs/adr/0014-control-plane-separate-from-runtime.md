# 0014. The multi-mount control plane is separate from the single-mount runtime

- Status: accepted
- Date: 2026-11-28
- Recorded from: [sync-control-plane.md](../design/sync-control-plane.md)

## Context and problem

Multi-mount lifecycle (which drives run, reload, pause, panic isolation) changes for different reasons than single-mount execution. In one package both were harder to reason about ([sync-control-plane.md](../design/sync-control-plane.md), Rationale).

## Decision drivers

- per-mount isolation
- one path for one drive or many
- separate reasons to change

## Considered options

### `multisync` and `synccontrol` own mounts; `internal/sync` runs one

- Good: one panic cannot poison unrelated mounts; one configured drive and many mounts share semantics
- Bad: a boundary to keep narrow
- Failure modes: a lifecycle fact owned on both sides

### One package for both

- Good: fewer boundaries
- Bad: mixed reasons to change; panic and shutdown semantics differ by count
- Failure modes: one mount's failure stopping others

## Decision

Keep the control plane separate from the runtime, always use the same top-level path for one or many mounts, and make per-mount isolation explicit: one report per mount, one panic fails only its mount.

## Consequences

The CLI supplies the managed data directory and the config snapshot to multisync; the control plane does not derive ambient paths.

## Confirmation

Tests tagged `Validates: R-6.3.8`, `R-6.3.9` and `R-6.3.10`; [sync-control-plane.md](../design/sync-control-plane.md) Verified By.

## Retirement proof

A design where mount lifecycle and execution provably share one owner without losing isolation.

## Reversal plan

Fold the packages together and keep the isolation tests; days of work.
