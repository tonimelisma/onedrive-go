# 0002. Never lose user data: unresolved disagreements become kept conflict copies

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants; [sync-decision.md](../design/sync-decision.md); [safety.md](../safety.md)

## Context and problem

A two-way sync decides, many times a second, whether to delete or overwrite a file on one side because of what it saw on the other. A wrong delete is the one failure a user cannot recover from. The safety requirements R-6.2.1 to R-6.2.6 and the conflict requirements R-2.3.1 and R-2.3.2 describe the resulting behavior; this ADR records the decision behind them.

## Decision drivers

- no silent data loss under any interleaving of local and remote changes
- the user can always see and resolve what sync could not
- safety holds even when observation is partial

## Considered options

### Conservative: act only on changes seen synced; keep both versions on conflict

- Good: no file is lost; every conflict is visible as a file
- Bad: conflict copies accumulate and must be cleaned by the user
- Failure modes: a conflict copy where a smarter merge was possible; the user sees an extra file

### Last writer wins by timestamp

- Good: no conflict files
- Bad: clock skew and timestamp-only edits lose content
- Failure modes: a newer-timestamped but older content silently replaces the user's work

## Decision

A sync never deletes or overwrites a local or remote file whose change it has not seen synced, never deletes from an incomplete enumeration, and every disagreement it cannot resolve becomes a kept conflict copy (`<name>.conflict-<timestamp>.<ext>`, remote keeps the path).

## Consequences

The rules of the decision have to be safe in every case, and mass-delete protection blocks rather than proceeds. Edge cases produce conflict copies instead of guesses. Any change that makes a delete or overwrite easier needs a test against these requirements.

## Confirmation

Tests tagged `Validates: R-6.2.1` to `R-6.2.6`, `R-2.3.1` and `R-2.3.2`, the model seeds, and the rules in [sync-decision.md](../design/sync-decision.md).

## Retirement proof

None expected: this is the product's core promise. A narrower rule may replace part of it only with evidence from the decision model that nothing is lost.

## Reversal plan

Not intended to be reversed. Relaxing one rule means changing its requirement, its rule and their tests in one PR.
