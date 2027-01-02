# Live Incidents

This ledger records every investigated live CI / E2E / integration issue.

Use it as the exhaustive history. When the same live issue recurs, update the
existing entry instead of creating a duplicate. Behavior-shaping recurring
issues may also be summarized in curated reference docs such as
[graph-api-quirks.md](graph-api-quirks.md), but the ledger remains the source
of truth for what was seen, when it was seen, and how it was handled.

Each incident is one entry, headed by its ID and title. The entry
itself says its status, its classification and when it was last seen, and
whether it recurs; no other list repeats them.

Promotion contract:
- this ledger owns chronology and investigation history
- promoted design/reference docs own the current repo policy
- recurring incidents should point to a canonical promoted-doc section so the
  current policy can be opened directly without replaying the whole incident
  history in your head

## Historical test names

Entries keep the test names that were current when the incident was seen.
These names no longer exist in the repo; the table records what became of each
one (checked 2026-10-25 against `git log -S` and the current `e2e/` tree).
"No direct replacement" means the incident's regression coverage now rests on
the product fix and the broader tests named, not on a dedicated test.

What the entries call the baseline is the synced state: what both sides last
agreed on, today the `synced` view of the store.

| Historical name | Removed in | Current coverage |
| --- | --- | --- |
| `TestE2E_FileOps_Whoami`, `_LsRoot`, `_LsFolder`, `_Mkdir`, `_Put`, `_Stat`, `_Get`, `_RmFile`, `_RmSubfolder`, `_RmPermanent`, `_Status` | #487 (`bc9913f8`), fast-lane smoke reset | `TestE2E_FileOpsSmokeCRUD` (fast lane) and `TestE2E_FileOps_RoundTrip` subtests (full suite) |
| `TestE2E_Sync_DownloadOnlyIgnoresLocal` | #487 (`bc9913f8`) | renamed to `TestE2E_Sync_DownloadOnlyDefersLocalOnlyChanges` |
| `TestE2E_Sync_UploadOnlyIgnoresRemote` | #487 (`bc9913f8`) | renamed to `TestE2E_Sync_UploadOnlyDefersRemoteOnlyChanges` |
| `TestResolveConflict_KeepLocal_FollowUpSyncDoesNotRedetectConflictWhenRemoteDeltaStillShowsLoser` | #496 (`83d303d4`), with the manual conflict-resolution workflow | no direct replacement; the `resolve` workflow no longer exists |
| `TestE2E_ConflictDetectionAndResolution`, `TestE2E_Resolve_Both_PreservesConflictCopy`, `TestE2E_Resolve_WithWatchDaemonExecutesQueuedIntent`, `TestE2E_Resolve_DeletesWithWatchDaemon`, `TestE2E_Sync_ResolveAll`, `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal`, `TestE2E_Sync_EditEditConflict_ResolveKeepRemote` | #595 (`406a5409`); the `resolve` command itself went in #496 (`83d303d4`) | conflict detection and preservation: `TestE2E_Sync_Conflicts`, `TestE2E_Sync_DirectionalModes_PreserveEditEditConflict`, `_PreserveEditDeleteConflict`, `_PreserveCreateCreateConflict`; absence of `resolve`: `TestE2E_CLI_NoResolveCommand` |
| `TestE2E_Status_JSON_ConflictDetails`, `TestE2E_Status_History_ShowsResolvedStrategies` | #595 (`406a5409`), with status history | no direct replacement; status history no longer exists |
| `TestE2E_Status_NoLegacyHistorySurface` | #899 | a clean status: `TestE2E_Status_PerDrive_NoIssuesOrRetries`; the `--history` flag no longer exists, and an unknown flag is refused like any other |
| `TestE2E_Sync_DeleteSafetyThreshold` | #595 (`406a5409`); the threshold itself went in #496 (`83d303d4`) | no direct replacement; the threshold no longer exists |
| `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile` | #595 (`406a5409`); `sync_paths` itself went in #496 (`83d303d4`) | no direct replacement; `sync_paths` no longer exists |
| `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload` | #595 (`406a5409`); the ignore-marker filter itself went in #496 (`83d303d4`) | no direct replacement; the ignore-marker filter no longer exists |
| `TestE2E_Status_PerDrive_NoConditionsOrRetries`, `TestE2E_Status_JSON_ConditionDetails`, `TestE2E_Status_ConditionLifecycle` | #701 (`75f872de`), status redesign | renamed to `TestE2E_Status_PerDrive_NoIssuesOrRetries`, `TestE2E_Status_JSON_IssueDetails`, `TestE2E_Status_IssueLifecycle` |
| `TestE2E_Sync_QuietMode` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SyncIsolated_QuietMode` |
| `TestE2E_Sync_MtimeOnlyChange` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SyncIsolated_MtimeOnlyChange` |
| `TestE2E_Sync_TransferWorkersConfig` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SyncIsolated_TransferWorkersConfig` |
| `TestE2E_Sync_IncrementalDeltaToken` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SyncIsolated_IncrementalDeltaToken` |
| `TestE2E_Sync_DriveRemovePurgeResetsState` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SyncIsolated_DriveRemovePurgeResetsState` |
| `TestE2E_Sync_MultiDriveReport` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Orchestrator_MultiDriveReport` |
| `TestE2E_Shared_FileDiscoveryAndSelectorReadCommands` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SharedRead_FileDiscoveryAndSelectorReadCommands` |
| `TestE2E_Shared_FileDiscoveryRejectsDriveAdd` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SharedRead_FileDiscoveryRejectsDriveAdd` |
| `TestE2E_Shared_JSON_RecipientListingUsesLiveAccountCatalog` | 2026-11, renamed for its bucket family | renamed to `TestE2E_SharedRead_JSON_RecipientListingUsesLiveAccountCatalog` |
| `TestE2E_EdgeCases` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Sync_EdgeCases` |
| `TestE2E_RoundTrip` | 2026-11, renamed for its bucket family | renamed to `TestE2E_FileOps_RoundTrip` |
| `TestE2E_ErrorCases` | 2026-11, renamed for its bucket family | renamed to `TestE2E_FileOps_ErrorCases` |
| `TestE2E_JSONOutput` | 2026-11, renamed for its bucket family | renamed to `TestE2E_FileOps_JSONOutput` |
| `TestE2E_QuietFlag` | 2026-11, renamed for its bucket family | renamed to `TestE2E_FileOps_QuietFlag` |
| `TestE2E_ZeroByteFileSync` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Edge_ZeroByteFileSync` |
| `TestE2E_UnicodeFilenameRoundtrip` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Edge_UnicodeFilenameRoundtrip` |
| `TestE2E_InvalidFilenameRejection` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Edge_InvalidFilenameRejection` |
| `TestE2E_RapidFileChurn` | 2026-11, renamed for its bucket family | renamed to `TestE2E_Edge_RapidFileChurn` |
| `TestE2E_RecycleBinRoundtrip` | 2026-11, renamed for its bucket family | renamed to `TestE2E_RecycleBin_Roundtrip` |
| `TestE2E_RecycleBinEmpty` | 2026-11, renamed for its bucket family | renamed to `TestE2E_RecycleBin_Empty` |
| `TestLocalObservationBatchForEvent_DirectoryDeleteRemovesPrefix` | 2026-11, a removal no longer carries a kind | merged into `TestSendRemoved_RemovesTheSubtree` |

## LI-20270102-01: GitHub lost the runner of the stress lane, twice

First seen: 2027-01-02
Last seen: 2027-01-02
Area: `internal/devtool/verify_stress.go`, job `stress`
Suite / test: a manual full run (53262146676), step `sync-tree-race-repeated`
Classification: CI capacity
Status: fixed
Recurring: no
Summary: the job ended with "The runner has received a shutdown signal" 73
minutes into the step, and its re-run with "The hosted runner lost communication
with the server", after two hours in all. No test had failed.

Evidence:
- The step ran the whole sync tree three times in one process per package
  (`-count=3`), under the race detector.
- The same test binary, run here with the race detector, grew by about 250 MB a
  minute, without a bend, from 0.6 GB after one minute to 5.1 GB after 17.
  A CI runner has 16 GB.
- The Go heap was 12 MB after a collection at the end of six runs of one random
  test, as at the end of the first. The memory was in the race detector's own mappings.
  The same test without the race detector stayed at 45 to 70 MB for twelve runs.
- The tree as it was before the changes under test grew in the same way, so they
  did not bring it. They add a random test, so a run takes longer.
- GitHub says of the second loss that a process that takes the CPU or the memory
  can cause it, not which did. At that rate the tree's tests reach the 16 GB in
  about an hour, and a slow runner needs more than that for three runs.

Fix: each run of the tree is a go test of its own, so what the race detector held
goes with its process (`TestRunVerifyStressRunsTheSyncTreeInNewProcessesEachTime`).

## LI-20261230-01: Three race runs of the sync tree outgrew their deadline on a slow runner

- Status: fixed; verification budget; first and last seen 2026-12-30
- Seen: job `stress` of a manual full run (52723588377), `sync-tree-race-repeated`:
  `test timed out after 1h30m0s` in `internal/sync`, with four tests running and
  none of them hung.
- Evidence: the same step took 66, 66 and 86 minutes in the three full runs before it.
  Tests that no change touched took about a fifth longer in the slow ones. One race run
  in `verify-race` took 18.8 to 29.2 minutes on five pushes to `main` that day, against
  12.2 and 15.8 when its deadline of 30 minutes was set (LI-20261115-02).
- Cause: the sync tree has grown more tests, and its deadline had not been measured
  again since.
- Fix: one race run of the tree has 45 minutes. The three of the `stress` job and both
  jobs' `timeout-minutes` follow from it (`TestCIJobTimeoutsCoverEveryGoTestDeadline`).
- Promoted docs: [system.md](../design/system.md)

## LI-20261229-02: The tests' wait in virtual time returned before what was due had been done

First seen: 2026-12-29
Last seen: 2026-12-29
Area: `internal/sync/internal/syncfixture/virtual_clock.go`
Suite / test: a manual full run (52574653591) on macOS,
`TestRunWatch_ATrialThatClosesItsOwnScopeIsNotTheNextOneAgain/a_full_disk_after_503`
Classification: test harness
Status: fixed
Recurring: no
Summary: the race detector reported the test's write of what its OneDrive answers
against a download's read of it a minute of virtual time earlier. Everything else in
the run passed.

Evidence:
- The write is the first statement of the test after `VirtualWait`; the read is in
  the worker, in the watch's first sync, which had ended.
- `VirtualWait` only received from `time.After`. The passing of virtual time puts
  no order between two goroutines, and one that is due at the same moment may
  still have to run when the wait returns.

Resolution:
- `VirtualWait` then calls `synctest.Wait`, which returns when all else is idle and
  is what orders the two for the race detector. The two tests that used it to
  have something take time in the program receive from `time.After` instead, since
  only one goroutine may wait like that.
- `synctest.Wait` orders only this way: what the program did comes before what the test
  does next. What a test writes for the program to read later is under a lock or an atomic,
  as what this test's OneDrive answers now is, or the program is told by a channel.
- `TestVirtualWait_ReturnsWhenWhatWasDueIsDone` fails without it, with and without
  the race detector.

## LI-20261229-01: The multisync tests' OneDrive answered nothing while it waited for the content of an upload

First seen: 2026-12-29
Last seen: 2026-12-29
Area: `internal/multisync/friends_cloud_test.go`
Suite / test: a manual full run (52455994413) on macOS,
`TestRunWatch_AnOwnFolderThatStaysAtAKeptNameSyncs/a_file_is_replaced`
Classification: test harness
Status: fixed
Recurring: no
Summary: the test saw "Condition never satisfied" after 30 s, and its OneDrive
"read an upload: unexpected EOF" when the watch was stopped.

Evidence:
- The stand-in read an upload's content while it held the lock that every other
  request needs. Sync holds back the last byte of an upload while a look at
  OneDrive waits for its answers (R-2.8.6), so each waited for the other.
- The upload was cut off with its content not all sent, and the test's own
  condition, which takes the same lock, had no answer either.
- 28 repetitions of the test on Linux did not meet it: the look has to begin
  between the start of the upload and its last byte.

Fix: the stand-in reads a request's content before it takes its lock
(`TestFriendsCloud_AnswersWhileAnUploadIsOnItsWay`).

## LI-20261227-02: The watch's timer told the test it had fired after the watch had ended

- Status: fixed; product code, harmless outside tests; first and last seen 2026-12-27
- Seen: `TestModel_WatchWithSlowTransfersConverges/seed=1` in job `stress`, under the race
  detector.
- Evidence: the detector paired the test's write of the engine's debug listener, for its
  next batch, with a read of it by the callback of the loop's timer (`setWake`).
- Cause: the callback sent a debug event before it signaled the loop. Stopping a timer does
  not wait for a callback that has begun, so the event could come after `RunWatch` had
  returned. In production nothing listens to these events.
- Fix: the callback only signals, and the loop says that it woke.
- Promoted docs: `docs/design/sync-engine.md`, What The Loop Waits For

## LI-20261227-01: A folder just made refused a new file in it with `409 resourceModified`

- Status: fixed; graph quirk; first and last seen 2026-12-27
- Seen: `TestIntegration_RemoveEmptyItem_AfterAbandonedUploadSession` in job
  161051216912, on pull request #1441.
- Evidence: the test's folder was made at 09:04:31.085 UTC (201). The create of the first
  file in it, `POST /items/{folder}/children`, went out a millisecond later and was
  answered 409 `resourceModified` at 09:04:31.630, request ID
  `ef669f80-9ce9-4370-910d-06d3decac672`. The folder had a name of its own and nothing
  else in it.
- Cause: the children route of a folder just made is not settled yet. It was known to
  answer 404 `itemNotFound` then (LI-20260405-09); this is another answer to the same request, and only the 404 was sent again.
- Effect: `put` into a folder just made failed, since a 409 reads as a taken name and no
  item has it. `mkdir` of a folder in it failed alike. Sync tries again by itself.
