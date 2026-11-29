# Mutation checks of the data-safety invariants

- Date: 2026-10-31
- Status: research record; it describes what was found then, not current behavior.
- Source: `spec/history/onedrive-go-review-2026-10-31/mutation-checks.md`, in git history before
  commit cae38767.

The exercise asked whether each data-safety requirement marked verified is held by a test that
can see it. The rules it taught are in [lessons.md](../lessons.md); the thin pins it found are
tracked in [#1078](https://github.com/tonimelisma/onedrive-go/issues/1078).

## Method

- In a clean worktree, apply one semantic mutation per data-safety invariant, for example `if false && <guard>`, or a comparison forced true.
- Run only the focused tests that cite the invariant, with `-count=1` and no `-race`.
- Revert with `git checkout -- .` and confirm `git status` is empty.
- A mutation that does not compile is a non-result. Discard it and mutate differently.
- Expected result: red. A green result means the requirement is marked verified on the strength of a test that cannot see it.

## Result

17 mutations: 16 went red and one stayed green.
- The red ones covered: no remote delete without a baseline; orphan live lookup; the hash check before a local delete, and its size+mtime fallback; both delete-hold rules; root identity; a root read error stopping the scan; an unrepresentable synced path counting as unavailable; mount points as read boundaries; the local trash; the free-space check; partials never observed; equality needing both hashes; upload hash verification.

- The green one: removing the download's file fsync before the rename left every test passing.
  - The recording fake logged a step named "chmod,fsync" on the reopen, not on the sync.
  - A fake cannot wrap `*os.File.Sync`, so no test could see the call.
  - Fixed: the fsync goes through the `syncFile` seam in `internal/driveops/transfer_manager.go` and is asserted as its own ordered step, failure branch included.

## Lessons

- A step name in a recording fake is a claim. Check that it is recorded where the step actually happens.
- A call on a concrete OS type needs a seam before any test can observe it.
- Defence in depth makes single-layer mutations look covered at the engine level. For example, the empty-side delete hold also catches a disabled root-identity check, and only the unit test sees the scan's own check.
- Two invariants were pinned thinly: the foreign-mount check by one unit test, and the owned-partial exclusion by one filter test with no end-to-end case. Re-run this exercise after large refactors of delete, scan or transfer code.
