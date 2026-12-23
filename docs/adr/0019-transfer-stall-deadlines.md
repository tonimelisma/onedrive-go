# 0019. Transfers use connection deadlines and stall detection, not a total timeout

- Status: accepted
- Date: 2026-11-28
- Recorded from: [drive-transfers.md](../design/drive-transfers.md); [graph-client.md](../design/graph-client.md)

## Context and problem

A transfer can legitimately take hours for a large file on a slow link, so a total `http.Client.Timeout` either kills good transfers or never fires. Dead or silent connections still have to be detected ([drive-transfers.md](../design/drive-transfers.md)).

## Decision drivers

- large files finish
- dead connections detected within about a minute
- interrupted downloads resume

## Considered options

### Response-header timeout, TCP keepalives, HTTP/2 pings, and a 2-minute no-progress stall rule

- Good: duration scales with size; dead links found fast
- Bad: several mechanisms to configure
- Failure modes: a slow but moving transfer is never abandoned, by design

### A total client timeout

- Good: one setting
- Bad: kills long transfers or waits forever
- Failure modes: large uploads that never finish

## Decision

Transfer clients use `ResponseHeaderTimeout: 2m`, TCP keepalives and HTTP/2 pings with no `http.Client.Timeout`; the Graph boundary abandons a body that moves no bytes for 2 minutes (`graph.ErrTransferStalled`), and a stalled download keeps its partial for resume.

## Consequences

Every transfer path must report progress to the stall detector.

## Confirmation

Tests tagged `Validates: R-6.8.20`, `TestDownloadToFile_AnInterruptedFirstAttemptKeepsItsPartial`.

## Retirement proof

A measured case where the stall rule abandons a healthy transfer.

## Reversal plan

Tune the window or add a per-size budget; a constant and its tests.
