# 0003. Files that matter are written atomically

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants; [sync-execution.md](../design/sync-execution.md)

## Context and problem

Downloads, config writes, token files and the catalog can be interrupted by a crash, a signal or a full disk. A half-written file at the real path is indistinguishable from a real one to the next run and to the user (R-6.2.3).

## Decision drivers

- no torn file at a user-visible path
- resume of large downloads after interruption
- the same rule for every durable file

## Considered options

### Temp file in the target directory, fsync, then rename

- Good: rename is atomic within one filesystem; the partial can be resumed
- Bad: a partial file per in-flight write; cleanup on every exit path
- Failure modes: a leftover partial after a hard crash, ignored and reclaimed by the next run

### Write in place

- Good: simple
- Bad: a crash leaves a torn file the next sync may upload or trust
- Failure modes: corrupted content propagated to OneDrive

## Decision

Every file that matters is written to a temp file in the target directory, synced with `fsync`, then renamed over the target. Downloads use client-owned namespaced partials, verified by hash before the rename.

## Consequences

Temp files always live next to their target, never in `/tmp`, so the rename stays on one filesystem. A partial survives Ctrl-C so a retry can resume it; only an intentional delete (hash mismatch) removes it.

## Confirmation

Tests tagged `Validates: R-6.2.3`, `R-5.2.2` and `R-6.8.20`, including `TestDownloadToFile_AnInterruptedFirstAttemptKeepsItsPartial`; [sync-execution.md](../design/sync-execution.md) and [drive-transfers.md](../design/drive-transfers.md).

## Retirement proof

A platform where same-directory rename is not atomic, shown by a failing test there.

## Reversal plan

Not intended. A different write strategy would replace the one helper each owner uses and its tests.
