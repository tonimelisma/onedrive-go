# 0021. Foreign keys only where the code already asserts the reference

- Status: accepted
- Date: 2026-11-29
- Recorded from: [lessons.md](../lessons.md); [sync-store.md](../design/sync-store.md)

## Context and problem

The state database holds many references between tables, and SQLite can enforce any of them with a foreign key. A key the code does not already treat as an invariant turns a legitimate state (a row on one side only, a row written before its target exists) into a failed write, and a cascading key turns one mistaken delete into silent loss of durable retry work. The engine once wrote a scope row and its blocked retry work in separate transactions, and a reference check was needed to catch it ([sync-store.md](../design/sync-store.md), "Retry and block state invariants").

## Decision drivers

- refuse malformed durable state at the statement that makes it
- never delete durable work as a side effect
- leave the one-sided and not-yet-existing references the sync model relies on representable

## Considered options

### One immediate key, no cascade, where the code already asserts the reference

- Good: the broken statement fails where it runs; nothing is deleted behind the code's back
- Bad: other references stay checked by code and debug invariants, not the schema
- Failure modes: a reference the code stops asserting keeps a key that now refuses good writes; the store generation and its tests show it

### Foreign keys on every reference, with cascades

- Good: the schema states every relationship
- Bad: a row on one side only is the create or delete signal between `baseline` and `remote_state`; `pending_creates` is written before its item exists; a cascade would silently delete retry work whenever a scope was deleted by mistake
- Failure modes: lost retry work, refused legitimate writes

### Deferred keys

- Good: tolerate statement order inside a transaction
- Bad: fail only at COMMIT, far from the statement that broke the reference, and would not have fixed the real bug (parent and child written in separate transactions)
- Failure modes: an opaque commit failure

## Decision

The one key is `retry_work.scope_key` → `block_scopes(scope_key)`: no cascade, checked immediately. It is NULL for work that waits for a retry time of its own, and nothing else says that a row is blocked. Scope rows are updated in place, because `INSERT OR REPLACE` is a delete plus an insert and the delete would hit the key. The other references are not keys, each for its own reason:

- `baseline` ↔ `remote_state`: a row on one side only is the create or delete signal.
- `pending_creates`: written before the item exists.
- `held_deletes`: rewritten on every plan.
- `delete_ledger`: outlives its baseline row on purpose.
- `observation_issues.scope_key`: holds read-boundary tags, not scope rows.
- `baseline.parent_id`: a top-level item's parent is the remote root, which has no row, and a folder rebind re-points children before the new parent row exists.

## Consequences

`DiscardScope` deletes the blocked rows before the scope row, and a release clears the key of each row it makes ready. A new key is added only where the code already asserts the reference, and, like every schema change, it raises the store generation.

## Confirmation

`TestRetryWorkSchema_BlockedRowsReferenceTheirScopeRow` and `TestBlockScopeRows_CannotGoWhileBlockedWorkReferencesThem` in `internal/sync/syncstore`; [sync-store.md](../design/sync-store.md), "Retry and block state invariants".

## Retirement proof

A reference listed above that the code starts asserting as an invariant, shown by a test, becomes a candidate key in its own ADR.

## Reversal plan

Drop the key from `schema.go` and raise the store generation; the debug invariant pass keeps asserting the reference. One PR.
