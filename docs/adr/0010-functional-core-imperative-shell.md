# 0010. Functional core, imperative shell

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Engineering philosophy; [system.md](../design/system.md)

## Context and problem

Planning, classification, validation and safety policy decide what happens to the user's files. If they do I/O they cannot be tested exhaustively or replayed from a seed, and their effects cannot be audited at one boundary.

## Decision drivers

- exhaustive, deterministic tests of policy
- replayable model seeds
- effects confined to narrow capabilities

## Considered options

### Deterministic core, effects at the edges behind explicit capabilities

- Good: the planner runs under model tests in virtual time; effects are auditable
- Bad: capabilities must be threaded through constructors
- Failure modes: a capability that grows too wide; lint and review keep them narrow

### Ambient `os` and `http` calls where needed

- Good: less plumbing
- Bad: policy that cannot be tested without real I/O
- Failure modes: untestable safety rules

## Decision

Planning, classification, validation and safety policy are deterministic and side-effect free. Filesystem, network, database, clock and process effects stay at the edges behind explicit capabilities (narrow objects for a sync root, a token file, a store), never ambient `os` or `http`.

## Consequences

"Pure" is used only for code that neither logs, mutates nor does I/O; otherwise "deterministic". The planner model and chaos seeds depend on this split (R-6.10.33, R-6.10.34).

## Confirmation

depguard rules in `.golangci.yml` (R-6.10.20), the model-seed tests (`TestModel_ChaosSameSeedReplaysIdentically`), and the review rule in CLAUDE.md.

## Retirement proof

None expected while the planner is model-tested.

## Reversal plan

Not intended; moving an effect into the core would need its model tests replaced first.
