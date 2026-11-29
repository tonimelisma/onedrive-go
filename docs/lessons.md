# Lessons

Rules learned the hard way that the code does not make obvious, and the open problems, each with
its issue. It is bounded: a rule leaves once a test, a design doc, an ADR or `CLAUDE.md` holds it,
and a problem leaves when its issue closes. Decisions are ADRs ([adr/](adr/README.md)); the
measurements and analyses behind these rules are dated records in [research/](index.md#research).

## Rules learned

**Code structure**

- **Delete the wide pointer.** A narrow capability added beside a wide back-pointer is bypassed;
  the compiler enforces the boundary only once the pointer is gone
  ([sync-engine.md](design/sync-engine.md), "Run Capabilities Are Passed, Not Reached For";
  [research](research/2026-11-10-sync-split.md#engine-structure-findings)).
- **A store mutator mirrored by a cache returns what it changed.** One that returns only an error
  or a bool makes the cache guess; one file writes retry work, and a cache-equals-store invariant
  runs after every completion ([sync-store.md](design/sync-store.md), "Outcome writes").
- **A lock that guards nothing is a false contract.** It hides a second goroutine's access from
  the race detector. Loop-only state carries no mutex, only a test-only owner check (R-6.3.4).
- **Nothing per-plan goes into a closure or cleanup that outlives the plan.** Watch cleanup once
  captured the first plan's dependency graph, so its drain log could never fire.
- **An invalid state is refused by a table, not by setter discipline**
  ([sync-engine.md](design/sync-engine.md), "Loop Completion Is Phase-Checked, Not Assumed").
- **A config called immutable must be built whole or refused.** The executor config was
  documented as immutable and had 14 mutation points.

**SQL and the store**

- **Foreign keys only where the code already asserts the reference**
  ([ADR 0021](adr/0021-foreign-keys-only-where-asserted.md)).
- **Every schema change raises the store generation.** Constraints are invisible to the
  canonical-schema comparison ([sync-store.md](design/sync-store.md), "State-DB Diagnosis And Reset").
- **Path-prefix SQL uses a range, never `substr()`/`length()`:** `path >= p||'/' AND path <
  p||'0'`. On 100k rows a 1,000-row subtree delete took 6 ms against 44 ms
  ([research](research/2026-11-01-planner-and-store-at-drive-scale.md)).
- **modernc SQLite compiles every `ExecContext`/`QueryContext` again.** Prepare a `*sql.Stmt`
  for any per-row loop; compiling was about half of every such loop at drive scale.

**Shutdown and contexts**

- Shutdown cancels at the first signal and never drains
  ([ADR 0022](adr/0022-shutdown-cancels-never-drains.md)). Housekeeping that fails only because
  the context was canceled logs at Debug, or a clean shutdown prints a false WARN.

**Tests and CI** (numbers in [research](research/2026-11-20-test-suite-and-ci-profile.md))

- **In e2e, wait for content before acting on a daemon.** A new remote file's name is visible
  while it still has 0 bytes: wait for size (new file) or content (overwrite). A local download
  appears by one atomic rename, so existence proves a new local file; only content proves a
  modified one ([live-recurring-families.md](reference/live-recurring-families.md)).
- **Choosing a converge helper for a one-shot sync in e2e.** A pass that must see a remote change
  needs a predicate converge, not retry-only re-running. Never wrap a pass meant to end in a
  permanent per-item refusal. First-pass assertions, dry runs and idempotence checks stay single
  passes, or the helper hides a regression.
- **A new race test is a true negative on fixed code, not a reliable positive on broken code.**
- **Deadlines follow measured profiles, never literals**
  ([system.md](design/system.md), "Verification Policy").
- **On a 2-core host, rank tests by their own time and total by package wall time.** Summed
  per-test time overstates wall time about 1.8x.
- **The filesystem dominates sync test time;** TMPDIR on tmpfs cut the long sync tier from
  1,760 s to 720 s.
- **A differential harness finds what exhaustive tables miss:** run the same generated steps
  against `main` and the fix, and compare convergence, final trees and superseded counts.
- **Run the repository self-checks explicitly.** Removing a test can delete the last citation of
  an identifier; run the `RealRepoIsClean` tests in `internal/devtool`, which a targeted `-run`
  skips.
- **File dates past 2262 do not hold.** `os.Chtimes` wraps times outside 1678–2262, and macOS
  did not hold a date past 2262; tests that set extreme times accept the clamped value.
- **A step name in a recording fake is a claim,** and a call on a concrete OS type needs a seam
  before a test can see it. Defence in depth makes single-layer mutations look covered
  ([mutation checks](research/2026-10-31-mutation-checks.md)).

**Agent work** (details in [research](research/2026-11-16-multi-agent-work.md))

- Never load a large plan or analysis whole; keep tool output small, through a quiet runner that
  prints the exit status and tail.
- A brief is a short file the launch prompt points to; the analysis it cites carries no
  authority, and the builder follows the code where they disagree.
- Builders run only their packages' tests and never push, open PRs or run live tests. Check each
  hand-back for process words or plan IDs in code and commits, and for mangled escape sequences.
- Task notifications, the agent list and the worktree's `git log` decide what is running, never a
  note written before a compaction. After every rebase, run build, vet and the touched tests.

## Open problems

- Publication runs one fsync'd transaction per baseline update: [#1063](https://github.com/tonimelisma/onedrive-go/issues/1063).
- Per-row unprepared statements in observation commits: [#1064](https://github.com/tonimelisma/onedrive-go/issues/1064).
- `substr()` prefix predicates remain in the store: [#1065](https://github.com/tonimelisma/onedrive-go/issues/1065).
- A changed but unsynced large file is hashed on every full scan: [#1066](https://github.com/tonimelisma/onedrive-go/issues/1066).
- Stored-form twins with different OneDrive keys are not reported: [#1067](https://github.com/tonimelisma/onedrive-go/issues/1067).
- Reserved names use ASCII folding, not OneDrive's collation: [#1068](https://github.com/tonimelisma/onedrive-go/issues/1068).
- Engine hooks installed by setters after construction: [#1069](https://github.com/tonimelisma/onedrive-go/issues/1069).
- The engine model is not fully deterministic: [#1070](https://github.com/tonimelisma/onedrive-go/issues/1070).
- Junk cleanup deletes every `*.partial` in the sync folder: [#1071](https://github.com/tonimelisma/onedrive-go/issues/1071).
- The local trash has no size cap or location setting: [#1072](https://github.com/tonimelisma/onedrive-go/issues/1072).
- The process never rotates its own log: [#1073](https://github.com/tonimelisma/onedrive-go/issues/1073).
- Behavior tested only locally, not live: [#1074](https://github.com/tonimelisma/onedrive-go/issues/1074).
- Slow tests nobody has profiled: [#1075](https://github.com/tonimelisma/onedrive-go/issues/1075).
- The R-6.1.1 memory target was never measured end to end: [#1076](https://github.com/tonimelisma/onedrive-go/issues/1076).
- Adaptive throttling and a per-drive rate cap, not adopted: [#1077](https://github.com/tonimelisma/onedrive-go/issues/1077).
- Two data-safety invariants pinned thinly: [#1078](https://github.com/tonimelisma/onedrive-go/issues/1078).
