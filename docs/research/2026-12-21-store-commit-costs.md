# Store commit costs at drive scale

- Date: 2026-12-21
- Status: research record; it describes what was measured then, not current behavior.
- Source: issue [#1123](https://github.com/tonimelisma/onedrive-go/issues/1123), item 5; issues
  [#1063](https://github.com/tonimelisma/onedrive-go/issues/1063),
  [#1064](https://github.com/tonimelisma/onedrive-go/issues/1064) and
  [#1065](https://github.com/tonimelisma/onedrive-go/issues/1065).

Three store changes were proposed for the cost of a large sync: batched commits, prepared
statements and range queries for path prefixes. Each was measured before it was built. Only
the range queries were taken.

## Where a first sync spends its CPU

A CPU profile of the 10,000-file first-sync scale test (`TestScale_EnginePhase`, macOS, 8
cores, real fsync) had 41.3 s of samples over 88.9 s:

- 76% of the samples were raw system calls, 73% under the workers. The largest share was the
  sync tree reopening the sync folder for every operation: `os.OpenRoot` was 25%, and
  `synctree.(*Root).statWithRoot` 38%, with the download target checks
  (`validateDownloadTargetPrecondition` 21%, `validateDownloadTargetBeforeReplace` 14%,
  `refuseLiveDatabaseTarget` 12%) as its main callers.
- The store's commit of outcomes (`CommitMutation`) was 8.7%, `Tx.Commit` 5.9%.
- Statement preparation (`sqlite3Prepare`) was 1.45%.

## Batched commits (#1063): not taken

The ceiling is a store that never waits for the disk. On CI (`devtool bench`, three runs each,
same runner, store opened with `synchronous=OFF` against main):

| Scenario | Wall, fsync → none | System CPU, fsync → none |
| --- | --- | --- |
| engine-first-sync-10k | 11.2 s → 9.6 s (−14%) | 4.13 s → 3.79 s (−8%) |
| engine-first-sync-100k | 153 s → 145 s (−5%, within the runs' 141–166 s spread) | 59.3 s → 56.9 s (−4%) |

Batching keeps a commit per batch, so it saves less than that. The saving does not justify
holding finished work out of the store, where a crash loses the records of work already done
(R-2.5.2): the publication of each outcome stays its own transaction.

## Prepared statements (#1064): not taken

Preparing statements is 1.45% of the profile above, which is all that caching them could save.

## Range queries for path prefixes (#1065): taken

Every `substr(path, 1, length(?)) = ?` predicate became a range on the path index
(`prefixBounds`). Two statements ran on every observation commit and read the whole
`remote_state` table: the check for parked rows, and the list of shadowed remote twins, whose
marker sits inside the path and now has a partial index (store generation 31).
`BenchmarkCommitObservationWindow`, one window of 200 new files, three runs each:

| remote_state rows | Before | Ranges only | Ranges and twin index |
| --- | --- | --- | --- |
| 10,000 | 15.3 ms | 14.5 ms | 13.7 ms |
| 100,000 | 31.4 ms | 23.6 ms | 12.8 ms |

A window's cost no longer grows with what the store holds, so a first sync's observation is
linear in the drive's size.

## Open

Reopening the sync folder for every filesystem operation is the largest cost in the profile.
It is [#1183](https://github.com/tonimelisma/onedrive-go/issues/1183).
