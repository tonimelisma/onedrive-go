# 0015. internal/sync is split along authority boundaries

- Status: accepted
- Date: 2026-11-28
- Recorded from: [the sync split research record](../research/2026-11-10-sync-split.md); [system.md](../design/system.md)

## Context and problem

`internal/sync` was one package of 169 production files, where every unexported name was reachable from every file; that is how a wide engine back-pointer and off-loop writers spread. A name-based layering check could not stop it ([research record](../research/2026-11-10-sync-split.md)).

## Decision drivers

- compiler-enforced boundaries
- no stage reaching another stage or the store
- smaller, faster test binaries

## Considered options

### Split by authority: `syncdomain`, `syncshortcut`, `syncstore`, private stages under `internal/sync/internal/`, the engine wiring them

- Good: the compiler and depguard enforce the boundaries
- Bad: 444 exported identifiers and seams to maintain
- Failure modes: a seam that widens; lint catches new imports

### Split by file family as it stood

- Good: mechanical
- Bad: 13 import cycles and 119 illegal references
- Failure modes: does not compile

### Split by one-shot vs watch, or shortcuts into multisync, or a re-export layer

- Good: smaller moves
- Bad: considered and not done, on value; aliases would hide the boundaries
- Failure modes: boundaries that exist only on paper

## Decision

Cut by authority: vocabulary in `syncdomain`, the shortcut-root state machine in `syncshortcut`, the one store in `syncstore`, the planner, observers and executor private under `internal/sync/internal/`, scheduling in `syncsched`, and the engine in `internal/sync` the only package that wires stages to the store. No stage imports the store, and there is no re-export layer. No stage imports another, with one exception: a step is one value from the scheduler to its completion (`syncexec.StepWork`, `syncexec.Completion`), so `syncsched` imports `syncexec` for those two types, and `syncdecide` for what a step is, rather than keep a description of its own that has to be translated. It calls nothing of the executor.

## Consequences

Imports run one way (R-6.10.20). A rename or move updates every comment, doc and `GOVERNS:` line in the same change.

## Confirmation

depguard rules in `.golangci.yml` tagged R-6.10.20, the `spec-governs` repository rule, and [system.md](../design/system.md), "The sync tree's layering is machine-checked".

## Retirement proof

Evidence that a boundary costs more than it protects, shown by a measured case.

## Reversal plan

Merge two packages and delete their depguard rule; each merge is one PR.
