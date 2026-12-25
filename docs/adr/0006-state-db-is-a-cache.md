# 0006. The state database is a cache of decisions, not the source of truth

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants; [sync-store.md](../design/sync-store.md); [data-model.md](../design/data-model.md)

## Context and problem

Sync keeps a SQLite store per mount with what it last agreed on and what it last observed. If that store were the truth, its loss or corruption would mean losing track of the user's files. The local tree and OneDrive are what the user actually owns (R-2.5.1 to R-2.5.6).

## Decision drivers

- restart safety after a kill
- recovery without user help when state is lost
- no second authority that can disagree with the trees

## Considered options

### Store as a rebuildable cache of observed truth and prior agreement

- Good: a kill resumes from durable truth; a missing or older-generation store is rebuilt from the trees
- Bad: rebuilding is a full observation of both sides
- Failure modes: a rebuild without a baseline treats every pair as new; the safety rules keep that from deleting anything

### Store as the authority, including an executable plan

- Good: faster restarts
- Bad: a stale plan acts on a world that changed
- Failure modes: actions replayed against files that moved or changed

## Decision

The state database stores only prior synced agreement, current local and remote truth, observation resume metadata, current problems, delayed work and blocker timing. It never stores an executable plan, nor what the user decided and neither side can tell again: where they have put each shared folder here is a file of its own ([ADR 0027](0027-where-a-shared-folder-is-has-its-own-record.md)). A missing store is bootstrapped fresh, and a store an older version wrote is rebuilt at startup without user action (R-2.5.6, R-2.5.9); either way the rebuilt store has no baseline, so its first pass plans no delete. A damaged store (R-2.5.8), or one this version cannot read (a non-canonical schema, or a newer generation), is neither trusted nor deleted: startup skips that drive and tells the user to pause it, sync other drives, or run `drive reset-sync-state` (R-2.5.5). Recovering on its own there would mean either reading a store that may be wrong, where a missing `remote_state` row looks like a remote delete and plans local deletes, or destroying state a newer version still needs.

## Consequences

Interrupted work is rediscovered from durable truth, not from in-progress lane state (R-2.5.3). In-memory state is a projection that can always be rebuilt.

## Confirmation

Tests tagged `Validates: R-2.5.1` to `R-2.5.6`, `R-2.5.8` and `R-2.5.9`, among them `TestRunOnce_StoreFromAnOlderGenerationIsRebuiltAndDeletesNothing`, `TestNewEngine_RequiresResetForUnsupportedStoreGeneration`, `TestNewEngine_RequiresResetForIncompatibleSchemaStateDB` and `TestNewEngine_RequiresResetForCorruptStateDB`; [sync-store.md](../design/sync-store.md) and [data-model.md](../design/data-model.md), "One Database Per Mount".

## Retirement proof

A measured restart or rebuild cost that users cannot accept, with a design that keeps the trees authoritative.

## Reversal plan

Persist more derived state behind a new store generation; the trees stay the truth.
