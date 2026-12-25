# Planner and store at drive scale

- Date: 2026-11-01
- Status: research record; it describes what was found then, not current behavior.
- Source: `spec/history/onedrive-go-review-2026-10-31/plan-profile-2026-11-01.md` and the
  analyses under `spec/history/onedrive-go-program-2026-11-10/analysis/`, in git history before
  commit cae38767.

Measurements from the pre-refactor analyses and profiles, at 140k–154k items on a 2-core
development host. The incident, Graph and naming findings of those analyses are in the docs:
- [live-incidents.md](../reference/live-incidents.md): the 0-byte placeholder incident;
- [graph-api-quirks.md](../reference/graph-api-quirks.md): the upload session's eTag move, name collation and path limits;
- [sync-decision.md](../design/sync-decision.md): what is decided about each item;
- [2026-10-25-rearchitecture-candidates.md](2026-10-25-rearchitecture-candidates.md): the rejected identity-keyed planner.

The work these numbers point to is tracked in [#1063](https://github.com/tonimelisma/onedrive-go/issues/1063) (publication),
[#1064](https://github.com/tonimelisma/onedrive-go/issues/1064) (prepared statements),
[#1065](https://github.com/tonimelisma/onedrive-go/issues/1065) (prefix predicates) and
[#1076](https://github.com/tonimelisma/onedrive-go/issues/1076) (the memory target).

## Planner and store

- **Dependency building:**
  - The old all-pairs dependency build took 6.4 s at 11k actions, 148 s at 44k and 1,877 s at 154k. That was 91% of a 34-minute first plan.
  - The indexed rewrite takes 0.63 s at 154k ([design/performance-benchmarking.md](../design/performance-benchmarking.md)).
- **Memory:**
  - The live heap after plan plus dependency graph is about 95 MB. Path views take 46.5 MB, and the copy of the action slice made while partitioning takes 21 MB (144 B per action).
  - The R-6.1.1 memory target (100 MB per 100k files) has never been measured end to end.
- **Local scan:** 113 s wall against about 27 s CPU. It is I/O-bound: 154k each of `openat`, `statx` and `read`.
- **Second baseline read:** the baseline copy read inside the planning transaction costs 3.7–3.9 s CPU per replan. It exists because of a real race with concurrent commits.
- **Commits:**
  - Committing remote state after a full enumeration took about 100 s CPU, 48% of it statement compiling.
  - The first local-state replace at 140k took 33 s, about 6 s of it compiling. Later passes write only the diff (0.6 s at 10k).
- **Publication:**
  - It is fsync-bound: 11,010 baseline updates took 214.9 s wall against 25.1 s CPU, 19.5 ms each.
  - At 138k items that is about 45 minutes of publishing after a first plan.
- **What does not help:**
  - `synchronous=FULL` costs only commits; no fsync appeared in read-heavy profiles.
  - Neither `temp_store` nor a larger `cache_size` is the lever. A bigger cache only moves the cliff; fixing the query is the cure.
- **Reading the timers:** `observe_time_ms` includes the SQL planning read, so a slow planning query shows up as observe time.

## SQL costs

- **Path-prefix predicates:** on 100k rows, a 1,000-row subtree delete takes 6 ms with a range (`path >= p||'/' AND path < p||'0'`) and 44 ms with `substr()`; 100 single-file deletes take 12 ms against 4.4 s. A correlated `substr()` prune cost 10 s, then 65 s, then 619 s per replan at 11.4k rows as the baseline filled ([sync-store.md](../design/sync-store.md), "Observation writes").
- **Statement compiling:** modernc SQLite compiles every `ExecContext`/`QueryContext` again; only a prepared `*sql.Stmt` is reused. Cost per row: 170 µs for one statement per row, 48 µs prepared, 16 µs in a 200-row chunk. Compiling is about half of every per-row loop at drive scale.
