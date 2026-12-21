# 0024. A debug log and an activity log are kept on disk by default

- Status: accepted
- Date: 2026-12-20

## Context and problem

The client is young, and the first question after a surprise is what it did and why. With no log unless `log_file` was set, that was gone by the time anyone asked, and what happened to each file was only ever on the console.

## Decision drivers

- the evidence exists before anybody knows it is needed
- bounded disk use, with no setup such as logrotate
- a log failure never stops a sync
- "what happened to this file?" is answerable weeks later

## Considered options

### Two logs, both on: a debug log and an activity log

- Good: debug volume cannot push out the history of the user's files; the history is small, stable and readable by a future interface (R-7.4.4)
- Bad: two files to know about
- Failure modes: the two disagree; both carry the run's id, so they can be read together

### One debug log

- Good: one file
- Bad: a busy day of HTTP records rotates away last week's file history; the history's shape would follow every change of a log message

### Off by default

- Good: writes nothing the user did not ask for
- Bad: the first occurrence of every problem is lost

## Decision

Both are on. The log file records everything at debug level; the activity log records one line per run, drive and file outcome. They live in `logs/` of the data folder, owner-only, each bounded to 100 MB by rotation the client does itself. `log_file = ""` and `activity_log = false` turn them off.

## Consequences

Both hold file names and account addresses, so they are owner-only and the user is told to check them before sharing. No record may hold a token or a pre-authenticated URL. Several processes append to one log, so rotation is locked and every writer follows it. Tests isolate the data folder.

## Confirmation

Tests tagged `Validates: R-4.7.4` to `R-4.7.8`; [cli.md](../design/cli.md) Verified By.

## Retirement proof

When the client has proven itself, `log_level` can default to `info`; the activity log stays.

## Reversal plan

Change the defaults in `internal/config/defaults.go`.
