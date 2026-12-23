# 0012. The planner compares paths; an identity-keyed planner was rejected

- Status: accepted
- Date: 2026-11-28
- Recorded from: [sync-planning.md](../design/sync-planning.md); [2026-10-25-rearchitecture-candidates.md](../research/2026-10-25-rearchitecture-candidates.md)

## Context and problem

A second planner that keyed the three trees by item identity and decided position and content in one step ran in shadow beside the path planner, compared on every model round and replan but never executed. Both cannot stay ([sync-planning.md](../design/sync-planning.md), "Considered And Rejected").

## Decision drivers

- correctness under the planner model
- cost per replan
- R-2.17.1: filesystem identity alone never proves a file move without a birth time

## Considered options

### Path-keyed planner with move composition

- Good: 2 of 2000 model seeds failed (both since fixed); cheap per replan
- Bad: move-plus-edit composition had to be ported explicitly
- Failure modes: a missed composition becomes a delete plus create, never data loss

### Identity-keyed planner

- Good: composes a move with an edit in one pass
- Bad: 59 of 2000 seeds failed; 0.94 s and 242 MB per replan at 100k files; paired on inode alone where no birth time exists
- Failure modes: an unrelated file given another item's sharing links and history

## Decision

Keep the path-keyed planner. The identity planner was deleted in November 2026; its one proven win, move composition with OneDrive's edit, was ported.

## Consequences

Moves are proven by the rules of R-2.17.1. No shadow planner runs.

## Confirmation

Tests tagged `Validates: R-2.17.1` and the planner-model seed runs (the nightly `model-seeds` job).

## Retirement proof

A new identity design that beats the path planner on the same model seeds and per-replan cost, and honors R-2.17.1.

## Reversal plan

Reintroduce an identity planner in shadow first, compared on model rounds, before it executes anything.
