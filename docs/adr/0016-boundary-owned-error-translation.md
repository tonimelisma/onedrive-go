# 0016. Errors are translated once, at the boundary that understands them

- Status: accepted
- Date: 2026-11-28
- Recorded from: [system.md](../design/system.md); [error-model.md](../design/error-model.md)

## Context and problem

Graph, filesystem and SQLite failures reach the CLI through several layers. If each layer interprets raw errors, the same failure is classified differently in different places ([error-model.md](../design/error-model.md)).

## Decision drivers

- one classification per failure
- error chains that read as a path through the program
- retry decisions from one contract

## Considered options

### Each boundary normalizes the failures it understands into the shared domain model (`internal/errclass`)

- Good: downstream code consumes one contract
- Bad: every boundary needs a translation layer
- Failure modes: an untranslated error, shown as unknown

### Inspect raw errors wherever needed

- Good: no translation code
- Bad: duplicated, drifting classification
- Failure modes: retries and messages that disagree

## Decision

One domain error model spans configuration, Graph I/O, sync runtime, persistence and CLI presentation. Each boundary translates the failures it understands once and wraps once per boundary (`verb noun: %w`); an error a package makes leads with its own package's name.

## Consequences

Sentinels exist only when a caller branches on them. Errors are logged once, at the boundary that owns the decision.

## Confirmation

The error-prefix repository rule (R-6.10.5), [error-model.md](../design/error-model.md) Verified By, and lint rules in `.golangci.yml`.

## Retirement proof

None expected.

## Reversal plan

Not intended.