- Fix: the create is sent again on both answers, as quirk `create-in-new-folder`.
- Promoted docs: [graph-api-quirks.md#recently-created-parent-folders-can-lag-child-routes](graph-api-quirks.md#recently-created-parent-folders-can-lag-child-routes)

## LI-20261225-04: Two shortcut tests waited for a clean sync of a drive with another shortcut that leads nowhere

- Status: fixed; test bug; first and last seen 2026-12-25
- Seen: `TestE2E_Shortcut_ReadOnlyDownloadOnlyProjectsChildMount` and
  `TestE2E_Shortcut_ReadOnlyBlockedUploadStatus` in job `e2e` of run
  51774495367 on `a77190d5`.
- Evidence: each sync ended with `1 still not synced` and exit status 1, as it
  should (R-2.8.1): the drive holds a second shortcut, inside a folder, and
  OneDrive answers 404 itemNotFound for the shared folder it leads to.
  `syncShortcutDownloadUntilProjected` accepts no run that fails.
- Whose shortcut it is: none of our tests' as far as the code and the logs
  show. No commit on `main` ever asked OneDrive for a shortcut, the folders a
  test moves one into have names of their own (`shortcutFolderPrefix`), and
  this folder has none of them. The nightlies of 2026-12-10, 2026-12-22 and
  2026-12-24 already found one item unsynced on that drive before their first
  test. It is left as it is; only a person can say whether it may go.
- Cause: the shortcut tests synced every shortcut on the drive, while the tests
  of the account's own files leave them all out. The run before had no second
  account, so the shortcut tests were skipped in it.
- Fix: a shortcut test leaves out every shortcut but its own
  (`writeShortcutConfig`). Nothing on the drive is deleted.
- Promoted docs: [system.md](../design/system.md)

## LI-20261225-03: A watch test waited three minutes for a poll that came every five

- Status: fixed; test bug; first and last seen 2026-12-25
- Seen: `TestE2E_Shortcut_WatchRemoteWakeUpdatesChildRoot` in job `e2e` of run
  51774495367 on `a77190d5`.
- Evidence: the watch polled the shared folder once, at 11:27:36. The test's
  upload was complete at 11:27:38. With notifications off and the default
  `poll_interval` of 5 minutes the next poll was due at 11:32:36, and the
  test's 3 minutes ended before it.
- Cause: the test could pass only when its upload came before the watch's first
  poll.
- Fix: the test sets `poll_interval = "30s"`, as the other watch tests do.

## LI-20261225-02: Fifty race passes of the multisync tests outgrew their 25 minutes

- Status: fixed; test harness; first and last seen 2026-12-25; the multisync
  form of
  [LI-20261115-02](#li-20261115-02-the-stress-lanes-race-runs-of-the-sync-tree-ran-past-a-fixed-40-minute-deadline)
- Seen: step `multisync-race-repeated` of job `stress`, run 51774495367 on
  `a77190d5`, and again, after a first fix, in run 51798138058.
- Evidence: the step ended at its deadline after 5 to 6 passes, 4 to 5 minutes
  each. The test that ran then was 3 s old. Fifty passes had taken 8m50s in
  run 51569659682 of the day before. In the second run the step ended at a
  deadline of 75 minutes after 38 passes, about 117 s each.
- Cause: the lane repeated the marked tests of the sync tree, but every test of
  the multisync package, concurrent or not. #1373 added 56 tests of shared
  folders there, each a series of real one-shot syncs checked by the state they
  end in. Repeating them looks for nothing that one race run of them does not,
  and it cost nearly all of the step.
- Fix: one rule for both trees. One step, `sync-concurrency-race-repeated`,
  repeats the tests marked `//stress:repeat` in the sync tree and in multisync,
  where the mark stands on the tests of what goroutines do to each other. The
  full tier still runs every test under the race detector once a night.
- First fix, which did not hold: the shared-folder tests run in parallel and
  start from one sync instead of three, which stays, and the step got 60 seconds
  a pass, 75 minutes in all, and SQLite without `checkptr`, which are gone. The
  60 seconds were an estimate from another host, never seen on a runner.
- Tried and dropped: SQLite without the race detector. It reported 13 races
  inside `encoding/json` that are none, because the linker kept that build's
  copy of the generic code in `sync.Map`.
- Promoted docs: [system.md](../design/system.md)

## LI-20261225-01: Two more tests asked macOS for names its volume cannot hold

- Status: fixed; test bug; first and last seen 2026-12-25; the same kind as
  [LI-20261223-01](#li-20261223-01-two-tests-seen-green-only-on-linux-failed-the-macos-nightly)
- Seen: `verify-full (macos-latest)` of run 51774495367 on `a77190d5`.
- Evidence: `TestRunOnce_ANameThatIsNoUnicodeHasNoSharedFolderForgotten`
  stopped at `rename ...: illegal byte sequence`.
  `TestRun_AFolderItCannotCleanFails/two_names_become_one` got no error.
- Cause: the first test renames a folder to a name that is not Unicode, which
  that volume refuses, so the case cannot come up there. The second wrote two
  files whose names differ only in letter case. That is one file there, and
  the filter had nothing to refuse: it neither lost nor leaked a log.
- Fix: the first test is skipped where the volume refuses the name. The second
  uses two spellings that are two files on every volume, and also checks that
  both are still there after the refusal.

## LI-20261224-02: Microsoft blocked the second live test account

- Status: accepted; no product fault; last seen 2026-12-24
- Seen: the manual full live run 51662927397. From 20:54:50 UTC every request
  to the second test drive answered `403 accessDenied`, the first drive's reads
  of what that account shared included; when its access token ran out, the
  refresh answered `invalid_grant`, `AADSTS70000: User account is found to be in
  service abuse mode`. 20 tests failed, all of them tests that need that
  account. The first account worked to the end of the run.
- Cause: Microsoft blocked the account and says no more. The e2e job had run
  280 times from December 21 to 24, for one pull request after another, where
  it had run about once a day in the week before. That is the likeliest reason,
  not a proven one. By 2026-12-25 04:51 UTC the account signed in again, and a
  live test read its files (runs 51727343610 and 51733612509).
- Fix: only the schedule and a manual dispatch use both accounts; a pull request
  uses the first. Without the second, the tests that need it skip by one check,
  and the run says so (`requireSecondAccount`; [system.md](../design/system.md),
  Verification Policy). The Graph client's own live tests used the blocked
  account in a job of their own; they are a step of the `e2e` job now. The
  shortcuts on the first drive point into the blocked one, and a sync of the
  whole drive exited 1 over them (run 51700927157,
  `TestE2E_Sync_UploadOnly`, `TestE2E_Sync_DownloadOnly`), so a test of the
  account's own files leaves every shortcut out (`driveSection`). To keep the remaining account, finished changes
  land together rather than one by one when each would start a live run, and a
  full live run is dispatched by hand only when the nightly cannot answer the
  question.

## LI-20261224-01: The live tests looked for a drive in status by an address its ID no longer holds

- Status: fixed; test bug, no product fault; last seen 2026-12-24
- Seen: a manual run of the full live suite, run 51548296346. Eight
  tests of `status`, a delete hold, a timed pause and a shortcut failed with
  `missing status drive`, and a wait for request counts timed out.
- Cause: the lookup took the account's address out of the canonical ID and
  looked for an account of that address. A canonical ID names the account by
  its permanent ID since #1354, so no account matched. The fast lane reads no
  drive this way on a pull request, so #1354 merged green.
- Fix: a drive and a shared folder are found by `mount_ref`, the one identity
  `status --json` publishes (R-3.1.6).
- Regression: `TestFindStatusDriveJSON_FindsADriveByItsPublishedReferenceAlone`,
  which needs no account and so runs on every pull request.

## LI-20261223-03: A folder upload gave up on a few files while OneDrive was limiting requests

- Status: fixed; product bug, no data lost; last seen 2026-12-23
- Seen: the live benchmark's fixture upload, `put` of 2,668 small files, in
  runs 51452759910 (one file failed) and 51459961014 (three).
- Evidence: the second run's record ends `sending the file: graph: HTTP 429
  quota ... The request has been throttled`, `3 items failed to upload`. The
  first run's record had lost the reason, which #1331 fixed. Three times the
  output said that OneDrive asked for a 44 s wait.
- Cause: the retrying transport counted each 429 as one of a request's six
  attempts, although it had waited as told. It also sent a retry after that
  request's own wait, even when another request had since been told to wait
  longer, and a request sent during a throttle prolongs it. Which of the two
  used up the attempts of these files is not known: the runs keep no debug log.
- Fix: waiting as a 429 says uses up no attempt for 30 minutes, and every send
  waits for the latest deadline.
- Promoted docs: [retry.md](../design/retry.md)

## LI-20261223-02: An upload into a folder whose record the same plan moved was reported as failed

- Status: fixed; product bug, no data lost; last seen 2026-12-23
- Seen: `verify-unit (1/3)` of run 51408017758, on a pull request that changed
  tests only.
- Evidence: `TestRunOnce_AFolderOneDriveMovedToAPathReplacedHereIsNotDeleted`
  stopped at `errors: [parent folder d has not been synced yet]`. Under load
  it failed in about one run of six, on every commit since the test was added.
- Cause: OneDrive moved folder d to e, where the user had put a file, and the
  user saved a file in d. One plan made folder e here, which gives d's
  baseline row the path e, and uploaded the file into d, whose OneDrive folder
  the executor finds by that row. Nothing ordered the two, so an upload that
  came second failed; the next pass uploaded the file.
- Why no test saw it: the planner model takes the refusal for an out-of-date
  plan that the next pass replaces, which is right, but the executor reported
  it as a failure, and no test compared the two.
- Resolution / mitigation: a parent folder without a baseline row supersedes
  the action (`StepWork.newParentID`), so the same run plans it again. The model
  also runs plans with the last ready action first.
- Promoted docs: [sync-execution.md](../design/sync-execution.md)

## LI-20261223-01: Two tests seen green only on Linux failed the macOS nightly

- Status: fixed; test bug; last seen 2026-12-23
- Seen: `verify-full (macos-latest)` of run 51313546790 on `611e1b6f`, both on
  macOS alone.
- Evidence: `TestRunOnce_ADeleteWaitsForAFileANameClashHoldsInTheFolder` (and
  the two re-runs of it) stopped at `open .../sync/c: is a directory`, and
  `TestSeedSweepCompareAnswersWhatWasAsked/one_fails_on_both` read
  `::warning::       1 seeds fail on both sides`.
- Cause: the first test saves a file c beside a folder C, which a
  case-insensitive volume cannot hold. The Linux run on the emulated volume
  could not tell, as the test writes past the emulation. In the second,
  `scripts/seed-sweep.sh` printed `wc -l` as it came, and macOS's wc pads it.
- Fix: a scenario that leaves two names an emulated volume takes for one now
  fails there (`requireNamesAVolumeCanHold`), and a test whose sync tree lists
  two such names fails on every volume unless it asked for them
  (`synctest.FailOnTwins`). The first test's two names differ by an emoji,
  which OneDrive ignores and every volume tells. The script strips the
  padding, and its tests run with a wc that pads.

## LI-20261221-24: A file renamed here onto a deleted file's name never moved when OneDrive changed only the case of its name

- Status: fixed; product bug; last seen 2026-12-21
- Seen: crash model seed 4300014 in a Linux seed sweep of 2026-12-21 (issue
  1116): the sides still differed when the test ended, with "move waits for
  the next pass" for the same file on every pass. It reproduces on any disk.
- Evidence: here a.txt was deleted and c.md renamed onto it, while OneDrive
  renamed c.md to C.md. A move here wins over a case-only rename on OneDrive,
  so c.md was to move onto a.txt there, where a.txt still stood. SQLite read
  a.txt here as the old file edited, and that upload was left out as the
  move's own work, so nothing deleted a.txt on OneDrive.
- Cause: a synced file deleted here whose path another synced item took had
  no work at all, and the move onto its OneDrive path waited for it forever.
  The remote delete's absence check would also have refused to run while an
  entry stood at the path.
- Fix: such a file is deleted on OneDrive before the move, when OneDrive holds
  it unchanged (`StepWork.StandsAt`); the delete runs only
  while the entry here has the moved item's planned identity
  (`TestPlannerPairs_AFileMovedHereOntoAFileDeletedHereWhileOneDriveRespelledIt`,
  `TestRunOnce_AFileRenamedHereOntoAFileDeletedHereWhileOneDriveRespelledIt`,
  `TestExecuteRemoteDelete_AFileReplacedHereRunsOnlyWhileThePlannedItemHoldsThePath`).

## LI-20261221-23: Two folders nested the other way on each side never finished moving

- Status: fixed; product bug; last seen 2026-12-21
- Seen: engine seed 4320165 in a Linux seed sweep of 2026-12-21 (issue 1116):
  the sides still differed when the test ended, and every pass logged "planner
  dropped an action caught in a dependency cycle" for the same two moves.
- Evidence: here a folder moved out of its parent and the parent moved into it,
  while OneDrive renamed the parent. The divergent rename keeps OneDrive's name,
  so the parent moved here out of the child, and the child moved on OneDrive out
  of the parent. The cycle held exactly those two moves.
- Cause: a move waited for another move whose destination held its source,
  whatever side each ran on. The local move's source, a path in this computer's
  tree, lay below the remote move's destination, a path in OneDrive's tree, and
  the reverse held too: the same paths named different folders on each side, so
  each move waited for the other on every pass.
- Fix: only a move on the same side waits for a destination that holds its
  source (`underMoveDestination`,
  `TestUnderMoveDestination_AMoveOnTheOtherSideIsNotBelowIt`,
  `TestRunOnce_FoldersNestedTheOtherWayOnEachSideConverge`).

## LI-20261221-22: A file moved inside a rotation through nesting made here closed a cycle with the rotation's moves on OneDrive

- Status: fixed; product bug; last seen 2026-12-21
- Seen: planner seed 11007204 of `TestPlannerModel_RandomTriplesConverge` in a
  local run of 20,000 fresh seeds on 2026-12-21: "local and OneDrive differ"
  after a pass that planned only an unrelated download.
- Evidence: "planner dropped an action caught in a dependency cycle" for the
  three OneDrive moves `x -> p/p`, `p -> x` and `x/f -> x/p/f` in the pair
  reproduction.
- Cause: here `x` moved into `p` as `p/p`, `p/f` into it and `p` to `x`. On
  OneDrive `f`'s move runs after `p`'s, so its source is rebased to `x/f`, which
  `underMoveSource` reads as below `x`'s old path, work leaving `x` before `x`
  moves. `x`'s move waited for `f`'s, `f`'s for `p`'s, and `p`'s for `x` to leave
  its path. The guard for such a misread (`rebasedSourceMisread`) ran only when
  the source was rebased through the move that vacates the target's path, not
  through an ancestor's move.
- Fix: the guard runs for both rebases, and the file waits for the pass that
  sees the folders moved (`TestPlannerPairs_ARotationThroughNestingHereWithAFileMovedInside`,
  `TestRunOnce_ARotationThroughNestingHereWithAFileMovedInsideConverges`,
  `TestPlannerModel_ARotationThroughNestingHereWithAFileMovedInside`).

## LI-20261221-21: A folder made in a folder whose move here was undone kept its baseline row where the folder had been

- Status: fixed; product bug; last seen 2026-12-21
- Seen: planner seeds 4250291 and 3713008 of `TestPlannerModel_RandomTriplesConverge`
  in Linux seed sweeps of 2026-12-21: "local and OneDrive differ" after a
  pass that planned nothing, OneDrive's move of a folder waiting every pass.
- Evidence: the model's baseline after the first pass held the new folder's
  row at `e/d/a.txt` while `d` was back at `d` here, so OneDrive's move of `e`
  into `d/a.txt/d` read as a move of `e` into its own subtree.
- Cause: here `d` moved into `e` (and the file at `d/a.txt` moved out), while
  OneDrive replaced `d/a.txt` with a folder and moved `e` into it. OneDrive's
  nesting is kept, so `d` moves back, and the new folder is made in `d` where
  it sits here at first, `e/d/a.txt`, and committed there. `commitMove`
  re-pathed only the rows below the folder's previous baseline path, `d`,
  where its row already was.
- Fix: a local move also carries the rows below its source here when no other
  item has a row there (`rowsMadeAtALocalMoveSource`;
  `TestCommitMutation_LocalMoveCarriesRowsMadeBelowItsSource`,
  `TestRunOnce_AFolderMadeInAFolderMovingBackFollowsIt`,
  `TestPlannerPairs_AFolderMadeInAFolderMovingBackFollowsIt`,
  `TestPlannerModel_AFolderMadeInAFolderMovingBackFollowsIt`). The planner
  model and the pair harness, which keep the baseline as the store commits
  it, follow the same rule.

## LI-20261221-20: A file OneDrive made in a folder whose move here was undone waited for the folder it would later sit beside

- Status: fixed; product bug; last seen 2026-12-21
- Seen: planner seeds 4213058 and 3841471 of `TestPlannerModel_RandomTriplesConverge`
  in Linux seed sweeps of 2026-12-21: "local and OneDrive differ" after a pass
  that planned nothing for the moves.
- Evidence: "planner dropped an action caught in a dependency cycle" for a
  download into the folder, a folder create at the folder's path here and the
  folder's move back.
- Cause: here `e` moved into `d` as `d/e`, while OneDrive made `d/e`, moved `d`
  into `e` and made a file in `e`. OneDrive's nesting is kept, so `e` moves back
  here, and the new file is made in `e` where it sits here at first, `d/e`. Its
  parent was found by path: the folder create of OneDrive's new `d/e`, which
  waits for `e` to leave that path, while `e`'s move waits for the file.
- Fix: a create made where its folder sits here now waits for no folder create
  at that path while a local move takes the folder there away
  (`landsInAFolderMovingAway`; `TestPlannerPairs_ACreateInAFolderMovingBackLandsInIt`,
  `TestRunOnce_AFileOneDriveMadeInAFolderMovingBackLandsInIt`,
  `TestPlannerModel_ACreateInAFolderMovingBackLandsInIt`). The exhaustive pairs
  stop at three edits; this takes four.

## LI-20261221-13: A synced file whose move failed was copied when a folder took its old path

- Status: fixed; product bug; last seen 2026-12-21
- Seen: `TestPlannerExhaustive_ShortHistoriesOnBothSidesKeepContentAndConverge`
  with every pair, run by hand on 2026-12-21 (issue 1153): two pairs ended with
  the synced file `f` twice on both sides. No CI lane ran every pair.
- Evidence: the store keeps one row per path. The pass that made a folder at
  `f`'s synced path recorded it there, which dropped `f`'s row, while `f`'s own
  move in the same plan failed.
- Cause: nothing ordered the two. With its row gone, `f`'s two copies read as two
  new files in the next pass, and each was copied to the other side. Any failed
  move could do it: a folder here that took no changes for a moment was enough.
- Fix: what records another item at the synced path of a moved item waits for
  that item's move, and is skipped with it when it fails (`addRowTakenDeps`,
  `TestRunOnce_AFileWhoseMoveFailsIsNotCopiedWhenAFolderTakesItsPath`,
  `TestPlannerPairs_AnItemWhoseMoveFailsKeepsItsRow`). The nightly seeds lane
  runs every pair.

## LI-20261221-15: One failed question about a deleted item kept it here for a quarter of an hour

- Status: fixed; product bug; last seen 2026-12-21
- Seen: watch seed 3600006 in a Linux seed sweep of 2026-12-21: an item deleted
  on OneDrive and made again at its path was still the old one here when the
  test's 90 seconds ended.
- Evidence: a 410 had forced a full listing, and "could not confirm an item
  missing from a listing is gone; keeping it" named the deleted item with a 503.
- Cause: the item is rightly kept, and only the next full refresh asks again.
  That was due after 15 minutes, the spacing meant for bursts of folder deletes.
  Until then the new item at the path was held as a second item of the same
  name.
- Fix: every pass asks about the item until OneDrive answers, without another
  full refresh (`TestFullRefresh_AnItemNobodyCouldAskAboutIsAskedAboutInTheNextPass`).

## LI-20261221-14: An edit on OneDrive was recorded as synced and never downloaded after a folder rename it refused once

- Status: fixed; product bug; last seen 2026-12-21
- Seen: watch seed 3130003 in a Linux seed sweep of 2026-12-21: a file kept its
  old content here while OneDrive held an edit of it, and sync reported nothing
  left to do.
- Evidence: the "action planned" record of a `baseline_update` whose `path` and
  `old_path` were the same named OneDrive's new hash beside the old one here;
  after it no pass planned anything for the file.
- Cause: a folder was renamed here, and OneDrive answered that rename with an
  error once. OneDrive's rename of a file inside it had been applied here
  already, so the file's baseline row stood at its final path. The next plan
  re-keyed the row onto that same path. A re-key keeps the content facts of a
  side with an edit still to transfer, but it was recognized by its two paths
  being different, so this one recorded the edit as synced.
- Fix: a baseline update that carries an old path is a re-key whatever that
  path is (`TestRunOnce_ARekeyOntoItsOwnPathRecordsNoUnseenEdit`,
  `TestPublicationMutation_ARekeyRecordsNoUnseenEdit`).

## LI-20261221-38: A folder moved into a new folder at the path of a file it now holds was never moved here

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 5340185 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_CrashAtSeededPointsRecovers` in the Linux seed sweeps of
  2026-12-22, on `main` too: "sync did not converge". It fails on every replay.
- Evidence: "move waits for the next pass" for the same two items on each of
  eight syncs, with nothing else left that could run.
- Cause: OneDrive moved the file into `docs`, made a folder at the path of the
  file and moved `docs` into it. Here `docs` could not land while the file held
  the path of the new folder, and the file waited for `docs`, below which it
  lands.
- Fix: the file moves aside first (`parkOneHolderBelowItsOwnLanding`,
  `TestRunOnce_AFileWhosePathTakesTheFolderItMovedIntoMovesAsideFirst`).

## LI-20261221-37: A new file at the path of one OneDrive deleted unseen waited a day and was called a second item of its name

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 4700027 of `TestModel_WatchModeConverges` in Linux seed sweeps
  of 2026-12-21: "sync did not converge". It fails on every replay.
- Evidence: "OneDrive has two items that this computer would store under one
  name" for `c.md`, while OneDrive held one. The older item was in no change
  list after it was synced.
- Cause: on OneDrive `c.md` moved into a folder never synced here, which was
  then deleted, and a new `c.md` took its place, all between two reads. The
  change list reports the deleted folder alone, which means nothing to this
  client, so the old item stayed recorded at `c.md` until the daily full check
  and held the new one back.
- Fix: a new item at the path another one is recorded at, and that the same
  window says nothing about, makes the full check due within 15 minutes
  (`windowMissesADeleteTx`,
  `TestRunOnce_NewItemAtThePathOfAnItemDeletedInAnUnsyncedFolderIsDownloaded`).

## LI-20261221-36: A folder moved below new folders at its own path and at the path of a folder in it never moved on OneDrive

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 3540037 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_ChaosGraphConverges` in Linux seed sweeps of 2026-12-21: "sync did
  not converge".
- Evidence: "move waits for the next pass" for `x` and for everything moved
  beside it, the same on every pass.
- Cause: here `x`, which holds a folder `photos`, moved into a new `x/photos`.
  A folder moved below a new folder at its own path moves aside first, but the
  planner asked only who holds the deepest new folder's path on OneDrive: the
  `photos` in `x`, which stays in `x`. So `x` waited for `photos` to leave, and
  `photos` goes only with `x`.
- Fix: an item below the moving folder holds no path of its own; the search
  goes on up to the folder itself, which moves aside (`landingFolderHolder`,
  `TestRunOnce_AFolderMovedBelowNewFoldersAtItsOwnAndItsChildsPathMovesOnOneDrive`).

## LI-20261221-35: The watch model's storm outlasted the watch's start

- Status: fixed; test bug; last seen 2026-12-22
- Seen: seed 3850025 of `TestModel_WatchModeConverges` in Linux seed sweeps and
  replays of 2026-12-21: "timed out waiting for batch 4: the watch's local
  observer to start". It fails on every replay.
- Evidence: the log shows only delta page retries for the whole minute, with
  waits of 23, 4, 10, 4, 8 and 30 seconds.
- Cause: the product did as designed. The model ends a storm, planned for at
  most 400 ms, when it checks it, and it did not check while it waited for
  the watch to start. The storm went on faulting each page of the
  bootstrap's listing, whose retries wait on the wall clock.
- Fix: the wait for the start ends the storm when it is due
  (`batchStorm.awaitStart`,
  `TestBatchStorm_EndsWhileTheWatchIsStillStarting`).

## LI-20261221-34: A folder made again here with a new file in it held the move of the folder above it

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seeds 3830025 and 4210213 of `TestModel_CrashAtSeededPointsRecovers`,
  and 3830025 of `TestRunOnce_RandomizedBidirectionalEditsConverge`, in Linux
  seed sweeps of 2026-12-21: "sync did not converge".
- Evidence: the delete of the folder here failed on every pass with "folder
  still contains files that are not on OneDrive".
- Cause: here `docs/q` was made again with a new `notes.txt` in it, its old
  one moved out, while OneDrive renamed `docs`. SQLite reads the new `q` as
  another folder than the synced one, so the plan deleted it and made it
  again below the new name; the delete refuses new files, whose upload waited
  for the rename, which waited for the delete.
- Fix: a folder made again at its path goes along when OneDrive moves the
  folder it is in (`madeAgainWhereOneDriveKeptIt`, `carriedWithItsParent`,
  `TestRunOnce_AFolderMadeAgainHereFollowsTheFolderOneDriveMoved`).

## LI-20261221-33: A file saved under the name of a folder moved away here held the folder when OneDrive's nesting won

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 4800014 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_CrashAtSeededPointsRecovers` in Linux seed sweeps of 2026-12-21:
  "sync did not converge".
- Evidence: the moves of both folders and the upload of the new file were left
  out of the plan on every pass, each waiting for another.
- Cause: here `archive` moved into `docs` and a file was saved as `archive`,
  while OneDrive moved `docs` into `archive`. OneDrive's nesting is kept, so
  `archive` goes back to its place, where the new file is. Only a new folder
  there gave way.
- Fix: a new file there is renamed to a conflict copy too, kept and uploaded
  (`newEntryAtAnUndonePlace`,
  `TestRunOnce_AFolderMovedBackOntoANewFileKeepsTheFileAsAConflictCopy`).

## LI-20261221-32: A folder making way for a new one was sent into a folder OneDrive had respelled, which had no synced row there

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 4730074 of all four model tests in Linux seed sweeps of
  2026-12-21: "sync did not converge".
- Evidence: the move failed on every pass with "parent folder x/Photos has not
  been synced yet".
- Cause: here `docs` moved into `x/photos`, a new `docs` was made and `photos`
  moved into it, while OneDrive respelled `photos` as `Photos`. `docs` makes
  way for the new `docs` by landing in `photos` where OneDrive has it,
  `x/Photos`. The executor finds the folder a move lands in by its synced
  path, still `x/photos`, as its own move had yet to run.
- Fix: where OneDrive holds the folder at another path than its synced one,
  the item moves aside first and lands on a later pass
  (`landsInTheFolderItMakesWayFor`,
  `TestRunOnce_AFolderMakesWayBesideTheFolderOneDriveRespelled`).

## LI-20261221-31: Two folders moved into each other here and made again never moved on OneDrive

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 4820004 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_ChaosGraphConverges` in Linux seed sweeps of 2026-12-21: "sync did
  not converge".
- Evidence: "planner dropped an action caught in a dependency cycle" for the
  same moves and folder creates on every pass.
- Cause: here `docs` moved into `photos`, a new `docs` was made, `photos`
  moved into it and a new `photos` was made. The move of `docs` runs inside
  the old `photos` before that folder moves, but it also waited for the new
  `photos`, which waits for the old one to leave its path, and so round to
  `docs` leaving its own.
- Fix: a move that runs inside a folder another move of the plan then carries
  on waits for no folder create at that folder's path
  (`landsInAFolderAMoveCarries`,
  `TestRunOnce_FoldersMovedIntoEachOtherAndMadeAgainHereMoveOnOneDrive`).

## LI-20261221-39: A folder deleted here was refused on OneDrive on every pass while it held a file a name clash blocks

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 5850149 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_CrashAtSeededPointsRecovers` in a Linux seed sweep of 2026-12-22:
  "sync did not converge".
- Evidence: every pass planned one action, the delete of `photos/x` on
  OneDrive, and refused it because the folder holds `c.md/inside.txt`.
- Cause: `C.md/inside.txt` here could not move while the folder `C.md` clashes
  with the file `c.md`, and OneDrive had it in `photos/x`, deleted here. A held
  item kept a delete from being planned only on the side it is to move on, and
  this one was to move here only.
- Fix: an item kept from moving by a path that cannot be read holds the deletes
  above it on both sides (`pathsAboveHeldMoves`,
  `TestRunOnce_ADeleteWaitsForAFileANameClashHoldsInTheFolder`).

## LI-20261221-30: A file leaving a moving folder for the path of a file that follows the folder closed a cycle dropped on every pass

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 4110213 of `TestRunOnce_RandomizedBidirectionalEditsConverge` in
  Linux seed sweeps of 2026-12-21: "sync did not converge".
- Evidence: "planner dropped an action caught in a dependency cycle" for four
  local moves on every pass. The state dump, rebuilt into a store, planned the
  same on a Mac.
- Cause: OneDrive renamed a folder `photos/photos` to `photos/remote-photos`,
  moved `X` below it and swapped two files: the one below the renamed folder
  moved to `photos/c.md`, and `photos/c.md` into the moved `X`. Here the file
  left the folder first (children leave first), but it lands where
  `photos/c.md` stands, whose move waits for the folder's.
- Fix: such a local move waits for the next pass and moves from the folder's
  new place (`landsWhereAnItemFollowingTheFolderStands`,
  `TestRunOnce_AFileLeavingForThePathOfAFileFollowingItsFolderWaitsAPass`).

## LI-20261221-29: The model looked for a case variant's local file at its own path after the engine kept its folder apart as a conflict copy

- Status: fixed; test bug; last seen 2026-12-21
- Seen: seed 3810014 of `TestRunOnce_RandomizedBidirectionalEditsConverge`,
  `TestModel_ChaosGraphConverges` and `TestModel_CrashAtSeededPointsRecovers`
  in Linux seed sweeps of 2026-12-21: "the local case variant photos/a.txt
  must survive the collision", with no such file.
- Evidence: the Debug log shows the planner keeping OneDrive's move of
  `photos` over a local move that would nest the folders (R-2.17.6), which
  brought the synced folder back to `photos`, where a new local folder held
  the new `a.txt`. That new folder was kept apart as
  `photos.conflict-<stamp>`, and `a.txt` uploaded from there with its content.
- Cause: no data was lost. The model's user, who renames the local file of a
  case-variant pair after the first pass, read it only at its own path.
- Fix: the model finds the file inside a conflict copy of a folder above it,
  out of the collision, and renames nothing
  (`TestModel_ACaseVariantKeptApartInItsFoldersConflictCopyNeedsNoRename`).

## LI-20261221-28: A hard link moved into the folder replacing its twin held the twin's delete on OneDrive on every pass

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 4140203 of `TestRunOnce_RandomizedBidirectionalEditsConverge` in
  Linux seed sweeps of 2026-12-21 (run 50950766968): "sync did not converge",
  the same five actions left out of the plan on every pass.
- Evidence: the planner's Debug log named the root, "delete waits for the
  create that carries its content", for the delete of `q%20r/c.md` on
  OneDrive with its content at `q%20r/c.md/a.txt` here. The state dump,
  rebuilt into a store, planned the same on a Mac.
- Cause: `docs/c.md` and `q%20r/c.md` were hard links synced as two items.
  `docs/c.md` moved here into a new folder at `q%20r/c.md`, so the other
  item's delete on OneDrive found its content here at the moved name and
  waited for an upload of it, which no pass plans: the move carries that
  content. The folder waited for the delete, and the move for the folder.
- Fix: a move on the removal's side that brings an item with the same synced
  content to where the content is releases the removal (`contentMovedThere`,
  `TestRunOnce_AHardLinkMovedIntoTheFolderReplacingItsTwinLetsTheTwinGo`).

## LI-20261221-27: The model read a folder kept until the daily full check as non-convergence when OneDrive replaced the new folder holding it

- Status: fixed; test bug; last seen 2026-12-21
- Seen: seed 4100189 of `TestRunOnce_RandomizedBidirectionalEditsConverge` and
  `TestModel_CrashAtSeededPointsRecovers` in Linux seed sweeps and replays of
  2026-12-21 (run 50950766968): "local and OneDrive differ", where this
  computer held `q%20r/docs/c.md` and OneDrive did not.
- Evidence: the store's three tables agreed with each other and with this
  computer; only the fake OneDrive lacked `q%20r/docs`. OneDrive had made a new
  folder `x`, moved the synced `docs` into it and replaced `x` with a file
  before any pass, and the change list reports a deleted folder alone.
- Cause: the client finds such an item gone only at the daily full check
  (R-2.8.4), which the model waits for when OneDrive deletes a folder this
  client never synced (`deleteRemotely`). Its remote replace, and the remote
  half of its wipe, deleted around that rule.
- Fix: every remote delete of the model goes through `deleteRemotely`
  (`TestModel_ARemoteReplaceOfANewFolderWaitsForTheFullCheck`).

## LI-20261221-26: A move out of a folder that left on one side waited for the folder taking its name

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 4601849 of `TestPlannerModel_RandomTriplesConverge` in the Linux
  seed sweep of 2026-12-21 (run 50942734692, on the branch and on main alike;
  the planner model is the same everywhere): "local and OneDrive differ".
- Evidence: every pass logged at Error "planner dropped an action caught in a
  dependency cycle" for three OneDrive moves; printing the cycle's edges gave
  `a.txt`'s move waiting for `e`'s move onto `d`, which waited for `d`'s move,
  which waited for `a.txt`'s.
- Cause: here `a.txt` left `d` for `c.txt`, `d` moved into `e` and `e` was
  renamed `d`. The rule that a move whose source lies below another move's
  destination waits for that move (`underMoveDestination`) is right for a
  source rebased through that move, which names what it brings, but
  `d/a.txt` was where OneDrive had the file now, inside the old `d` that
  leaves first.
- Fix: an OneDrive move records whether its source was rebased
  (`SourceRebased`), and only a rebased source waits for the move landing
  above it (`TestBuildDependencies_ALocalMoveFromBelowAnotherLocalMovesDestinationRunsFirst`,
  `TestPlannerModel_AMoveOutOfAFolderLeavingRunsBeforeTheFolderLandingThere`,
  `TestRunOnce_AMoveOutOfAFolderLeavingRunsBeforeTheFolderLandingThere`).

## LI-20261221-25: A folder moved away on OneDrive stayed here for a move into it that waited for the folder

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 4644119 of `TestPlannerModel_RandomTriplesConverge` in the Linux
  seed sweep of 2026-12-21 (run 50942734692, on the branch and on main alike;
  the planner model is the same everywhere): "local and OneDrive differ".
- Evidence: the planner's debug log of the second pass held the local move of
  `d` to `e/d` for the next pass, left out `b.txt`'s move to `d/a.txt` as
  "another item still holds the path", and held the delete of `e` for the
  work below it; the pass planned nothing while the sides differed.
- Cause: here `d/a.txt` was renamed and edited and `e` deleted, while OneDrive
  moved `d` into `e`, made a new `d` and moved `b.txt` into it as `d/a.txt`.
  `b.txt`'s move lands in the old `d` here, so `d`'s own move waited a pass
  (`holdsALocalLanding`). But that move waits for `a.txt`, whose synced row is
  at `d/a.txt`, and `a.txt` follows `d`: no move ran, on any pass.
- Fix: a move that lands on the synced path of an item that follows the folder
  does not hold the folder (`landsOnARowThatFollows`)
  (`TestPlannerModel_AMoveIntoAFolderLeavingWaitsForTheRowThatFollowsIt`,
  `TestRunOnce_AMoveIntoAFolderLeavingWaitsForTheRowThatFollowsIt`).

## LI-20261221-40: A folder OneDrive moved to the path of a folder replaced with a file here was deleted for the file

- Status: fixed; product bug; last seen 2026-12-22
- Seen: seed 6504771 of `TestPlannerModel_RandomTriplesConverge` in a Linux
  seed sweep of 2026-12-22, on `main` too: "local create-file of d/b.txt was
  lost". It fails on every replay.
- Evidence: the first pass planned `remote_delete e` beside the uploads into
  `d`. The same course through the engine deleted the item `d` on OneDrive,
  never uploaded the new file in it and never settled.
- Cause: here `e` was replaced with a file, while OneDrive deleted `e` and moved
  `d` there. The folder at `e` held nothing new, so it read as the synced `e`,
  unchanged, which a file made here replaces: its delete deleted `d`.
- Fix: another OneDrive item at the path counts as a change, so both are kept
  (`reconcileDivergedTypes`,
  `TestRunOnce_AFolderOneDriveMovedToAPathReplacedHereIsNotDeleted`,
  `TestRunOnce_AFileOneDriveMovedToAPathReplacedHereIsNotDeleted`).

## LI-20261221-19: A file OneDrive made where a file moved away here was planned for deletion with its folder

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3634898 of `TestPlannerModel_RandomTriplesConverge` in Linux seed
  sweeps of 2026-12-21 (and on a Mac: the planner model is the same
  everywhere): "remote create-file of e/c.txt was lost".
- Evidence: the plan held a remote delete of `e` and no download of OneDrive's
  new `e/c.txt`; the comparison read `e/c.txt` as the source of the local move
  of the file to `a.txt` and nothing else.
- Cause: here `e/c.txt` moved to `a.txt` and `e` was deleted, while OneDrive
  moved the file to `d/moved-c.txt` and made a new `e/c.txt`. The path was
  planned as the move's source alone, so OneDrive's new file was never
  downloaded, and with nothing to keep `e` the delete of `e` went to OneDrive.
  In the engine's scenario only the delete's eTag check refused it, because
  the test's OneDrive changes a folder's eTag when a file is made in it, as
  OneDrive does (graph-api-quirks.md); the planner model checks no folder
  eTag.
- Fix: what OneDrive made at the path a file moved away from here is made
  here, a file downloaded as a folder already was
  (`createOneDrivesItemsAtAMovedSource`), which keeps `e`
  (`TestPlannerModel_AFileOneDriveMadeWhereOneMovedAwayHereIsKept`,
  `TestRunOnce_AFileOneDriveMadeWhereOneMovedAwayHereIsKept`).

## LI-20261221-17: A new folder at a moved file's old path never reached OneDrive when the file's new folder had moved into it

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3240065 of the engine, crash, chaos and watch models, in a Linux
  seed sweep of 2026-12-21: the new folder's files were not uploaded on any
  pass, and neither move was made on OneDrive.
- Evidence: every pass planned only the upload, with two moves held for the next
  pass, and the upload was refused because its parent on OneDrive "is not a
  folder": the file still had the path.
- Cause: here the file b moved into the folder p, a new folder b was made, and p
  moved into it. On OneDrive p can move only once the new folder is there, the
  new folder only once the file has left its path, and the file, whose target
  lies below p, only once p has moved. The planner moves a folder in such a loop
  aside first, but made p's move wait for a file before it looked for the loop.
- Fix: a file whose target hangs off the waiting move moves aside on OneDrive
  first, as a folder does
  (`TestRunOnce_AFileMovedIntoAFolderThatMovedIntoTheNewFolderAtItsPathConverges`).

## LI-20261221-18: A hard link whose name changed only in case never synced when another name of the file was deleted

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3050127 of the engine and crash models, in a Linux seed sweep of
  2026-12-21: a move, a delete and a new folder's files waited on every pass.
- Evidence: the planner logged a move of b.txt's item to C.md, held for the next
  pass, and the delete of c.md, which "waits for the create that carries its
  content" at C.md.
- Cause: a.txt, b.txt and c.md were hard links of one file. b.txt was deleted and
  c.md renamed C.md, so C.md matched the items of both, and the first in path
  order was taken: b.txt's. On OneDrive that item cannot take the name while
  c.md's holds it, and c.md's delete waited for that move.
- Fix: among the items a new name matches, the one it only respells is the item
  renamed (`TestRunOnce_ARespelledHardLinkKeepsItsItemWhenAnotherNameOfItGoes`).

## LI-20261221-16: A new file in a folder deleted here never arrived once OneDrive renamed a folder above it

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seeds 3310207, 3030054, 3040087, 3050197, 3140157, 3500005 and 3510088
  of the engine, crash, chaos and watch models, in Linux seed sweeps of
  2026-12-21: the same download was superseded on every sync, and the rename
  behind it never ran.
- Evidence: "action superseded; replanning" with "download parent ... is
  missing", and the "action planned" record of the folder's `local_move`
  waiting for that download.
- Cause: a folder was deleted here while OneDrive made a file in it and renamed
  a folder above it. The deleted folder reads as moved along with the renamed
  one, so the plan neither deleted it nor made it again. The download was
  addressed below its old path, where no folder was, and the rename waits for
  the writes below its source.
- Fix: such a download waits for the next pass. The rename runs, and that pass
  brings the folder back with the new file
  (`TestRunOnce_ANewFileInAFolderDeletedHereArrivesWhenOneDriveRenamesTheFolderAbove`).

## LI-20261221-11: A file moved on OneDrive into the folder that then replaced its own held every change around it

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3233422 of `TestPlannerModel_RandomTriplesConverge` in a Linux
  seed sweep of 2026-12-21: every pass planned nothing and the two sides stayed
  different.
- Evidence: "move waits for the next pass" for `d/a.txt` with one and the same
  local, remote and target path, then the delete of `d`, the rename of `e` and a
  new folder held for that move.
- Cause: OneDrive moved `d/a.txt` into `e`, deleted `d` and renamed `e` to `d`.
  The file is in another folder at the same path. The planner compared the two
  paths, found nothing to move and put the item off. Planned, the move was then
  refused as out of date by the worker, which read the file at its old path on
  OneDrive as a move undone there.
- Fix: the file moves into `e` first, `d` goes, and `e` takes its place; the
  worker expects the file at that path on OneDrive
  (`TestPlannerPairs_AFileMovesIntoTheFolderThatReplacesItsOwn`,
  `TestRunOnce_AFileMovedIntoTheFolderThatReplacesItsOwnEndsInOneSync`).

## LI-20261221-12: Two new folders at one path in two folders were recorded as one

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3102870 of `TestPlannerModel_RandomTriplesConverge` in a Linux
  seed sweep of 2026-12-21: "baseline update e/d: missing a side".
- Evidence: the plan held a move of `e` to `d/e` on OneDrive and a record of
  `e/d` as synced. A whole sync of the same shape failed an upload with "parent
  folder p/g has not been synced yet", and with the folder moved on OneDrive it
  put a file made in the old folder into the new one, on both sides.
- Cause: here `e` had moved and a new `e` got a new folder `d`, while OneDrive
  made its own `d` in the `e` it still had. The planner pairs new items by path,
  so it took the two for one folder, although the move parts them.
- Fix: such a pair, and what the plan does inside it, waits for the pass after
  the move, which finds each folder at its own path
  (`TestRunOnce_NewFoldersAtOnePathInTwoFoldersStayTwo`,
  `TestPlannerPairs_NewItemsAtOnePathInTwoFoldersAreNotPaired`,
  `TestPlannerModel_NewFoldersAtOnePathInTwoFoldersAreNotPaired`).

## LI-20261221-08: Folders OneDrive turned inside out never synced when it made something new in the inner one

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seeds 3002002 and 5005061 of `TestPlannerModel_RandomTriplesConverge`,
  the first in a Linux seed sweep of 2026-12-21, the second in a local run of
  20,000 fresh seeds: every pass planned nothing and the two sides stayed
  different.
- Evidence: the planner logged "planner dropped an action caught in a
  dependency cycle; it is replanned next pass" for the same three actions on
  every pass: the create of the new item, and the moves of the two folders.
- Cause: OneDrive moved d into e, made something in it, and moved e onto d. The
  new item is created in d here before d moves. Its path lies below d, where e
  lands, so the planner read it as going into e and made it wait for e's move,
  while d's move waited for the create and e's for d's.
- Fix: a create here at the path its folder has now does not wait for a move
  that lands on that path
  (`TestPlannerPairs_ANewItemInAFolderOneDriveTurnedInsideOutLandsBeforeTheMoves`,
  `TestRunOnce_FoldersOneDriveTurnedInsideOutWithANewFileInsideEndInOneSync`,
  `TestPlannerModel_ANewItemInAFolderTurnedInsideOutClosesNoCycle`).

## LI-20261221-07: A folder's move waited for ever for a new folder that held its place

- Status: fixed; product bug; last seen 2026-12-21
- Seen: the scheduled run
  [50787156135](https://github.com/tonimelisma/onedrive-go/actions/runs/50787156135)
  of 2026-12-21, job `model-seeds`: seed 354355 of
  `TestPlannerModel_RandomTriplesConverge` ended with the two sides different.
  Seed 2118010 of the same test, from a sweep, failed the same way.
- Evidence: every pass logged "move waits for the next pass" for the same
  folder and planned nothing else. The folder's place here was held by a folder
  made here with something in it.
- Cause: such a folder leaves its path only when the user moves it. The planner
  had a rule for an empty one and for two more shapes, but none for the folder
  a cycle of moves sends back to its place, nor for a folder deleted and made
  again at a path OneDrive moved another folder onto.
- Fix: the new folder is kept as a conflict copy and the move lands
  (`TestPlannerPairs_AFolderWhoseMoveHereIsUndoneSetsANewFolderWithContentAside`,
  `TestPlannerPairs_AFolderMadeAgainHereGivesWayToTheOneOneDriveMovedOntoItsPath`,
  `TestPlannerModel_AFolderMoveNeverWaitsForANewFolderThatHoldsSomething`).

## LI-20261221-10: An older listing of OneDrive was saved over a newer one

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seed 3250028 of `TestModel_WatchModeConverges` in a Linux seed sweep of
  2026-12-21. A file moved on OneDrive went back to its old place here, and the
  two sides stayed different while the engine had nothing to do.
- Evidence: the change list expired, so the poll listed the whole drive, while
  the full check, due just then, did the same. The check read the file's page,
  the file moved, and the poll read the new place. The poll's listing was saved
  first and the check's 20 ms later: "local move complete" from the new place
  to the old one.
- Cause: the two list OneDrive from their own goroutines, and the loop saved
  the listings in the order they ended. The poll went on from a change-list
  position past the move, so OneDrive never reported it again.
- Fix: one listing at a time, saved before the next begins
  (`TestRootWatch_VirtualTime_AListingWaitsUntilTheOneBeforeIsSaved`).

## LI-20261221-09: A running watch never repeated a full check of OneDrive that had failed

- Status: fixed; product bug; last seen 2026-12-21
- Seen: seeds 3120008, 3130039 and 3200012 of `TestModel_WatchModeConverges`
  in the Linux seed sweeps of 2026-12-21: the two sides stayed different while
  the engine had nothing to do. Seed 3120008 failed so on a Mac too.
- Evidence: a poll in which the change list expired listed the drive again.
  OneDrive had replaced a file, and the lookup of the old item timed out, so
  its row was kept and the new item read as a second one under its name, to
  be judged by a full check due in 15 minutes. That check failed too: "Full
  check of OneDrive for changes failed; will retry". No later check followed.
- Cause: the failed check only marked the next replan as a full refresh, which
  the replan logged and ignored, and only a check that succeeded armed the next
  one. In production the daily check stopped the same way after one failure,
  until a restart or a change that asks for one.
- Fix: a failed check is armed again on a backoff from 1 minute to 1 hour, and
  the mark nothing read is gone
  (`TestWatch_VirtualTime_AFullCheckThatFailsRunsAgainOnABackoffAndHoldsUpNoPoll`).

## LI-20261221-06: A folder made again here never took a change of case made on OneDrive on a disk that ignores case

- Status: fixed; product bug; last seen 2026-12-21
- Seen: the scheduled run
  [50787156135](https://github.com/tonimelisma/onedrive-go/actions/runs/50787156135)
  of 2026-12-21, job `verify-full (macos-latest)`: crash seed 360159 of
  `TestModel_CrashSeedsOfTheNightliesConverge`. Seed 810974, run
  on a Mac, failed too and passes with the fix. Both always passed on Linux.
- Evidence: every pass planned a `folder_create` of `remote-x/X` and a
  `local_delete` of `remote-x/x`, and the create was superseded with "another
  entry holds the name".
- Cause: the local `x` had another identity than the synced folder, so
  OneDrive's rename of it to `X` was not paired as a move. On a disk that takes
  both names for one, `X` can't be made while `x` is there.
- Fix: a folder at its synced path is the item whatever its identity, and is
  renamed as OneDrive respelled it
  (`TestRunOnce_AFolderMadeAgainHereFollowsOneDrivesRespelling`).

## LI-20261221-05: A second change of a file renamed here was refused until the next poll of OneDrive

- Status: fixed; product bug; last seen 2026-12-21
- Seen: a sweep of fresh model seeds on Linux, run
  [50849332234](https://github.com/tonimelisma/onedrive-go/actions/runs/50849332234)
  of 2026-12-21: `TestModel_WatchModeConverges`, seed 3010037.
- Evidence: right after a `remote move complete`, the next `remote_move` of the
  same file ended `superseded` with "changed since planning" and was planned
  again 638 times (`consecutive=638`), from one poll of the change list to the
  next. The first plan after that poll moved it.
- Cause: the commit of a remote move recorded the item's new path in
  `remote_state` but not the eTag of the move's reply. The file's next action
  was planned with the eTag from before the move, which OneDrive no longer had.
- Fix: the move records that eTag
  (`TestRunOnce_ASecondRenameNeedsNoChangeListToFollowTheFirst`,
  `TestExecutor_RemoteMove_RecordsTheETagTheMoveGave`).

## LI-20261221-04: A conflict copy whose download failed renamed the file on OneDrive

- Status: fixed; product bug; last seen 2026-12-21
- Seen: the scheduled run
  [50787156135](https://github.com/tonimelisma/onedrive-go/actions/runs/50787156135)
  of 2026-12-21, job `model-seeds`: seed 354001 of
  `TestModel_WatchModeConverges` did not converge.
- Evidence: after `saved conflict copy`, the next plan held a `remote_move` of
  the item from its name to the copy's name, and each later round added one
  more `.conflict-` marker to it.
- Cause: a conflict copy is a rename, so the file keeps its device, inode and
  birth time, and its commit left the item's baseline row as it was. When the
  download after it failed or was superseded, the row still named that file, and
  the next plan paired the copy as the user's rename of the item.
- Fix: the conflict copy of a synced file ends the item's baseline row
  (`TestRunOnce_AConflictCopyIsNoRenameWhenTheDownloadAfterItFails`,
  `TestCommitMutation_AConflictCopyEndsTheRowOfTheFileItWas`).

## LI-20261221-03: The worker pool logged its end after `Stop` had returned

- Status: fixed; product bug; last seen 2026-12-21
- Seen: the scheduled run
  [50787156135](https://github.com/tonimelisma/onedrive-go/actions/runs/50787156135)
  of 2026-12-21, job `stress`, once in the repeated race runs.
- Evidence: `panic: Log in goroutine after
  TestWorkerPool_FolderCreateThenUpload_ParentResolvedFromBaseline has
  completed`, from the `worker pool stopped` log line of `worker.go`.
- Cause: a goroutine of the pool waits for the workers, logs, then closes the
  completion channel. `Stop` waited for the workers too, but not for that
  goroutine, and closed the channel itself, so it could return first. In the
  product the late line did no harm.
- Fix: `Stop` waits for that goroutine
  (`TestWorkerPool_StopWaitsForEveryGoroutineItStarted`).

## LI-20261221-02: Model seeds in which one item stayed unsynced on every pass, a pass ended with a store error, or a crash left a needless conflict copy

First seen: 2026-12-20 (sweeps of 5,000 new seeds, run by hand; issue 1116)
Last seen: 2026-12-21
Area: `internal/sync/internal/syncplan`; `internal/sync/syncstore`; the model's own rules
Suite / test: `internal/sync.TestRunOnce_RandomizedBidirectionalEditsConverge` and `internal/sync.TestModel_CrashAtSeededPointsRecovers`, seeds 700169 to 812304 and 361014 to 361997
Classification: product bugs and test bugs
Status: fixed
Recurring: no
Summary: `sync did not converge`, two sides that differ, `UNIQUE constraint failed: remote_state.path`, an empty file without an allowance, and `remote ... missing`.

Product bugs, each with a test in `engine_unsettled_scenario_test.go` that was
red before its fix:

- An item moved here whose name OneDrive changed only in case was moved back
  beside a new entry at its old name, which OneDrive takes for the same name
  (`TestRunOnce_AMoveHereWinsOverACaseOnlyRenameOnOneDrive`).
- The delete of a folder below a moved folder, in use on the other side, was
  refused on every pass, and the move above waited for it
  (`TestRunOnce_AFolderDeletedBelowAMovedFolderStaysWhileTheOtherSideUsesIt`).
- A file OneDrive moved into a folder and deleted with it keeps its row until
  the next full check, since OneDrive reports only the folder; a second item
  arriving at that path ended the pass with the UNIQUE error
  (`TestRunOnce_AFileSwappedIntoADeletedFolderDoesNotStopTheDrive`).
- One new name of a hard-linked file was paired with two items
  (`TestRunOnce_OneNewNameOfAHardLinkedFileIsTheRenameOfOneItem`).
- The download of a moved file's edit was sent to where the folder above still
  sat (`TestRunOnce_AFileEditedAndMovedIntoAFolderRenamedOnBothSidesLands`).
- An empty folder that gives way to a moved one waited for a delete inside the
  moved one, a dependency cycle
  (`TestRunOnce_AnEmptyFolderGivesWayToAFolderWhoseFileWasReplacedHere`).
- After a crash during an upload to the path of a deleted file, OneDrive's
  report of that delete ended the upload's record, so the client took its own
  unfinished file for a stranger's and kept a conflict copy
  (`TestCrash_ReuploadOfADeletedFileKeepsItsNameWhenTheDeleteIsReportedAfterTheCrash`).

Test bugs: the model did not know that a hard link whose original is deleted
reads as a rename, or that the delete of an unsynced folder waits for the daily
full check; and its two-sided edits took an empty file held on one side for one
held on both.

The seeds are not kept as fixed seeds: their courses depend on the volume (inode
reuse, case), and each cause has its own test.

## LI-20261221-01: A crash that lost the record of a downloaded edit made a hard link or renamed copy of the old file be overwritten

First seen: 2026-12-20 (a sweep of 600 seeds from 360000, run by hand on a case-sensitive macOS volume; no nightly had drawn it)
Last seen: 2026-12-20
Area: `internal/sync/syncstore/sqlite_compare.go`; `internal/sync/internal/syncplan/planner_move_inputs.go`
Suite / test: `internal/sync.TestModel_CrashAtSeededPointsRecovers`, seed 360159
Classification: product bug
Status: fixed
Recurring: no
Summary: a file made here was reported as lost.

Evidence: OneDrive edited `B.txt`, a pass wrote the edit here, and a crash lost
the record. The user's hard link of the old file, `c.md`, was then the only name
with the synced identity, so the plan moved the item to `c.md` on OneDrive and
downloaded the edit over it. The old content was left only in OneDrive's version
history. A renamed old file met the same end, and where OneDrive had moved the
file, the user's name was given up for OneDrive's.

Fix: a path that holds OneDrive's edit still holds the item
(`sqlite_compare.go`), and `writtenWhereOneDriveMovedIt` also follows moves that
end at a new path. `TestRunOnce_TheUsersNameForAFileALostRecordReplacedIsKept`
was red before the fix, and `TestModel_KeptSeedsConverge` keeps
the seeds.
## LI-20261220-02: A timed pause never ended when the watch loop ran in the second after it

First seen: 2026-12-07 (scheduled nightly, `e2e`)
Last seen: 2026-12-19 (scheduled run 50471575965, `e2e`)
Area: `internal/multisync/watch_wake.go` (`nextPauseExpiryDelay`)
Suite / test: `e2e.TestE2E_SyncWatch_TimedPauseExpiry`
Classification: product bug
Status: fixed
Recurring: yes (2026-12-07, 2026-12-16, 2026-12-19)
Summary: "timed out after 3m0s waiting for remote stat size 20" for the file
written during the pause. The daemon stayed paused after a 30-second pause.

Evidence: the daemon's debug logs of all three nights show the same. On
2026-12-19 the reload that applied the pause ran at 10:06:02.2, followed by a
tick every 30 seconds with `drive set unchanged` and no "Reloading the config
(timed pause expired)" until the test stopped it at 10:09:37. The loop re-arms its pause wake before every wait, for
`paused_until` plus one second, and skipped a pause already past
`paused_until`: any iteration inside that second cancelled the wake and armed
none. The test reads `status`, a control command and so an iteration, over and
over as the pause runs out. A user's `status`, or the loop's own 15-second
tick, does the same, and the drive then stays paused until a `resume` or
another config change.

Fix: a pause in force keeps the wake armed whether or not its end has passed,
and one a failed reload left in force is asked for again a minute later.
`TestRunWatch_ALoopWokenAsTheTimedPauseEndsStillEndsIt` was red before the fix.

## LI-20261220-03: Three single nightly failures of early December

First seen: 2026-12-07
Last seen: 2026-12-11
Area: live harness; `internal/devtool/verify_workflow_lint.go`
Suite / test: `e2e.TestE2E_Sync_KillMidDownloadResumesPartial` (run 48086429826),
`e2e.TestE2E_Shared_FolderNameDriveAdd_HonorsAccountFilter` (run 48864568729),
`internal/devtool.TestVerifyLint_RefusesAnInvalidWorkflowFile` (run 47838285672)
Classification: test harness (the two live tests); unknown, now diagnosable (the lint test)
Status: fixed (the two live tests); mitigated (the lint test)
Recurring: no
Summary and evidence:
- The killed download: OneDrive's download host reset the connection before the
  first byte. The one-shot sync recorded a retry for the next sync and ended,
  as it should; the test waited three minutes for a partial of a sync that was
  gone.
- The shared folder: `drive add <name>` found none of its 13 search results
  actionable, and a `shared --json` moments later listed the folder. Each runs a
  search of its own, whose results come and go (LI-20260422-04). The test took
  the second answer as proof against the first and failed at once.
- The workflow lint: `go run` of the pinned actionlint exited 1 without a
  finding. The error held no word of the command's output, so the cause of that
  night is not known.

Fix: the kill test starts another sync when one ends before its download wrote
a byte. The shared-folder test retries within its poll window and still fails
when `drive add` misses the folder at the end of it while `shared --json` sees
it. A lint that fails without a finding quotes what the command said.

## LI-20261220-01: Crash seeds: a swap already written here never reached the baseline, and copies of a lost create's empty item read as strays

First seen: 2026-12-01 (scheduled run 46754007998, `model-seeds`, Linux; issue #1087, then #1088 on 2026-12-03, #1091 on 2026-12-09, and #1094 and #1095 on 2026-12-17)
Last seen: 2026-12-17
Area: `internal/sync/internal/syncplan/planner_move_inputs.go`; `internal/sync/sync_invariants_test.go`
Suite / test: `internal/sync.TestModel_CrashAtSeededPointsRecovers`, seeds 350007 (product bug) and 334011, 336002, 342003, 350005 (test bug)
Classification: product bug and test bug
Status: fixed
Recurring: no
Summary: 350007 reported "no baseline rows whose item is elsewhere"; the
other four reported "no empty file without an allowance".

Evidence: all five fail on Linux and on a case-sensitive macOS volume, and
pass where the filesystem folds case, since the model then takes another
course.
- 350007 lost the WAL at `download.renamed`, after the pass had written both
  paths of a OneDrive swap (`x/a+b.txt <-> a+b.txt`, two files synced with one
  content, one of them edited). The engine's log shows the same Debug line on
  every later pass, "move waits for the next pass" for `a+b.txt`, then 0
  actions and "no changes detected". `a+b.txt` still matched its old item by
  content, so the item read as unmoved; its destination held the version
  OneDrive has there, which matched no baseline item, so nothing ever vacated
  it. Files were right on both sides; only the baseline was wrong, for good.
- The other four lost the WAL at `upload.created_unrecorded`, which leaves the
  create's empty item on OneDrive and downloads it beside the user's file, as
  designed (R-2.3.5). A later batch hard-linked or renamed that empty file
  here, and the copy was uploaded as an item of its own. The state dumps show
  the copy with the inode of the allowed file (1215, 1351, 1556 and 1780);
  the invariant allowed the first item's ID only.

Fix: when every path of a ring of OneDrive moves already holds what OneDrive
has there, the items are placed there and the baseline is re-keyed
(`writtenWhereOneDriveMovedIt`, sync-planning.md). The empty-file allowance
follows the user's copies by file identity, so a sync's own placeholder, a new
file, is still a stray. `TestRunOnce_ASwapAlreadyWrittenHereIsRecorded`
reproduces the first on any filesystem, and
`TestModel_KeptSeedsConverge` keeps the seeds; both were red
before the fix.

## LI-20261128-01: A synced file at the other name of a hard link was moved to the link's OneDrive name and deleted on OneDrive

First seen: 2026-11-25 (scheduled run 45623639723 of `main` at 225ccdf7, `model-seeds`, Linux; issue #1046)
Last seen: 2026-11-25
Area: `internal/sync/internal/syncplan/planner_move_inputs.go` (`movedOntoAnotherItemsPath`)
Suite / test: `internal/sync.TestRunOnce_RandomizedBidirectionalEditsConverge`, seed 328009
Classification: product bug
Status: fixed
Recurring: no
Summary: the seed reported "batch 4: untouched a+b.txt changed". In batch
3 a hard link `q%20r/photos/x/50%.txt` of `a+b.txt` was made here and
uploaded as a new file, so two baseline rows hold one inode. In batch 4 the
folder `q%20r` was replaced here by a file, which took the link's name with
it, while OneDrive renamed `q%20r/photos` and its `x` in case only. Sync
moved `a+b.txt` here to `q%20r/Photos/X/50%.txt` and, on the next pass,
deleted `a+b.txt` on OneDrive.

Evidence: the seed fails on Linux at the run's commit and at cae38767 and
passes on macOS, where the model makes no case-only rename and the seed
takes another course. The model's trace (`ONEDRIVE_GO_MODEL_TRACE=1`) and
the engine's log show the pass's notice "Renamed differently on both sides"
with `path=q%20r/photos/x/50%.txt local_path=a+b.txt`: the link's item, gone
from its path on both sides, was found by its inode at `a+b.txt`
(`movedOntoAnotherItemsPath`), a path whose baseline names another item,
and paired as moved there. That rule is for a path the other item vacated
or freed; `a+b.txt` still held its own synced file, the same inode, so the
local move carried it to OneDrive's name of the link and its path read as
deleted here. The same shape on any filesystem (synced hard link, its name
removed here, its item moved on OneDrive) reproduces it.

Fix: a path whose own synced file still holds the identity there is not a
destination (`heldByItsOwnSyncedFile`), as SQLite's pairing already refuses
a hard link while the source path holds the identity. The seed is kept as
`TestModel_KeptSeedsConverge`, and the shape as
`TestRunOnce_AHardLinkDeletedHereAndMovedOnOneDriveLeavesTheOtherNameInPlace`
and a case of `TestMovedOntoAnotherItemsPath_NeedsTheIdentityAndTheSyncedContent`,
each red before the fix.

## LI-20261125-02: The planner model's baseline, folder create and local move were unlike the store's and the executor's

First seen: 2026-11-24 (a sweep of seeds 1 to 42,000, LI-20261124-05)
Last seen: 2026-11-25
Area: `internal/sync/internal/syncplan/planner_model_test.go` (`pmState`)
Suite / test: `internal/sync/internal/syncplan.TestPlannerModel_RandomTriplesConverge`, seeds 6678, 9132, 25963, 26899, 39126, 41422
Classification: test bug
Status: fixed
Recurring: no
Summary: 6678, 9132 and 26899 reported "the plan never went quiet", repeating
folder creates and baseline updates; 25963, 39126 and 41422 reported "local
and OneDrive differ". All fail on `main` before LI-20261124-05's fix.

Evidence: the plans were right; the model applied them unlike the store and
the executor do.
- The store keys the baseline by item ID with a unique path
  (`commitUpsert`): binding a folder made here to an item drops the item's row
  at its old path. The model kept both rows, and the store it wrote them into
  kept the old one, so 9132 and 26899 bound the folder again every pass.
- The store's move and re-key find the row by item ID and repath the subtree
  from where that row was (`commitMove`); with no row left (6678: a folder
  create at the old path took it first) they insert the row the outcome
  carries. The model moved whatever row sat at `OldPath`, the new folder's.
- The remote folder create carries the item ID of the file the path had
  (25963, 39126, 41422: a file here replaced with a folder while OneDrive
  moved the file away), which the executor ignores: it creates by parent and
  name (`createRemoteFolder`). The model looked the folder up by that ID,
  found the moved file and created nothing, and the upload below it went into
  a folder OneDrive never had.

Fix: the model's baseline writes follow the store (`putSynced`,
`moveSynced`), its remote folder create goes by name, and two more
differences the corrected baseline exposed were closed with it, as no seed on
`main` reaches them: a local move refuses a taken destination unless it
replaces the very file the plan saw, and a missing source or parent
(`ExecuteLocalMove`), where the model overwrote and made parents; and a
refused action's dependents are skipped, as the engine retires them
(`completeSubtree`), where the model ran them. Without the first, seed 450
lost OneDrive's edit to a move the executor refuses; without the second,
seed 9196 failed an upload below a refused move. The seeds are kept as
`TestPlannerModel_ABaselineRowFollowsItsItemID`,
`TestPlannerModel_ARekeyFindsItsRowByItemID` and
`TestPlannerModel_ARemoteFolderCreateIsMadeByName`.

## LI-20261125-01: A file made here in a folder carried on by a second folder move was uploaded at a path the moves had emptied

First seen: 2026-11-24 (a sweep of seeds 1 to 42,000, LI-20261124-05)
Last seen: 2026-11-25
Area: `internal/sync/internal/syncplan/planner_actions.go` (`rebaseRemoteCreatesThroughLocalFolderMoves`)
Suite / test: `internal/sync/internal/syncplan.TestPlannerModel_RandomTriplesConverge`, seed 6943
Classification: product bug
Status: fixed
Recurring: no
Summary: the seed reported "upload of d/e/b.txt: no local file". OneDrive
moved `e` into `d` and then `d` onto `e`'s name; here `e/b.txt` was made. The
plan moved `e` to `d/e` here, inside `d` before `d` moves, then `d` to `e`,
and uploaded `d/e/b.txt`.

Evidence: the seed fails on `main` before LI-20261124-05's fix. The upload of
a new file below a folder this plan moves here is rebased to the folder's new
path, but through one folder move only. `e`'s move lands inside `d`, whose
move carries it on to `e/e` (`landsInTheFolderMoveCarries`), so the file ends
at `e/e/b.txt`; at `d/e/b.txt` the upload found no file here, and its parent
resolved through the baseline to nothing on OneDrive.

Fix: the rebase follows each folder move that carries the previous one's
destination on, so the upload goes to `e/e/b.txt` and waits for both moves
(`TestPlannerPlanCurrentState_ACreateFollowsAFolderMoveCarriedOnByAnother`,
`TestPlannerModel_ACreateFollowsAFolderMoveCarriedOnByAnother`, both red
before the fix).

## LI-20261124-05: The planner model's folder conflict copy left the folder's subtree behind and reported a new file lost

First seen: 2026-11-24 (dispatched run 45513256819 of `main` at c4661602, `model-seeds`)
Last seen: 2026-11-24
Area: `internal/sync/internal/syncplan/planner_model_test.go` (`pmState.applyAction`)
Suite / test: `internal/sync/internal/syncplan.TestPlannerModel_RandomTriplesConverge`, seed 327056
Classification: test bug
Status: fixed
Recurring: no
Summary: the seed reported "local create-file of e/b.txt was lost". Here a
file `e/b.txt` was created and `e/d` made; OneDrive deleted `e`, moved
`b.txt` into `d` and moved `d` onto `e`'s name. The plan conflict-copied the
local `e`, then moved the local `d` onto `e`.

Evidence: the seed fails at every commit back to ec8c705f, before this
week's increments, so a new seed found it; no change caused it. The
executor's conflict copy renames the entry (`ExecuteConflictCopy`), so a
folder's copy carries its subtree, and the store leaves the baseline as it
was. The model moved only the folder's own key: the new file stayed at
`e/b.txt`, the later move of `d` landed the downloaded `b.txt` on that path,
and the oracle found the user's content gone. The planner's plan keeps the
file in `e.conflict-<n>/b.txt`.

Fix: the model's conflict copy moves the whole subtree, as the executor
does; the seed is kept as `TestPlannerModel_AFolderConflictCopyCarriesItsSubtree`,
which fails on the old model. A sweep of seeds 1 to 42,000 on the
corrected model found seven other failing seeds (6678, 6943, 9132, 25963,
26899, 39126, 41422) that fail the same way on `main` before this fix: plans
that never go quiet, sides left different, and an upload planned after its
file moved. Each involves folders moved onto or into each other's names;
they are a separate investigation of the planner's move resolution, not
this model bug. That investigation is LI-20261125-01 (6943, a planner bug)
and LI-20261125-02 (the other six, model bugs).

## LI-20261124-04: The e2e fault proxy wrote an answer of unknown length unframed, and a folder create's answer never ended

First seen: 2026-11-23 (nightly run 45275981385 on `ec8c705f`)
Last seen: 2026-11-24
Area: `e2e` fault proxy (`e2e/sync_lost_create_answer_full_e2e_test.go`)
Suite / test: `e2e.TestE2E_Sync_CreateWhoseAnswerWasLostFinishesIntoItsOwnFile`
(`e2e-full`, bucket `full-serial-sync`)
Classification: test bug
Status: fixed
Recurring: no
Summary: the proxy dropped no answer (`expected: 1, actual: 0`): the file
create it is there to break was never sent. The folder create before it got
its 201 through the proxy, and then the CLI read the body until the stall
watchdog gave up after two minutes ("response stalled: no data moved for
2m0s", on the proxy's loopback connection), so the pass ended with the
folder's create left to retry.
Evidence: the proxy forwarded through a clone of `http.DefaultTransport`,
which asks for gzip itself and hands back a compressed answer decompressed
with no length (`ContentLength -1`, `Uncompressed`), and talks HTTP/2 to
Graph, where a body need not state its length. `Response.Write` writes such a
body unframed: with `Uncompressed` it adds neither a length nor
`Connection: close`, and without it `Connection: close` on its own copy of
the response, so the proxy, which keeps the tunnel open for the next
request, never closed it and the CLI never saw the body end. A scratch
program showed both framings. Graph compresses some answers and not others,
which is why the test passed on other nights.
Resolution / mitigation: the proxy's transport no longer compresses
(`DisableCompression`): the CLI's own Accept-Encoding goes through and the
answer comes back as sent. `writeAnswer` writes every answer as HTTP/1.1,
the tunnel's protocol, and frames a body of unknown length in chunks, so the
tunnel stays usable. The live test runs only in the nightly full tier; the
next nightly is the proof.
Promoted docs: none (test harness only).

## LI-20261124-03: A chaos seed's fault draws were checked on macOS, where the model takes another course

First seen: 2026-11-23 (nightly run 45275981385 on `ec8c705f`, `verify-full (macos-latest)`)
Last seen: 2026-11-24
Area: `internal/sync` chaos model test (`chaos_remote_test.go`)
Suite / test: `internal/sync.TestModel_ChaosGraphConverges/ONEDRIVE_GO_MODEL_SEED=79`
Classification: test bug
Status: fixed
Recurring: no
Summary: seed 79 converged with every model check holding, and then failed
"seed 79 drew no upload-session:timeout-after-create fault". The seed is
pinned because, on Linux, it draws both faults of a create that took
effect; the run checks that it still does.
Evidence: the replay passes on Linux with and without the race detector.
The model makes case-variant creates (`case-variant-create`), which are one
entry on a case-insensitive volume, so on macOS the run takes another course
and draws other faults; nothing failed to converge.
Resolution / mitigation: the draw check runs only where the seed was
chosen, a volume that tells the two cases apart (`NamesCoexist`, a probe
in the test's temporary folder); every model check still runs everywhere.
Promoted docs: none.

## LI-20261124-02: A folder OneDrive made at a name a waiting folder here held in another case was made into that folder on macOS

First seen: 2026-11-23 (nightly run 45275981385 on `ec8c705f`, `verify-full (macos-latest)`)
Last seen: 2026-11-24
Area: `internal/sync/internal/syncplan` (`dropCreatesOntoComposedItems`)
Suite / test: `internal/sync.TestRunOnce_AFileEditedHereThatBothSidesMovedStaysOneItem`,
`internal/sync.TestRunOnce_AFileWhoseMoveWaitsKeepsItsSyncedRowAndIsNeverCopied`,
and both again under `internal/sync.TestReverseDispatch_RunOnceScenariosPass`
Classification: product bug
Status: fixed
Recurring: no
Summary: macOS only. A folder x is renamed x2 here while OneDrive makes X2,
so x's rename waits (OneDrive takes x2 for X2's name). The sync then made
X2 here; on a case-insensitive volume that found x2, the old x, and
recorded it as X2. When OneDrive renamed X2 away, x2's files went with it
and the old x was deleted on OneDrive (`deletes: [item-x]`), or an edit here
stayed beside a stale copy instead of being uploaded as the same item.
Evidence: run on Linux through the case-insensitive volume emulation
(`synctest.CaseInsensitive`), both tests failed with exactly the macOS
trees; the DEBUG log showed `created local folder path=X2` while x2's
move waited. The planner removed a create onto a path a waiting item holds
only when the paths were spelled alike.
Resolution / mitigation: `dropCreatesOntoComposedItems` also removes a
create here at a name an item that stays put here holds under OneDrive's
name comparison (`foldedHeldPaths`), and the creates below it as spelled
(`dropCreatesBelowSpelled`), so OneDrive's file downloaded into x2 keeps its
folder. A first try, refusing the create in the executor when the volume
found the name under another spelling, failed five other scenarios: the
refusal superseded the create and its dependents. The recreate scenarios now
also run on the emulated volume: the two failures in every tier
(`TestCaseInsensitiveVolume_AFolderOneDriveMadeAtAHeldFoldersNameWaits`), and
every RunOnce scenario in the exhaustive tier
(`TestCaseInsensitiveVolume_RunOnceScenariosPass`, sampled like the reversed
re-run), so Linux CI meets what macOS's volume does.
Promoted docs: `sync-planning.md` (`Dropped`).

## LI-20261124-01: An observer's exit event came before the watch counted it stopped

First seen: 2026-11-23 (nightly run 45275981385 on `ec8c705f`, `stress`)
Last seen: 2026-11-24 (push runs of `03cfb9b3` (#1018) and `95b19a80` (#1019), `verify-race`)
Area: `internal/sync` watch goroutines (`engine_watch_goroutines.go`)
Suite / test: `internal/sync.TestRunWatch_ObserverThatIgnoresItsContextIsNamedAfterTheBound`
(one of fifty race runs); after the first fix, a data race failing
`TestModel_CrashAtSeededPointsRecovers`, `TestModel_SameSeedReplaysIdentically`,
`TestRunOnce_RandomizedBidirectionalEditsConverge` and the rest of the
`internal/sync` race binary
Classification: test bug, then a product race its fix introduced
Status: fixed
Recurring: yes (the first fix caused the second failure)
Summary: the stop's Warn named `[local observer remote observer]`; the test
expects the remote observer alone, as the local one had exited.
Evidence: the observers sent their exit debug event from a deferred call
inside the goroutine, before the tracker closed the goroutine's done
channel. The test waited for the local observer's event and then let the
bound pass; in the window between the event and the close, the stop found
the local observer still running.
Resolution / mitigation: the tracker sends the exit event itself once the
goroutine has returned and is counted as stopped (`watchGoroutines.exited`,
`finishWatchGoroutine`); 200 race runs of the test pass.
That fix closed done before it sent the event, so stop, which waited for
done, could return while a goroutine it had counted stopped was still
emitting: the race detector caught the report's read of the debug hook
against a model test resetting the hook as the watch returned
(a setter of the engine then, against `Engine.emitDebugEvent` from
`reportGoroutineExited`), first in the push run of #1018 and again in the
next. The tracker now keeps two facts: returned closes when the function
returns (the Warn reads it, so the reported goroutine is never named) and
done closes after the report (stop waits for it, past the bound too, since a
report is one debug event), so no goroutine outlives the watch's return
(`TestRunWatchGoroutine_ReportsItsExitBetweenReturnedAndDone`). Without the
change three race runs of the model tests report the race; with it they are
clean.
Promoted docs: [sync-engine.md](../design/sync-engine.md).

## LI-20261123-02: A refused retry dropped the intent of a lost create, and the user's new file became a conflict copy beside an empty one

First seen: 2026-11-23
Last seen: 2026-11-23
Area: `internal/sync/internal/syncexec` (`uploadNewFile`, pending-create
intents, R-5.6.15)
Suite / test: `internal/sync.TestModel_WatchModeConverges/seed=4`, a local run
of the whole test (all seeds in parallel) on `bd5d6a0`; the seed alone passed
Classification: product bug
Status: fixed
Recurring: no
Summary: after batch 4 ("local create watch-4.txt while the watch runs"),
`watch-4.txt` was empty on both sides and the user's 22 bytes sat in
`watch-4.conflict-<time>.txt`. The model's invariant "no empty file without
an allowance" failed.

Evidence (DEBUG log of the run):
- The watch planned one upload of `watch-4.txt` with its content (the local
  scan hashed it). The first attempt's create landed and its answer was lost
  (chaos "create after it took effect: connection reset"): an empty
  `created-14` on OneDrive, `graph.ErrCreateOutcomeUnknown`, and the log
  "kept the pending create intent of a create whose outcome is unknown".
- The second attempt was refused with 429 `activityLimitReached` before it
  created anything. `uploadNewFile` takes such a refusal as "known to have
  created nothing" and cleared the path's intent, the one record of the
  lost create.
- From the third attempt on, every create got 409 "Name already exists" on
  `created-14`. Without an intent from before the retry the 409 claims
  nothing (`resolveCreateConflict`), so it was a stale precondition: 590
  supersedes, parked with backoff from the third (the model compresses the
  backoff into milliseconds), while the remote observer's watch loop, which
  logged `interval=30s` at its start, did not poll again for 30 s.
- The next delta showed `created-14`, empty, with no intent left to claim it:
  "has current remote truth but was absent when planned", a create-create
  conflict, the local file saved as a conflict copy and the empty item
  downloaded at its own name.
- The scenario's own write (`O_CREATE|O_EXCL`, then the content) did not
  matter here: the empty file was the create's placeholder, not a scan of
  the half-written local file. Load mattered only for the interleaving (the
  429 landing between the lost create and the first 409, and the poll's
  delay).

Fix: a retry that fails short of a 409 (a 429, a request that never left)
keeps a fresh intent an earlier attempt left without an item: it created
nothing itself, but it cannot speak for the earlier create. The next retry's
409 then claims the empty file and uploads into it by ID with If-Match, and
observation claims it too if it sees it first
(`TestUploadNewFile_RefusedRetryKeepsTheIntentOfAnEarlierLostCreate`, which
failed before the fix; sync-execution.md, sync-store.md, R-5.6.15).

## LI-20261123-01: A watch test still counted the pools' workers without their floor

First seen: 2026-11-23
Last seen: 2026-11-23
Area: `internal/sync` watch runtime tests
Suite / test: the push-to-`main` `verify-race` job on `af131d7`
(`internal/sync.TestLoop_PendingReplanRetiresDependentsReleasedByRunningAction`)
Classification: test bug
Status: fixed
Recurring: no
Summary: #977 made the watch count its workers as the pools run them, with
their floor of four, so a replan's idle-worker time counts four workers where
it counted the two the test configured. The change updated the idle-worker
counts of the test's debug events but not its idle-time total: three idle
workers over the 10ms drain record 30ms, and the test still expected 10. The
per-PR lane runs a sample of the engine tests under `-short` and missed it;
the push run of the whole sync tree under `-race` found it.

Fix: the test expects the three idle workers' 30ms.

## LI-20261121-02: The nightly report could not read a red job's log and did not say why

First seen: 2026-11-21
Last seen: 2026-11-24 (dispatched run 45513443214, a reproduction; run 45275981385, all three red jobs; also issues #919, #951, #964)
Area: `internal/devtool/nightly_verdict.go` (`attributeNightlyFailures`)
Suite / test: the `nightly-report` job of the scheduled run, for the red
`verify-full (ubuntu-latest)` job
Classification: test harness
Status: fixed
Recurring: yes (every red night since at least 2026-11-15)
Summary: the `nightly-failure` issue said of the red job "failed; its log
could not be read". The reader kept only that the read failed and dropped
why, so neither the issue nor the job's output named the cause.

Evidence:
- The report printed the issue text about two seconds after it posted the
  commit status, so the job-log read failed on its first attempt: the
  client repeats a 5xx, a dropped connection and an unreachable host with
  backoff for 35 seconds, so the failure was none of those.
- The job had finished an hour before the report ran, and the same
  `GET repos/{owner}/{repo}/actions/jobs/<id>/logs` request, made with a
  maintainer's token on 2026-11-23, returned the whole 90 kB log, so the log
  existed and was not too large. What remains is how GitHub answered the
  report's own `GITHUB_TOKEN` (`contents: read`, `actions: read`), which the
  report did not keep.

Fix: the reader keeps, per job, why its log could not be read, in the
report's own words, and the check's job line and the issue print it: the
HTTP status GitHub answered, how GitHub failed on every attempt, or that the
request failed without a status; gh's text, which quotes the request, never
reaches the public issue (`nightlyLogReadFailure`,
`TestNightlyLogReadFailureNamesTheStatusAndNoText`,
`TestNightlyReportIssueTextHoldsOnlyJobsTestsAndTheRunURL`). The next red
night with an unreadable log names the status; the token's permission is
the fix to make if it is a 403.

2026-11-23: the status fix showed no status: all three red jobs' reads
failed "without an HTTP status", within two seconds, while the same reads
from a session after the run finished returned every log. gh's own words,
the only evidence left, were still dropped. Since 2026-11-24 the report
prints them in its job log, one line per job, the first line of the error
with every URL's query cut, since a log's redirect is signed
(`nightlyLogReadDetail`,
`TestNightlyReportPrintsWhyAJobLogCouldNotBeRead`); the issue keeps the
report's own words. The next red night names the cause; the leading
suspicion is that the report reads logs while its own run is still in
progress.

2026-11-24: cause found. A manual dispatch of the report against one red
job (run 45513443214, on a throwaway commit later dropped) printed gh's
words: "the response contains terminal escape sequences; pass
--allow-escape-sequences to output it anyway". The runner's gh refuses to
print a response holding an escape sequence, and every job log holds the
colored output of the runner's own command lines; GitHub had answered 200
with the whole log. A session's gh (2.89.0) prints the response and knows no
such flag, which is why the same reads from a session always worked. The
suspicion of the in-progress run was wrong: the same dispatch, and a read of
a finished job of a run still in progress made from a session, both read the
log. Fix: the reader makes the plain read, and repeats it once with
`--allow-escape-sequences` only when gh refused it naming that flag, so
neither an older gh (which rejects the flag) nor a newer one (which
requires it) fails (`readNightlyJobLog`,
`TestNightlyReportReadsALogThatHoldsEscapeSequences`,
`TestNightlyReportReadsALogWithAnEarlierGHInOneRequest`). The same
reproduction dispatched on the fix (run 45513851094) read the red job's log
and printed no read failure; the dry run of run 45275981385 from a session
keyed its failed tests and would have opened the seed issue for
`TestModel_ChaosGraphConverges` seed 79.

## LI-20261121-01: The full tier's `internal/sync` race+coverage run ran past go test's 20-minute per-package deadline

First seen: 2026-11-20
Last seen: 2026-12-30
Area: `internal/devtool/verify.go` (`unitTestBaseTimeout`)
Suite / test: nightly `verify public`, reported as
`internal/sync.TestReverseDispatch_RunOnceScenariosPass`
Classification: test harness
Status: fixed
Recurring: yes (LI-20261115-02 is the stress lane's form of the same growth)
Summary: go test's deadline is per package, and the test running when it
expires is the one reported. Under race and coverage the `internal/sync`
package took 1136 s on the 2026-11-20 nightly and passed the 1200 s deadline
on 2026-11-21; no test was hung, the package had outgrown the budget.

Evidence:
- The 2026-11-20 nightly finished the package in 1136 s, 64 s under the
  deadline; the 2026-11-21 nightly stopped at it.
- 2026-12-29: two manual full runs, 52426907930 on Linux and 52437001307 on
  macOS, stopped at a deadline of 50 minutes with no test hung. The package
  had taken 31 minutes on macOS in the nightly of 2026-12-26 and took 46 in
  the last run that passed. The random histories of a change not yet on
  `main` took a part of it, and the runners differ in speed by up to 1.7
  times between runs of the same tests.
- The named test was the one in flight when the deadline expired; no test
  of the package was hung.
- 2026-12-30: three full runs on macOS took 3221 s, 3511 s and 4034 s of the
  4200 s. Of 4531 s of processor time that the package takes on Linux with race
  and coverage, 820 s were `TestCaseInsensitiveVolume_RunOnceScenariosPass`, in
  which 418 of 506 scenarios built no engine on the emulated volume and ran
  again as they had run by themselves. On macOS, whose volume is
  case-insensitive, all of them did.

Fix: the full tier's base deadline is 70 minutes on a host with at least 3
cores (`unitTestBaseTimeout`), still inside the 90-minute `verify-full` job
timeout (`TestCIJobTimeoutsCoverEveryGoTestDeadline`); the small-host budget
of 180 core-minutes is unchanged.
The run on the emulated volume leaves out what only repeats
(`TestCaseInsensitiveVolume_SkipsWhatIsNotOnIt`): 116 s instead of 820 s of
processor time on Linux, and next to none on macOS.

## LI-20261115-01: Graph answered an ordinary folder move with 400 `Invalid request`

First seen: 2026-11-15
Last seen: 2026-11-15
Area: Graph item move (`PATCH /drives/{d}/items/{item}` with a new parent),
the CLI's `mv`
Suite / test: a hand-started run of the full e2e tier, run `43687851252`,
job `e2e`, `TestE2E_Mv_Folder` (`e2e_full`)
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: The test creates `source-dir` in a new test folder with one
`mkdir`, which creates both, uploads `inner.txt` into `source-dir` with
`put`, creates `dest-parent` beside it with `mkdir`, and waits until a
listing of the test folder shows `source-dir`. It then runs one `mv` of
`source-dir` to `dest-parent/moved-dir`. In that command the lookup of the
destination path answered 404, as it should, the lookup of the new parent
answered 200, and the move itself, the `PATCH` of the item with its new
parent, answered HTTP 400 with the message `Invalid request`. The command
failed, and with it the test. The cause is unknown. It is the second bare 400
on an ordinary write in four days; the first was a folder create
(LI-20261111-01).

Evidence (no account, drive, item or request IDs recorded):
- The run was started by hand on a branch whose change touched neither the
  test nor the move code. No other test of that job failed.
- The log holds no error code, and it does not show whether the answer's body
  was a Graph error object at all: the client uses the raw body as the
  message when the answer has no `error.message`, so a plain-text body and
  a parsed `error.message` printed the same.
- The same test passed alone from a developer host, against another Personal
  test account, about an hour later.
- The move was sent once. By the code, the CLI's retrying transport resends
  only the statuses of `isRetryable` (`internal/retry/transport.go`: 408,
  429, 500, 502, 503, 504 and 509), so a 400 is returned at once; and it
  resends a `PATCH` under no status, because only GET, HEAD, OPTIONS, TRACE,
  PUT and DELETE, and a create marked replay-safe, are resent
  (`retryableRequest`, R-6.8.21). `mv` itself does not retry.

Resolution / mitigation: no runtime special case and no change to the test.
Two occurrences without a recorded code are still not the payload evidence a
quirk rule needs (`docs/design/graph-client.md`, Design Constraints). Since
2026-11-15 a failed answer leaves that evidence: the error text names the most
specific code after the status when the answer has one, and the client's
`request failed` debug record names the code, the inner codes, the answer's
`Content-Type`, the body's length and whether the body was a Graph error
object, something else or empty. A full-tier failure of this shape is rerun
and recorded here as a recurrence.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md) ("A Write Can Be Refused With A Bare 400"), [live-recurring-families.md](live-recurring-families.md#bare-400-invalid-request-on-an-ordinary-write), [graph-client.md](../design/graph-client.md) (Error Handling)

## LI-20261115-02: The stress lane's race runs of the sync tree ran past a fixed 40-minute deadline

First seen: 2026-11-15
Last seen: 2026-11-15
Area: scheduled stress verifier, `.github/workflows/ci.yml` `stress` job
Suite / test: scheduled CI run `43739908483` of 2026-11-15 at main
`341d9820`, job `stress`, step `sync race x3`:
`go test -json -race -count=3 -shuffle=on -timeout=40m ./internal/sync/...`
Classification: test harness
Status: fixed
Recurring: yes
Summary: The step ended at go test's 40-minute alarm, and the night named the
tests running at that moment as its failures. They had been running for 3
and 4 seconds, so nothing hung: three race runs of the tree no longer fit
the deadline. That deadline was a literal `40m` beside a count of 3, chosen
when three runs took 31 minutes, and nothing tied it to the race profile's
own deadline for one run of the same tree. Why one run of the tree grew was
not measured. The step before it, `sync concurrency race x50`, passed the
same night 37 seconds short of its own fixed 40-minute deadline. A stress
step outgrew a fixed deadline before:
[LI-20260412-04](#li-20260412-04-internalsync-stress-verification-outgrew-the-old-20-minute-race-budget).

Evidence:
- Scheduled run `43739908483` of 2026-11-15 (main `341d9820`): the step ended
  at the 40-minute alarm; the tests running then were 3 and 4 seconds old.
  The slow-test summary held tests that had finished three times and one
  that had finished twice: two runs of the tree were done and the third was
  underway.
- The same step took 31.3 minutes in scheduled run `43615207680` of
  2026-11-14 (main `2b1c5afa`) and 26.3 minutes in `43473280688` of
  2026-11-13 (main `27e76cc3`).
- The `verify-race` job, one race run of the tree plus the job's setup, took
  12.2 minutes on `04983d12` and 15.8 minutes on `341d9820`.
- `sync concurrency race x50` took 11.5, 24.0 and 39.4 minutes in the same
  three scheduled runs, against a fixed 40-minute deadline. Its `-run`
  pattern selected 214 top-level tests at the first of those commits and
  244 at the last. Why the step took 3.4 times as long is not known.
- Everything in the `stress` job outside its verify step took 9 seconds in
  run `43739908483`.

Fix: the number of race runs of the tree is one constant,
`stressSyncRaceRuns` (3), and the step's `-count`, name, status line and
deadline come from it. The deadline is that many times the race profile's
deadline for the host's cores (`raceSyncTimeoutForCores`): 90 minutes on a
CI runner, 360 on a 2-core host
(`TestRunVerifyStressRunsTheSyncTreeInNewProcessesEachTime`). The
fifty-times step runs marked tests, not a name pattern, and its deadline is
its stated budget for one pass times the fifty runs times a margin: 75
minutes on a runner
(`TestStressRepeatedStepDeadlineFollowsFromItsPassBudget`). The
`stress` job's `timeout-minutes` is 175, the two steps' deadlines on a
runner (75 + 90 minutes) plus setup
(`TestCIJobTimeoutsCoverEveryGoTestDeadline`).
Promoted docs: [system.md](../design/system.md)

## LI-20261115-03: Nightly incremental-delta E2E read only the last converge pass for a download an earlier pass made

First seen: 2026-11-15
Last seen: 2026-11-15
Area: scheduled `e2e_full`, the suite's converge loop around a one-shot sync
Suite / test: scheduled CI run `43739908483`, job `e2e`,
`TestE2E_Sync_IncrementalDeltaToken` (historical test names; see [Historical test names](#historical-test-names))
Classification: test bug
Status: fixed
Recurring: no
Summary: The test uploads a new file with `put`, repeats a download-only
sync until a pass exits clean and the file is on disk with its content, and
then asserted that the output of that last pass named the download. In this
run the first pass downloaded the file and printed its `Downloaded` line, but
exited 1: a file in the folder of another test, which ran at the same time on
the same account, failed its download check ("the downloaded file doesn't
match OneDrive's copy"). The loop ran a second pass. It had nothing of this
test left to download and counted as clean, since it left only what the
account held before the suite started. The assertion read that pass's output
and failed. The product did what it should in both passes.

Evidence (no account, drive, item or request IDs recorded):
- The failed assertion's message was "incremental download should name the
  new file once delta catches up", and the output it printed was the second
  pass's, which named folders and files of other tests only.
- The test's debug log dump holds both passes: the first with the
  `Downloaded` line of the test's own file, one `Failed to download` line for
  a file in another test's folder and exit 1; the second, about 15 seconds
  later, with no line for the test's folder.
- The suite's timing record of the wait said `outcome=success attempts=2`.

Resolution / mitigation: the test reads every pass's output for the
`Downloaded` line and fails only when no pass printed it. The product is
unchanged.
Promoted docs: none

## LI-20261112-01: Graph answered `GET /me` with 502/504 and every upload-session URL with 401 for the Personal test accounts

First seen: 2026-11-12 (about 17:57 UTC)
Last seen: 2026-11-13 11:48 UTC
Area: Microsoft Graph identity and upload-session hosts; every CLI command
that asks `/me` first; live CI tiers
Suite / test: nightly run `43274485305`, job `e2e` (its sign-in preflight)
and job `integration` (`TestIntegration_Me`,
`TestIntegration_SearchDriveItems`); the `e2e` and `integration` jobs of
every pull request opened that day
Classification: provider incident
Status: closed
Recurring: no
Summary: From about 17:57 UTC on 2026-11-12 to 11:48 UTC on 2026-11-13,
`GET /v1.0/me` for the Personal test accounts was answered 502 or 504 after
about 21 s, from the development host and from the CI runners alike. Item and folder requests on the drives
answered normally: a running watch kept syncing. Requests to upload-session
URLs failed too, with 401. In its last hours the fault came and went. The
cause is unknown.

Evidence (no account, drive or item ID recorded):
- `GET /v1.0/me`: 502 or 504 after about 21 s, on the host and in CI, from
  about 17:57 UTC and still at 22:17 UTC on 2026-11-12.
- The end, seen from the host by running `status` with a 40 s limit every
  one to two minutes: between 06:06 and 11:48 UTC on 2026-11-13, 60 runs
  answered (some only after 19 to 31 s) and 119 hit the limit; the last one
  to hit it started at 11:48 UTC. The 44 runs after that (to 12:53 UTC, and
  again from 22:02 UTC) all answered. Between 22:17 UTC and 06:06 UTC the
  host was not probed at regular intervals. The scheduled nightly run
  `43473280688` (17:29 UTC on 2026-11-13) passed every job.
- A live probe on the host (21:35 to 21:49 UTC, drive endpoints only) sent
  six requests to the upload URL of sessions it had just opened on
  `my.microsoftpersonalcontent.com`: a fragment `PUT`, the status `GET` and
  the cancelling `DELETE`. All six were answered 401 after about 12 s. The
  session-opening `createUploadSession` itself answered 200, and item reads
  and conditional deletes on the drive answered normally
  ([graph-api-quirks.md](graph-api-quirks.md), "An Upload Session Moves An
  Empty Item's eTag").
- The drive's Socket.IO subscription endpoint
  (`GET /drives/{d}/root/subscriptions/socketIo`) was degraded in a probe
  between 22:24 and 22:52 UTC: of 14 calls through a retrying transport,
  which waits out a 503's `Retry-After`, three answered 200 (after 6 to 32 s,
  with and without a `Content-Type` alike); the others ended in 503
  `serviceNotAvailable` or at the probe's own deadline (40 s, once 2 min)
  while the transport waited to retry.
- What it broke: in nightly run `43274485305` the `e2e` job at its sign-in
  preflight and the `integration` job in `TestIntegration_Me` and
  `TestIntegration_SearchDriveItems` (the unit, race and stress jobs passed);
  the `e2e` and `integration` jobs of every pull request opened that day. On
  the host, `status` took minutes and every file command failed, because
  each asks `/me` first. Uploads to the test account failed at their first
  fragment while the upload URLs answered 401; the client reads such a 401 as
  `ErrPreAuthURLRejected`, so only that transfer fails and sync retries it.

Resolution / mitigation: none in the client for the outage itself, which is
Microsoft-side and ended without a change here. A transfer whose upload URL answers 401 fails alone and sync
retries it.
Follow-up: the incident showed two product faults that are not Microsoft's:
`status` waited minutes on a slow `/me`, and `ls`, `get` and `put` failed on
a failing `/me` though the drive itself answered.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md) ("An Upload Session Moves An Empty Item's eTag")

## LI-20261111-01: Graph answered an ordinary folder create with 400 `Invalid request` while sibling creates were in flight

First seen: 2026-11-11
Last seen: 2026-11-15
Area: Graph folder create (`POST /drives/{d}/items/{parent}/children`),
sync per-item retry work
Suite / test: nightly run `43070648626` on `472e50ba`, job `e2e`,
`TestE2E_Sync_IdempotentReSync` (`e2e_full`)
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: A bidirectional sync of a configured shared-folder root on Personal
created a new folder, three files in it and a subfolder `sub`. The three file
creates were answered 201; the create of `sub`, sent while they were in
flight, was answered HTTP 400 with the message `Invalid request`. The sync
recorded the folder as retry work and exited zero, and the test's listing,
taken before the retry was due, had no `sub`. The test half of this is
LI-20260422-05 (one sync pass read as the end state).

Evidence (the run's `--debug` log; account, drive and item IDs omitted):
- The parent folder was created at 17:57:23.300 UTC. In it, `a.txt` was
  created at 25.431 (201 at 25.608), `b.txt` answered 201 at 26.158, and
  `c.txt` was sent at 26.522 (201 at 27.075).
- The folder create of `sub` went out at 26.521, with the token that served
  every other request of the pass, to the same parent route as the three file
  creates. It was answered at 26.934: status 400, message `Invalid request`.
  The log records no error code; the request ID and the
  `X-Ms-Ags-Diagnostic` routing record are in the log.
- The client sent the create once: sync's transport retries nothing, and a
  folder create is replayed only by the CLI's retrying transport (R-6.8.21).
- The sync logged `retry_work recorded` with `failure_class=actionable`,
  `condition_key=unexpected_condition` and `http_status=400`, and the status
  projection `sync retry work condition_type=transient_failure`; it printed
  `1 failed; 1 will be retried on the next sync.` The test's second sync, two
  seconds later, found the retry not yet due. No retry of the create ran in
  the test, so its outcome on a later pass was not observed.

Why it is classed as a transient provider answer: the request is the folder
create every sync of every run sends (the name in a JSON body with
`"folder": {}` and `conflictBehavior=fail`), the name `sub` is short and
plain, and the parent was live and took three creates within the same
second. The answer named no property of the request: no code, and neither of
the 400 messages that name a real limit (`name is too long`, `400 characters
or less`), which sync classifies as a durable path-too-long condition. What
the 400 reflects is the service at that moment.

Resolution / mitigation: no runtime special case. One occurrence with no code
is not the payload evidence a quirk rule needs (`docs/design/graph-client.md`,
Design Constraints). A bare 400 lands in sync's catch-all server answer
(`serverAnswerOther`): per-item retry work with backoff that says nothing
about a wider scope, so the next pass that is due sends the create again.
The test now converges instead of trusting one pass (LI-20260422-05,
recurrence 2026-11-11).

Recurrence 2026-11-15 (run `43687851252` of the full tier): a folder move,
not a create, was answered the same way, HTTP 400 `Invalid request` with no
code on record; it has its own entry, LI-20261115-01. Since 2026-11-15 the
error text and the client's `request failed` debug record name the code
chain and what the body held, so the next occurrence records the code this
entry lacks.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md) ("A Write Can Be Refused With A Bare 400"), [live-recurring-families.md](live-recurring-families.md#bare-400-invalid-request-on-an-ordinary-write)

## LI-20261110-01: A failed upload's cleanup was refused with 412 and left an empty file on OneDrive

First seen: 2026-10-30
Last seen: 2026-11-10
Area: `internal/graph` create-then-upload cleanup, `internal/driveops`
placeholder removal, `e2e` watch tests
Suite / test: nightly run `42865435904` on `70301c0e`, job `e2e`,
`TestE2E_SyncWatch_PauseResume` (`e2e_full`); on 2026-10-30
`TestE2E_SyncWatch_FileModification` (`e2e_full`)
Classification: product bug
Status: fixed
Recurring: yes
Summary: On 2026-11-10 the test read back a remote file of 0 bytes where it
expected the 21 bytes it had written locally. Two defects met. The test
stopped the daemon as soon as `stat` saw the file's name, and a new file's
name is visible from the create, before any content: the daemon was stopped
between the request that creates the empty item and the answer to the one
that opens its upload session. That alone fails the test, and it is a test
bug. The product bug is what was left behind: the upload's cleanup read the
empty item and deleted it conditional on the eTag just read, once; the delete
answered 412 and the empty file stayed on OneDrive, against R-5.6.14.

Evidence:
- The daemon's debug log of the run, times in UTC on 2026-11-10: the create
  by body answered 201 at 18:00:48.058 and `createUploadSession` on the new
  item was sent at 48.060. The test's `stat` answered 200 at 48.213 and
  printed `Size: 0 B (0 bytes)`; the test sent SIGTERM. At 48.218 the daemon
  logged `graceful shutdown: sealing new work admission` with `in_flight=1`
  and the session request failed with `context canceled`, 0.16 s after it
  was sent.
  The cleanup's read answered 200 at 48.487 and its `DELETE` answered 412 at
  48.805. The daemon logged `failed to remove the empty file a failed upload
  created` at DEBUG, then `action failed action=upload`, and exited. The
  test's `get` then wrote 0 bytes.
- A 412 on an eTag read 0.3 s earlier is explained if the canceled
  `createUploadSession` still reached the server and opened a session after
  the read: opening a session on an empty item moves its eTag
  ([graph-api-quirks.md](graph-api-quirks.md), "An Upload Session Moves An
  Empty Item's eTag"). The client cannot cancel such a session, because it
  never received its upload URL.
- A live probe on Personal on 2026-11-11 confirmed that order. It created an
  empty item, canceled `createUploadSession` at a set delay after the request
  was written, and read the item every 0.1 s. Canceled 40, 80 and 160 ms
  after the write (four rounds), the request failed with `context canceled`
  and the item's eTag still moved from `,1` to `,2`, 0.24 s to 0.65 s after
  the client had given up, with the item still 0 bytes. Canceled at once (two
  rounds), the eTag never moved.
- A second probe on 2026-11-12 read the item for a minute after the session
  step, in two rounds whose session opened and two whose request was
  abandoned after 80 and 160 ms: the eTag moved once, to `,2`, and held; the
  modification time and the empty-content hash never changed; a delete
  conditional on the eTag read last answered 204 every time. An orphaned
  session does not keep moving the eTag, so the cleanup's attempts need no
  pause between them ([graph-api-quirks.md](graph-api-quirks.md)).
- Canceling the upload on the first signal is the specified behavior
  (R-6.3.6). The cleanup runs on a context detached from the canceled one:
  both of its requests were answered after the cancel.
- `getRemoteFile` could not tell a placeholder from the file: a `get` of a
  0-byte item succeeds and yields an empty file.
- The create hook runs before the session request, so the pending-create
  record of the item existed when the daemon exited. A later pass would have
  uploaded into the empty item by ID rather than treat it as a remote file
  (R-5.6.15); the test had stopped the daemon for good, so nothing did.
- 2026-10-30, `TestE2E_SyncWatch_FileModification` (#818): the same leftover
  by another route. The first upload of a new file was abandoned because the
  file changed during it; opening and canceling its session had moved the
  empty item's eTag, and the cleanup deleted with the creation eTag: 412, and
  the empty file stayed. #818 made the cleanup read the eTag back first,
  still with one read and one delete. No ledger entry was written then.

Fix: `graph.Client.RemoveEmptyItem` reads the item and deletes it while still
empty, conditional on the eTag just read, and after a 412 reads again: three
attempts in all, within 10 s on a detached context. It never deletes an item
that reads back with content or without an eTag, and a 404 counts as removed.
The Graph client's own cleanup and the transfer manager's
both go through it. `TestE2E_SyncWatch_PauseResume` now waits for the remote
content (`waitForRemoteFileContent`), not the name, before it stops the
daemon, so it no longer provokes the cleanup; the integration test
`TestIntegration_RemoveEmptyItem_AfterAbandonedUploadSession` does, by
abandoning the session request on purpose. In nine live rounds on 2026-11-11
Graph refused the first delete with 412 four times and the second attempt
removed the item every time. Canonical policy: `docs/design/graph-client.md` (Transfers) and
`docs/design/drive-transfers.md` (New files and their placeholder).
The test bug had seventeen siblings: every other e2e wait that stopped,
edited or acted on a live daemon's upload once the file's name was visible,
in the watch, orchestrator, websocket and shortcut tests. One is
`TestE2E_SyncWatch_FileModification`, whose 2026-10-30 run changed the file
while its first upload was still in flight. They now wait for the size
(`waitForRemoteStatSize`, `waitForRemoteStatSizeForDrive`) or the content
(`waitForRemoteFileContent`), and `pollForDrive2File`, a name-only wait on a
second drive, is gone. Current test policy:
[live-recurring-families.md](live-recurring-families.md#name-only-wait-stops-the-daemon-mid-create-and-leaves-an-empty-placeholder)
and `docs/design/system.md` (Verification Policy).
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [graph-client.md](../design/graph-client.md), [drive-transfers.md](../design/drive-transfers.md), [transfers.md](../requirements-transfers.md), [system.md](../design/system.md)

## LI-20261029-01: NFD-named local file was never uploaded on Linux while sync reported success

First seen: 2026-10-29
Last seen: 2026-10-29
Area: `internal/sync` executor and observer, `internal/synctree`
Suite / test: `TestE2E_Sync_NamingCorpusRoundtrip` (`e2e_full`)
Classification: product bug
Status: fixed
Recurring: no
Summary: On the Linux runner the corpus file `café nfd.txt`, written with
`e` + U+0301, never reached OneDrive. Every pass logged at DEBUG
`action failed action=upload path="corpus/café nfd.txt" error="file changed
while it was being synced: upload source corpus/café nfd.txt is missing"` and
`action superseded; replanning`, and the sync ended successfully, so the user
was never told.

Evidence:
- Every stored path is NFC (R-2.13.1). ext4 compares names byte for byte, so
  the NFC spelling of an NFD-named file answers ENOENT; macOS volumes find
  either spelling, which is why the behavior only showed on Linux.
- The emulated case-insensitive volume (`internal/synctest.CaseInsensitive`)
  folds NFC and NFD like macOS, so no unit test reproduced it;
  `TestRunOnce_LocalNFDNamedFileUploadsInOnePass` on the real filesystem did.
- The same mismatch affected every operation on an existing local entry: a
  download over the file would have written an NFC sibling, local deletes,
  moves and conflict copies saw the file as already absent, NFD-named folders
  got an NFC twin for remote additions, watch re-checks read an atomic save
  as a delete, and `verify` reported the file missing.

Fix: `synctree.Root.Spelling` resolves a stored path to the spelling on disk
(exact path first, then one listing per missing component, an ambiguous
match resolving nothing), and every local operation on an existing entry
uses it (R-2.13.2). Canonical policy: `docs/design/system.md` (synctree
spelling) and `docs/design/sync-execution.md` (Local spelling on disk).

## LI-20261024-01: Overlapping live E2E runs against one test account failed each other

First seen: 2026-10-24
Last seen: 2026-10-24
Area: `.github/workflows/ci.yml` live jobs
Suite / test: full `e2e` job (`verify e2e-full`) dispatched on several stacked
PR branches at once
Classification: CI configuration
Status: fixed
Recurring: no
Summary: While landing PRs #776-#781, full E2E runs were dispatched on several
branches at the same time. Every run scrubs and mutates the same test drive,
so runs deleted each other's fixtures and failed on state they did not create.
The same branches passed when rerun one at a time.

Evidence:
- The failures appeared only while two or more `e2e` jobs overlapped.
- Each branch passed when its run had the account to itself.

Fix: the `integration` and `e2e` jobs each declare a job-level concurrency
group (`live-account-integration`, `live-account-e2e`) with
`cancel-in-progress: false`, so runs of one job queue instead of overlapping.
`queue: max` keeps every waiting run; without it GitHub keeps one per group
and cancels it when another arrives, which failed pull requests whose code was
sound (run 51565290169, its `e2e` canceled without a step). The same change runs CI for
PRs on any base, so stacked PRs no longer need a manual `workflow_dispatch` to
get checks.

## LI-20260830-01: Watch shutdown test intermittently saw watch mode stop before it began draining

First seen: 2026-08-30
Last seen: 2026-08-31
Area: `internal/sync` watch runtime lifecycle
Suite / test: `go test -race -count=50 ./internal/sync`,
`TestRunWatch_ShutdownStopsRetryAndTrialTimers`
Classification: product bug
Status: fixed
Recurring: yes
Summary: Roughly one run in twenty-five, the test failed with
`timed out waiting for debug event: shutdown started`. The reported symptom
was misleading in two ways, and both were fixed; the race under them is
explained under Root cause.

Evidence:
- Reproduced 2 failures in 48 runs under `-race -count=50`. Two later probe
  runs (50 and 60 iterations) reproduced nothing, so the window is narrow
  enough that added work in the loop hides it.
- `beginDrain` emits `ShutdownStarted` and logs
  `graceful shutdown: sealing new work admission` together under one
  `enterDraining()` guard. Neither appears in a failing run, so the drain
  genuinely never ran rather than the event being missed.
- Log timestamps show `watch mode stopped` roughly one millisecond after the
  observers started, and before the test called `cancel()`. `RunWatch`
  therefore returned on its own with a live context; the test then waited the
  full ten seconds for a shutdown that could no longer happen.
- `runLoopStep` calls `beginWatchDrainIfCanceled` at the top of every
  iteration, so a loop that iterated even once after cancellation would have
  drained. It did not, and the select cannot be the blocking point because
  `<-ctx.Done()` is one of its cases.
- Within the steady-state loop the only paths that report completion are
  bootstrap quiescence and `drainLoopDone`. Every closed-channel handler
  returns "not done" and nils its channel, and no signal handler reports
  completion. Elimination points at a stale bootstrap phase, which is the
  exact condition `beginObserverBackedRunning` exists to prevent, but no
  probe has yet caught the phase in the act.

Handling:
- The steady-state loop now checks the rule it depended on: completing in any
  phase other than draining returns an error naming the phase and the context
  state, instead of the `nil` that made the stop silent.
- `startObservers` refusing to start observers into a drain is now a sentinel
  (`errWatchObserversDuringDrain`) and is classified through
  `isWatchObserverStartupStopped`, so a cancellation landing between bootstrap
  and observer startup reads as a clean stop. Previously that stage was the
  only one in `RunWatch` whose error bypassed shutdown classification.
- The test waited only on the debug event, so an early `RunWatch` return sat
  unread in a buffered channel and surfaced as a timeout that said nothing.
  `waitUntilSeenOrExit` now races the run's result against the event and
  reports the run's own error.

Root cause (2026-08-31): a loop step that fails *because* the caller canceled.

Each step begins by draining when the context is already done, so a
cancellation landing between steps was always handled. One landing inside a
step was not: the handler's own I/O fails with the context error, the step
returns it, and the loop returned that error without ever draining. RunWatch
then classifies the cancellation as a clean stop and returns nil, so shutdown
looks complete while the retry and trial timers it was supposed to stop are
still armed -- which is exactly what the test asserts.

The diagnostics added while this was open are what named it. The failure
stopped reading as an anonymous ten-second timeout and became
`run returned before debug event: shutdown started: run returned <nil>`, which
rules out every error path and leaves only a nil return that skipped the drain.

Fix: a step failure under cancellation begins the drain and continues, handing
the loop to the drain step rather than returning. A second failure while
draining is still returned, so the loop cannot spin.

Timing note: the window is one step wide, which is why the reproduction rate
was roughly one run in twenty-five and why probes that added work to the loop
hid it entirely.


## LI-20260823-01: Graph returned `serviceReadOnly` on `/me/drives` for every test account

First seen: 2026-08-23
Last seen: 2026-08-23 (ongoing at time of writing, ~1 hour)
Area: live `integration` and `e2e` CI jobs, Graph drive discovery
Suite / test: CI run `32622492185` on PR #704; `integration` job
(`TestIntegration_Drives`, `TestIntegration_Drives_PersonalAccountFiltersPhantomDrives`)
and `e2e` job (`TestE2E_AuthPreflight_Fast` for both accounts)
Classification: provider outage
Status: mitigated
Recurring: no
Summary: Every live job failed at drive discovery. `GET /me/drives` returned
`HTTP 403` with Graph code `serviceReadOnly` and the message
`Database Is Read Only`, for both test accounts, on freshly issued Key Vault
tokens. The existing `drives-token-propagation` quirk retry treated it as a
propagation delay and exhausted all ten attempts, because the retry family
matches on 403 regardless of Graph code. No repo change is implicated: the
failing call is plain drive discovery, the tokens were valid, and the same
commit passed both `verify` legs including the full unit suite.
Evidence:
- `integration` job `97152688410`: ten consecutive attempts, all
  `StatusCode:403 GraphCode:serviceReadOnly`, ending
  `graph: drives-token-propagation retry exhausted after 10 attempts:
  graph: HTTP 403 ...: Database Is Read Only`.
- Token log line immediately before the failure reads
  `expiry=2026-08-23T07:17:30.886Z expired=false`, so this is not credential
  expiry.
- `e2e` job `97152688313`: `TestE2E_AuthPreflight_Fast` failed for
  `drive-1` and
  `drive-2` with 43 occurrences of the same
  `serviceReadOnly` / `Database Is Read Only` pair.
- `verify (ubuntu-latest)` and `verify (macos-latest)` on the same commit were
  unaffected; both legs passed fully.
- The failure is scoped to one endpoint, which is the strongest evidence that
  it is provider-side rather than credential or account state. In the same job,
  `GET /me` returned `200` and `GET /drives/{driveID}/items/root` returned
  `200`, while `GET /me/drives` returned `403 serviceReadOnly` on all twenty
  attempts. Authentication works and the drive itself is readable; only drive
  enumeration is unavailable.
- Reproduced across thirteen CI runs over roughly two and a half hours
  (`32622492185`, `32622862051`, `32623668929`, `32624226459` and ten
  scripted reruns of the failed jobs), affecting both test accounts
  identically every time. Both `verify` legs passed on every one of those
  runs, so the failure never touched anything but the live lane.
Resolution / mitigation: the outage itself is Microsoft-side and cleared on
its own, but it exposed two client-side defects that are fixed.

First, misclassification. The `drives-token-propagation` quirk family matches
on `accessDenied`, which is the *outer* code here; `serviceReadOnly` is the
inner one. A read-only window was therefore retried as if it were post-login
projection lag, burning the full ten-attempt budget -- roughly 70-90 seconds
per call -- on a condition that had been refusing for hours, and then
reporting `retry exhausted`, which describes the client's behavior rather
than the provider's state. `serviceReadOnly` is now excluded from that family
and carries its own `graph.ErrProviderReadOnly` sentinel.

Second, a false assertion. A red required check asserts that the change under
test is broken. That was untrue: `GET /me` and `GET /drives/{id}/items/root`
both returned `200` throughout, so authentication and the drive were fine and
only the service was refusing. The live lanes now skip on this one explicit
signal, reporting that the suite could not run. The skip is deliberately
narrow -- ordinary `accessDenied` and every other failure stay red -- and is
recorded in [system.md](../design/system.md) as the single documented
exception to strict per-PR live verification.

Note that the product already degraded correctly during the outage:
`discoverAccessibleDrives` falls back to `/me/drive` and reports the account
as degraded. Only the tests, which assert `Drives()` succeeds, had no way to
distinguish "this endpoint is broken" from "this endpoint is unavailable".

Follow-up: none outstanding. The retry-family and live-lane fixes described
above were implemented in this increment.

## LI-20260503-01: Nightly incremental-delta E2E failed on unrelated unrecoverable delete noise

First seen: 2026-05-03
Last seen: 2026-05-03
Area: scheduled `e2e_full`, remote observation, root delta
Suite / test: scheduled CI run `25276657575`; `e2e` job,
`full-parallel-misc`, `TestE2E_Sync_IncrementalDeltaToken` (historical test names; see [Historical test names](#historical-test-names))
Classification: product bug
Status: fixed
Recurring: no
Summary: The nightly full E2E lane failed when an incremental upload-only sync
observed a deleted root-delta item that was not part of the test's isolated
baseline and whose delta payload carried neither a name nor a recoverable
parent chain. The observer skipped the delete as unactionable but still marked
the whole observation batch incomplete, so the sync command returned
`sync: remote observation incomplete` even though there was no known local path
or stored remote truth to preserve.
Evidence:
- Scheduled CI run `25276657575` on May 3, 2026 passed auth preflight, fast
  fixture preflight, fast E2E, and full fixture preflight, then failed only the
  `full-parallel-misc` bucket.
- The failing log showed `TestE2E_Sync_IncrementalDeltaToken` completing its
  first upload-only sync successfully, then the second upload-only sync read an
  incremental root delta page containing a deleted item with empty name,
  parent ID `0123456789ABCD00!invented000xxxxxxxxxxxxxxxxxxxxxx`, and no
  matching inflight or baseline parent.
- The observer logged `skipping remote delete without recoverable path` and
  then returned `Error: run sync engine once: sync: observing remote delta:
  sync: remote observation incomplete`.
Resolution / mitigation: remote observation now treats deleted items that are
absent from baseline and still have no recoverable path as unactionable delete
noise: it logs and skips them without marking the delta batch incomplete.
Orphaned create/modify items still fail closed because advancing the cursor
would lose materialized provider truth.
Promoted docs: [sync-observation.md](../design/sync-observation.md)

## LI-20260426-01: Pre-authenticated shared download URL returned 401 immediately after fresh metadata

First seen: 2026-04-26
Last seen: 2026-04-26
Area: fast E2E, shared fixture preflight, Graph download
Suite / test: local `go run ./cmd/devtool verify default`,
`TestE2E_FixturePreflight_Fast`
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: A shared-folder sentinel was readable through Graph metadata and
child enumeration, but the immediately returned
`@microsoft.graph.downloadUrl` failed with HTTP 401 before content streaming.
The same fixture succeeded for the other shared target in the same preflight,
so the account and shared selector were healthy while one pre-authenticated
download URL was unusable.
Evidence:
- The command fetched `/me`, the shared target item, and the target's children
  successfully.
- The item metadata request for the shortcut fixture's sentinel file returned HTTP 200.
- The following pre-authenticated content request returned HTTP 401 with
  request ID `8aae0da2-d037-c000-f685-3ecafdebf39b`.
Resolution / mitigation: `graph.Client.Download()` and `DownloadRange()` now
handle only this narrow class by refetching the item metadata once after a
pre-authenticated download URL returns HTTP 401, then retrying content download
with the fresh URL. Authenticated Graph requests keep their existing 401 token
refresh behavior; 403 download responses are still permanent permission
failures and are not retried through this path.
Promoted docs: [graph-api-quirks.md#pre-authenticated-download-url-401](graph-api-quirks.md#pre-authenticated-download-url-401)

## LI-20260425-01: The writable shortcut was gone from the test drive, and its tests skipped for months

First seen: 2026-04-25
Last seen: 2026-12-23
Area: live E2E, shortcut fixtures
Suite / test: `TestE2E_FixturePreflight_Fast`, `TestE2E_FixturePreflight_Full`,
`TestE2E_ShortcutSmoke_DownloadOnlyProjectsChildMount` and seven
`TestE2E_Shortcut_*` tests
Classification: test harness
Status: mitigated
Recurring: yes
Summary: The tests of a writable shared folder used one shortcut a person had
added to the test drive by hand, which two of them rename and move. It has been
missing since April 30, 2026. That day's change made a missing shortcut a skip
that called it a provider omission, so no run failed. What removed it is not
known: the logs of that day are gone.
Evidence:
- On April 25 and 28 the shortcut or its shared folder was missing from one
  listing for minutes and then came back. After the April 25 loss, a request to
  make the shortcut (`remoteItem` in a create) answered
  `503 SERVICE UNAVAILABLE`, and several minutes later the shortcut stood in the
  root with a new item ID.
- On April 30 at 10:42 UTC the scheduled run `25161027100` still had it: a
  missing shortcut failed the fixture preflight then, and the run went past the
  preflight to `TestE2E_Status_JSONShape`. The change that introduced the skip
  (#685) was opened at 19:18 UTC the same day, after a local
  `full-serial-watch-shared` run and a rerun of
  `TestE2E_Shortcut_RestartIdempotentKeepsChildMountVisible` had found the
  shortcut missing and the root's other eight items there.
- Pull requests of April 30, May 1 and May 5 (#686, #688, #689, #699) record
  the skip. GitHub has deleted the job logs of before October 2026. In the
  nightly logs read since, from October 4 to December 23, every run that reached
  a test of the writable shortcut skipped it, and none passed one. The nights
  with fewer skip lines or none (November 9, 11 and 12) had stopped before those
  tests.
- It is not a listing that lags: for months the drive's root has shown the same
  eight other items, the same request shows the read-only shortcut in the other
  drive's root, and the shared folder itself is read without error.
- Only two tests changed the shortcut itself. The one that moved it could
  delete it in three ways: its cleanup removed the folder it had moved the
  shortcut into even when moving it back had failed; it did not move it back at
  all when the move had been made but its answer was an error; and the folder
  was named `e2e-...`, which the next run's preflight scrub deletes with all it
  holds. The code allows each; no log that still exists shows one, and no scrub
  since October 4 deleted such a folder.
- OneDrive makes no shortcut on request on this account: two live probes of
  December 24, 2026 (runs `51556763133` and `51563330566`) got a 503 or a 400 to
  every form of the create, and no shortcut appeared.
Resolution / mitigation: The maintainer added the shortcut once more on December
24, 2026. A missing one now fails its tests, which say so: the skip is gone. No test,
cleanup or scrub can lose it as the ones above could
(`e2e/shortcut_keeper_helpers_test.go`). One helper finds it by the shared
folder it leads to, wherever it is on the drive, puts it back in the root under
its name before and after each test, and confirms that with a listing. It sends
no create and no delete of a shortcut. The folder a test moves it into has no
name the scrub matches, and goes only once it is empty and the shortcut is back.
The scrub keeps whatever holds a shortcut.
Promoted docs: [graph-api-quirks.md#making-a-shortcut](graph-api-quirks.md#making-a-shortcut)

## LI-20260430-01: Output validation E2Es assumed selected parents had stable shortcut children

First seen: 2026-04-30
Last seen: 2026-04-30
Area: scheduled `e2e_full`, output validation E2Es
Suite / test: scheduled CI run `25161027100`; `e2e` job,
`full-parallel-misc`; `TestE2E_Status_JSONShape`
Classification: test bug
Status: fixed
Recurring: no
Summary: `TestE2E_Status_JSONShape` still asserted that filtered status for
one configured parent drive always reported exactly one mount. That was stale
after managed shortcut child projections became nested status rows and
`summary.total_mounts` intentionally started counting both parent and child
mounts. The test also used the account root for status-shape setup, so a schema
test was coupled to manually configured shortcut children and their live target
availability. The product output matched the documented mount-shaped status
contract; the test had overfit a live fixture shape with no child shortcuts.
Evidence:
- Scheduled run `25161027100` failed `TestE2E_Status_JSONShape` with
  `expected: 1 actual: 3` after `status --json` returned the selected parent
  plus two `child_mounts` under `accounts[].mounts[0]`.
- A local targeted rerun on April 30, 2026 reproduced the same failure with
  `expected: 1 actual: 2` against the alternate configured account, whose
  selected parent published one child shortcut row.
- The first local full-profile rerun after the count assertion fix failed
  before the assertion when `sync --upload-only` tried to run the discovered
  shortcut child mount and Graph returned HTTP 503 while verifying that child
  drive identity.
- A later local full-profile rerun exposed the same account-root shortcut
  coupling in `TestE2E_Sync_QuietMode`, where `sync --quiet --upload-only`
  failed on a child mount HTTP 503 before the test could assert quiet output.
- [cli.md](../design/cli.md) and [sync.md](../requirements-sync.md) already
  require selected parents to include attached child mounts and
  `summary.total_mounts` to count the mount-shaped read model.
Resolution / mitigation: The output validation E2Es that only need owned sync
state now run their setup against fresh isolated shared-root canonical IDs. The
status-shape test still asserts that `summary.total_mounts` equals the
recursive count of `accounts[].mounts` plus nested `child_mounts` and separately
verifies the selected mount still has its sync-state section. A focused helper
regression covers nested child counting without depending on how many manual
shortcut fixtures are visible in a live account on that run.
Promoted docs: [cli.md](../design/cli.md)

## LI-20260430-02: Conflict-resolution downloads rejected their own conflict-copy removal

First seen: 2026-04-30
Last seen: 2026-04-30
Area: local/manual `e2e_full`, sync execution
Suite / test: `go run ./cmd/devtool verify e2e-full --classify-live-quirks`,
`full-serial-sync`; `TestE2E_Sync_Conflicts`,
`TestE2E_Sync_DirectionalModes_PreserveEditEditConflict`, and
`TestE2E_Sync_DirectionalModes_PreserveCreateCreateConflict`
Classification: product bug
Status: fixed
Recurring: no
Summary: A conflict plan correctly expanded edit/edit and create/create
conflicts into `ActionConflictCopy` plus a dependent `ActionDownload`, but the
download executor revalidated the original planned local state after the
conflict copy had intentionally renamed that canonical local file away. The
download therefore returned `errActionPreconditionChanged` before restoring the
remote winner, leaving the conflict copy on disk and the canonical path absent.
Evidence:
- The first local full-profile rerun after the status-harness fix passed
  `full-parallel-misc`, then failed `full-serial-sync` in
  `TestE2E_Sync_Conflicts` with
  `open .../conflict.txt: no such file or directory`.
- The debug log for that test showed `saved conflict copy` followed by
  `sync: action precondition changed: download target ... disappeared`.
- The same rerun later failed the download-only subtests of
  `TestE2E_Sync_DirectionalModes_PreserveEditEditConflict` and
  `TestE2E_Sync_DirectionalModes_PreserveCreateCreateConflict` with the same
  absent canonical-path symptom.
- A focused unit regression reproduced the executor boundary by adding the
  planned `localState` to `TestExecutor_Conflict_EditEdit_KeepBoth`; it failed
  with the same stale precondition before the implementation change.
Resolution / mitigation: Conflict-resolution downloads now treat the missing
canonical local path as the expected post-`ActionConflictCopy` state while
still rejecting a canonical path that reappears before the download. The new
unit coverage includes the happy path, the failed-download preservation path,
and the reappeared-target stale-precondition guard. The direct targeted E2E
rerun of all three failed conflict tests passed after the fix.
Promoted docs: [sync-execution.md](../design/sync-execution.md)

## LI-20260430-03: NestedDeletion setup treated transient mount-root delta 504 as deterministic failure

First seen: 2026-04-30
Last seen: 2026-04-30
Area: local/manual `e2e_full`, sync edge-case harness
Suite / test: `go run ./cmd/devtool verify e2e-full --classify-live-quirks`,
`full-serial-sync`; `TestE2E_Sync_NestedDeletion`
Classification: test harness
Status: fixed
Recurring: yes
Summary: The same full-profile rerun that exposed the conflict executor bug
also saw `TestE2E_Sync_NestedDeletion` fail during setup because one
`sync --upload-only` pass hit a raw provider `504 UnknownError` while reading
mount-root delta. This was not the nested-deletion assertion; an immediate
targeted rerun of the test passed.
Evidence:
- The failing debug log showed
  `sync: mount-root delta: graph: HTTP 504 ... UnknownError` with request ID
  `c018a0b2-b2b9-435f-a1c5-6657ed0b4377`.
- The failure happened before the test deleted the remote tree and before the
  existing deletion-convergence loop was reached.
- The direct targeted rerun
  `go test -tags='e2e e2e_full' -race -v -run '^TestE2E_Sync_NestedDeletion$' -parallel 1 -count=1 -timeout=15m ./e2e/...`
  passed on April 30, 2026, consistent with a transient Graph gateway failure.
Resolution / mitigation: `TestE2E_Sync_NestedDeletion` now runs its initial
upload-only setup through the shared convergence helper with a strict readiness
predicate: it retries only when the CLI stderr contains the documented
transient Graph gateway family (`502`, `503`, or `504`) and fails immediately
for any other setup error. The nested remote-delete assertion remains strict
after setup succeeds.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [system.md](../design/system.md)

## LI-20260424-01: Nightly status E2Es decoded deleted drive-shaped status JSON fields

First seen: 2026-04-24
Last seen: 2026-04-24
Area: scheduled `e2e_full`, status JSON E2E helpers
Suite / test: scheduled CI run `24885266572`; `e2e` job,
`full-parallel-misc`; `TestE2E_Status_JSON`,
`TestE2E_Status_JSONShape`,
`TestE2E_Status_FilteredDriveIsSubsetOfAllDrives`,
`TestE2E_Status_PerDrive_NoConditionsOrRetries`,
`TestE2E_Status_NoLegacyHistorySurface`,
`TestE2E_Status_JSON_ConditionDetails`, and
`TestE2E_Status_ConditionLifecycle`
Classification: test bug
Status: fixed
Recurring: no
Summary: The nightly full-suite status tests failed after the CLI status
contract moved to mount-shaped JSON. Product output in the debug logs contained
the expected `summary.total_mounts` and `accounts[].mounts` payload, but the
shared E2E status decoder still read deleted `summary.total_drives` and
`accounts[].drives` fields. That made every status lookup see zero mounts and
fail with `missing status drive` even when the CLI emitted the selected mount.
Evidence:
- Scheduled run `24885266572` reached `full-parallel-misc` after auth, fast
  fixture, fast E2E, and full fixture preflight all passed. The verifier
  reported no classified live quirks and no rerun candidates.
- The failing logs showed the affected status tests all failing in the shared
  helper with empty decoded drive rows or `missing status drive`.
- The corresponding debug stdout for `TestE2E_Status_JSON` contained
  `summary.total_mounts: 1` and a standalone row under `accounts[].mounts` for
  `drive-1`, matching the documented status
  contract in [cli.md](../design/cli.md).
- On April 24, 2026, the narrowed local rerun
  `go test -tags='e2e e2e_full' -race -run '^(TestE2E_Status_ConditionLifecycle|TestE2E_Status_FilteredDriveIsSubsetOfAllDrives|TestE2E_Status_JSON_ConditionDetails|TestE2E_Status_NoLegacyHistorySurface|TestE2E_Status_JSONShape|TestE2E_Status_JSON|TestE2E_Status_PerDrive_NoConditionsOrRetries)$' -count=1 -v ./e2e/...`
  passed all seven affected tests in 34.427 seconds.
Resolution / mitigation: E2E status helpers now decode the current mount-shaped
status schema and the failing status tests assert `total_mounts` and
`accounts[].mounts`. This is intentionally not classified as a live-provider
quirk because the failure was deterministic repo-local test drift.
Promoted docs: [cli.md](../design/cli.md)

## LI-20260424-02: Recovery E2Es overfit whole-run `No changes detected` output in multi-mount sync

First seen: 2026-04-24
Last seen: 2026-04-25
Area: local/manual `e2e_full`, durable mirror recovery coverage
Suite / test: `go run ./cmd/devtool verify e2e-full`, `full-serial-sync`,
`TestE2E_Sync_ReconcilesDurableRemoteMirrorTruthWithoutFreshDelta`; scheduled
`e2e` `full-parallel-misc`, `TestE2E_Sync_DriveRemovePurgeResetsState` (historical test names; see [Historical test names](#historical-test-names))
Classification: test harness
Status: fixed
Recurring: yes
Summary: The full-suite durable mirror recovery test created remote edit/delete
drift and immediately asserted that the next upload-only pass must report
deferred remote work. On April 24, 2026, the first upload-only pass returned
`No changes detected` even though direct CLI mutations had succeeded. This
matches the existing live-provider policy: Microsoft Graph delta visibility is
state-oriented and can lag recent mutations, so live sync tests must poll until
the expected remote observation has entered the delta feed before asserting the
next recovery phase. The same investigation also showed that transparent child
mounts make global negative checks on `No changes detected` too broad: a parent
mount can report deferred or applied work while an idle child projection in the
same orchestrator run still reports no changes. On April 25, 2026, the same
test-harness pattern recurred in `TestE2E_Sync_DriveRemovePurgeResetsState`:
the parent mount re-enumerated and re-downloaded purged local files, but an idle
managed child mount also printed `No changes detected`, so a whole-stderr
negative assertion misclassified a valid multi-mount run.
Evidence:
- `go run ./cmd/devtool verify e2e-full` passed auth preflight, fast fixture
  preflight, fast E2E, full fixture preflight, and `full-parallel-misc`, then
  failed `full-serial-sync` at
  `TestE2E_Sync_ReconcilesDurableRemoteMirrorTruthWithoutFreshDelta`.
- The failing assertion was the upload-only observation check, not the later
  durable mirror settlement. A focused rerun showed the parent mount reporting
  deferred downloads and local deletes while its managed shortcut child still
  printed `No changes detected`, so the old whole-stderr negative assertion was
  no longer a valid parent-mount assertion.
- The repository already uses `requireSyncEventuallyConverges` for comparable
  live delta catch-up in incremental and directional-mode E2Es, so this test
  was the outlier rather than a new product contract.
- Scheduled run `24928718325` on April 25, 2026 failed the `e2e` job's
  `full-parallel-misc` bucket at `TestE2E_Sync_DriveRemovePurgeResetsState`
  because the assertion rejected any `No changes detected` string in the whole
  multi-mount stderr stream.
Resolution / mitigation: the upload-only observation phase now uses
`requireSyncEventuallyConverges` and waits until a successful pass reports
positive deferred remote drift before verifying that local download-only side
effects remain deferred. The download-only settlement phase now also asserts
positive parent work and local filesystem convergence rather than assuming no
other mount in the run can be idle. The rest of the test still proves the
original contract: a later download-only pass must settle the already observed
durable remote mirror truth without needing fresh delta events. The purge-reset
test now asserts structured positive work (`Plan:` and `Downloads:`) plus the
local files on disk instead of a whole-output negative `No changes detected`
check.
Promoted docs: [sync-store.md](../design/sync-store.md)

## LI-20260417-01: Nightly `e2e_full` preflight duplicated `TestE2E_Status_ConfigTolerance` and stopped before live full-suite coverage

First seen: 2026-04-17
Last seen: 2026-04-23
Area: scheduled `e2e_full`, drive-list/status tolerance coverage
Suite / test: scheduled CI runs `24560684468`, `24602596763`,
`24662080702`, `24717800559`, and `24773770364`; `e2e` job,
`full fixture preflight`
Classification: test bug
Status: fixed
Recurring: yes
Summary: Beginning with the April 17 nightly, the scheduled `e2e` job stopped
failing for live-provider reasons and started failing deterministically while
compiling the nightly-only `e2e_full` package. The fast verifier-owned auth
preflight, fast fixture preflight, and fast live smoke tests all passed, but
the single full-suite preflight never started because the drive-list/status
refactor created two functions named `TestE2E_Status_ConfigTolerance` in the
same `e2e && e2e_full` file.
Evidence:
- Scheduled CI runs `24560684468` (April 17), `24602596763` (April 18),
  `24662080702` (April 20), `24717800559` (April 21), and `24773770364`
  (April 22) all failed the `e2e` job in under two minutes with the same
  compile error from `e2e/drive_list_e2e_test.go:253` and `:290`, while the
  same logs reported `auth preflight: pass`, `fast fixture preflight: pass`,
  and `fast e2e: pass`.
- The workspace at nightly `HEAD`
  `d24793735682a1c86cef42e9eb682ea3a685ce74` reproduced the same failure
  locally with
  `go test -tags='e2e e2e_full' -run '^TestE2E_FixturePreflight_Full$' -count=1 -v ./e2e/...`,
  which proved the break was repo-local and independent of live credentials.
- Commit `24fed9f` (`refactor: unify status and remove catalog wrappers (#508)`)
  rewrote the former `whoami` tolerance test block into a second
  `TestE2E_Status_ConfigTolerance`, but the original status tolerance test was
  still present earlier in the file. That left the package with two identical
  test function names instead of one text-mode status tolerance test plus one
  live-overlay status tolerance test.
- Scheduled/manual CI intentionally switches from fast `e2e` to `e2e-full` in
  [ci.yml](../../.github/workflows/ci.yml), and the verifier's
  [system design](../design/system.md) documents that these files build only
  under `//go:build e2e && e2e_full`. That is why the required PR lanes kept
  passing while nightly/manual CI turned red.
Resolution / mitigation: fixed by restoring distinct full-suite test ownership
(`TestE2E_Status_ConfigTolerance` for basic status tolerance and
`TestE2E_Status_LiveOverlay_ConfigTolerance` for the absorbed live
identity/catalog path) and by adding a required compile-only
`go test -c -race -tags='e2e e2e_full' ./e2e` guard to verifier `public` and
`default` so future nightly-only tagged build breaks fail before merge.
Promoted docs: [system.md](../design/system.md)

## LI-20260422-01: Nightly `e2e_full` buckets still carried removed manual-resolution and path-narrowing workflows

First seen: 2026-04-22
Last seen: 2026-04-23
Area: scheduled/manual `e2e_full`, verifier bucket curation, stale live-only contract drift
Suite / test: local `go run ./cmd/devtool verify e2e-full`; verifier buckets `full-parallel-misc`, `full-serial-sync`, and `full-serial-watch-shared`
Classification: test bug
Status: fixed
Recurring: yes
Summary: After the April 17 compile break was fixed, the nightly lane finally
reached the live `e2e_full` buckets again and exposed a second repo-local
problem: large parts of the full-suite inventory still described deleted
product workflows. The verifier buckets still named tests for manual
`resolve` commands, `status --history`, blocked-delete approval, and removed
path-narrowing config (`sync_paths`, `ignore_marker`) even though the current
product contract is engine-owned immediate conflict handling plus one
condition-based status surface. Once that stale coverage was removed, the same
nightly investigation could finally reach deeper shared-root product bugs,
which are tracked separately in [LI-20260422-02](#li-20260422-02-shared-root-full-sync-commands-widened-or-destabilized-the-configured-subtree-after-nightly-harness-repair).
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 22, 2026 progressed
  past the repaired compile-only gate and immediately surfaced failures in
  nightly-only tests that still expected manual post-conflict or
  path-filtering behavior.
- Repository inspection showed the full-suite bucket lists in
  [`internal/devtool/verify_e2e.go`](../../internal/devtool/verify_e2e.go)
  still naming removed-workflow tests such as
  `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile`,
  `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload`,
  `TestE2E_Sync_ResolveAll`,
  `TestE2E_Resolve_WithWatchDaemonExecutesQueuedIntent`, and
  `TestE2E_Resolve_DeletesWithWatchDaemon`.
- The affected E2E files still encoded removed semantics directly:
  [`e2e/sync_full_test.go`](../../e2e/sync_full_test.go) and
  [`e2e/sync_edge_cases_full_test.go`](../../e2e/sync_edge_cases_full_test.go)
  queued manual resolution requests, and the historical
  `e2e/sync_scope_e2e_test.go` coverage that was later merged into
  [`e2e/sync_e2e_test.go`](../../e2e/sync_e2e_test.go) still configured
  deleted `sync_paths` / `ignore_marker` keys. Meanwhile,
  [`e2e/cli_commands_e2e_test.go`](../../e2e/cli_commands_e2e_test.go) still
  carried watch/delete-approval assertions for a removed `resolve deletes`
  flow.
- After those stale workflows were removed, the same bucket still carried a
  shared-drive assumption that `status.sync_state.remote_drift` must be zero
  after an `--upload-only` run. Live status snapshots correctly surfaced
  unrelated deferred remote work on the shared test drive with
  `condition_count: 0`, `retrying: 0`, and non-zero `remote_drift`, so the
  failing assertion was test drift rather than a product regression.
- The current product docs already described the opposite contract:
  [`docs/requirements-sync.md`](../requirements-sync.md) requires immediate
  engine-owned conflict preservation with no replayable manual conflict or
  delete-approval mutations, and [`docs/design/cli.md`](../design/cli.md)
  states that `status` no longer exposes separate conflict-history or
  delete-safety sections.
- Scheduled CI run `24830652647` on April 23, 2026 progressed through fast
  E2E and full fixture preflight, then failed `full-parallel-misc` only in
  [`TestE2E_RoundTrip/status`](../../e2e/fileops_full_e2e_test.go) because the
  direct file-op roundtrip still asserted `Last sync: never`.
- The failing nightly log showed the current product surface instead:
  `Sync dir:  (not set)`, `State:     ready`, and `No active conditions.`
  under the configured drive with no `Last sync:` line. A focused local rerun
  at the merge of #611 (pre-rewrite SHA) reproduced the same
  mismatch with
  `go test -tags='e2e e2e_full' -run '^TestE2E_RoundTrip$' -count=1 -v ./e2e/...`,
  and the updated assertion passed immediately afterward.
Resolution / mitigation: the stale full-suite tests were removed or rewritten
to match the current product contract. Nightly coverage now keeps the
condition-based `status` assertions, rejects removed `resolve` / `--history`
surfaces explicitly, preserves current one-shot and watch conflict behavior by
checking conflict copies plus canonical-path winners, and deletes the old
path-narrowing-only test file entirely. The verifier bucket lists were trimmed
to the surviving coverage. The remaining per-drive status smoke now asserts
the stable “no durable conditions / no retrying work” contract instead of
assuming zero shared-drive remote drift, and the stale non-functional
delete-safety requirement wording was aligned with the existing
no-manual-approval design. The same stale-contract family recurred on April 23
in direct file-operation coverage, so `TestE2E_RoundTrip/status` now asserts
the current empty status snapshot (`No active conditions.`) and explicitly
rejects reintroduced `Last sync:` history text. The shared-root product bugs
that this cleanup unmasked are tracked in
[LI-20260422-02](#li-20260422-02-shared-root-full-sync-commands-widened-or-destabilized-the-configured-subtree-after-nightly-harness-repair).
Promoted docs: [system.md](../design/system.md), [cli.md](../design/cli.md), [non-functional.md](../requirements-non-functional.md)

## LI-20260422-02: Shared-root full-sync commands widened or destabilized the configured subtree after nightly harness repair

First seen: 2026-04-22
Last seen: 2026-04-24
Area: shared-root sync/config/path operations after nightly full-suite harness cleanup
Suite / test: focused reruns of `TestE2E_Sync_IdempotentReSync` and `TestE2E_Sync_BidirectionalMerge`; local `go test ./internal/sync`; shared-root config resolution
Classification: product bug
Status: fixed
Recurring: no
Summary: Once the nightly-only stale tests were removed, the repaired full
suite still exposed three repo-local shared-root bugs. Catalog-backed shared
drives could drop their canonical `RemoteRootItemID` during config resolution and
widen sync back to the sharer's whole drive, CLI `mkdir` still walked from the
backing drive root instead of the configured shared root, and SQLite
reconciliation still treated folder size/mtime/ETag churn as edit/edit drift
and scheduled folder conflict/download actions on clean re-syncs.
Evidence:
- Focused reruns of `TestE2E_Sync_IdempotentReSync` on April 22 initially
  showed the sync engine observing and downloading unrelated top-level siblings
  such as `benchmarks` and the read-only shortcut fixture's folder into the local test tree.
  The selected drive was already
  `shared:drive-2-account:<driveID>:<itemID>`, which isolated the
  problem to config/session resolution rather than test selection.
- Config inspection showed `buildResolvedDrive` only preserving shared
  `RemoteRootItemID` on the fallback branch that also derived `DriveID` from the
  canonical ID. When a catalog drive record already supplied `DriveID`, the
  resolved shared root was silently dropped, which widened sync back to
  whole-drive observation.
- After preserving `RemoteRootItemID`, the same focused re-sync still failed with
  two conflict copies plus two download actions targeted at folders. A new
  regression test,
  `TestQueryReconciliationState_FolderMetadataChurnIsNoop`,
  reproduced that `baseline + local_state + remote_state` folder rows with only
  size/mtime/ETag churn were classified as `diverged` / `conflict_edit_edit`
  instead of `unchanged` / `noop`.
- Focused reruns of `TestE2E_Sync_BidirectionalMerge` then showed shared-root
  `mkdir` creating the first missing segment under `parent_id:"root"` instead
  of the configured shared root item. The command then waited for
  `/shared-subtree/.../data` to become visible even though it had created the
  folder outside that subtree, exhausting the bounded visibility budget with
  `remote path not yet visible`.
Resolution / mitigation: fixed in three product boundaries. Shared-root config
resolution now always preserves the canonical `RemoteRootItemID` even when the
backing drive ID comes from the catalog. CLI `mkdir` now anchors its recursive
path walk at the session's configured root item, so shared-root commands
create descendants inside the configured subtree instead of the backing drive
root. SQLite current-state comparison now treats folders as existence/type-only
truth, ignoring folder size/mtime/ETag churn so clean re-syncs stay `noop`
instead of expanding into conflict/download work. Focused reruns of
`TestE2E_Sync_IdempotentReSync` and `TestE2E_Sync_BidirectionalMerge` both
passed after those repairs.
Promoted docs: [config.md](../design/config.md), [cli.md](../design/cli.md), [drive-transfers.md](../design/drive-transfers.md), `sync-planning.md`

## LI-20260422-03: Shared-drive sync startup still aborted when `sync_dir` did not exist yet

First seen: 2026-04-22
Last seen: 2026-04-22
Area: sync startup, shared-drive `drive add`, local sync-root materialization
Suite / test: `go run ./cmd/devtool verify e2e-full`; `full-serial-watch-shared`;
focused reruns of `TestE2E_Shared_ReadOnlyFolder_DiscoveryDriveAddAndBlockedWriteUX`,
`TestE2E_SharedFolder_RemoteMutationSyncsToRecipient`, and
`TestE2E_SharedFolder_RecipientSyncTwice_Idempotent`
Classification: product bug
Status: fixed
Recurring: no
Summary: After the shared-root path fixes landed, the same repaired nightly
bucket still exposed a startup bug in ordinary sync command wiring. A fresh
`drive add` for a shared drive correctly wrote config and catalog state, but
the first `sync --download-only` run still handed the selected drive to the
scanner before the local `sync_dir` existed. The runtime then aborted with
`sync root directory does not exist`. At the time, the config contract allowed
missing sync roots and sync startup owned creation; the current contract moves
that creation to login/drive enrollment and lets engine startup reject missing
roots per mount.
Evidence:
- April 22, 2026 local `go run ./cmd/devtool verify e2e-full` failed the
  `full-serial-watch-shared` bucket in three shared-drive tests with the same
  command error: `sync: local scan: sync: sync root directory does not exist`.
- The failing cases all created or selected a fresh shared-drive config via
  `drive add`, then invoked sync immediately. The live failure happened before
  any shared-folder write or watch assertion, which isolated the bug to sync
  startup rather than the shared fixture logic.
- [`internal/sync/internal/syncobserve/scanner.go`](../../internal/sync/internal/syncobserve/scanner.go) intentionally
  refuses a missing root directory, so once startup
  reached the scanner without creating the directory first the failure was
  deterministic.
- [`docs/design/config.md`](../design/config.md) documented the historical
  contract: `ValidateResolvedForSync` accepted non-existent sync roots because
  sync created them on first run.
- Current focused CLI regressions cover both startup paths:
  [`TestRunSyncCommand_PassesMissingSyncDirToRunOnce`](../../internal/cli/sync_test.go)
  and
  [`TestRunSyncDaemon_PassesMissingSyncDirToOrchestrator`](../../internal/cli/sync_runtime_test.go).
Resolution / mitigation: the original fix created roots in one-shot/watch
startup. The May 1, 2026 ownership change supersedes that by materializing
`sync_dir` during login/drive add and keeping sync startup read-only with
respect to root creation. Missing roots now surface as per-mount engine startup
failures instead of all-or-nothing config reload failures.
Promoted docs: [config.md](../design/config.md), [cli.md](../design/cli.md)

## LI-20260422-04: Shared-folder `drive list` exact-selector check assumed one-pass search visibility

First seen: 2026-04-22
Last seen: 2026-04-30
Area: nightly/manual `e2e_full`, shared discovery, live harness selector visibility
Suite / test: `go run ./cmd/devtool verify e2e-full`; `full-serial-watch-shared`;
`TestE2E_SharedFolder_DriveList_ShowsExplicitSharedFixtures`
Classification: test harness
Status: fixed
Recurring: yes
Summary: After the shared-drive startup fix landed, the same repaired nightly
bucket still failed one shared discovery assertion. The product command was not
broken: `drive list --json` depends on best-effort `search(q='*')`, and one
live invocation returned zero actionable shared identities before a second call
seconds later exposed the known writable and read-only shared-folder fixtures
unchanged. The harness bug was assuming that one successful search pass must
already expose the exact shared selectors deterministically.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on April
  22, 2026 failed only the `full-serial-watch-shared` bucket in
  `TestE2E_SharedFolder_DriveList_ShowsExplicitSharedFixtures` after the fast
  suite, full preflight, `full-parallel-misc`, and `full-serial-sync` buckets
  all passed.
- The debug log
  `/var/folders/l2/wj7kybc14wxbb7bv5l86glkh0000gn/T/e2e-debug-logs/TestE2E_SharedFolder_DriveList_ShowsExplicitSharedFixtures.log`
  showed that the failing `drive list --json` at `2026-04-22T14:42:37-07:00`
  completed successfully but logged `shared discovery ignored search results
  without actionable remote identity` with `ignored_count=7`,
  `actionable_count=0`, and `search_count=7`. The JSON output had
  `"available": []`.
- A second `drive list --json` in the same test at
  `2026-04-22T14:42:40-07:00` on the same recipient account logged
  `search_count=11`, `ignored_count=8`, and `actionable_count=3`, and its JSON
  output included both configured shared-folder fixture selectors exactly:
  `shared:drive-1-account:0123456789abcd01:0123456789ABCD01!invented001xxxxxxxxxxxxxxxxxxxxxx`
  and
  `shared:drive-1-account:0123456789abcd01:0123456789ABCD01!invented002xxxxxxxxxxxxxxxxxxxxxx`.
- The fixture selectors in `.testdata/fixtures.env` already matched those
  exact IDs, which ruled out stale fixture configuration and isolated the
  failure to one provider search-visibility window.
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on April
  23, 2026 recurred in `TestE2E_DriveList_AllFlag`: the first
  `drive list --json` returned one shared available canonical ID, while the
  immediate follow-on `drive list --json --all` on the same config returned
  `"available": []`. That showed the same provider family can also break
  repeated-output comparisons, not just exact-selector assertions.
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on April
  30, 2026 recurred in
  `TestE2E_Shared_FolderNameDriveAdd_HonorsAccountFilter` after the status,
  sync-conflict, and nested-deletion failures had been fixed. A focused rerun
  showed `drive add "the standalone shared folder fixture" --account
  drive-1-account` completed the Graph search with
  `search_count=7`, `ignored_count=7`, and `actionable_count=0`, then returned
  the documented `no shared folders matching ... Graph shared discovery ...`
  error even though the known fixture had been visible to the preceding
  `shared --json` preflight.
Resolution / mitigation: the full-suite shared-folder drive-list assertion now
polls `drive list --json` for the exact selector across one ordinary read-only
propagation window. If Graph still never exposes the known fixture on that run,
the test skips with `provider_skip=drive_list_shared_selector_omitted` and the
last live command output instead of failing the nightly lane as though the
product regressed. The promoted system and Graph quirk docs now say explicitly
that repo-owned live fixture validation must treat one empty search pass as a
provider limitation window, not a deterministic product fact. The same policy
now also applies to `default` versus `--all` comparisons: nightly drive-list
checks poll `drive list --json --all` until it contains the default-visible
shared entries from the earlier pass, and skip if Graph never stabilizes within
one ordinary read-only window. Name-based shared-folder `drive add` checks only
skip the documented no-match error when an independent `shared --json
--account` read also omits the known fixture, or when that independent read
hits a retryable Graph gateway error. Those skips use
`provider_skip=shared_folder_name_omitted` or
`provider_skip=shared_discovery_gateway`; a no-match while the fixture is
independently visible remains a hard failure because that can be a
selector/filtering regression rather than a provider omission.
Promoted docs: [system.md](../design/system.md), [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260422-05: Transfer-worker E2E assumed one upload-only pass could not leave retryable transient work

First seen: 2026-04-22
Last seen: 2026-11-11
Area: nightly/manual `e2e_full`, concurrent upload coverage, retry-work contract
Suite / test: `go run ./cmd/devtool verify e2e-full --classify-live-quirks`;
`full-parallel-misc`; `TestE2E_Sync_TransferWorkersConfig` (historical test names; see [Historical test names](#historical-test-names))
Classification: test harness
Status: fixed
Recurring: yes
Summary: After the shared-folder selector wait fix landed, the next full-suite
rerun exposed a different harness assumption. `TestE2E_Sync_TransferWorkersConfig`
claimed to validate non-default `transfer_workers`, but it also assumed that a
single `sync --upload-only` pass must publish all five files immediately. Live
Graph returned one raw `504 UnknownError` on one of the concurrent uploads, the
engine correctly persisted retryable transient work, and the test failed even
though a later pass is the documented recovery path.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on April
  22, 2026 progressed through fast E2E and full fixture preflight, then failed
  `full-parallel-misc` only in `TestE2E_Sync_TransferWorkersConfig`.
- The failing sync pass reported `Mode: upload-only`, `Succeeded: 5`,
  `Failed: 1`, and the exact failed action was
  `worker-file-3.txt` with `graph: HTTP 504` / `UnknownError`, request ID
  `076b816d-bb9e-46ce-b150-e80692f4d7e5`.
- The same stderr log recorded the engine-owned durable path:
  `retry_work recorded`, `failure_class:"retryable transient"`,
  `condition_key:"service_outage"`, and `condition_type:"service_outage"`,
  which matches the existing sync failure-management contract for 5xx service
  outages rather than a transfer-worker-specific product regression.
- The old test body in
  [`e2e/sync_edge_cases_full_test.go`](../../e2e/sync_edge_cases_full_test.go)
  used one hard `runCLIWithConfig(..., "sync", "--upload-only")` call and then
  asserted the remote listing already contained all five files, so one valid
  retryable transient action made the whole test red.
Resolution / mitigation: the transfer-worker coverage now uses the shared
`requireSyncEventuallyConverges` helper and asserts eventual remote visibility
of all five files across bounded later `--upload-only` passes. That keeps the
test focused on non-default worker-count behavior while honoring the engine's
existing retry-work contract for live 5xx outages instead of demanding
single-pass perfection from the provider.

Recurrence 2026-11-09 (nightly run 42692556240 on `59f1ee6f`): the same
assumption in two other tests. `TestE2E_RapidFileChurn` and
`TestE2E_InvalidFilenameRejection` each ran one `sync --upload-only` and then
polled `ls` for 30 s. In both, the upload's chunk PUT to
`my.microsoftpersonalcontent.com` failed with `net/http: TLS handshake
timeout` within one second of each other; the client logged `action failed`,
`retry_work recorded` and `sync retry work condition_type=transient_failure`,
printed `created 1 folder; 1 failed.` and exited zero, which is the contract
(R-6.6.28, R-6.8.15). The file was never uploaded, so the poll timed out.
`TestE2E_Sync_FolderMovesBothWays` had failed the same way earlier.
Resolution: `runSyncThroughTransientFailures` (`e2e/e2e_test.go`) runs a
must-succeed sync again, bounded by `transientGraphRetryTimeout`, while the
first pass recorded retry work and the summary still reports failed or
left-over work. Every setup or single-pass sync in
`e2e/edge_cases_e2e_test.go` and `e2e/sync_hardening_full_e2e_test.go` now
goes through it.
Recurrence 2026-11-11 (nightly run 43070648626 on `472e50ba`): a test the first
conversion had not reached. `TestE2E_Sync_IdempotentReSync` ran one
bidirectional `sync` and then listed the folder. Graph answered the create of
the `sub` folder with HTTP 400 `Invalid request` while three sibling file
creates in the same new parent were in flight; the request was the usual one
(the provider answer is LI-20261111-01). The client recorded `retry_work`
for the folder, printed `1 failed; 1 will be retried on the next sync.` and
exited zero. The listing had the three files and no `sub`.
Follow-up 2026-11-11: the rest of the suite was swept, this test included. Both converge helpers
now take a `syncRunner` with per-drive and all-drives variants, so the
per-drive and all-drives one-shot syncs (shortcut child mounts, explicit shared
folders, the multi-drive orchestrator) converge too. Every one-shot sync whose
test reads only the end state goes through `runSyncThroughTransientFailures*`
or, where a remote change must first reach delta,
`requireSyncEventuallyConverges*`; the three `require.Eventually` loops around
a must-succeed sync and the shortcut projection loop use the helper. Each sync
left single-pass carries a `Single pass by design:` comment naming what that
one pass proves (system.md, Verification Policy).
Promoted docs: [system.md](../design/system.md)

## LI-20260416-01: Fast E2E suite preflight assumed local `.testdata` always carried `drive_*.json`

First seen: 2026-04-16
Last seen: 2026-04-16
Area: fast E2E, suite isolation bootstrap, drive-session identity
Suite / test: local `go run ./cmd/devtool verify default`, fast E2E auth preflight setup
Classification: test harness
Status: fixed
Recurring: no
Summary: The E2E suite isolation harness copied `config.toml`, tokens, and any
metadata files from `.testdata/` into a temporary XDG data root, then used the
CLI itself to scrub old `e2e-*` folders before auth preflight. On April 16,
the local credential bundle contained valid tokens and config but no
`drive_*.json` files, so the scrub command reached `driveops.SessionRuntime`
with a configured drive whose backing Graph drive ID was still zero. The
product error was accurate for that isolated state, but the harness had
incorrectly assumed older local credential bundles would always contain cached
drive metadata.
Evidence:
- Local `go run ./cmd/devtool verify default` on April 16, 2026 failed the
  fast E2E auth preflight setup while scrubbing root artifacts for
  `drive-2`, with
  `create drive session: drive ID not resolved ... re-run 'onedrive-go login'`.
- Inspecting the shared local `.testdata/` bundle showed `token_*.json` and
  `config.toml`, but no `drive_*.json` files, even though
  [`scripts/bootstrap-test-credentials.sh`](../../scripts/bootstrap-test-credentials.sh)
  and the config docs already describe drive metadata as part of the durable
  credential bundle.
- The suite isolation code in
  [`e2e/testenv_test.go`](../../e2e/testenv_test.go) copied whatever metadata
  existed but never repaired missing personal/business drive metadata before
  invoking CLI commands that require a resolved backing drive ID.
Resolution / mitigation: the E2E isolation bootstrap now repairs missing
personal/business `drive_*.json` files inside the temporary app-data root by
calling `/me/drive` through the saved token before suite scrub starts. Existing
metadata files are preserved, and sharepoint/shared-root test drives still fail
loudly if their required metadata is missing because that identity cannot be
reconstructed from `/me/drive` alone. Unit coverage lives in
`e2e/drive_metadata_bootstrap_test.go`, since moved to
[`e2e/catalog_drive_bootstrap_test.go`](../../e2e/catalog_drive_bootstrap_test.go) (#508).
Promoted docs: [developer-onboarding.md](developer-onboarding.md), [config.md](../design/config.md)

## LI-20260415-01: Nightly `e2e_full` preflight still referenced deleted sync-control status counters

First seen: 2026-04-15
Last seen: 2026-04-16
Area: scheduled `e2e_full`, daemon control-socket status assertions
Suite / test: scheduled CI runs `24449782292` and `24505667136`; `e2e` job,
`full fixture preflight`
Classification: test bug
Status: fixed
Recurring: yes
Summary: The April 15 and April 16 nightlies failed before any full live tests
ran because `e2e/cli_commands_e2e_test.go` still compiled against
`synccontrol.StatusResponse` fields that had been deleted by the sync-control
protocol refactor. The runtime API change landed in production code on April
14, but the nightly-only `e2e_full` assertions were not updated until April
16, so scheduled CI spent two nights red on a deterministic test compile
break instead of exercising live provider behavior.
Evidence:
- Scheduled run `24449782292` (April 15) failed `full fixture preflight` with
  compile errors at `e2e/cli_commands_e2e_test.go:483`, `:484`, `:1066`, and
  `:1071`: `PendingConflictRequests`, `ApplyingConflictRequests`, and
  `PendingHeldDeleteApprovals` were undefined on `synccontrol.StatusResponse`.
- Scheduled run `24505667136` (April 16) failed with the same compile errors
  after the fast auth preflight, fast fixture preflight, and fast E2E slice
  all passed, which showed the failure was stable and repo-local rather than a
  live-provider flake.
- Commit `83d303d` (`refactor: simplify sync scope and control model (#496)`)
  removed those counters from
  [`internal/synccontrol/protocol.go`](../../internal/synccontrol/protocol.go)
  and narrowed `StatusResponse` to `OwnerMode` plus `Drives`.
- Commit `9aa8644` (`refactor: centralize account and drive inventory in catalog (#506)`)
  updated the affected E2E assertions to stop reading the deleted counters and
  instead assert the still-supported `OwnerMode`, which matches the new
  protocol contract.
Resolution / mitigation: fixed by `9aa8644`. The lasting lesson matches the
later April 17+ regression: nightly-only `e2e_full` files need at least a
tagged compile check in required verification, otherwise API-shape drift in
test-only code can sit on `main` until the next scheduled run.
Promoted docs: [system.md](../design/system.md)

## LI-20260420-01: Fast E2E smoke `get` exhausted the documented download-metadata `404` quirk budget

First seen: 2026-04-20
Last seen: 2026-04-28
Area: fast E2E, CLI `get`, Graph download metadata fetch
Suite / test: PR CI run `24698383652`, `e2e`, `TestE2E_FileOpsSmokeCRUD`
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: The fast smoke file-ops lane hit the already-documented Graph family
where a freshly visible file resolves by path but the immediate
item-by-ID metadata fetch used to obtain `@microsoft.graph.downloadUrl` still
returns transient `404 itemNotFound`. The product already owned the exact
quirk retry at the graph boundary, but this recurrence showed up in the PR
lane and exposed stale reference-doc drift that incorrectly claimed the retry
budget was six attempts instead of the actual four-attempt policy.
Evidence:
- PR `e2e` job `72236094830` in Actions run `24698383652` failed
  `TestE2E_FileOpsSmokeCRUD` while downloading
  `/onedrive-go-e2e-smoke-1776131801762376000/smoke.txt`.
- The child CLI log first resolved the file successfully by path with
  `GET /drives/0123456789abcd01/root:/onedrive-go-e2e-smoke-1776131801762376000/smoke.txt: = 200`.
- The immediate follow-on metadata fetch by item ID then returned HTTP 404
  `itemNotFound` on each documented quirk retry attempt until
  `download-metadata-transient-404 retry exhausted after 4 attempts`.
- [`graph-api-quirks.md`](graph-api-quirks.md) still claimed the production
  budget was six attempts / 4s max even though
  [`internal/retry/named.go`](../../internal/retry/named.go) had kept the real
  policy at four attempts / 2s max since `3cffe7e`.
- Re-running only the failed `e2e` job in the same PR run succeeded in `2m9s`,
  which matched the established live-provider-flake profile rather than a
  deterministic product regression.
Follow-up evidence:
- Local `go run ./cmd/devtool verify default` on April 28, 2026 reproduced the
  same family in `TestE2E_FileOpsSmokeCRUD`: path lookup succeeded for
  `/onedrive-go-e2e-smoke-1777392244287330000/smoke.txt`, but the follow-on
  `GET /drives/0123456789abcd01/items/0123456789ABCD01!invented003xxxxxxxxxxxxxxxxxxxxxx`
  returned four consecutive `404 itemNotFound` responses and exhausted the
  then-current four-attempt budget.
Resolution / mitigation: this increment corrected the stale quirk-reference
doc to match the actual graph retry policy, then the April 28 recurrence showed
that the four-attempt budget was too tight for the fast smoke lane. The
download metadata retry remains owned by `graph.Client.Download()` and
`DownloadRange()` for the exact item-ID `404 itemNotFound` family, but the
budget is now six attempts with a 4s max delay. Transfer callers do not add a
second retry loop.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [graph-client.md](../design/graph-client.md)

## LI-20260412-03: Directional conflict E2Es still expected one-way overwrite semantics

First seen: 2026-04-12
Last seen: 2026-04-12
Area: `e2e_full`, directional sync semantics, conflict coverage
Suite / test: local `go run ./cmd/devtool verify e2e-full`, `TestE2E_Sync_DownloadOnlyIgnoresLocal` (historical test names; see [Historical test names](#historical-test-names))
Classification: test bug
Status: fixed
Recurring: no
Summary: The product already classified true two-sided drift as conflict even
under `--download-only` and `--upload-only`, but the full-suite directional
tests still expected those modes to behave like one-way overwrite switches.
After the directional sync refactor, the planner and executor continued to do
the safer thing: surface EF5 / EF9 / EF12 as conflicts and preserve both sides
instead of silently destroying one winner. The stale full E2Es therefore
started failing even though product behavior matched the intended conflict
model.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 12, 2026 failed in
  `TestE2E_Sync_DownloadOnlyIgnoresLocal` with an internal baseline mismatch
  on `shared.txt`, because the test expected download-only to overwrite the
  divergent local edit and end clean.
- Repository inspection showed
  `docs/design/sync-planning.md`,
  `internal/sync/internal/syncplan/planner.go`, and
  `internal/sync/internal/syncexec/executor_conflict.go`
  already treating EF5 edit/edit, EF9 edit/delete, and EF12 create/create as
  conflict flows regardless of directional mode.
- The stale tests were
  `TestE2E_Sync_DownloadOnlyIgnoresLocal` and
  `TestE2E_Sync_UploadOnlyIgnoresRemote`, which encoded overwrite semantics
  instead of ordinary one-sided deferral plus explicit conflict preservation.
Resolution / mitigation: the requirements and planning docs now state
explicitly that directional modes defer ordinary one-way reconciliation but do
not downgrade real conflicts into overwrites. The stale full-suite tests were
replaced with one-sided deferral coverage
(`TestE2E_Sync_DownloadOnlyDefersLocalOnlyChanges`,
`TestE2E_Sync_UploadOnlyDefersRemoteOnlyChanges`) plus explicit directional
conflict regressions for edit/edit, edit/delete, and create/create. Planner
regression coverage now also asserts that those conflict classes expand into
concrete conflict-copy plus resolved upload/download work in bidirectional,
download-only, and upload-only modes.
Promoted docs: [sync.md](../requirements-sync.md), `sync-planning.md`, [sync-execution.md](../design/sync-execution.md)

## LI-20260413-01: Directional one-shot sync reported deferred remote drift as `No changes detected`

First seen: 2026-04-13
Last seen: 2026-04-13
Area: scheduled `e2e_full`, one-shot sync reporting, durable remote mirror recovery
Suite / test: scheduled CI run `24339030634`, `TestE2E_Sync_ReconcilesDurableRemoteMirrorTruthWithoutFreshDelta`
Classification: product bug
Status: fixed
Recurring: no
Summary: The product correctly observed remote-only drift during
`sync --upload-only`, committed the delta token, and left the local tree
unchanged for a later `--download-only` pass, but the one-shot report shape
only carried executable action counts. When a directional pass observed work
that it was not allowed to execute, the CLI flattened that state into the same
zero-count bucket as true idle and printed `No changes detected`.
Evidence:
- Scheduled CI run `24339030634` on April 13, 2026 failed the `e2e` job in
  `TestE2E_Sync_ReconcilesDurableRemoteMirrorTruthWithoutFreshDelta` because
  the `--upload-only` pass printed `No changes detected` even though the later
  `--download-only` pass immediately settled the already-observed remote edit
  and remote delete.
- Repository inspection showed [`internal/sync/api_types.go`](../../internal/sync/api_types.go)
  carrying only executable counts on `Report`, while
  [`internal/cli/sync_render.go`](../../internal/cli/sync_render.go) treated
  zero executable counts as proof of idleness.
- Targeted regression coverage now asserts both the planner-owned deferred
  counts and the rendered CLI text for upload-only/download-only suppressed
  work.
Resolution / mitigation: the planner now carries directionally deferred counts
for suppressible action classes, one-shot `Report` preserves those counts, and
the CLI renders them under `Deferred by mode:`. `No changes detected` is now
reserved for the strict case where both executable and deferred counts are
zero, and deferred-only runs no longer emit an empty `Results:` section.
Promoted docs: [sync-engine.md](../design/sync-engine.md), [cli.md](../design/cli.md)

## LI-20260412-04: `internal/sync` stress verification outgrew the old 20-minute race budget

First seen: 2026-04-12
Last seen: 2026-04-13
Area: scheduled/manual stress verifier
Suite / test: scheduled CI runs `24304404999` and `24339030634`, `go run ./cmd/devtool verify stress`
Classification: test harness
Status: fixed
Recurring: yes
Summary: The second stress verifier command had grown into an `internal/sync`
package run that no longer fit the shared `20m` timeout budget. `internal/multisync`
still completed, but the repeated `internal/sync` race/count=50 pass now timed
out at the package boundary before the verifier could surface which tests were
dominating runtime.
Evidence:
- Scheduled CI run `24339030634` on April 13, 2026 timed out at
  `FAIL github.com/tonimelisma/onedrive-go/internal/sync 1200.117s`, while the
  same job still logged `ok .../internal/multisync 76.659s`.
- The same timeout family already appeared in scheduled run `24304404999` on
  April 12, 2026, which showed the issue was recurring rather than a one-off
  timeout dump.
- The last green scheduled stress run on April 9, 2026 (`24185585854`) still
  finished `internal/sync` in `589.626s`, which showed the repeated race lane
  had outgrown the old verifier budget after the larger sync/runtime test
  surface landed.
Resolution / mitigation: `verify stress` now runs as three explicit steps:
watch-ordering stress, `internal/multisync` race x50, and `internal/sync`
race x50. The long `internal/sync` step now gets its own `30m` timeout,
executes via `go test -json`, and records a compact slow-test timing summary
in verifier stdout plus `--summary-json` artifacts. Scheduled/manual CI now
uploads that stress summary artifact on every run.
Promoted docs: [system.md](../design/system.md)

## LI-20260412-02: Queued conflict resolution could re-detect the same path before follow-up convergence

First seen: 2026-04-12
Last seen: 2026-04-12
Area: `e2e_full`, manual conflict resolution, one-shot follow-up planning
Suite / test: local `go run ./cmd/devtool verify e2e-full`, `TestE2E_ConflictDetectionAndResolution` (historical test names; see [Historical test names](#historical-test-names))
Classification: product bug
Status: fixed
Recurring: no
Summary: A legacy manual conflict-choice request could establish
the chosen file layout correctly and still let the immediately following
one-shot sync pass plan a brand-new conflict for the same canonical path. The
engine resolved the conflict row and changed the local layout, but the next
delta page could still report the losing side of the original edit race. With
no engine-owned follow-up change view for that just-resolved path, the planner
treated the stale remote delta plus the freshly chosen local layout as another
edit/edit conflict instead of converging the winner.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 12, 2026 failed in
  `TestE2E_ConflictDetectionAndResolution` after the test queued
  the keep-local choice and ran a normal `sync`; the conflict remained visible
  instead of clearing.
- Historical targeted unit reproduction in
  [`internal/sync/engine_watch_test.go`](../../internal/sync/engine_watch_test.go)
  showed `TestResolveConflict_KeepLocal_FollowUpSyncDoesNotRedetectConflictWhenRemoteDeltaStillShowsLoser`
  re-planning a new `edit_edit` conflict when the next remote delta still
  advertised the losing remote hash, even though the engine had already
  restored the chosen local winner.
- The same targeted suite showed the symmetric keep-remote case needed the
  same follow-up treatment to avoid unnecessary re-download or conflict
  re-detection when the next delta still showed the winner that was already on
  disk.
Resolution / mitigation: historical note: the older event-shaped runtime used
an engine-owned follow-up `PathChanges` batch that `RunOnce` merged before
normal planning. The current snapshot-first runtime no longer uses that
boundary, but this incident remains useful context for why conflict
follow-through must converge within the same pass instead of re-conflicting on
stale remote truth. Regression coverage lives in
[`internal/sync/engine_watch_test.go`](../../internal/sync/engine_watch_test.go).
Promoted docs: [sync-engine.md](../design/sync-engine.md)

## LI-20260412-01: Fast E2E smoke lane silently reran demoted direct file-op tests

First seen: 2026-04-12
Last seen: 2026-04-12
Area: fast-e2e verifier composition
Suite / test: PR `e2e` CI lane, `go run ./cmd/devtool verify e2e`
Classification: test bug
Status: fixed
Recurring: no
Summary: The documented fast-E2E contract from `#472` stayed correct, but the
direct file-op live tests that had been demoted to `e2e_full` were later
reintroduced into the fast-tagged [`e2e/e2e_test.go`](../../e2e/e2e_test.go).
That left the full-only owner file intact while also rerunning the legacy
file-op battery in the PR lane, so the “minimal smoke lane” silently grew back
to roughly three minutes even though the verifier, docs, and full-bucket
manifests still described the smaller suite.
Evidence:
- PR `e2e` run `24320726002` on April 12, 2026 finished `Run E2E tests` in
  `2m54s`, and the verifier summary inside that step still reported
  `fast e2e: pass (2m2.966s)` after separate auth (`14.165s`) and fixture
  (`8.841s`) preflights.
- PR `e2e` run `24320308641` on April 12, 2026 finished `Run E2E tests` in
  `3m04s`, and PR `e2e` run `24320303571` finished it in `2m52s`, confirming
  the PR lane had drifted back into the old ~3-minute band instead of the
  intended sub-2-minute envelope.
- Local `go test -tags=e2e ./e2e/... -list '^TestE2E_'` listed
  `TestE2E_FileOps_Whoami`, `TestE2E_FileOps_LsRoot`, `TestE2E_FileOps_Mkdir`,
  `TestE2E_FileOps_Put`, `TestE2E_FileOps_LsFolder`, `TestE2E_FileOps_Stat`,
  `TestE2E_FileOps_Get`, `TestE2E_FileOps_RmFile`,
  `TestE2E_FileOps_RmSubfolder`, `TestE2E_FileOps_RmPermanent`,
  `TestE2E_FileOps_Status`, `TestE2E_ErrorCases`, `TestE2E_JSONOutput`, and
  `TestE2E_QuietFlag` alongside `TestE2E_FileOpsSmokeCRUD`, proving the fast
  tag set contained both the old battery and the new smoke test.
- `git blame` traced the reintroduced block in
  [`e2e/e2e_test.go`](../../e2e/e2e_test.go) back to the merge of #473 (pre-rewrite SHA)
  (`refactor: finalize simplified directional sync architecture (#473)`).
Resolution / mitigation: The fast-tagged file no longer owns those demoted live
tests; [`e2e/fileops_full_e2e_test.go`](../../e2e/fileops_full_e2e_test.go)
remains the sole owner of the extended direct file-op coverage, and
[`internal/devtool/verify_runner_test.go`](../../internal/devtool/verify_runner_test.go)
now uses tagged-test discovery to regression-test that the `//go:build e2e`
set contains only the intended smoke live tests plus helper tests.
Promoted docs: [system.md](../design/system.md)

## LI-20260410-01: Server-side copy rejected a freshly visible destination folder

First seen: 2026-04-10
Last seen: 2026-04-19
Area: `e2e_full`, CLI `cp`, Graph copy start
Suite / test: local `go run ./cmd/devtool verify e2e-full`, `TestE2E_Cp_IntoFolder`
Classification: graph quirk
Status: fixed
Recurring: no
Summary: A full-suite copy flow proved that Graph's server-side copy verifier
can lag behind normal path reads for a freshly created destination folder.
During the live run, the destination folder was already readable by path, but
the immediate `POST .../copy` still returned `404` with `Failed to verify the
existence of destination location`. The product already had narrow retries for
other fresh-parent create routes, but copy start still treated this false
negative as terminal.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 10, 2026 failed in
  `TestE2E_Cp_IntoFolder` while copying
  `/e2e-cp-folder-1775879036248706000/src.txt` into
  `/e2e-cp-folder-1775879036248706000/dest`.
- The child CLI log first showed
  `GET /drives/0123456789abcd01/root:/e2e-cp-folder-1775879036248706000/dest: = 200`,
  proving the destination folder was already path-visible.
- The immediate follow-on
  `POST /drives/0123456789abcd01/items/0123456789ABCD01!invented004xxxxxxxxxxxxxxxxxxxxxx/copy`
  then returned HTTP 404 with request ID
  `f7f79148-fe82-4350-8bc7-a620c0598a1b` and message
  `Failed to verify the existence of destination location`.
Resolution / mitigation: `graph.Client.CopyItem()` now owns a narrow bounded
retry for that exact 404 family, and the full-suite `cp` assertions poll for
the copied child to appear instead of assuming post-copy listing is strongly
consistent on the first read.
Promoted docs: [graph-client.md](../design/graph-client.md), [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260408-03: Serialized `e2e_full` package exceeded the old 30-minute harness timeout

First seen: 2026-04-08
Last seen: 2026-04-08
Area: nightly/manual full E2E verifier
Suite / test: local `go run ./cmd/devtool verify e2e-full --classify-live-quirks`
Classification: test harness
Status: fixed
Recurring: no
Summary: After the verifier intentionally serialized the `e2e_full` package
with `go test -parallel 1`, the old package-level `-timeout=30m` budget was
no longer large enough for the now-non-overlapping live suite. The resulting
panic was a harness/runtime-budget bug, not a product regression in the test
that happened to be running when the package timer expired.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on
  April 8, 2026 reached `panic: test timed out after 30m0s`.
- The panic caught `TestE2E_Cp_IntoFolder` only 7 seconds into its own body,
  which showed the package-level timer, not that individual scenario, had
  become the limiting factor after serializing the suite.
- The same run had already cleared the earlier full-suite regressions
  (`TestE2E_SyncWatch_WebsocketRemoteWakeAndRestart` and
  `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal`) before hitting the
  harness cap.
Resolution / mitigation: `devtool verify e2e-full` no longer runs the whole
`e2e_full` package as one serial block. It now keeps the same `60m` timeout
budget but splits the suite into three verifier-owned buckets so only the
already-vetted misc lane regains `-parallel 5`, while sync/watch/shared lanes
stay serial. The full preflight still owns the one-time remote scrub, bucketed
runs skip repeat scrubs with `ONEDRIVE_E2E_SKIP_SUITE_SCRUB=1`, and scheduled
/ manual CI now uploads verifier and timing-summary artifacts so long-lane
runtime and classified reruns are visible instead of opaque.
Promoted docs: [system.md](../design/system.md)

## LI-20260408-02: `CreateFolder` returned success status with an empty body

First seen: 2026-04-08
Last seen: 2026-04-08
Area: `e2e_full`, CLI `mkdir`, Graph item mutation boundary
Suite / test: local `go run ./cmd/devtool verify e2e-full --classify-live-quirks`, `TestE2E_Cp_File`
Classification: graph quirk
Status: mitigated
Recurring: no
Summary: Graph returned success for `POST .../children` during `mkdir`, but the
body was empty enough that `CreateFolder()` failed on `EOF` before it could
normalize the created item. Retrying the non-idempotent create would risk
turning a committed success into a false `nameAlreadyExists` conflict, so the
client needed a read-back confirmation path instead of a replay.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on April
  8, 2026 failed in `TestE2E_Cp_File` while creating
  `/e2e-cp-file-1775671921484525000`.
- `POST /drives/0123456789abcd01/items/root/children` returned HTTP 200 with
  request ID `4b1bc4e6-0a58-4d5c-bda6-95c14326203f`.
- The body was empty enough that `CreateFolder()` surfaced
  `graph: decoding create folder response: EOF`.
Resolution / mitigation: `graph.Client.CreateFolder()` now treats an empty
success body as ambiguous success, then confirms the created folder by
re-listing the parent collection under the bounded post-mutation visibility
budget instead of replaying the create request.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [graph-client.md](../design/graph-client.md)

## LI-20260408-01: Immediate post-simple-upload mtime PATCH failed transiently after successful create

First seen: 2026-04-08
Last seen: 2026-04-24
Area: fast E2E, full E2E, CLI `put`, simple-upload finalization
Suite / test: local `go run ./cmd/devtool verify default`, `TestE2E_RoundTrip/rm_permanent` setup `put` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: Graph can return a concrete item ID from a successful small-file
simple upload and then immediately reject the follow-on
`UpdateFileSystemInfo` PATCH for that same item with a transient false
negative (`404 itemNotFound`) or a transient 502/503/504 service failure. The
file creation itself succeeded; the failure is in the mtime preservation step.
Evidence:
- Local `go run ./cmd/devtool verify default` on April 8, 2026 uploaded
  `/onedrive-go-e2e-1775667044557991000/perm-test.txt` successfully via
  simple upload during `TestE2E_RoundTrip/rm_permanent` setup.
- The upload response returned item ID
  `0123456789ABCD02!invented005xxxxxxxxxxxxxxxxxxxxxx`.
- The immediate follow-on
  `PATCH /drives/0123456789abcd02/items/0123456789ABCD02!invented005xxxxxxxxxxxxxxxxxxxxxx`
  still returned HTTP 404 `itemNotFound` with request ID
  `c597aa4d-e4c5-4c89-8888-fa9a07ab36db`.
- The later `rm_permanent` failure in that same fast-suite run was secondary:
  the fixture path had never been created cleanly because the preceding `put`
  had already surfaced this false negative.
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on
  April 22, 2026 hit the same family again in
  `TestE2E_Sync_DownloadOnlyDefersLocalOnlyChanges` while a shared-root
  helper used CLI `put` to create `remote-owned.txt`.
- The simple upload itself succeeded and returned item ID
  `0123456789ABCD01!invented006xxxxxxxxxxxxxxxxxxxxxx`, but the immediate
  follow-on `PATCH /drives/0123456789abcd01/items/0123456789ABCD01!invented006xxxxxxxxxxxxxxxxxxxxxx`
  still returned HTTP 404 `itemNotFound` on six straight attempts between
  14:12:48 and 14:12:59 PDT before the old budget exhausted.
- Local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on
  April 23, 2026 hit the same boundary again in
  `TestE2E_SyncWatch_FileDeletion`.
- The simple upload itself succeeded and returned item ID
  `0123456789ABCD01!invented007xxxxxxxxxxxxxxxxxxxxxx`, but the immediate
  follow-on `PATCH /drives/0123456789abcd01/items/0123456789ABCD01!invented007xxxxxxxxxxxxxxxxxxxxxx`
  returned HTTP 504 `UnknownError` with request ID
  `0bb61a88-1a17-44e0-bed9-e92c3b6bc0b7`.
- The later watch deletion failure was secondary: the file content already
  existed remotely, but the failed finalization PATCH left the upload in a
  false-failed state, so upload-only watch planned the later local delete as
  deferred remote drift instead of a remote delete.
- PR #626 CI `e2e` on April 24, 2026 hit the same `404 itemNotFound`
  item-ID visibility lag in `TestE2E_Sync_DownloadOnly` setup after a simple
  upload created `download-test.txt`. The previous 7-attempt budget exhausted
  while Graph still rejected the follow-on mtime PATCH, even though the content
  create had already returned an item identity.
Resolution / mitigation: simple-upload finalization now owns a bounded retry
for the exact follow-on `UpdateFileSystemInfo` `404 itemNotFound` case and the
same immediate boundary's transient 502/503/504 service failures. Direct
`UpdateFileSystemInfo()` calls remain strict; only the immediate
post-simple-upload patch gets this normalization. The April 10, 2026
recurrence widened the budget to 6 total attempts with a 250ms base, 2x
multiplier, no jitter, and 4s max. The April 22, 2026 shared-root recurrence
showed that budget still under-ran live item-ID visibility, so the production
policy is now 7 total attempts with the same 250ms / 2x / no-jitter curve and
an 8s max delay. The April 23, 2026 watch recurrence broadened the same
bounded quirk matcher to include transient 502/503/504 server failures on
that exact post-upload PATCH edge. The April 24, 2026 PR recurrence showed
that item-ID visibility can outlive that window, so the current production
policy is 8 total attempts with the same base and multiplier, no jitter, and a
16s max delay.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [graph-client.md](../design/graph-client.md), [drive-transfers.md](../design/drive-transfers.md), [transfers.md](../requirements-transfers.md)

## LI-20260405-06: Strict auth preflight treated transient `/me` or `/me/drives` glitches as durable failure

First seen: 2026-04-05
Last seen: 2026-04-28
Area: scheduled/full live verification, auth preflight, drive catalog
Suite / test: scheduled `e2e_full` `whoami`, local `verify default`
`TestE2E_AuthPreflight_Fast`, local `verify e2e-full`
`TestE2E_Sync_BidirectionalMerge`
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: Microsoft Graph can expose short-lived auth-preflight inconsistencies
on either endpoint the repo uses as an early live-account check. Earlier
failures showed `/me` succeeding while `/me/drives` stayed on transient
`403 accessDenied`; later verifier evidence broadened the family when `/me`
itself returned a one-off `504 GatewayTimeout` / `ProfileException` before
recovering. The production CLI already degrades or retries at the correct
runtime boundaries, but the repo-owned strict auth preflight still needed its
own endpoint-specific transient handling so live suites do not fail on a
single recoverable `/me` glitch.
Evidence:
- Scheduled `e2e_full` run `23999446320` on April 5, 2026 got `GET /me = 200`,
  then 3 consecutive `/me/drives = 403 accessDenied` failures over about 3.1
  seconds under the old production retry budget, before a later `whoami`
  command in the same run succeeded again.
- Local `go run ./cmd/devtool verify default` on April 8, 2026 failed
  `TestE2E_AuthPreflight_Fast/drive-1` after 10
  consecutive `/me/drives = 403 accessDenied` responses over 29.942 seconds.
- Request IDs from that April 8 strict-preflight failure:
  `312b53d7-f478-48c4-9f36-363067a2c1b6`,
  `b58ff5b7-6764-4223-9c83-ceb6f1ca3222`,
  `b0cec41d-7b15-4c81-8391-312edf2239d0`,
  `1cf97115-e2ab-4330-9706-c39df8294dcb`,
  `03c81db2-eb2f-4d77-b142-1a1b481f0cd9`,
  `0db09ec7-3a42-4ae7-aba0-fbf45beeb6fc`,
  `9c3ff205-3eaf-4dc8-83fa-8b80afdd9d02`,
  `69c9fbf9-ffa8-49e8-94f0-558cea646da9`,
  `24529051-0dd1-49a9-a908-f0c1b53930e4`,
  `a7fe6793-d731-4c0d-b6f5-a424e9de2d45`
- Local `go run ./cmd/devtool verify default` on April 9, 2026 failed
  `TestE2E_AuthPreflight_Fast/drive-2` when
  `GET /me` returned HTTP 504 `GatewayTimeout` with message
  `ProfileException` and request ID `446dc036-f752-4805-9c33-d637eb70975d`.
- Local `go run ./cmd/devtool verify default` on April 10, 2026 failed
  `TestE2E_AuthPreflight_Fast/drive-2` after 10
  consecutive `/me/drives = 403 accessDenied` responses over about 30.2
  seconds with request IDs
  `33133131-635a-459d-ae94-27ad662726fc`,
  `1735118a-3af3-4c10-9ca9-42341dc34d3c`,
  `02c6479c-b1f1-48a2-9df7-59839e9aeb13`,
  `c8c28fc2-602d-4353-93dc-8bc922e322cc`,
  `2609dbc8-b7cd-4c21-a4e2-a9fea4b97685`,
  `6b8f17e3-0afc-4449-9018-0b75a7ec9464`,
  `db8fbae0-2a00-47fe-95c8-bd922e5b1daf`,
  `635af068-cb2c-4854-b2a9-5419966d6a69`,
  `003f4e1e-0183-4168-8d9d-6c392e6406d0`, and
  `79db09a2-6d40-4a44-ba9a-73d1119690ac`.
- Local `go run ./cmd/devtool verify default` on April 19, 2026 failed
  `TestE2E_AuthPreflight_Fast/drive-2` when
  `GET /me` again returned HTTP 504 `GatewayTimeout` with message
  `ProfileException` and request ID `fff6e081-d5f3-4caf-b745-24583b661130`
  before the rest of the repo gates had already passed.
- Local `go run ./cmd/devtool verify e2e-full` on April 24, 2026 failed
  `full-serial-sync` in `TestE2E_Sync_BidirectionalMerge` when test fixture
  setup called `mkdir /e2e-sync-root-...` and the command exhausted six
  `GET /me` attempts with HTTP 504 `GatewayTimeout` / `ProfileException`.
  The next cleanup command for that same test account succeeded against
  `GET /me`, confirming the failure was another transient profile endpoint
  outage rather than a durable credential or product regression.
- PR #661 CI run `25069006652` on April 28, 2026 failed the separate required
  `e2e` and `integration` jobs for `drive-2` while
  the local and CI default verifier jobs passed. The `e2e` job saw 10
  consecutive `/me/drives = 403 accessDenied` responses over the strict
  30-second auth-preflight window; the `integration` job exhausted the
  production 5-attempt `graph.Client.Drives()` quirk retry in
  `TestIntegration_Drives`.
- An immediate isolated rerun of the same preflight later passed for that
  account, confirming both the `/me/drives` and `/me` failures were transient.
Resolution / mitigation: `graph.Client.Drives()` now owns a narrow 5-attempt
retry for `/me/drives` `403 accessDenied`, and caller behavior above it treats
retry exhaustion as authenticated degraded discovery rather than auth failure.
The repo-owned auth preflight now keeps separate bounded endpoint windows:
`/me` retries only transient gateway/service or transport-read failures,
while `/me/drives` keeps polling through the already documented projection lag.
That keeps required lanes strict for durable auth failures while no longer
failing on a single recoverable `/me` glitch. E2E fixture mkdir/put setup now also
classifies a pre-mutation account-identity probe 502/503/504 as a retryable
live-provider recurrence, so a transient `/me` outage before any fixture-create
side effect does not fail the whole serial sync bucket. A
preflight that still fails is red: nothing reruns it.
Required PR live lanes now give the strict auth preflight a longer live-provider
endpoint budget, and graph integration tests use a test-only drive-discovery
policy scoped to the integration timeout. Production `graph.Client.Drives()`
keeps its shorter policy so CLI discovery still degrades promptly for users.
Promoted docs: [graph-api-quirks.md#transient-504-profileexception-on-me-during-strict-auth-preflight](graph-api-quirks.md#transient-504-profileexception-on-me-during-strict-auth-preflight), [graph-client.md](../design/graph-client.md), [degraded-mode.md](../design/degraded-mode.md), [cli.md](../design/cli.md)

## LI-20260405-09: Recently created parent folder lagged child create and child-list routes

First seen: 2026-04-05
Last seen: 2026-04-23
Area: `e2e_full` and fast `e2e`, child create or child-list after recently created parent visibility
Suite / test: `verify e2e-full`, `TestE2E_SyncWatch_WebsocketStartupSmoke`; later `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal`; later `TestE2E_Sync_DriveRemoveAndReAdd`; later PR `e2e` CI `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload` fixture setup (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: A recently created folder can become readable by path lookup before
Graph accepts follow-on child routes against that same parent. The live
failures first showed up on upload/create routes and later recurred on the
shared-root children-list route itself, even though the parent folder had
already become path-visible.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 5, 2026 created
  `/e2e-watch-websocket-1775447250013596000`, then confirmed the folder was
  already readable by path lookup with request ID
  `c19f75f0-9a85-43e0-8144-0b4be7387226`.
- The immediate follow-on `POST ...:/createUploadSession` for `first.txt`
  still returned HTTP 404 `itemNotFound` with request ID
  `d02b9317-d3d5-44ad-a30c-327df8c859d3`.
- The same Graph family recurred on April 7, 2026 in
  `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal`, where repeated
  parent-route `createUploadSession` failures for `collision.txt` ended with
  request ID `9dce082f-97ae-4f6c-9cc2-69b650dcf4c1` before the product fix
  stopped using that route when authoritative item identity was already known.
- The same family recurred again on April 8, 2026 during
  `go run ./cmd/devtool verify e2e-full --classify-live-quirks`, where
  `put /e2e-sync-cc-1775669439198173000/collision.txt` first got simple-upload
  `404 itemNotFound`, then exhausted the bounded `createUploadSession` retry
  budget with final request ID `29f1df3d-8ec4-422a-8065-27336de29f00`.
- The same family recurred again on April 8, 2026 in
  `TestE2E_Sync_DriveRemoveAndReAdd`: after the first `sync --upload-only
  --force` created `/e2e-sync-readd-1775676089553365000/file1.txt`, the second
  sync still exhausted `createUploadSession` on `file2.txt` for parent
  `0123456789ABCD01!invented008xxxxxxxxxxxxxxxxxxxxxx`, then exhausted the old
  final simple-upload replay budget with request ID
  `a9ad7aa8-ba79-424d-9ead-9b718939ddca`.
- The same family recurred again on April 10, 2026 during local
  `go run ./cmd/devtool verify default` in `TestE2E_RoundTrip/put`: the fresh
  parent `/onedrive-go-e2e-1775869538090298000` was initially readable by path
  lookup (`request-id: 789200c7-e924-42d6-b7b6-5e4c4b9d2dad`), but the child
  create for `test.txt` still hit the documented fresh-parent path lag. The
  fallback `POST ...:/createUploadSession` retried through request IDs
  `53caf9d0-a53a-4a36-91ae-80f4edaa50e0`,
  `a54221af-4bef-4591-ab24-e94b5a1d8e2e`,
  `45bc7457-377d-434a-b00c-d4c702a89bbb`,
  `121a4763-1951-4bf3-8020-e1e815b166c2`,
  `9916ac49-9af8-4acd-98bd-28a64eced354`, and
  `46d04eb1-07df-4141-adf8-7e31c20d48e8` before the replayed simple-upload path
  also exhausted with final request ID `1f05a8a1-16e7-4e98-baad-72edfbe95218`.
  The rest of `TestE2E_RoundTrip` then failed only because the original child
  create never converged, leaving the parent path intermittently unreadable by
  exact route while root listing still showed unrelated siblings.
- An immediate isolated rerun on April 10, 2026 passed:
  `go test -tags=e2e ./e2e -run TestE2E_RoundTrip -count=1`
  completed successfully in about 66 seconds, confirming the same transient
  fresh-parent create family rather than a deterministic product regression.
- GitHub Actions PR `e2e` run `24275068041` on April 11, 2026 hit the same
  family in `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload`
  before the test reached its actual ignore-marker assertion. After
  `mkdir /e2e-sync-marker-1775883434742317229/blocked`, fixture setup
  `put /e2e-sync-marker-1775883434742317229/blocked/secret.txt` exhausted the
  bounded `simple-upload-create-transient-404` retry family through request
  IDs `0cca0a1f-1ddb-4be4-8455-8fd1f06dbfc2`,
  `b9d5a1df-6fec-411c-9111-bb42feae1179`,
  `915727ce-0845-413f-a498-28b88c29ea48`,
  `229237c5-f2c1-438d-bb0c-d7b416482345`,
  `e5cd276f-fb21-4117-bc12-4cd738b1a81b`,
  `46a997a3-1e97-4ce3-b2b4-a27244a5adf1`, and final request ID
  `2ffe00d6-8b13-4f83-b4e0-9de51a8691ad`.
- The same family recurred again on April 10, 2026 during a local rerun of
  `go run ./cmd/devtool verify default` in `TestE2E_Sync_Conflicts`. The
  earlier local `sync --upload-only` had already returned success for
  `/e2e-fast-conflict-1775883850469638000/conflict.txt`, but the later fixture
  `put` used to seed the remote edit still spent its full bounded parent-path
  convergence window getting `GET ...root:/e2e-fast-conflict-1775883850469638000:`
  `404 itemNotFound` responses, ending with request ID
  `2017317f-6a94-454d-9bbb-6476355e92f1`, while the companion root listing also
  still omitted that folder on its final pass (`request-id:
  2fc18cd3-4efb-470b-ba09-5df096fe3a91`). The helper then surfaced
  `resolving parent "...": remote path not yet visible` before the test ever
  reached its actual conflict assertion.
- The same family recurred again on April 12, 2026 while fixing
  `TestE2E_Sync_BidirectionalMerge`. After a separate planner regression was
  fixed, the remaining isolated repro still recreated
  `/e2e-sync-bidi-1776045531019802000/local-only`, then immediately tried to
  upload `stuff.txt` through that fresh parent item's ID. The child upload
  exhausted the bounded `simple-upload-create-transient-404` family and the
  follow-on `ls /e2e-sync-bidi-1776045531019802000/local-only` still returned
  `404`, showing the already-documented fresh-parent create lag rather than a
  new Graph behavior.
- The same family recurred again on April 22, 2026 during local
  `go run ./cmd/devtool verify e2e-full --classify-live-quirks` in
  `TestE2E_SyncWatch_FileModification` and `TestE2E_SyncWatch_FileDeletion`.
  The isolated shared-root helper had already created `/e2e-sync-root-...`
  and resolved its item ID, but repeated `onedrive-go ls /` and follow-on
  `onedrive-go stat /e2e-watch-mod-.../modifiable.txt` calls under the derived
  shared-root canonical drive still hit
  `GET /drives/{driveID}/items/{rootID}/children` `404 itemNotFound`
  responses for request IDs such as
  `ed1d7224-518c-45db-ba3d-ec2187e371b9`,
  `89564bf8-ccbd-441c-a666-f17a127c9e30`, and
  `4d344132-5657-489b-a0c6-1e895f1ff486` until the shared-root route caught up.
- The same family recurred again on April 22, 2026 during the rebased local
  `go run ./cmd/devtool verify e2e-full --classify-live-quirks` rerun in
  `TestE2E_Sync_DownloadOnlyDefersLocalOnlyChanges` and
  `TestE2E_Sync_UploadOnlyDefersRemoteOnlyChanges`. Both tests had already
  proved the target files visible through the shared-root config, but the
  later remote-content verification helper still failed in `onedrive-go get`
  after `GET /drives/{driveID}/items/{rootID}/children` returned
  `404 itemNotFound` again while resolving the first path segment under the
  shared root.
- The same family recurred again on April 23, 2026 during local
  `go run ./cmd/devtool verify e2e-full` in
  `TestE2E_SyncWatch_ConflictDuringWatch`. The isolated shared-root watch test
  had already created `/e2e-watch-conf-1776958144182171000/conflict-watch.txt`
  locally and started polling
  `stat /e2e-watch-conf-1776958144182171000/conflict-watch.txt` through the
  derived shared-root canonical drive, but the read kept failing with
  `resolve item path ... list children for segment ... graph: HTTP 404`
  against `GET /drives/0123456789abcd01/items/0123456789ABCD01!invented009xxxxxxxxxxxxxxxxxxxxxx/children?$top=200`
  until the 3-minute poll budget expired. A focused rerun of
  `go test -tags='e2e e2e_full' -run '^TestE2E_SyncWatch_ConflictDuringWatch$' -count=1 -v ./e2e/...`
  passed immediately after the shared-root read pollers were taught to
  re-establish `ls /` on that exact failure family.
Resolution / mitigation: `graph.Client.CreateUploadSession()` now owns a
bounded retry for the exact fresh-parent `404 itemNotFound` case, and flows
that already know the authoritative remote `itemID` avoid parent-route create
paths entirely by overwriting via item ID instead. When a small-file create has
already seen the initial simple-upload `404`, the graph boundary now replays
that original simple upload under a second, slightly longer bounded
create-convergence policy after the session path still exhausts on exact
`itemNotFound`. Fast E2E fixture helpers that are only seeding unrelated tests
now retry the whole fixture `put` when that command hits either the documented
fresh-parent create exhaustion signatures or the bounded
`resolving parent ... remote path not yet visible` variant, so the suite does
not tie unrelated assertions to one specific command window being the moment
Graph finally converges. Sync execution now also waits for the already-known
parent path to become readable before it spends dependent remote folder-create
or new-file upload routes under that parent, so one sync pass does not race a
freshly created parent item ID into the same documented Graph lag family.
Isolated shared-root fixture setup now also waits for `ls /` under the derived
shared-root drive before handing that root to upload-only or watch tests, so
those tests no longer assume owner-drive path visibility proves the shared-root
children route is ready. Shared-root remote-read helpers now re-establish the
same `ls /` boundary before and after known exact-path `stat`, `get`, or
equivalent CLI read-poller `404` failures, so later sync assertions do not
treat this documented route-lag family as a product regression once the
shared-root drive has already been selected successfully.
Current policy (historical note): new files are no longer created through
`createUploadSession` or a simple upload. `graph.Client.CreateFile` creates
each one by body (`POST /items/{parent}/children`), and it is that request
whose fresh-parent `404 itemNotFound` is retried, as quirk
`create-in-new-folder` (`graph.QuirkCreateInNewFolder`) with
`retry.FreshParentPolicy()`.
Promoted docs: [graph-api-quirks.md#recently-created-parent-folders-can-lag-child-routes](graph-api-quirks.md#recently-created-parent-folders-can-lag-child-routes), [system.md](../design/system.md), [graph-client.md](../design/graph-client.md), [drive-transfers.md](../design/drive-transfers.md), [sync-execution.md](../design/sync-execution.md)

## LI-20260405-08: Delete-by-ID returned `404 itemNotFound` after successful path lookup

First seen: 2026-04-05
Last seen: 2026-04-12
Area: `e2e_full`, CLI `rm`, forced-overwrite cleanup
Suite / test: `go test -tags='e2e e2e_full' ./e2e -run '^TestE2E_EdgeCases$|^TestE2E_Sync_BidirectionalMerge$'`; later isolated `TestE2E_Sync_DeleteSafetyThreshold` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: Graph can agree that a path exists and then immediately reject the
delete for the resolved item ID with `404 itemNotFound`. Later live coverage
showed the same delete-convergence family can also hit the initial exact path
lookup during repeated sibling deletes, so a one-shot resolve-plus-delete flow
was not trustworthy enough for path-authoritative CLI delete intent.
Evidence:
- Local `go test -tags='e2e e2e_full' ./e2e -run '^TestE2E_EdgeCases$|^TestE2E_Sync_BidirectionalMerge$'`
  on April 5, 2026 resolved
  `/onedrive-go-e2e-edge-1775450932112095000/concurrent-1.txt` successfully by
  path during cleanup.
- The immediate `DELETE /drives/0123456789abcd01/items/0123456789ABCD01!invented010xxxxxxxxxxxxxxxxxxxxxx`
  still returned HTTP 404 `itemNotFound` with request ID
  `335ea56d-e3a9-4d2f-8b4c-742da9088eec`.
- On April 7, 2026, the isolated repro for `TestE2E_Sync_DeleteSafetyThreshold`
  extended the same family: after repeated sibling deletes, the initial exact
  path lookup for `file-10.txt` returned `404 itemNotFound` even though the
  file had been created successfully earlier in the same run.
- On April 9, 2026 local `go run ./cmd/devtool verify default` hit the same
  delete-intent family in `TestE2E_RoundTrip/rm_subfolder`: the exact target
  path `/onedrive-go-e2e-1775721721283528000/subfolder` returned `404
  itemNotFound`, and the first fallback `GET
  /root:/onedrive-go-e2e-1775721721283528000:/children` also returned `404`
  even though the parent subtree had already been used successfully earlier in
  the same round-trip. The failing request IDs were
  `b98e08f8-d6ee-43ee-9fc5-29229235a489` for the exact target path and
  `88168b5c-0f40-482e-8512-de77dc1c24e7` for the parent-children route.
Resolution / mitigation: `driveops.Session` now owns delete-specific recovery.
`ResolveDeleteTarget()` falls back from exact path lookup to the parent
collection before declaring a path missing. When that parent-path collection
route is itself in a transient `itemNotFound` gap, delete intent now resolves
the parent folder recursively through ancestor collections and then lists the
parent's children by item ID instead of failing on the first path-shaped
false negative. `DeleteResolvedPath()` / `PermanentDeleteResolvedPath()` still
retry delete intent against the currently resolved target while treating a
now-missing path as success.
Promoted docs: [graph-api-quirks.md#post-mutation-path-reads-can-lag-successful-mkdir-put-mv-and-sync-created-writes](graph-api-quirks.md#post-mutation-path-reads-can-lag-successful-mkdir-put-mv-and-sync-created-writes), [drive-transfers.md](../design/drive-transfers.md)

## LI-20260405-07: Destination path stayed unreadable after successful mutation

First seen: 2026-04-05
Last seen: 2026-05-01
Area: `e2e_full`, CLI mutation follow-on path reads
Suite / test: `verify e2e-full`, `TestE2E_Sync_EditEditConflict_ResolveKeepRemote`; later `TestE2E_Sync_BidirectionalMerge`, `TestE2E_Resolve_Both_PreservesConflictCopy`, local `verify default` scoped-sync fixture setup, and `TestE2E_RoundTrip/rm_permanent` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: Graph can acknowledge a successful metadata-changing mutation and
still return `404 itemNotFound` on the immediate follow-on path read for the
destination. The same convergence family later also affected parent-path reads
that `put` depended on before uploading a child.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 5, 2026 completed
  `put /e2e-sync-ee-1775448127403708000/conflict-file.txt` during
  `TestE2E_Sync_EditEditConflict_ResolveKeepRemote`.
- The immediate follow-on
  `stat /e2e-sync-ee-1775448127403708000/conflict-file.txt` kept returning HTTP
  404 `itemNotFound` with request ID
  `0d76a7d9-c2b4-4eec-acd2-de29e5aec5c7` until the test's 30-second poll window
  expired.
- The same day, `TestE2E_Sync_BidirectionalMerge` exhausted the older
  six-step visibility schedule with 7 consecutive `GET by path = 404
  itemNotFound` responses after a successful `put
  /e2e-sync-bidi-1775450238168612000/data/info.txt`, which led to the added
  final `16s` visibility step.
- Local `go run ./cmd/devtool verify default` on April 8, 2026 failed
  `TestE2E_Sync_DriveRemoveAndReAdd` after `sync --upload-only --force`
  completed successfully and its own executor visibility probe read
  `file1.txt` via path, but follow-on CLI `stat
  /e2e-sync-readd-1775668702253491000/file1.txt` still returned repeated
  `404 itemNotFound` for more than 30 seconds. Request IDs from that run
  included `f8bcdbf0-4d3a-4308-8641-2eae31d32728`,
  `001ccaad-0943-41d4-bc46-c2f33cea05c7`,
  `393649c4-9a53-45e9-9dcd-bd9d4689adbe`, and
  `f91e7f3b-24ea-4f62-b985-3a513002e2e8`.
- Later the same day, another local `go run ./cmd/devtool verify default`
  failed the same test one step later in the scenario: after drive remove and
  re-add, `sync --upload-only --force` completed but follow-on CLI `stat
  /e2e-sync-readd-1775673996862622000/file2.txt` still returned repeated
  `404 itemNotFound` for more than 2 minutes, and the cleanup `rm -r
  /e2e-sync-readd-1775673996862622000` also observed the parent path as
  missing. Request IDs from that run included
  `718c9dc3-5bd6-41c3-a6ac-f8ef4dee49f5`,
  `71f924c5-2675-4d03-b207-70426adcb3c2`,
  `9b7a6bc5-213d-4c26-bb49-951571a0b809`, and
  `b2f572f0-161d-4363-a45a-4550ba093a28`. An immediate isolated rerun of
  `TestE2E_Sync_DriveRemoveAndReAdd` passed in 13.49s, which points to the
  same transient Graph propagation family rather than a deterministic product
  regression in the refactor under test.
- A later April 8, 2026 `go run ./cmd/devtool verify default` hit the same
  broader visibility family in `TestE2E_RoundTrip/rm_subfolder`: `rm -r
  /onedrive-go-e2e-1775674310493677000/subfolder` deleted the child folder, but
  the follow-on parent visibility confirmation kept reading the parent path
  `/onedrive-go-e2e-1775674310493677000` as `404 itemNotFound` for more than
  30 seconds and eventually failed with `remote path not yet visible`. The run
  also saw the initial child DELETE return `404` before the by-path read proved
  the child was gone. Representative request IDs from that run included
  `b7fd7590-1fa2-440c-93ff-6e437e84f1ef`,
  `6006d2b2-c23e-451f-867a-0548d72e93d1`,
  `d3f4aee6-6ccc-4b87-8c44-2cddcefccdca`, and
  `333e6384-ec68-4812-b48d-44da956a029d`. An immediate isolated rerun of
  `TestE2E_RoundTrip` passed in 30.35s, again pointing to transient Graph
  visibility lag rather than a deterministic regression in the branch under
  test.
- Another April 8, 2026 `go run ./cmd/devtool verify default` reproduced the
  same family one increment later in `TestE2E_RoundTrip`: after `rm
  /onedrive-go-e2e-1775674751903651000/test.txt` returned success, every
  follow-on by-path read of the still-existing parent
  `/onedrive-go-e2e-1775674751903651000` returned `404 itemNotFound` for more
  than 30 seconds, which then cascaded into `rm_subfolder` and `rm_permanent`
  failures because the root folder never reconverged for subsequent commands.
  Representative request IDs from that run included
  `71dd8282-dc1f-4270-b87b-4da16e664cdc`,
  `cff44bae-7863-4a8b-b345-6d85ace95cd8`,
  `73104aa2-ef31-4543-945d-d05506521ed2`, and
  `9eee346a-951e-48b9-8484-da811a59c4dd`.
- On April 7, 2026, `TestE2E_Resolve_Both_PreservesConflictCopy` hit the same broader
  family earlier in the flow when a freshly visible parent path still returned
  `404 itemNotFound` to the next `put`, which is tracked separately in
  `LI-20260407-01`.
- On April 8, 2026 local `go run ./cmd/devtool verify e2e-full --classify-live-quirks`
  failed `TestE2E_Sync_DriveRemoveAndReAdd` after a successful
  `sync --upload-only --force` because the test still used the generic
  30-second stat poll for `/e2e-sync-readd-1775675752503071000/file1.txt`.
  Repeated `stat` reads kept returning HTTP 404 `itemNotFound` with request IDs
  `0b005d4f-c866-45b4-be1e-acb6d28b6cb2`,
  `6b60ec38-202b-4108-8487-e877fa6794d3`, and
  `d7c1d501-09df-4629-ae2c-03c12d1276a0` before the short harness timeout
  expired.
- On April 9, 2026 local `go run ./cmd/devtool verify default` hit the same
  family again in `TestE2E_Sync_DriveRemoveAndReAdd`, this time after the
  harness had already been widened to the shared 2-minute write-visibility
  helper. The underlying product claim for that test was durable state reuse
  across drive removal and re-add, but the harness was still asserting a
  stronger cross-command remote path readability guarantee by polling `stat
  /e2e-sync-readd-1775720725721617000/file1.txt` until timeout. The final
  request ID on the last failing `stat` was `c61afc1d-20ce-488c-8d3e-8b4bc037cb6f`.
- The same April 9, 2026 `go run ./cmd/devtool verify default` run then hit
  the same family one test earlier in `TestE2E_Sync_UploadOnly`: the sync pass
  itself succeeded, but the harness still treated `stat
  /e2e-sync-up-1775721401287802000/upload-test.txt` as the proof of success
  and timed out waiting for a follow-on by-path read that the product does not
  promise. The final request ID on the last failing `stat` was
  `fe8a7c70-ab69-44ed-9be3-c2ff83b05684`.
- On April 10, 2026 local `go run ./cmd/devtool verify default` reproduced the
  same family again in `TestE2E_RoundTrip/rm_permanent`, but this time the log
  proved the `put` command had already crossed its own visibility boundary:
  `put /onedrive-go-e2e-1775871160938777000/perm-test.txt` ended with a
  successful exact-path `GET .../root:/onedrive-go-e2e-1775871160938777000/perm-test.txt: = 200`
  and then the harness's separate follow-on `stat` on the same path kept
  returning `404 itemNotFound` for more than two minutes. Representative
  request IDs from that recurrence included `105db850-9f4d-41a6-8a60-cad58732c009`
  for the product-owned success read, followed by repeated harness failures
  such as `75777728-d7e4-4172-91ef-5a183c209999`,
  `a172eda8-3091-43e3-a20c-d355f14e93c8`, and
  `9ad0757a-d809-46cb-ae4f-cbff943f1bcf`.
- The same family recurred again later on April 10, 2026 during another local
  `go run ./cmd/devtool verify default`, this time one substep earlier in
  `TestE2E_RoundTrip/put`. The `put /onedrive-go-e2e-1775884436088088000/test.txt`
  command had already succeeded, but the harness's extra follow-on exact-path
  `stat /onedrive-go-e2e-1775884436088088000/test.txt` still timed out under
  the shared two-minute write-visibility window with final request ID
  `b5a70314-3791-4118-bc31-697c6af18177`, before later round-trip substeps even
  got a chance to run. That proved the `put` subtest was still asserting a
  stronger second read-after-write guarantee than the product command itself.
- On April 9, 2026 local `go run ./cmd/devtool verify default` reproduced the
  same family twice in sync-scope fixture setup. First,
  `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile` uploaded
  `/e2e-sync-scope-file-1775720244168811000/docs/other.txt`, but the
  follow-on exact-path `stat` still timed out under the 2-minute
  remote-write visibility window. Then
  `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload` hit the
  inverse read-model lag: exact-path lookup for
  `/e2e-sync-marker-1775721144409607000` had already succeeded after `mkdir`,
  but repeated `ls /e2e-sync-marker-1775721144409607000` still returned 404
  while the child-folder setup was trying to prove `blocked` visibility.
- The same April 9, 2026 `go run ./cmd/devtool verify default` run also hit
  the product boundary directly in fast E2E `TestE2E_RoundTrip/rm_permanent`.
  Earlier substeps in that same round-trip had already created, listed, and
  partially cleaned up `/onedrive-go-e2e-1775753944282690000`, but the later
  `put /onedrive-go-e2e-1775753944282690000/perm-test.txt` still exhausted the
  older `WaitPathVisible()` budget resolving parent
  `/onedrive-go-e2e-1775753944282690000`. Representative late request IDs from
  that failing run were exact-path `54cd8b32-1efd-4927-8583-faa972d45e7a` and
  root-children `38ebde5b-9ff5-487a-89db-45b85f704e4b`.
- GitHub Actions PR `#456` `e2e` run on April 10, 2026 hit the same broader
  family in `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload`:
  after `mkdir /e2e-sync-marker-1775870853588831314` had already produced a
  readable parent item ID
  `0123456789ABCD00!invented011xxxxxxxxxxxxxxxxxxxxxx`, the immediate child
  create `POST /drives/0123456789abcd00/items/0123456789ABCD00!invented011xxxxxxxxxxxxxxxxxxxxxx/children`
  still returned `404 itemNotFound` with request ID
  `c98813fc-6726-4d1f-ad89-a8a7da8522b3`. Cleanup immediately afterward also
  saw `/e2e-sync-marker-1775870853588831314` as missing by exact path with
  request ID `aa7dda79-1cad-4129-b6a6-6c1f37ad75bd`, even though the earlier
  setup had already used the same parent successfully. That extends the same
  post-mutation visibility family from follow-on read lag to immediate
  follow-on child-create instability.
- On April 12, 2026 local `go run ./cmd/devtool verify default` hit the same
  family earlier in `TestE2E_RoundTrip`: `mkdir
  /onedrive-go-e2e-1776012180531584000/subfolder` and the follow-on
  `put /onedrive-go-e2e-1776012180531584000/test.txt` both reported success,
  but the later round-trip assertions never regained a readable parent path.
  Repeated `ls /onedrive-go-e2e-1776012180531584000` and
  `stat /onedrive-go-e2e-1776012180531584000/test.txt` calls kept returning
  `404 itemNotFound` for more than two minutes, and later cleanup still saw
  the same parent as missing while `GET /items/root/children` returned an
  otherwise healthy root listing. Representative request IDs from that run
  included folder-list/read failures `a25ff48e-c887-4568-8a15-d7ba89e989f9`,
  `db5d96ce-646a-434e-b457-ad290b70675b`, and
  `820427af-adb4-4134-83e7-22d87e0c037a`.
- Later on April 12, 2026 another local `go run ./cmd/devtool verify default`
  hit the same family in `TestE2E_FileOps_RmFile`: `put
  /onedrive-go-e2e-rm-file-1776033974888448000/test.txt` had already reported
  success through the shared fixture-seed helper, but the immediate
  follow-on `rm /onedrive-go-e2e-rm-file-1776033974888448000/test.txt` still
  saw `GET .../root:/onedrive-go-e2e-rm-file-1776033974888448000/test.txt: = 404
  itemNotFound`, then `GET .../root:/onedrive-go-e2e-rm-file-1776033974888448000:/children = 404`,
  and finally a healthy root listing that still omitted the freshly written
  folder. Representative request IDs from that recurrence included
  `dedfd276-c419-44a8-b589-8f0b79ba10da`,
  `90d90008-00f9-47f7-bec4-aff991088c22`,
  `aa642558-d6d9-40c6-b50b-d61301f0cf37`, and
  `dd6863d6-e576-42dd-84ba-901a9808143f`.
- On April 22, 2026 local `go run ./cmd/devtool verify default` hit the same
  product-owned convergence boundary directly in `TestE2E_FileOpsSmokeCRUD`.
  `mkdir /onedrive-go-e2e-smoke-1776877833458381000` succeeded, the follow-on
  `put .../smoke.txt` uploaded 20 bytes successfully, but the command's own
  visibility confirmation still spent its full bounded window getting exact-path
  `404 itemNotFound`, parent-children `404 itemNotFound`, and root listings that
  omitted the freshly created folder before surfacing `confirming upload
  visibility: remote path not yet visible`.
  Representative request IDs from that recurrence included exact-path failures
  `fdaecb9a-9953-4b3e-980f-dd708cffb493`,
  `cdbc5e66-dfaf-4e23-8e9c-9486b5f032e1`, and
  `cc69ae76-1e24-4921-bbf8-a609cfcad950`, paired with parent-route failures
  `832c6052-c6e7-4f60-b1f4-ffb484bbf131`,
  `b703b405-d8cd-4ae1-bcf3-a0508f769b7a`, and
  `c3861e06-fd8f-419c-91e4-160eb909ffbb`.
Resolution / mitigation: CLI mutation flows now treat destination visibility as
a bounded driveops-owned convergence concern. `mkdir`, single-file `put`, and
`mv` wait for the destination path to become readable before reporting success,
and `put` also routes already-expected parent-path reads through the same
bounded visibility gate. Repo-owned E2E sync-upload visibility checks now use
the shared `waitForRemoteWriteVisible()` helper with
`remoteWritePropagationTimeout` instead of the older generic 30-second poll
when they are asserting follow-on remote readability after a successful write.
E2E fixture setup now accepts either exact-path `stat` or parent `ls`
visibility, so setup helpers stop depending on one specific Graph read model
being the first one to converge after a mutation.
The fast file-operation battery no longer chains unrelated assertions through
one long-lived `TestE2E_RoundTrip` folder. At the time it used isolated
`TestE2E_FileOps_*` cases (since collapsed into `TestE2E_FileOpsSmokeCRUD`;
see [Historical test names](#historical-test-names)) with fresh remote folders, so one transient
destination-visibility wobble cannot cascade into later `rm`, `get`, or
`status` assertions that are trying to prove something else.
`rm` now keeps the same bounded parent-read check for
non-root deletes, but once delete intent has already proved the target path is
gone it downgrades a pure `PathNotVisibleError` on that follow-on parent read
to a warning instead of reporting a false delete failure. For
`TestE2E_RoundTrip/rm_permanent`, the harness now uses that same `stat`-or-parent-`ls`
visibility helper before issuing the permanent delete instead of insisting on a
second exact-path `stat` after `put` already reported success. The generic
`TestE2E_RoundTrip/put` subtest now follows the same rule and does not add its
own second exact-path `stat`; later `ls_folder` and `stat` subtests still own
the end-to-end readability assertions for that round-trip. For
the isolated fast file-op delete cases, the harness now waits for the exact
target path to become stat-readable before it uses `rm` / `rm --permanent` as
the next assertion step, so the delete command no longer doubles as the first
exact-path visibility probe after a softened fixture seed. For
`TestE2E_Sync_DriveRemoveAndReAdd`, the harness now asserts the thing the test
actually claims: the durable `baseline` rows survive config removal and are
reused after drive re-add. It no longer treats follow-on remote path
readability as the proof for that state-preservation contract. The same rule
now applies to `TestE2E_Sync_UploadOnly`: immediate success is proven through
the durable baseline row written by the sync outcome boundary, not by a
separate follow-on remote `stat`. After the April 9 recurring `rm_permanent`
repro proved the product boundary itself could still exhaust too early,
`PathVisibilityPolicy()` was widened to keep its deterministic `32s` cap for
three capped sleeps, which yields about `95.75s` of deterministic wait before
request overhead and roughly a two-minute wall-clock budget before surfacing
`ErrPathNotVisible`.
Promoted docs: [graph-api-quirks.md#post-mutation-path-reads-can-lag-successful-mkdir-put-mv-and-sync-created-writes](graph-api-quirks.md#post-mutation-path-reads-can-lag-successful-mkdir-put-mv-and-sync-created-writes), [drive-transfers.md](../design/drive-transfers.md), [cli.md](../design/cli.md)

## LI-20260407-04: Shared-file preflight assumed only one configured recipient could open the raw link

First seen: 2026-04-07
Last seen: 2026-04-07
Area: fast E2E, shared-file fixture preflight
Suite / test: local `go run ./cmd/devtool verify default`, `TestE2E_FixturePreflight_Fast`
Classification: test bug
Status: fixed
Recurring: no
Summary: The shared-file fixture resolver still assumed the raw shared link had
exactly one configured recipient account. On April 7, 2026, the live fixture
could be opened by two configured accounts, both resolving to the same remote
file identity. The product behavior was fine; the fast preflight failed only
because the harness encoded stale one-recipient lore.
Evidence:
- Local `go run ./cmd/devtool verify default` on April 7, 2026 failed
  `TestE2E_FixturePreflight_Fast` with
  `shared-file fixture should resolve to exactly one configured recipient account, got 2 matches`.
- The failure came from `discoverSharedFileFixture()` after both configured
  recipient candidates succeeded against the same raw link; no product command
  under test had failed yet.
Resolution / mitigation: Shared-file fixture resolution is now identity-based.
The harness accepts multiple configured recipients when they all resolve to the
same remote drive/item identity, prefers a unique listing-backed match when one
exists, and otherwise chooses a stable candidate deterministically instead of
failing the suite on recipient-slot assumptions.
Promoted docs: [system.md](../design/system.md)

## LI-20260407-03: Exact delete-target path lookup lagged parent listing during repeated sibling deletes

First seen: 2026-04-07
Last seen: 2026-04-07
Area: `e2e_full`, CLI `rm`, delete-safety setup
Suite / test: local isolated repro of `TestE2E_Sync_DeleteSafetyThreshold` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: fixed
Recurring: no
Summary: During repeated sibling deletes, Graph could return `404 itemNotFound`
for the exact path lookup of a still-existing child before the delete route was
even attempted. The product already treated delete-by-ID `404`s as a
path-convergence problem, but the same test proved the path lookup itself could
lie too. For a path-authoritative delete intent, one-shot `GET by path` was not
trustworthy enough to decide the file was already gone.
Evidence:
- The local isolated repro on April 7, 2026 first created
  `/e2e-sync-bigdel-1775633571947871000/file-10.txt`, then later failed while
  running `rm /e2e-sync-bigdel-1775633571947871000/file-10.txt` during the
  remote setup loop.
- The failing command died in the initial resolve step with
  `resolving "/e2e-sync-bigdel-1775633571947871000/file-10.txt": graph: HTTP 404`
  after earlier sibling deletes had already succeeded for `file-01.txt`
  through `file-09.txt`.
- [graph-api-quirks.md](graph-api-quirks.md) already documented the adjacent
  delete-by-ID `404 itemNotFound` family; this incident extended the same live
  consistency gap to the exact path route used before deletion starts.
Resolution / mitigation: `driveops.Session` now owns a delete-specific
`ResolveDeleteTarget()` helper. It falls back from exact path `itemNotFound` to
the parent collection before declaring the target missing, and
`DeleteResolvedPath()` / `PermanentDeleteResolvedPath()` reuse that helper
during delete retry reconciliation. CLI `rm` now resolves its initial delete
target through that same driveops helper instead of a one-shot `ResolveItem()`.
Promoted docs: [drive-transfers.md](../design/drive-transfers.md), [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260407-02: Keep-local conflict resolution used parent-route upload despite known item identity

First seen: 2026-04-07
Last seen: 2026-04-07
Area: `e2e_full`, conflict resolution, upload execution
Suite / test: `verify e2e-full`, `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal` (historical test names; see [Historical test names](#historical-test-names))
Classification: product bug
Status: fixed
Recurring: no
Summary: A full-suite keep-local resolution proved that sync upload execution still recreated files through the parent-path upload route even when the conflict record already carried the authoritative remote `itemID`. During the live run, the small-file overwrite first hit the simple-upload `404` fallback and then exhausted the parent-based `createUploadSession` retry budget on the same folder. The Graph inconsistency was already known, but the executor widened its exposure by ignoring the narrower item-ID overwrite route it already had available.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 7, 2026 failed in `TestE2E_Sync_CreateCreateConflict_ResolveKeepLocal` while resolving `e2e-sync-cc-1775631264479623000/collision.txt` with the legacy keep-local conflict command.
- The child CLI log showed that legacy keep-local flow restoring the conflict copy, then attempting a parent-path simple upload followed by repeated `POST /drives/0123456789abcd01/items/0123456789ABCD01!invented012xxxxxxxxxxxxxxxxxxxxxx:/collision.txt:/createUploadSession` failures ending with request ID `9dce082f-97ae-4f6c-9cc2-69b650dcf4c1`.
- [graph-api-quirks.md](graph-api-quirks.md) already documented the broader fresh-parent `createUploadSession` `404 itemNotFound` family; this incident showed the executor still depended on that family in an overwrite flow that already had stable remote item identity.
Resolution / mitigation: `ExecuteUpload` now overwrites by item ID whenever the action carries a non-empty `ItemID`, using parent-path upload only for true create flows with no remote identity yet. The legacy keep-local flow therefore restored the local conflict copy and then overwrote the known remote item directly instead of recreating it through the parent route.
Promoted docs: [drive-transfers.md](../design/drive-transfers.md), [sync-execution.md](../design/sync-execution.md), [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260407-01: Follow-on `put` lost a freshly visible parent path

First seen: 2026-04-07
Last seen: 2026-04-09
Area: `e2e_full`, CLI `put`, conflict setup
Suite / test: `verify e2e-full`, `TestE2E_Resolve_Both_PreservesConflictCopy` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: fixed
Recurring: yes
Summary: A full-suite conflict setup proved that a parent folder could be visible to one command and still fail the immediate next command's parent-path resolution. The test helper confirmed the folder path before starting the remote edit step, but the subsequent CLI `put` still died resolving the same parent path with `404 itemNotFound` instead of treating it as a bounded visibility-convergence gap.
Evidence:
- Local `go run ./cmd/devtool verify e2e-full` on April 7, 2026 failed in `TestE2E_Resolve_Both_PreservesConflictCopy` while uploading `/e2e-cli-keepboth-1775630146992732000/both.txt`.
- The child CLI log showed `GET /me` first stalling to a transient `504`, then succeeding on retry, followed by `GET /drives/0123456789abcd01/root:/e2e-cli-keepboth-1775630146992732000:` returning `404 itemNotFound` with request ID `55b3980f-1c7c-4465-b09f-6683a0771f08`.
- [graph-api-quirks.md](graph-api-quirks.md) already records the broader path-visibility lag family for adjacent `mkdir` / `put` / `mv` flows; this incident showed the same family could hit pre-upload parent resolution too.
- Local `go run ./cmd/devtool verify default` on April 8, 2026 hit the same family in fast E2E `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile`: after `mkdir /.../docs` succeeded, the harness still timed out polling `stat /.../docs` before the follow-on helper-driven `put`, even though the product `put` command already owns parent convergence through `WaitPathVisible()`.
- Local `go run ./cmd/devtool verify default` on April 9, 2026 hit the same
  family one step later in that same fast E2E legacy path-narrowing setup: the second
  `put /e2e-sync-scope-file-1775722231752954000/docs/other.txt` still failed
  resolving parent `/.../docs` even after `WaitPathVisible()`, because the
  exact parent path kept returning `404 itemNotFound` and the old visibility
  gate did not yet confirm the parent by exact-name ancestor listing. The
  final request ID on the last failing parent lookup was
  `264a05bf-5833-4592-9f73-3e4d5c2293df`.
- Local `go run ./cmd/devtool verify e2e-full` on April 10, 2026 hit the same
  family in `TestE2E_EdgeCases`: after `mkdir /onedrive-go-e2e-edge-...`
  succeeded and earlier subtests had already used that folder, later `put`
  calls for `spaces_in_filename` and `concurrent_uploads` still exhausted the
  parent-visibility budget because the long-lived shared parent folder kept
  flapping out of the path/listing read model.
- Local `go run ./cmd/devtool verify e2e-full` on April 10, 2026 later hit the
  same family again in `TestE2E_Status_JSON_ConflictDetails` and
  `TestE2E_Status_History_ShowsResolvedStrategies`: the tests treated a
  completed `sync --upload-only` as proof that the freshly uploaded remote file
  path was ready for immediate direct `put` edits, but the next remote edit
  still occasionally failed resolving `/e2e-cli-.../*.txt` through the shared
  path model.
Resolution / mitigation: CLI `put` and folder upload bootstrap now resolve the parent path through `driveops.MountSession.WaitPathVisible()` instead of one-shot `ResolveItem()`. That visibility boundary now confirms settling paths through exact-name parent/ancestor listing when the direct path route still lies with `itemNotFound`, instead of trusting only repeated exact-path retries. The E2E upload helper no longer tries to prove fresh-parent stability in a separate preflight command before invoking `put`; it now relies on the product command's owned convergence boundary and waits only for the uploaded child path afterward. The full-suite edge-case E2E no longer shares one long-lived remote parent folder across independent subtests; each subtest now gets its own fresh remote folder so the test stays focused on file-name/upload behavior instead of incidental parent-path flapping over minutes of unrelated activity. The status/conflict E2Es now also wait for the upload-only baseline file path itself to become remotely visible before starting direct remote edits, so they no longer assume that sync completion alone means the next raw REST mutation can resolve the same path immediately. The repo-owned quirk summary now mirrors that split explicitly: fixture `put` retry classification records only command-window parent-create and parent-resolution lag, while the follow-on readiness wait owns `post_mutation_destination_visibility_lag`.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md), [drive-transfers.md](../design/drive-transfers.md)

## LI-20260406-01: Personal scoped delta not ready after path resolution

First seen: 2026-04-06
Last seen: 2026-04-06
Area: fast-e2e, sync scope bootstrap
Suite / test: `e2e`, `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: fixed
Recurring: no
Summary: A newly created folder in a personal drive could resolve successfully by path, but the immediate first folder-scoped delta request for that same folder still returned `404 itemNotFound`. This caused legacy path-narrowing bootstrap to fail even though the configured folder was real and readable.
Evidence:
- [graph-api-quirks.md](graph-api-quirks.md) documents the folder-scoped delta readiness lag and dates it to the fast E2E lane on April 6, 2026.
- The original live investigation showed that a newly created personal-drive scope could resolve successfully by path while the first folder-scoped delta call for that same scope still returned transient `404 itemNotFound`, which is why the long-term fix falls back to recursive enumeration for that scope instead of trusting immediate folder-scoped delta readiness.
- Merged fix: `74da628` (`fix: replay crash recovery in one-shot sync (#420)`), which included the scoped-delta fallback.
Resolution / mitigation: the old primary-scope path-narrowing observation now mirrored scoped-root behavior and fell back to recursive enumeration when folder-scoped delta was temporarily unavailable for the already-resolved scope. This note is historical because path-narrowing inside a drive has since been removed.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260405-05: One-shot crash recovery left durable work unreplayed

First seen: 2026-04-05
Last seen: 2026-04-05
Area: fast-e2e, sync recovery
Suite / test: `e2e`, `TestE2E_Sync_ReconcilesDurableRemoteMirrorTruthWithoutFreshDelta`
Classification: product bug
Status: fixed
Recurring: no
Summary: A live recovery investigation showed that one-shot sync had tied durable remote observation too closely to in-progress execution lanes. Once the delta token advanced, later runs could lose the ability to settle already-observed remote drift unless that work was restated through synthetic queue-style bridge rows.
Evidence:
- The original live recovery investigation exposed that replay depended on queue-style `remote_state` lifecycle rather than durable remote truth plus baseline reconciliation, which made one-shot recovery brittle and over-coupled to startup lane repair.
- Merged fix: `74da628` (`fix: replay crash recovery in one-shot sync (#420)`).
Resolution / mitigation: The sync engine now persists remote truth in `remote_state`, observes both sides in every mode, and recomputes reconciliation from `baseline + remote_state + local disk`. Directional runs can therefore defer forbidden-direction work without losing it, and later runs settle already-observed remote drift directly from durable truth instead of from crash-shaped queue lanes.
Promoted docs: [sync-store.md](../design/sync-store.md), [sync-engine.md](../design/sync-engine.md)

## LI-20260405-04: Fast E2E download-only tests assumed delta visibility too early

First seen: 2026-04-05
Last seen: 2026-05-01
Area: fast-e2e, download-only sync
Suite / test: `e2e`, `TestE2E_Sync_DownloadOnly`; later `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile` (historical test names; see [Historical test names](#historical-test-names))
Classification: graph quirk
Status: closed as test
Recurring: yes
Summary: The tests treated direct remote visibility or newly-unblocked remote state as proof that the next incremental download-only sync pass would converge immediately. In live CI that assumption was false: first-pass sync could still lag delta visibility or hit a documented transient download-metadata `404`, even though a later pass converged correctly.
Evidence:
- [sync_e2e_test.go](../../e2e/sync_e2e_test.go#L340) now explicitly waits for the local synced file after delta catches up.
- Historical `e2e/sync_scope_e2e_test.go` coverage, now merged into
  [sync_e2e_test.go](../../e2e/sync_e2e_test.go), used the same
  eventual-convergence helper for the legacy exact-file path-narrowing
  download coverage.
- [graph-api-quirks.md](graph-api-quirks.md) already documents delta endpoint consistency lag as a live behavior.
- Merged fix chain is included in `74da628` after the earlier test hardening commit on the same PR line.
- April 7, 2026 local `go run ./cmd/devtool verify default` reproduced the same symptom once in the fast E2E lane, while an immediate targeted rerun of `go test -tags=e2e ./e2e -run '^TestE2E_Sync_DownloadOnly$' -count=1` passed, consistent with intermittent delta visibility lag rather than a deterministic product regression.
- April 8, 2026 local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` hit the same family in the classified fast-E2E pre-pass, and the targeted rerun passed immediately, confirming the scheduled/manual rerun path is now correctly scoped to this exact recurrence.
- April 9, 2026 local `go run ./cmd/devtool verify default` reproduced the same family in `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile`: direct `stat` calls showed `/e2e-sync-scope-file-.../docs/report.txt` and `/other.txt` as visible, but the immediate `sync --download-only --force` pass still saw `No changes detected` because the incremental scoped observation had not caught up yet.
- April 9, 2026 the same local `go run ./cmd/devtool verify default` later hit `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload`: after removing `.odignore`, the immediate `sync --download-only --force` pass planned the download but the worker hit the documented transient item-by-ID download-metadata `404` family for `secret.txt`. A later sync pass was sufficient to converge, so the test's first-pass assumption was too strict.
- April 10, 2026 local `go run ./cmd/devtool verify default` reproduced the
  same family again in
  `TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile`: after
  `mkdir /e2e-sync-scope-file-1775867945012522000/docs` and the helper-driven
  `put` steps completed, the eventual-convergence loop still timed out once
  because the immediate `sync --download-only --force` pass saw `No changes
  detected` while `GET /root:/.../docs/report.txt`, `GET /root:/.../docs`, and
  `GET /root:/...` all still returned `404 itemNotFound`. The delta page later
  returned only unrelated root items and one embedded shared-folder link item, with no events for the
  fresh scoped subtree.
- An immediate isolated rerun on April 10, 2026 passed:
  `go test -tags=e2e ./e2e -run TestE2E_Sync_SyncPathsExactFileDownloadsOnlySelectedRemoteFile -count=1`
  completed successfully in about 21 seconds, which confirmed the same
  intermittent delta-lag family rather than a deterministic product
  regression.
- The same April 10, 2026 `go run ./cmd/devtool verify default` run later hit
  `TestE2E_Sync_IgnoreMarkerRemovalReconcilesBlockedRemoteDownload` again:
  after removing `.odignore`, repeated `sync --download-only` passes kept
  reporting `No changes detected` while the root delta feed still omitted the
  newly unblocked scoped subtree. That test is also a scope-transition case,
  so it now uses the existing 3-minute `remoteScopeTransitionTimeout` instead
  of the shorter 90-second generic sync-convergence budget.
- May 1, 2026 local `go run ./cmd/devtool verify --dod --stage pre-pr`
  reproduced the same family in `TestE2E_Sync_DownloadOnly`: the convergence
  loop timed out after repeated `sync --download-only` runs reported `No
  changes detected` while root delta omitted the freshly created
  `e2e-sync-dl-...` subtree. An immediate isolated rerun of
  `go test -tags=e2e -run '^TestE2E_Sync_DownloadOnly$' -count=1 -v ./e2e/...`
  passed in 35.5 seconds, matching the established intermittent delta-lag
  profile rather than a deterministic product regression.
Resolution / mitigation: The fast E2E tests now wait for the real product outcome, the expected local sync result, instead of assuming the first pass after direct REST visibility or scope unblocking must succeed. Delta-sensitive live sync tests now reuse the same eventual-convergence helper pattern; a failed one is red, nothing reruns it. Those same live waits now emit `timing-summary.json`, so recurring convergence gaps show up as measured windows rather than only as pass/fail noise.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md)

## LI-20260405-03: Websocket watch tests timed websocket assertions before the steady-state subtree was ready

First seen: 2026-04-05
Last seen: 2026-04-24
Area: websocket watch E2E harness
Suite / test: `e2e`, `TestE2E_SyncWatch_WebsocketStartupSmoke`; later `e2e_full`, `TestE2E_SyncWatch_WebsocketRemoteWakeAndRestart`
Classification: test bug
Status: mitigated
Recurring: yes
Summary: The websocket harness originally treated an open socket connection as the readiness boundary, even though the product only starts honoring websocket-specific timing after bootstrap sync drains and the steady-state remote observer comes online. After managed shortcut projections became part of normal watch startup, the same harness family also treated an expected child mount-root polling fallback as if the parent drive socket had failed. The original smoke failure, later restart failure, and child mount-root fallback false positive were harness bugs, not websocket transport regressions.
Evidence:
- [socketio_e2e_test.go](../../e2e/socketio_e2e_test.go#L132) now documents the correct remote-observer-first boundary.
- [socketio_helpers_test.go](../../e2e/socketio_helpers_test.go#L87) contains the helper that waits for `observer_started(remote)` before websocket-specific timing.
- Merged fix: `52cef0f` (`fix: close W8 validation audit gaps (#415)`).
- On April 8, 2026 local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` reproduced the same harness gap in `TestE2E_SyncWatch_WebsocketRemoteWakeAndRestart`: after daemon restart, the test waited only for `websocket_connected`, so the first post-restart wake could still be consumed by bootstrap catch-up before the steady-state remote observer was ready.
- On April 8, 2026 a later local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` run still failed the same test even after the remote-observer fix, because the timed assertion also depended on creating the parent folder after daemon startup. The first post-mutation wake could legitimately reflect unrelated live-drive traffic or an incremental delta read that still had not observed the fresh parent subtree.
- On April 22, 2026 local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` still hit the same single-test family once in `full-serial-watch-shared`, timing out after a post-restart `websocket_notification_wake` without local convergence, while an immediate isolated rerun of `go test -tags='e2e e2e_full' -run '^TestE2E_SyncWatch_WebsocketRemoteWakeAndRestart$' -count=1 -v ./e2e/...` passed in about 90 seconds.
- On April 24, 2026 local `go run ./cmd/devtool verify e2e-full` reached `full-serial-watch-shared` and failed `TestE2E_SyncWatch_WebsocketStartupSmoke` because the debug event stream included `websocket_fallback` with note `mount_root` for a transparent managed shortcut child projection. The parent primary-root watch was still allowed to connect by socket.io; the child mount-root engine intentionally used polling because websocket watch is not supported for mount-root engines.
Resolution / mitigation: Websocket watch tests now wait for `observer_started(remote)` before starting websocket-specific timing on both initial startup and daemon restart paths, and the long full-suite wake/restart test seeds its remote subtree before daemon startup so the timed websocket assertion only covers steady-state remote file creation inside an already materialized subtree. The startup smoke helper now ignores `websocket_fallback` events whose note is `mount_root` because those belong to managed child mount-root projections, while endpoint, connect, or primary-root fallback failures still fail the test. Because the same isolated recurrence can still appear intermittently in scheduled/manual full-suite runs, `devtool verify e2e-full --classify-live-quirks` now reruns exactly `TestE2E_SyncWatch_WebsocketRemoteWakeAndRestart` once when it is the sole failure in `full-serial-watch-shared`; repeated or different failures remain red.
Promoted docs: [system.md](../design/system.md)

## LI-20260405-02: Stale root-level E2E artifacts inflated bootstrap and polluted live drives

First seen: 2026-04-05
Last seen: 2026-04-05
Area: fast-e2e, suite hygiene
Suite / test: `e2e` suite startup / fixture preflight
Classification: test bug
Status: fixed
Recurring: yes
Summary: Failed or interrupted live E2E runs left disposable `e2e-*` and `onedrive-go-e2e*` folders behind in the test drives. That cruft accumulated at drive root, polluted the test accounts, and made later bootstrap scans appear much slower than the fresh-suite case.
Evidence:
- [e2e_test.go](../../e2e/e2e_test.go#L22) defines the disposable artifact prefixes.
- [e2e_test.go](../../e2e/e2e_test.go#L95) now performs suite startup scrub against those root-level prefixes before the fast live battery begins.
- Merged fix: `52cef0f` (`fix: close W8 validation audit gaps (#415)`).
Resolution / mitigation: The live E2E suite now pre-scrubs only known disposable root-level artifacts and surfaces remote cleanup failures instead of silently ignoring them.
Promoted docs: [system.md](../design/system.md)

## LI-20260403-01: Live Graph metadata requests stalled before response headers

First seen: 2026-04-03
Last seen: 2026-04-05
Area: e2e_full, integration, metadata transport
Suite / test: scheduled `e2e_full` setup and `internal/graph` integration tests (`TestIntegration_Me`)
Classification: graph quirk
Status: mitigated
Recurring: yes
Summary: Ordinary metadata requests could connect successfully and then stall for tens of seconds before sending response headers. This first showed up in the scheduled full E2E battery during delete-safety setup, then recurred in GitHub Actions integration when a normal `GET /me` call stalled long enough to hit the old 30-second budget.
Evidence:
- [graph-api-quirks.md](graph-api-quirks.md#slowstalled-metadata-response-headers) records the incident family with dates April 3, 2026 and April 5, 2026.
- [internal/graph/integration_test.go](../../internal/graph/integration_test.go#L24) now keeps the live integration timeout above the observed GitHub runner tail latency.
Resolution / mitigation: Runtime policy moved away from client-wide `http.Client.Timeout` for metadata callers and uses connection-level header deadlines instead. The live integration budget was also raised to avoid misclassifying service/header stalls as product regressions.
Promoted docs: [graph-api-quirks.md](graph-api-quirks.md)
