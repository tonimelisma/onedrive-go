# Test suite and CI profile

- Date: 2026-11-20
- Status: research record; it describes what was found then, not current behavior.
- Source: the reports and analyses under `spec/history/onedrive-go-program-2026-11-10/`
  (`reports/test-profile.md` above all), in git history before commit cae38767.

Measured on a 2-core, 6.9 GB development host unless it says CI. The rules drawn from these
numbers are in [lessons.md](../lessons.md), "Tests and CI"; the verification policy that
follows them is in [system.md](../design/system.md), "Verification Policy". Unprofiled slow tests
are tracked in [#1075](https://github.com/tonimelisma/onedrive-go/issues/1075).

## Sync test-suite profile

- **Compiling dominates the short run:** `sqlite3Prepare` was 77.5% of CPU, against 8% spent running queries.
  - Every plan recompiles the comparison query (about 0.1 s CPU).
  - Only the exhaustive planner test caches statements.
  - The planner tables are created and rolled back per plan, so a statement cache would also need those tables kept alive on the connection.
- **Lane costs:**
  - The race lane on the sync tree took 87 min on a loaded 2-core host and 12–16 min in CI.
  - The seeds lane takes about 11.5 min.
  - The 50-times concurrency race step took 11.5, 24.0 and 39.4 min on three nights, for the same 244 tests (cause unknown).
- **Per-change pre-PR timings:**
  - lint 2–2.5 min, unit short tier 4.3–6 min, 7–11 min in total;
  - `internal/sync` is the critical path at about 220–260 s.

## Reading go test timings

- Summed per-test elapsed time is about 1.8x package wall time, because parallel tests queue for CPU. Rank tests by their own time and total by package wall time.
- The long tier is a few giants: the top 10 tests are 76% of it.
- The short tier is a long tail: about 300 engine run-once tests at about 0.1 s CPU per plan. Speeding up store and plan pays off there more than skipping tests.

## The filesystem

- **The filesystem dominates sync test time.** Test stores already skip fsync.
  - Moving TMPDIR to tmpfs cut the long sync tier from 1,760 s to 720 s and the short tier from 307 s to 190 s.
  - It cut the exhaustive planner test from 951 s to 217 s. That test made 16,159 `fsync` calls in 60 s.

## Race tests

- One race reproduced 2 times in 48 under `-race -count=50`, then 0 times in runs of 50 and 60.
- Another test caught an unguarded read on the old code in only 5 of 20 runs.

## Deadlines

- The `internal/sync` race run took 640 s on Linux and 892 s on macOS against a 20-minute deadline.
- A literal 40-minute stress deadline was outgrown within days.

## e2e waits

- An audit of 80 name-only waits in the e2e suite found 18 racy ones: a new remote file's name is visible while it still has 0 bytes ([live-recurring-families.md](../reference/live-recurring-families.md)).

## Differential harness

- Running the same generated step sequences against `main` and the fix, on both sides, and comparing convergence, the final trees and superseded counts found the move/folder-create cycle classes: 666 sequences, 1,332 runs. The exhaustive known-failures list `internal/sync/internal/syncplan/testdata/exhaustive/pairs.golden` is now empty.

## CI behaviour

- **GitHub starts scheduled runs 6–12 hours late.** Hence the 36-hour staleness rule and the off-hour cron.
- **A scheduled run's checks did not reach the commit's status rollup.** Hence the nightly's own commit status and issue.
- **Before the nightly report existed,** the nightly was red for 30 nights in a row, and that ended only when the schedule was deleted.
- **e2e buckets:** the Go deadlines (15m/40m/40m plus reruns and 10 minutes of setup) must fit inside the job's `timeout-minutes`.
