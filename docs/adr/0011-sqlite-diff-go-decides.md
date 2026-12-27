# 0011. SQLite owns the structural diff; Go decides

- Status: superseded by [0028](0028-one-decision-per-item.md)
- Date: 2026-11-28
- Recorded from: [system.md](../design/system.md), Design Principles and Rationale

## Context and problem

Comparing the latest local and remote snapshots with the baseline (move pairing, ancestor moves, content changes) is a set operation over large tables. Deciding what to do with each difference is policy that must be testable in Go ([system.md](../design/system.md), Design Principles).

## Decision drivers

- durable truth in one place
- efficient set comparison over large trees
- policy in testable Go code

## Considered options

### SQLite computes comparison facts; a Go decision table decides; the actionable set is runtime-owned

- Good: set work runs where the data is; decisions are table-driven and tested
- Bad: two languages of logic (SQL and Go) for one pass
- Failure modes: a SQL fact that disagrees with Go expectations, caught by planner tests

### Load everything into Go and diff in memory

- Good: one language
- Bad: memory grows with the tree; durable truth duplicated in memory
- Failure modes: high memory at 100k+ files

## Decision

`comparison_flags` computes snapshot-vs-baseline facts in SQLite; `syncplan.Decide` turns them into a decision per path; Go owns actionable-set construction, retry and blocker reconciliation, dependency ordering and final admission. The worker-dispatching actionable set stays runtime-owned and is never persisted.

## Consequences

Durable truth and executable planning stay separate. That something changed only schedules a replan and never defines truth.

## Confirmation

`sync-planning.md` decision tables and their tests; the planner model seeds.

## Retirement proof

A profile showing the SQL comparison is the bottleneck with a Go design that keeps truth durable.

## Reversal plan

Move comparison facts into Go behind the same `Decide` input; planner tests stay the contract.
