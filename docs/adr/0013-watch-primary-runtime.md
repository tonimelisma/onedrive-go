# 0013. Watch mode is the primary runtime

- Status: accepted
- Date: 2026-11-28
- Recorded from: [system.md](../design/system.md); [sync-engine.md](../design/sync-engine.md)

## Context and problem

The product runs both one-shot `sync` and a long-lived `sync --watch`. If one-shot were primary, watch would be a loop around it with different reload, shutdown and failure semantics ([system.md](../design/system.md), Design Principles).

## Decision drivers

- one set of lifecycle semantics
- the daemon is what users run continuously

## Considered options

### Watch-primary: every component serves both modes

- Good: one shutdown, reload and panic-isolation path
- Bad: one-shot carries runtime structure it uses briefly
- Failure modes: one-shot startup cost, measured by `devtool bench`

### One-shot primary, watch as a loop

- Good: simpler one-shot
- Bad: watch-only bugs in reload and shutdown
- Failure modes: a daemon that leaks or hangs on reload

## Decision

`sync --watch` is the primary runtime mode, and all components serve both one-shot and watch modes through the same top-level path.

## Consequences

A one-shot pass shall not claim it finished while its own deferred work remains (R-2.1.7). Reload, pause and shutdown are designed for the daemon first.

## Confirmation

Tests tagged `Validates: R-2.1.1`, `R-2.1.2`, `R-2.1.7` and `R-6.3.9`; [sync-engine.md](../design/sync-engine.md).

## Retirement proof

Watch mode being dropped as a product feature.

## Reversal plan

Not intended.
