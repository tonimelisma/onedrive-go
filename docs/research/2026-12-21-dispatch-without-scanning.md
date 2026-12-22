# Dispatch without scanning

- Date: 2026-12-21
- Status: research record; it describes what was measured then, not current behavior.
- Change: `engineFlow.nextDispatchable` looks for nothing while `Scheduler.WorkersBusy`,
  and `markDispatched` moves the entries before the one it takes, not those after it
  ([sync-engine.md](../design/sync-engine.md), "A fresh plan slow-starts").

## Question

A first sync's user CPU grew faster than its file count. After each finished action
the engine loop's dispatch picker read the outbox for an entry it could hand over. A one-drive plan has one slow-start target, which is full
while every worker is busy, so the read went through every queued action and found
none. A first sync queues every file, so the cost grew with the square of the files.

## Method

The `bench-engine` job of `bench.yml` with `baseline_ref=main` and `runs=3`: on one
runner it takes one sample of main and one of the branch in turn
([performance-benchmarking.md](../design/performance-benchmarking.md)). An A/A run of
main against main on `engine-first-sync-10k` (run 50919595465) put medians at 6.98 and
6.95 s, a spread of about 7% between samples.

## Results

Runs 50936078882 (100k) and 50936082349 (10k), samples in run order:

| scenario | measure | main | branch |
| --- | --- | --- | --- |
| `engine-first-sync-100k` | wall | 181, 181, 181 s | 148, 149, 150 s |
| | user CPU | 261, 262, 263 s | 136, 137, 137 s |
| | system CPU | 81, 82, 82 s | 82, 83, 82 s |
| | peak RSS | 302, 298, 299 MB | 288, 288, 288 MB |
| | execute phase | 159, 160, 160 s | 127, 128, 128 s |
| `engine-first-sync-10k` | wall | 7.14, 6.92, 6.95 s | 6.67, 6.67, 6.62 s |
| | user CPU | 8.75, 8.54, 8.37 s | 7.27, 7.28, 7.32 s |

Observation (about 20 s at 100k) and planning (about 0.5 s) are unchanged; the saving
is all in the execute phase, where the loop dispatches.

## Decision

Kept. At 100k the first sync takes 18% less wall time and half the user CPU, well
outside the spread between samples; at 10k the gain is 4% of wall time and 15% of
user CPU. The ranges of the two do not overlap at either size.

## Still open

System CPU, 82 s at 100k, does not move: it is the store's commits and the
filesystem. The candidates measured next are batched store commits (#1063),
prepared statements (#1064) and prefix range queries (#1065).
