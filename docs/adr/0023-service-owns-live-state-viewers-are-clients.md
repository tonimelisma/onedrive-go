# 0023. The syncing process owns live state, and every viewer is a client of it

- Status: accepted
- Date: 2026-12-20

## Context and problem

`sync` runs in a terminal, under systemd and from scripts, and its console is the only place that shows what it is doing. A live status view and a full-screen interface are wanted ([R-7](../requirements-interfaces.md)). Built into the syncing process, an interface would tie a sync's life to a window and work only in the terminal that started it.

## Decision drivers

- closing a window must never stop a sync
- one interface works with a sync in a terminal and one under a service manager
- one owner of what is happening now; the state databases stay a cache of decisions ([ADR 0006](0006-state-db-is-a-cache.md))
- third-party interfaces connect to the control socket ([requirements.md](../requirements.md), Non-Goals)

## Considered options

### Viewers are clients of the control socket

- Good: any number of viewers, any time; the same surface for ours and others'
- Bad: a snapshot and a change feed to design and keep compatible with our own viewers
- Failure modes: a slow viewer holding memory in the service, met by a bounded buffer and a new snapshot (R-7.2.3)

### A full-screen mode of `sync --watch`

- Good: no protocol; the interface reads memory directly
- Bad: useless with a service manager; output no longer fits a pipe or a journal; quitting the interface stops the sync
- Failure modes: an interface bug taking the sync down

### Viewers read the state databases and the logs

- Good: no change to the service
- Bad: neither holds running transfers, waits or the queue
- Failure modes: a second, disagreeing idea of what is happening

## Decision

The process that syncs owns one in-memory live model. A viewer in another process reads it through the control socket, as a snapshot and a feed of numbered changes, and steers through the same control requests as the command line. The console of a foreground sync is a viewer inside the process, fed by the same events and never asked by the engine for anything.

## Consequences

Engine code reports what happens through hooks that cannot block, and does not know who listens. `sync --watch` never becomes full-screen. History comes from the activity log ([ADR 0024](0024-logs-on-disk-by-default.md)), so the service keeps none in memory.

## Confirmation

When R-7 is built: a test that a stalled viewer delays no transfer, and one that a snapshot followed by the feed equals the live model.

## Retirement proof

A supported platform where a local socket cannot be used, or an interface need the snapshot and feed cannot carry.

## Reversal plan

The feed is additive: remove its endpoints and the viewers; the service is unchanged.
