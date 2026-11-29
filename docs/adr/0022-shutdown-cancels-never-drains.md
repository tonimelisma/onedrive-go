# 0022. Shutdown cancels at the first signal and never drains

- Status: accepted
- Date: 2026-11-29
- Recorded from: [lessons.md](../lessons.md); [cli.md](../design/cli.md); [sync-execution.md](../design/sync-execution.md)

## Context and problem

A user who presses Ctrl-C, or a service manager that sends SIGTERM, expects the process to stop soon. A drain that lets admitted transfers finish can run for hours on a large upload, and a second policy for "graceful" versus "forced" multiplies the shutdown paths. Work that already finished must still be recorded, or the next run repeats it (R-6.3.6).

## Decision drivers

- a bounded stop time after the first signal
- no finished work lost from the record
- one shutdown path for every command

## Considered options

### Cancel at the first signal; only outcome commits and cleanups outlive it

- Good: stop time is bounded by the detached contexts' bounds; finished work is recorded
- Bad: an almost-finished transfer is abandoned and redone on the next run
- Failure modes: a commit that exceeds its bound is lost and the next run re-plans it from current truth

### Drain admitted work before exiting

- Good: in-flight transfers complete
- Bad: unbounded stop time; a second signal becomes the normal way to stop
- Failure modes: a service manager kills the process mid-write after its own timeout

## Decision

The first SIGINT/SIGTERM cancels the command context, and in-flight work unwinds through its own cleanup. Only an action's outcome commit and best-effort cleanups outlive the cancel, each on a context detached from it and bounded (`OutcomeCommitTimeout`). A second signal exits at once.

## Consequences

Housekeeping that fails only because the context was canceled logs at Debug, so a clean shutdown prints no false WARN. No code waits for in-flight transfers to finish after a signal.

## Confirmation

`TestShutdownContext_FirstSignalCancels`, `TestShutdownContext_SecondSignalForcesExit` (R-6.3.6) and `TestWorkerPool_CommitsCompletedOutcomeAfterPoolCancellation`; [cli.md](../design/cli.md) and [sync-execution.md](../design/sync-execution.md).

## Retirement proof

A measured case where abandoning in-flight work costs users more than a bounded drain would, with the drain's worst-case stop time shown to fit service-manager timeouts.

## Reversal plan

Add a bounded drain phase between the first signal and the cancel, with its own deadline; one PR touching the CLI signal handler and the worker pool.
