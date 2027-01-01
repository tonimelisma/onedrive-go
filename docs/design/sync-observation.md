# Sync Observation

GOVERNS: internal/sync/internal/syncobserve/admission.go, internal/sync/internal/syncobserve/folder_descent.go, internal/sync/internal/syncobserve/item_converter_log.go, internal/sync/internal/syncobserve/scan_log.go, internal/sync/internal/syncobserve/inotify_linux.go, internal/sync/internal/syncobserve/inotify_other.go, internal/sync/internal/syncobserve/item_converter.go, internal/sync/internal/syncobserve/local_hash_reuse.go, internal/sync/internal/syncobserve/observation_remote_batch.go, internal/sync/internal/syncobserve/observation_root_identity.go, internal/sync/internal/syncobserve/observer_local.go, internal/sync/internal/syncobserve/dir_names.go, internal/sync/internal/syncobserve/observer_local_handlers.go, internal/sync/internal/syncobserve/observer_local_write.go, internal/sync/internal/syncobserve/observer_remote.go, internal/sync/internal/syncobserve/root_watch.go, internal/sync/internal/syncobserve/scanner.go, internal/sync/internal/syncobserve/scanner_collisions.go, internal/sync/internal/syncobserve/scanner_hash.go, internal/sync/internal/syncobserve/full_scan.go, internal/sync/internal/syncobserve/scanner_names.go, internal/sync/internal/syncobserve/scanner_unavailable.go, internal/sync/internal/syncobserve/scanner_hash_cache.go, internal/sync/internal/syncobserve/socketio.go, internal/sync/internal/syncobserve/socketio_conn.go, internal/sync/internal/syncobserve/socketio_protocol.go, internal/sync/internal/syncobserve/scan_walk.go, internal/sync/internal/syncobserve/scan_twins.go, internal/sync/internal/syncobserve/tree_readings.go, internal/sync/internal/syncobserve/observer_local_watch_timing.go, internal/sync/internal/syncobserve/observer_test_seams.go, internal/sync/internal/syncobserve/doc.go, internal/sync/internal/syncobserve/shared_folder_sighting.go

Implements: R-2.1.2, R-2.2.4, R-2.15.2, R-2.15.4, R-2.4.11, R-2.4.12, R-2.4.16, R-2.4.20, R-2.8.8, R-2.8.22, R-2.8.13, R-2.8.14, R-2.8.21, R-2.8.15, R-2.8.16, R-2.8.18, R-2.8.19, R-2.8.20, R-2.11, R-2.12, R-2.13.1, R-2.13.2, R-6.6.17, R-6.7.1, R-6.7.3, R-6.7.5, R-6.7.19, R-6.7.20, R-6.7.21, R-6.7.24, R-6.7.28, R-6.7.29, R-6.2.12, R-6.2.13, R-6.2.14, R-6.2.15, R-2.2.8

## Overview

Observation turns local filesystem changes and Graph delta/enumeration results
into live observation facts. The low-level observers do not write the sync DB
directly. The engine-owned observation orchestration persists the resulting
observation batch as one coherent durable set. `observation_state` owns the
remote cursor and the remote full-refresh cadence; local
watch safety-scan cadence is rebuildable run state. Observation
produces wake signals, dirty path/scope hints, observation findings, direct
local-snapshot rows for `local_state`. What OneDrive itself does to a delta,
a name or a rename is in
[onedrive-sync-behavior.md](../reference/onedrive-sync-behavior.md).

In watch mode, that ownership is explicit: local observers mark the sync folder
as changed (`LocalObserverInputs.Changed`) and send the watch loop their full
scans (`LocalObserverInputs.Scans`), while the watch of OneDrive
emits one `RemoteObservationBatch` value that the watch loop applies durably. No
observer goroutine commits state rows or observation cursors directly. Once the
engine starts applying that batch as durable current truth, failures in local
row commits, remote row commits, cursor commits, or observation-findings
reconciliation are fail-closed for that run/session rather than best-effort
warnings.
Those observer outputs are runtime-owned too: the run owns the local
observation stream, remote-batch stream, observer error stream, and
active-observer count, while the pipeline shell keeps only
the non-runtime dependencies needed by the loop.

The observation stack has four main pieces:

- `RemoteObserver`: Graph delta/enumeration and wake-driven watch polling
- `LocalObserver`: fsnotify-driven watch observation
- `Scanner`: full local walk for one-shot bootstrap and rebuild cases
- `RootWatch`: the one lister of OneDrive in a watch, its polls and its periodic
  full checks, each saved before the next begins (sync-engine.md)

## A Timed-Out Request Is Not A Stop

Every observer loop stops only when its run's context has ended (`RunEnded`),
never because an error has the shape of a cancellation: every transport
timeout carries `context.DeadlineExceeded` while the run goes on. A delta page
whose request timed out is retried by `fetchDeltaPageWithRetry` like any other
transport failure, and a watch poll, a mount-root poll or a Socket.IO
connection that timed out backs off on the run's clock and tries again. A
poll that needs a sign-in is not tried again: it ends the watch and the run with it
(`graph.SignInReason`, R-2.10.45,
`TestRunWatch_ALoginThatEndsWhileNothingChangesEndsTheWatch`). A
failure to hand a poll's batch over ends the remote watch with that failure
while the run goes on, whatever its shape, and is the stop once the run has
ended (R-6.8.29; `TestFullDelta_RetriesATimedOutPageUpToItsPolicy`,
`TestRemoteObserverWatch_BacksOffAfterATimedOutPollInsteadOfStopping`,
`TestWatch_MountRootPollThatTimedOutBacksOffAndPollsAgain`,
`TestSocketIOWakeSource_ReconnectsAfterAConnectionThatTimedOut`,
`TestRemoteObserverWatch_AFailedBatchEndsTheWatchUnlessItsRunEnded`).

## Observer Time Is Engine Clock Time

`LocalObserver` and `RemoteObserver` hold the engine's `SyncClock`, their one
source of time, sleeps, ticks and timers. So does the Socket.IO wake
source: its endpoint refresh deadline, the refresh timer, and its reconnect
backoff sleeps all read one clock (`SocketIOWakeSourceOptions.Clock`). Separate
now and sleep hooks with the refresh timer on wall time would make the refresh
test wait on a real 400 ms timer and fail on a loaded host
(`TestSocketIOWakeSource_RefreshesEndpointBeforeExpiry` advances a manual
clock). No code outside the package sets a field of an observer: what it works
with is given at construction.

## Ownership Contract

- Owns: local and remote change capture, path normalization, sparse-item recovery, and skipped-item reporting
- Does Not Own: planning, retry policy, scope persistence, or user-facing issue interpretation
- Source of Truth: live filesystem state, Graph responses, and read-only synced-state context supplied by the engine
- Allowed Side Effects: rooted filesystem reads, hashing, Graph observation calls, watch registration, and event emission. Hashing takes the observer's context (a test replaces the hash function through `Hooks.HashFile`): the full scan's hash workers start through the observer's clock (`SyncClock.Go`), at most `checkWorkers` at once, so a test that owns the clock owns them, and a cancel stops the phase starting more (`runHashWorkers`, `TestFullScan_HashWorkersStartThroughTheObserverClock`, `TestFullScan_CancelStopsTheHashWorkers`); a safety scan runs on the watch loop's goroutine, so a shutdown must stop a read in progress rather than wait it out (R-6.3.6; `driveops.ComputeQuickXorHashContext`).
- Mutable Runtime Owner: `RemoteObserver`, `LocalObserver` and `Scanner` each own only their own invocation- or run-scoped mutable state, watches, and goroutines. The engine owns lifecycle and composition across those pieces.
- Graph Access: the observers declare the calls they make: `DeltaFetcher` (`observer_remote.go`) and `SocketIOEndpointFetcher` (`socketio.go`). The engine hands its own wider seams over (sync-engine.md, `engine_graph_seams.go`); the fixture clients are pinned to these interfaces in this package's tests.
- Error Boundary: observation surfaces filesystem, watch, and Graph observation failures as observation results and control signals; its own sentinel (`errDescriptorBudget`) is unexported, since no other family branches on it; once the engine starts durably applying an observation batch, observation-finding reconciliation is fail-closed and execution paths do not invent observation-owned durable rows.

## Verified By

| Behavior | Evidence |
| --- | --- |
| Observers are built whole: `NewLocalObserver(LocalObserverInputs)` and `NewRemoteObserver(RemoteObserverInputs)` take every collaborator (clock, hooks, hash cache, filters, protected roots, the change mark, root identity, batch channel, safety-scan cadence, debug sink; fetcher, shortcut topology, expired-delta recovery) and keep their own copies of the slices, so nothing is installed after construction and no goroutine can see a half-built observer. An unset clock is the real clock. | `TestNewLocalObserver_KeepsItsOwnCopyOfItsInputs`, `TestNewRemoteObserver_KeepsItsOwnCopyOfItsInputs`, `TestObservation_OffLoopGoroutinesNeverHoldTheRuntime` |
| The local observer's test seams are one `Hooks` value (`observer_test_seams.go`), passed in `LocalObserverInputs.Hooks` by the engine, which passes its own through; its zero value watches through fsnotify, waits `writeQuiet` for a written file and hashes with QuickXorHash (R-6.10.29). | `TestHooks_ZeroValueIsProduction` |
| A full scan refuses a sync folder that is not the one the state was built from (replaced, an emptied mount point, a re-pointed root symlink) and a sync folder that cannot be read, rather than reading either as deletions; only a look that finds no folder says that it is missing, and a look that fails says why (`CheckSyncRoot`); every engine validates against an expected identity, parent-issued for shortcut children and store-recorded for primary roots. | `TestCheckSyncRoot`, `TestFullScan_ExpectedSyncRootIdentityMismatchReturnsMountRootUnavailable`, `TestRunOnce_EmptiedMountPointPlansNoRemoteDeletes`, `TestEngine_SymlinkedSyncDirRepointedIsRefused`, `TestRunOnce_SyncRootReplacedWhileEngineRunsIsRefused`, `TestFullScan_ASyncFolderThatCannotBeReadStopsTheScan`, `TestNewEngine_RootTokenDecidesOverInode`, `TestRunOnce_RemoteDeleteAfterRebindingInTheSameEngineSucceeds`, `TestWatchObserver_SeesBindingMadeAfterItWasBuilt`, `TestCommitLocalSnapshot_ConcurrentBindsLeaveOneMarker`, `TestValidateExpectedSyncRootIdentity_NamesTheMarkerAndTheWayOut`, `TestMarkRoot_TokenThatDoesNotReadBackIsUnsupported`, `TestNewEngine_RootRecreatedAtSamePathIsRefusedEvenIfInodeIsReused`, `TestNewEngine_UnboundStateWithSyncedItemsIsRefusedUntilRebind`, `TestSameRoot_TokenDecidesWhenRecorded`, `TestSameRoot_BtrfsSubvolumeRootAlsoNeedsDevice`, `TestMarkRoot_FilesystemWithoutXattrsFallsBack`, `TestSameRoot_BirthTimeMustMatchWhenBothSidesKnowOne`, `TestRootIdentity_LinuxBirthTimeIsStatxBtime`, `TestNewEngine_RootWithoutTokenIsRefusedWhenBirthTimeDiffers` |
| Synced paths the scan cannot represent (replaced by a skipped symlink or special file, renamed to an invalid, too-long or excluded name, unstat-able, unreadable) and mounts that sync does not go into are recorded as unavailable truth on the synced path, so nothing is deleted on either side. | `TestHandleFsEvent_ASyncedItemOutOfReachIsFoundByTheScanThatFollows`, `TestRunOnce_SyncedItemsMadeUnrepresentableAreNotDeletedOnline`, `TestFullScan_EntryLstatFailureIsReadBoundaryNotDelete`, `TestFullScan_HashEIOProducesNoUploadAndNoDelete`, `TestAdmitScannedFolder_GoesIntoAMountOnlyWhenItMay`, `TestMountTop_IsEnteredByNoTraversal`, `TestFullScan_ASyncFolderThatIsGoneStopsTheScan` |
| What sync deletes on OneDrive because it is missing here is nowhere in the sync folder. Each delete of a test engine's one-shot sync is held against the disk by the numbers of its files and folders alone (`goneIsNowhere`), which knows nothing of how the scan came to its answer. There may be: another item that is the same file, what is in an ignored folder now that it was not in where sync last found it, what is in a folder that was out of sight already then and still is, and what a new one of its kind took the place of. | `TestGoneIsNowhere_FindsWhatIsHere`, `TestRandomNamesOutOfReach_DeleteNothing`, `TestRandomTwins_DeleteNothing` |
| A disk that is mounted or unmounted in the sync folder, before, after or during a scan, deletes nothing (R-6.2.15): the same histories run on every system with folders put in each other's place, one sync at a time and every other one in a watch, and each once with real mounts, of one of the two kinds; random ones follow. | `TestRunOnce_DisksThatComeAndGoLoseNothing`, `TestWatch_VirtualTime_DisksThatComeAndGoLoseNothing`, `TestRealMounts_ThatComeAndGoLoseNothing`, `TestRealMounts_OneThatComesOrGoesDuringTheScanIsNotDeleted`, `TestRealMounts_FilesOfABindMountOutliveTheUpdate`, `TestRandomDisks_DeleteNothing`, `TestRealMounts_RandomDisksDeleteNothing` |
| A full local scan clears every finding it no longer reports and keeps every one it reports again, an interrupted removal's leftover included; every watch-mode full scan (safety, recovery, and the fallback scan while watching is unavailable) sends its finding set in its snapshot even when it is empty; every issue type a scan reports is a managed type of the local findings batch, checked against the scanner's source; only a regular file under a set-aside name is reported as an interrupted removal (R-6.4.9, R-2.8.21, R-2.8.22). | `TestLocalObservationManagedIssueTypes_ManageEveryTypeALocalScanReports`, `TestSyncStore_ReconcileObservationFindings_InterruptedRemovalLastsAsLongAsTheLeftover`, `TestRunOnce_InterruptedRemovalReportClearsOnceTheLeftoverIsGone`, `TestLocalObserver_RunSafetyScanForwardsAnEmptyFindingSet`, `TestLoop_FallbackScanRecordsAndClearsFindings`, `TestLoop_ASnapshotWhoseLastFindingClearedMarksDirty`, `TestFullScan_OnlyARegularFileIsReportedAsAnInterruptedRemoval` |
| An event is a fact about one path and no statement of what is there: it marks the sync folder as changed and brings the watches of folders up to date, and the full scan that every plan starts with says what changed. So a lone MOVED_FROM, an atomic save, the event of a Unicode-form twin or a misattributed event never deletes a file that is still there. | `TestHandleFsEvent_BothHalvesOfAMoveMarkAChange`, `TestHandleFsEvent_AnExcludedFileMarksNoChange`, `TestWatch_ADeletesRowsGoWithThePlansScan`, `TestWatch_RemovingAUnicodeFormTwinKeepsTheSyncedFilesRow` |
| Whole-drive observation emits normalized observation facts and direct local snapshot rows for `local_state` without writing the sync DB directly, including filesystem identity for files and directories when available. | `TestFullScan_NonexistentSyncRoot_ReturnsError`, `TestFullScan_StoresFilesystemIdentityForFilesAndDirectories`, `TestFullScan_NosyncMarkerIsAnOrdinaryItem`, `TestResolveDebounce_DefaultIsFiveSeconds` |
| Watch-mode local observation sends its full scans, which the run applies to `local_state`; none is lost, and what a watcher error or a failed scan missed is a mark, so the next plan finds it. | `TestLocalObserver_RunSafetyScanSendsTheScan`, `TestLoop_AScanReplacesLocalTruth`, `TestSendScan_WaitsUntilTheRuntimeHasTakenTheOneBefore`, `TestWatch_AFirstScanThatFailsRunsAgainSoon`, `TestScanInstead_AFirstScanThatFailsRunsAgainSoon`, `TestLoop_WithoutAWatcherAScanWaitsUntilTheLastOneIsTaken`, `TestLoop_AFallbackScanThatCouldNotLookIsTriedAgain` |
| Normal drive content observation suppresses embedded shared-folder shortcut placeholders from content events, including Graph items whose local placeholder is not a folder but whose `remoteItem.folder` target is a folder. Parent drive engines convert those placeholders into parent-owned shortcut-root state before publishing child work commands to the control plane. | `TestChangeList_EmitsShortcutFactsAndSuppressesContent`, `TestFullDelta_WhereItemsAre`, `internal/sync/remote_state_mirror_test.go` |
| Mount-root runtimes still support remote observation rooted at their configured remote root. Separately configured shared folders and managed shortcut child mounts use this path when their content root is below the backing drive root. | `internal/sync/engine_phase0_test.go` (`TestBootstrapSync_WithChanges`, `TestBootstrapSync_ReconcilesRemoteDeleteDriftWithoutFreshDelta`), `internal/sync/internal/syncobserve/observer_remote_test.go` |
| A watcher that cannot be created, for whatever reason, or not extended because of an operating-system limit (inotify watches or instances, open files, kernel memory) degrades to periodic full scans with one warning, naming the limit and its fix where it is one; a descriptor-limit failure after startup stops watching so the watcher's descriptors are released (R-2.8.22). | `TestWatchLimit_SaysWhatLiftsIt`, `TestWatchLimit_NamesTheInotifyInstances`, `TestWatch_EMFILEAtTheStartReturnsWatchUnavailable`, `TestWatch_ENOSPCAtTheStartLeavesNoWatch`, `TestWatch_ALimitInADeferredFirstScanEndsTheWatching`, `TestWatch_ALimitInTheFirstScanOfALaterWatchEndsTheWatching`, `TestRunWatch_AWatcherThatCannotBeMadeMeansScans`, `TestRunWatch_ASyncFolderGoneWhileScansRunEndsTheRun`, `TestLoop_AFallbackScanThatCouldNotLookIsTriedAgain`, `TestWatch_NewDirectoryEMFILEStopsWatchingForFallback`, `TestRunWatch_WatchFallbackScansAtOnceThenAtSafetyInterval`, `TestRunWatch_WatchFallbackRetriesTheWatcher` |
| Known-missed local changes (kernel queue overflow, watcher errors) mark the folder as changed and arm one coalesced recovery rescan instead of waiting for the periodic safety scan. | `TestWatch_EventOverflowRunsRecoveryScan`, `TestWatch_RecoveryRequestsCoalesceIntoOneArmedScan`, `TestRecoveryScanDelay_ScalesWithScanDurationAndBacksOffUnderStorm`, `TestCancelRecoveryScan_StaleTimerFiringIsIgnored`, `TestWatch_DirectoryCreatedDuringOverflowIsWatchedAfterRecoveryScan`, `TestFullScan_FailedWatchAddIsRetriedAtNextScan` |
| A full scan schedules a replan only when it changes committed truth, and a due scan is deferred while the runtime has not taken the last one, with one recovery scan armed at the base pace until it has. | `TestLoop_SafetyScanWithoutNewTruthKeepsAdmittedPlan`, `TestLoop_SkippedFindingsReplanOnlyWhenTheyChange`, `TestBuildObservationReconcilePlan_ReportsChangeOnlyWhenTheIssueSetDiffers`, `TestWatch_RecoveryScanDefersWhileRuntimeHasNotTakenObservations`, `TestWatch_SafetyTickDefersWhileRuntimeHasNotTakenObservations` |
| fsnotify reporting an error never holds up the watch, and a watch it has lost is given up without ending the watching of the drive. | `TestFsnotifyWatcher_AnErrorNobodyReadsStopsNothing`, `TestWatch_FoldersMovedAwayAndDeletedWhileTheLoopIsBusy`, `TestFsnotifyWatcher_RemovesAPathWhoseWatchWentToAnother` |
| A full scan has each folder watched before it reads it, listed as watched or not, until an add ends the watching. | `TestFullScan_WatchesAFolderBeforeItReadsIt`, `TestFullScan_WatchesTheFolderThatIsAtAPathNow`, `TestFullScan_WatchesAFolderWhoseLinkIsGone`, `TestFullScan_FailedWatchAddIsRetriedAtNextScan`, `TestFullScan_AsksForNoWatchOnceWatchingEnds` |
| A folder that a plan's scan went into, and no scan or event of the watch, gets its watch then, and the next plan finds what changed in it meanwhile. A folder that cannot be watched asks for no plan. | `TestRunWatch_AFolderThatWasLeftOutIsWatchedOnceItSyncs`, `TestWatchFoldersRead_AsksForAPlanOnlyWhenAFolderGetsItsWatch`, `TestWatchFoldersRead_AFolderWithTwoNamesHasOneWatch`, `TestFullScan_SaysWhichFoldersItRead`, `TestWatchRead_KeepsTheLastListAlone` |
| Whatever is done to folders, and whether events or a scan find it first, a change in any folder is an event afterwards. | `TestWatch_EveryFolderIsWatchedAfterEveryChange`, `TestWatch_EveryFolderIsWatchedAfterRandomChanges`, `TestWatch_KqueueReportsBothHalvesOfARename` |
| A watch starts with a full scan, which adds its watches; one that fails or has to wait runs again as a recovery scan, and a stop ends it. | `TestWatch_FirstScanSeesAFileMadeWhileItAddsWatches`, `TestWatch_AFirstScanThatFailsRunsAgainSoon`, `TestWatch_ALimitInADeferredFirstScanEndsTheWatching`, `TestWatch_AStopDuringTheFirstScanEndsTheWatch` |
| A folder renamed, or renamed away and back, stays watched whatever finds it first at its new name, and a followed link takes no watch from the folder it leads to, nor ends the drive's watching when it leads elsewhere and goes. | `TestWatch_ARenamedFolderKeepsItsWatch`, `TestWatch_AFolderWithTwoNamesKeepsBoth`, `TestWatch_ALinkThatLeadsElsewhereCanGo`, `TestWatchFolder_GivesUpOnlyItsOwnOldNames` |
| A deleted or renamed-away directory drops the watches of its whole subtree, deepest first, so the re-added tree reports its new paths. | `TestHandleFsEvent_ADeletedDirectoryRemovesDescendantWatchesDeepestFirst`, `TestWatch_RenamedDirectoryDescendantEventsUseNewPath`, `TestHandleFsEvent_AReplacedDirectoryDropsStaleDescendantWatches`, `TestHandleFsEvent_ADuplicateDirectoryCreateDoesNotWalkItsTreeAgain`, `TestWatchRegistry_SubtreeLookupFollowsTheIndexAndUnlinksEmptyBranches` |
| The hash fast path trusts the synced hash only when size, full-precision mtime, ctime and identity (device, inode, birth time) all match and the file is outside the racily-clean window; an in-place edit with a restored mtime and a different file renamed over the synced one are re-read, and transfers record ctime and identity so the fast path applies after them (R-2.2.4). | `TestFullScan_ContentChangedWithRestoredMtimeIsDetected`, `TestFullScan_IdentityChangeForcesRehash`, `TestFullScan_SubsecondMtimeDifferenceForcesRehash`, `TestFullScan_UnchangedFileWithMatchingIdentityAndCtimeSkipsHash`, `TestCanReuseSyncedHash_CtimeOrIdentityMismatchRequiresHash`, `TestCanReuseSyncedHash_SubsecondMtimeDifferenceRequiresHash`, `TestRunOnce_InPlaceEditWithRestoredMtimeUploads`, `TestRunOnce_InPlaceEditWithRestoredMtimeConflictsWithRemoteEdit`, `TestRunOnce_TransfersRecordLocalCtimeAndIdentity` |
| What moves from a folder not yet read into one already read is in no row, and is not gone. So nothing is taken for gone unless the folders show a moment at which it was nowhere (`LocalObserver.findEntries`, `treeReadings`). When a walk lacks something synced (what stands at its path counts only when it is a file or a folder as the item is), meets something twice, or opens another folder than the one it met (`folderReading.isAnother`; its disk can go or come before it is opened, and old copies of the same files would look edited), the folders that changed since they were read, or are not at their place any more, are read again until none is, and the walk goes over what was read. A followed link that leads to another folder by then has that one read. What it lacks then is gone, and what it meets is where it was at that moment, in one place, or in two when it has two names. | `TestRunOnce_ADryRunAnnouncesNoDeleteOfWhatMovedDuringTheScan`, `TestFullScan_AReusedNumberKeepsNoDeleteBack`, `TestFullScan_ALinkThatLeadsElsewhereShowsWhatIsThereNow`, `TestSteps_WhatMovesOnceDuringTheScanIsNotDeleted`, `TestSteps_WhatMovedDuringTheScanIsNotDeleted`, `TestSteps_WhatMovedDuringTheScanIsNotDeletedForItsOtherName`, `TestFullScan_WhatMovesBehindItsBackIsNotGone`, `TestFullScan_WhatGaveItsPlaceToAnotherIsNotGone`, `TestRunOnce_WhatIsInFoldersThatChangePlacesAndBackIsNotDeleted`, `TestFullScan_WhatIsInAFolderThatMovedIsNotGone`, `TestFullScan_WhatIsMetTwiceIsWhereItWent`, `TestFullScan_WhatLeftAFolderThatMovedIsNotGone`, `TestFullScan_WhatGetsAnotherNumberInEveryWalkIsThere`, `TestFullScan_AFileWithTwoFormsOfItsNameThereIsWhereItIs`, `TestFullScan_ATreeIsReadAgainOnlyWhenSomethingIsMissing`, `TestFullScan_ADiskThatGoesBetweenTwoReadingsDeletesNothing`, `TestFullScan_AFolderIsNotReadAsTheOneThatWasThereBefore`, `TestFolderReading_IsAnother`, `TestSteps_AFolderThatIsReplacedBeforeItIsOpenedIsLookedAtAgain`, `TestRunOnce_WhatIsInAFolderThatIsReplacedAtEveryLookIsNotDeleted`, `TestFullScan_AFileRenamedInEveryReadingOfItsFolderIsNotGone`, `TestFullScan_CoarseChangeTimesHideNoMoveAndNoDelete`, `TestFullScan_EveryTwoEventsDuringAScan`, `TestRunOnce_WhatMovedAndLeftItsNameToAnotherKindIsNotDeleted`, `TestFullScan_RandomRaces` |
| While a folder never rests, or new ones keep coming, something can go from one name to another unseen: what is missing is then not known until the next scan (`ScanResult.IsUnsettled`), which a watch makes by itself, and a dry run says that its preview leaves it out. That takes some fifty changes a second, in one folder or in several: in a small tree, one every 15 ms had each of 20 scans give up after 0.2 s, one every 25 ms none. | `TestSteps_AFolderThatChangesInEveryScanKeepsNoDeleteBack`, `TestFullScan_ADeleteWaitsUntilABusyFolderRests`, `TestRunOnce_ADryRunSaysThatTheFolderNeverRested`, `TestRunOnce_ADeleteWaitsWhileTwoFoldersNeverRest`, `TestWatch_VirtualTime_ADeleteWaitsWhileTwoFoldersNeverRest`, `TestRunOnce_ADeleteInAFolderThatMovesInEveryLookWaitsUntilItRests`, `TestSteps_AStormOfMovesDuringTheScansLosesNothing`, `TestWatch_VirtualTime_AStormOfMovesDuringTheScansLosesNothing` |
| A file is hashed some time after the walk met it, and its row says what the walk saw. So the file that is opened is asked whether it is the one that was met (`synctree.OpenFileOf`), by the same question that a folder's reading is asked (`synctree.IsAnother`). Another one, behind a link that leads elsewhere by then, on a disk that came or went, or saved by a rename, is not hashed in its place: an edit would count as none when that one has the synced content, and an old copy would be uploaded over the edit. The file is not known until the next look, which follows at once, also when nothing is synced at its path (`ScanResult.Unsure`, `ScanResult.Lost`). Where only another disk tells, a file replaced on the same disk is hashed as the one that was met, and the next look reads it again, since its facts differ. | `TestOpenFileOf_OpensOnlyTheFileThatWasSeen`, `TestIsAnother_GoesByTheDiskWhereNoBirthTimesAre`, `TestAFileThatIsAnotherOneWhenItIsHashedIsReadByTheNextLook`, `TestAFileThatIsAnotherOneAtEveryHashHoldsNothingUp` |
| A full scan records the hashes it computes for files the synced state does not know (`local_hash_cache`, written in batches of 256 from the hash phase, `hashCacheRecorder`), and the next scan trusts a recorded hash for a new file under the synced-hash fast path's own conditions (`cachedHashForNewFile`): the first scan of a large tree does not start over after a kill or a restart. A failed cache write is one Warn and the scan goes on; a dry run records them in its scratch store only; a committed local snapshot prunes rows the synced state owns and rows of files that are gone (R-2.2.8). | `TestFullScan_RecordedHashesSpareTheNextScanTheRead`, `TestFullScan_RecordedHashIsNotTrustedInsideTheRacilyCleanWindow`, `TestCachedHashForNewFile_IsGoodWhenTheSyncedHashWouldBe`, `TestLocalHashCache_StoreRoundTripAndPrune` |
| A written file marks the sync folder as changed once it is quiet, within a bounded wait while writes go on, and ever less often when it never settles. | `TestHandleWrite_MarksOnceTheFileIsQuiet`, `TestHandleWrite_WritesThatGoOnMarkWithinTheMaxWait`, `TestHandleWrite_AFileThatKeepsBeingWrittenBacksOff`, `TestForgetSettledWrites_KeepsWhatIsStillToBeMarked`, `TestWatch_AStopEndsTheWaitsForQuietFiles` |
| Observer and scan hashing run through the context-aware hasher, so a canceled run stops a whole-file read within one chunk (R-6.3.6). | `TestComputeQuickXorHashFromReaderContext_StopsAtCancel`, `TestComputeQuickXorHashContext_CanceledContextDoesNotHashTheFile` (driveops), with the observer's injected hasher exercised by `TestFullScan_HashEIOProducesNoUploadAndNoDelete` |
| On kqueue platforms every full scan of a watch projects its descriptor use (watched directories plus their entries) and falls back to periodic scans above half the open-file limit. | `TestWatch_OverDescriptorBudgetFallsBackBeforeExhaustingFiles`, `TestWatchTree_WithinDescriptorBudgetWatches`, `TestWatchTree_DescriptorProjectionCountsSubdirectoriesOnce`, `TestFullScan_ATreeGrownOverTheBudgetEndsTheWatching` |
| A network or FUSE sync root is identified with statfs, warned about once, and rescanned every two minutes. | `TestWatch_NetworkRootShortensSafetyScanInterval`, `TestAdaptToRootFilesystem_LocalRootKeepsInterval`, `TestMountFilesystemType_DistinguishesFuseblkFromNetworkFuse`, `TestLocalFilesystemKind_ReadsTheRealFilesystem` |
| A delta cursor that loops, is refused twice with a non-transient 4xx, or fails with 5xx for hours in watch mode is recovered through the full refresh; a single refusal is retried, empty pages with a nextLink continue, and a transient failure keeps the token (R-2.15.2). | `TestFullDelta_RepeatedNextLinkIsCursorUnusable`, `TestFullDelta_RepeatedPageItemsIsCursorUnusable`, `TestFullDelta_EmptyPageWithNextLinkContinues`, `TestFullDelta_SavedTokenRejectedTwiceIsCursorUnusable`, `TestFullDelta_OneRejectionOfASavedTokenIsRetried`, `TestWatch_TransientErrorRetriesAndKeepsToken`, `TestWatch_SustainedServerErrorsOnTheCursorResetIt`, `TestRunOnce_SavedTokenOneDriveKeepsRefusingIsReenumerated`, `TestWatch_VirtualTime_ADriveAndASharedFolderAreWatchedAlike` |
| An item delta reports without a type facet keeps the kind it is stored with; a new one has no known place, so the next look reads it; bundles, packages and the vault are left alone with all that is in them; a negative size is unknown (R-2.4.16). | `TestFullDelta_WhatAReportLeavesOut`, `TestFullDelta_WhereItemsAre`, `TestToItem_BundleAndMissingTypeFacet` |
| Items may come in any order, and one in a folder nobody reported neither stops the window nor holds the cursor: the next look reads the folder (R-2.15.4), and both of two folders reported in each other (`askForLoops`). | `TestRecognize_FoldersListedInEachOther`, `TestFullDelta_WhereItemsAre`, `TestRunOnce_AFileInAFolderNobodyReported`, `TestStoreItems_APartWithAnUnknownFolderDecidesAsTheWholeDoes` |
| A full scan watches an NFD-named folder by its spelling on disk, and the event of such a folder ends the watch by the name it was added under (R-2.13.2). | `TestFullScan_WatchesTheNFDNamedFolder`, `TestHandleFsEvent_EndsAWatchByTheNameItWasAddedUnder` |
| Local watch prefiltering keeps unknown-kind include-root and include-ancestor events observable until stat/type-aware observation can decide the exact item kind. | `TestContentFilter_ShouldObserveUnknownKindIncludesDirectoryCapablePaths` |
| A watch observer that drops an input by decision reports the drop as one debug event through the sink the run hands it (`DebugEvents`, the engine's own hook): wake signals waiting when a poll begins, which that poll covers (`remote_wakes_coalesced`, R-2.8.5). A test waits for the report, then asserts that nothing was emitted, instead of waiting out a window (system.md, Verification Policy). Watch mode drops nothing for a case collision: the replan's scan judges it (R-2.12.2). | `TestWatch_WakeSignalsCoalesce`, `TestLocalCollisions_ScanJudgesTheNamesOnDisk` |
| A failed websocket dial is reported without the URL that was dialed: `net/http` embeds it in `*url.Error` and it carries the notification URL's `snthgk` credential, so `connect` strips it to host, operation and cause before the retry log line and the lifecycle event see it (R-6.8.17). | `TestSocketIOWakeSource_DialFailureNeverLogsTheNotificationURL` |

## Remote Observation

The synced root, a drive or a shared folder, is read in one way: `observeRoot`
lists what changed since a position, or everything. Only what it asks differs: a
drive's change list (`RemoteObserver.ChangeList`), or a shared folder's change list
or, where there is none, its contents (`listSharedFolder`). `RootWatch` polls it,
and alone knows how long to wait, when a position is given up and when a listing is
handed to the loop. A drive's polls can also be woken:

- optional Socket.IO wakeups that tell the watch to poll sooner. The wake source dials the notification URL Graph returned, rewritten to `wss://…/socket.io/?EIO=4&transport=websocket` with its `snthgk` credential kept in the query. A dial that fails comes back from `coder/websocket` wrapping the HTTP client's `*url.Error`, whose text is the whole URL; `socketIODialError` rebuilds the failure from host, operation and cause so the credential never reaches the first-retry Info line or the lifecycle event (`TestSocketIOWakeSource_DialFailureNeverLogsTheNotificationURL`)

Important properties:

- observation says that something changed, and emits normalized remote facts
- delta windows that carried no items (apart from the root) do **not**
  advance the saved cursor; the old token replays the empty window at no cost
  while a recent delete may still be propagating
  ([graph-api-quirks.md](../reference/graph-api-quirks.md)). Such a poll
  still hands the loop a batch, which says when the poll began and that the root
  can be read. The run saved that already, so it costs no store access
  (`saveRootFindings`) and no replan
- every batch of a watch poll carries the time the poll began
  (`RemoteObservationBatch.PollStartedAt`, read from the run's clock
  before the first page is asked for), so the watch loop can drop the create
  intent of a file that is gone once a poll that began after the last create
  attempt at its path has been applied ([sync-engine.md](sync-engine.md);
  `TestWatch_EveryPollHandsOverTheTimeItBegan`,
  `TestWatch_ZeroEvents_NoTokenAdvance`,
  `TestWatch_MountRootPollDropsTheFreshIntentOfAGoneFile`)
- a window that carried items does advance the cursor whatever they were, for
  example deletes of items never synced here. Treating that as an empty window
  would replay the same deletes on every poll
  (`TestWatch_OnlyUnrecoverableDeletes_AdvancesToken`). Only items without an ID,
  and the root folder itself, are no items
- an incremental window that deletes a folder, or what may be one, makes the
  full refresh due within 15 minutes (`CommitObservationWindow`,
  `FullRefreshAfterFolderDeleteDelay`; deferred so a burst of folder deletions
  shares one enumeration and refreshes stay that far apart). Delta reports a
  deleted folder alone (R-2.17.2), and that also hides an item moved into the
  folder in the same window: without the refresh its row would stay at the old
  path and its synced local copy would never be deleted. The folder can have been made in that window
  too, so that nothing was ever seen of it, and its report need not say that it is a
  folder (`TypeUnknown`): a Personal drive's says so, a work drive's was not looked at
  (graph-api-quirks.md, "A Deletion Need Not Say What Was Deleted"). So the question is what is known to be a file:
  an item is what it was seen as here, else what its report calls it, and any answer but
  "a file" brings the refresh forward (`sqlHidesDeletes`,
  `TestStoreItems_AFolderDeletedOnOneDriveHidesDeletes`,
  `TestStoreItems_ADeletionThatDoesNotSayWhatWasDeletedMayHideDeletes`,
  `TestRunOnce_AFileMovedIntoADeletedFolderOfASharedFolderIsDeletedHere`). If OneDrive
  names no kind, a file made and deleted between two polls costs one refresh as well, at
  most one in 15 minutes. OneDrive is asked about what
  the full refresh lacks before anything is deleted. The echo of an item this client deleted
  is known as sync's own and costs nothing, whatever it says. A window that puts an item at
  the path another one is recorded at, and says nothing of that one, makes the
  full refresh due as soon. The store decides it, from the window it just applied
  (`CommitObservationWindow`, `windowMissesADelete`): it owns the rule that
  keeps the new item aside, and its record holds items never synced here too.
  Until that refresh the two read as remote twins and the new item does not sync
  (`TestRunOnce_ItemMovedIntoRemotelyDeletedFolderIsDeletedLocally`,
  `TestRunOnce_NewItemAtThePathOfAnItemDeletedInAnUnsyncedFolderIsDownloaded`,
  `TestCommitObservationWindow_MissesADeleteWhenAnItemIsAtAnUnreportedOnesPath`,
  `TestHandleRemoteObservationBatch_AnItemAtAnotherOnesPathPullsFullRefreshForward`,
  `TestHandleRemoteObservationBatch_SyncedFolderTombstonePullsFullRefreshForward`,
  `TestRunOnce_VirtualTime_FolderDeletesSpaceFullRefreshes`)
- a listing of everything takes the place of the stored tree, in the
  transaction that saves its position (`ExtentWhole`,
  `TestCommitObservationWindow_AListingOfEverythingReplacesTheTree`). It decides
  nothing about what it lacks: the next look asks OneDrive about each such item
  that is remembered (`sync-engine.md`, "Absence Must Be Confirmed"). When
  OneDrive does not answer, the item stays, and every later look asks again
  without another listing
  (`TestFullRefresh_AnItemNobodyCouldAskAboutIsAskedAboutInTheNextPass`,
  `TestRunOnce_AMountRootItemNobodyCouldAskAboutIsAskedAboutInTheNextPass`)
- HTTP 410 delta expiry is surfaced as `DeltaExpiredError`, which carries the
  resync flavor from the error's inner code; recovery is a listing of
  everything, in watch mode too (`RootWatch`,
  `sync-engine.md` "An Expired Token Is A Full Refresh", R-2.15.3)
- a full refresh asks about the saved position once everything is listed
  (`RemoteObserver.AskPosition`): one page, with the retries and the refusals of
  any other, for a drive and a shared folder alike (R-2.15.6)
- a cursor the client cannot continue takes the same recovery, through
  `NewCursorUnusableError` (R-2.15.2): `deltaLoopGuard` stops a window whose
  next link returns to a page already asked for, the window's first request
  included with or without a saved token, or whose non-empty page repeats an
  earlier page's items (followed, such a list ran to the 10,000-page guard
  with every item in memory). It keys pages by the paths the graph client
  resolved each request and next link to (`graph.DeltaPage.Path`,
  `NextPath`), so two spellings of one link are one page, and checks before
  the page is asked for again; a fetcher that does not say (a test fake)
  falls back to the token as spelled
  (`TestFullDelta_ALinkBackToAPageAskedForIsCursorUnusable`). A saved token
  that is not a link (`graph.ErrDeltaTokenNotALink`) is the same recovery, on
  the drive root and for a shared folder's folder delta
  (`TestFullDelta_ASavedTokenThatIsNotALinkIsCursorUnusable`,
  `TestRunOnce_ASavedPositionThatIsNotALinkIsRecoveredByAFullEnumeration`,
  `TestRunOnce_AMountRootPositionThatIsNotALinkIsRecoveredByAFullEnumeration`).
  A shared folder's folder delta follows its pages inside the graph client,
  whose paging guard ends a list that leads back, or runs past the page cap,
  with `graph.ErrPagingNeverEnds`; `listSharedFolder` reads that as a
  position that cannot be continued and enumerates the folder again from no
  token in the same pass
  (`TestRunOnce_AMountRootPositionWhoseChangeListLeadsBackIsRecoveredByAFullEnumeration`);
  `AskTwice` retries a token
  refused with a non-transient 4xx once and gives up on the second refusal;
  and `RootWatch` gives up on a token that has
  failed with 5xx for `cursorServerErrorResetAfter` (6 h). Every other failure
  keeps the token and backs off
- what a report leaves out is as an earlier one had it, and a delete needs the
  item's ID alone (R-2.4.17, R-6.7.29): the store keeps the item under its ID
  ([sync-store.md](sync-store.md)). A delete of an item it does not hold changes
  nothing (`TestFullDelta_WhereItemsAre`)
- explicit remote read denial discovered during observation is emitted as an
  observation-owned finding (`remote_read_denied`, or `remote_root_not_found`
  when OneDrive answered the root's read with "not found") plus
  `perm:remote:read:<boundary>`
- observation-owned read-denial boundary facts are subtree boundaries:
  descendants become unavailable for planning and status through the tagged
  boundary issue rather than through synthetic per-descendant issue rows or
  execution-time permission retries

### Drive-root and mount-root observation

The engine has two remote observation shapes:

- drive-root observation for ordinary drives
- mount-root observation for runtimes scoped below the remote drive root

There is no nested shared-folder-following runtime inside the content engine. If
a normal drive's delta stream contains an embedded shared-folder link or
shortcut placeholder item, observation suppresses that item from ordinary
content events. The parent drive engine is still the only Graph observer for
that drive, so it converts shortcut placeholders into engine-internal raw
shortcut observation facts before committing remote observation progress. The parent
records those facts ([sync-shortcut.md](sync-shortcut.md)) and publishes parent-declared child
process commands; `internal/multisync` only starts, skips, final-drains, or
stops managed children as separate mount-root engines.

The engine applies topology batches with its internal `ShouldApply` gate. When something a batch
tells of could not be looked up, the batch is applied and its cursor is not saved (`AskAgain`): the
observer keeps its position and reads the same change list at the next poll.
Any batch with facts applies, a complete batch applies even when it contains no
facts, and an empty incremental batch is a non-event. This lets a full parent
enumeration with no shortcuts have OneDrive asked for the known ones while keeping
ordinary zero-event delta polls from advancing observation progress.

A full refresh that lacked a shortcut and could not ask about it brings the next
full refresh forward, since no later change list tells of that shortcut again
(`moveOn`). The delay starts at a minute and doubles for each such
refresh in a row, up to the daily cadence
(`observation_state.undecided_refresh_streak`), so a lookup that keeps failing does
not have the drive listed every minute; a refresh that decides every shortcut
resets it (`TestFullRefresh_AShortcutNobodyCouldAskAboutBringsTheNextOneForward`,
`TestCommitObservationWindow_SavesWhenTheNextFullCheckIsDue`).
Nothing else needs that: the look asks about every other item a listing lacks.

Separately configured shared folders and managed shortcut child mounts use the
mount-root path when their content root is below the backing drive root.
Mount-root observation may use folder delta or recursive enumeration depending
on drive type and Graph support.

Local observation reads the drive's shared folders live from the engine
(`ProtectedRoots`), so an observer of a running watch knows one added a moment
ago (R-2.4.27). It knows a shared folder's own folder by identity, wherever it
is and whatever it is called, and neither goes into it nor makes a row for it. A
full scan returns one `FolderSighting` for each: where it is, that it is gone, or
that this cannot be told, and why. One the walk did not meet is looked for once
more by `folderLook`, which reads only folders and goes into every one, those
the walk leaves out too, so that what a scan leaves out is judged here and not
by each reader ([sync-shortcut.md](sync-shortcut.md) has the answers), and says that one is gone
only with the proof the scan has of what is gone (`treeReadings.prove`, below). A watch
event about a shared folder wakes the engine, which scans.
The path of a shortcut's place is kept free of the drive's own rows too; the scan
still goes into a folder of the user's that stands there, only to look for shared
folders in it.

Remote read-denied boundaries are observation-owned facts. When drive-root or
mount-root observation proves that remote truth is unreadable, the engine
persists one managed observation batch containing:

- an `observation_issues` row at `/` whose type is OneDrive's answer to the
  read of the root (`rootReadFailureIssueType`): `remote_root_not_found` for
  "not found", `remote_read_denied` for "forbidden". A folder delta answered
  "not found" is read as change tracking the folder does not offer, so a
  mount root then lists the folder, and that listing's answer is the root's
- `ScopeKey` tags of `perm:remote:read:<boundary>` on those issue rows

The two types block the same truth, take the same arm in every per-type
switch except the condition family, and both mark a shared folder unreadable for its release
(`IssueTypeIsRootReadFailure`, `sharedFolderUnreadable`); their condition families differ, so what `status` tells the user
(cli.md) and the label in a watch's condition log differ too. The batch manages both, so the next observation replaces whichever
one an earlier answer left, including a `remote_read_denied` row for a root
whose next read answers "not
found" (`TestRootObservation_AnswerDecidesTheStoredRootIssue`). Healthy
observation batches reconcile that managed set away again, and so does the release of a removed shared folder that cannot be read (sync-engine.md). Worker `403`
results do not create these read-denied findings.

## Item Conversion

`item_converter.go` is the single item-to-observation normalization path.

It owns:

- the stored (NFC) form of each name (`namekey.Stored`, R-2.13.1), which a direct read of an item gives too (`syncexec.RemoteEntry`,
  `TestRunOnce_ADecomposedNameIsOneNameHoweverItIsRead`)
- drive/item identity handling
- the folder an item is in, as the ID it was reported with: `""` for the synced
  folder. Nothing becomes a path here, so it does not matter whether that
  folder was ever reported, or comes later (R-2.15.4). `parentReference.path` is
  read only to learn which ID the drive's root has, in a window that does not
  report the root (`TestRunOnce_AWindowWithoutTheDrivesRoot`)
- what the report leaves out: a missing name, parent or type facet is recorded
  as missing (`ParentUnknown`, `TypeUnknown`), never guessed (R-2.4.16). Read as a file, a sparse
  update of a synced folder would delete the local folder. A negative size is
  unknown (`SizeUnknown`). A deletion that names no kind says so by the same flag
- that sync touches neither an item nor anything in it (`ObservedItem.LeftAlone`):
  what is no ordinary file or folder (`graph.Item.SpecialKind`: the Personal
  Vault, R-2.4.7, a package such as a OneNote notebook, a bundle such as an
  album, R-2.4.16, a shortcut inside a shared folder, which no engine syncs,
  R-2.4.3), or an item whose name cannot be one local path segment (`.`, `..`,
  `/`, NUL, invalid UTF-8; R-2.11.9). Such a name is not recorded
  (`namekey.Recorded`) and gets a warning. A direct read of an item marks it by
  the same two (`syncexec.RemoteEntry`). What is in it is reported with its
  place like any item, and the look passes the mark down. What vanishes from
  there stays recorded where it was last seen (`inLeftAloneTx`, `Listing.Now`),
  whether a window, a full listing or a direct read lacks it: a locked vault
  shows nothing of what it holds, so that is no delete, and the copy here stays.
  All of it goes when the vault or notebook itself is gone
  (`TestRunOnce_WhatVanishesWhereItIsLeftAloneStaysHere`). The price is that a
  synced file moved into a notebook and deleted there also stays here
  (`TestRunOnce_NothingIsSyncedIntoWhatIsLeftAlone`,
  `TestRunOnce_WhatIsInAFolderIsLeftAloneWithIt`). Names are otherwise
  opaque: the Graph client never URL-decodes them
- the shortcuts in a whole drive, by the folder and name they are reported with, for
  the shortcut topology alone: the record of a shared folder says where its
  shortcut is, so the drive's stored tree has none
  (`TestFullDelta_AShortcutIsToldToItsRecordAndNotToTheTree`,
  `TestDirectReader_AShortcutItMeetsIsNotStored`). Inside a shared folder one is
  stored as an item left alone (`TestConvertSharedFolder_AShortcutInItIsLeftAlone`)

The store records the items ([sync-store.md](sync-store.md)), and the look asks
what it cannot tell from them ([sync-decision.md](sync-decision.md)): an item in
a folder nobody reported, or that no single report has told the name, folder and
type of, is read by its ID, and then
the folder. A folder that turns out to be in the vault or a package leaves the
item alone; one that is gone takes the item with it; one that cannot be read
is asked about again by the next look. None of that holds the cursor
(`TestRunOnce_AFileInAFolderNobodyReported`).

A folder renamed on OneDrive is reported alone. It is one row, so whatever is in
it is under the new name at once (R-2.4.20;
`TestRunOnce_ANewFileBelowAFolderRenamedOnOneDriveLandsUnderItsNewName`,
`TestMountRootItems_ANewFileLandsWhereItsParentFolderLastWasOnOneDrive`).

Product content filters are applied when the store reads a look, not by deleting
rows. The store says whether a window changed an item sync looks at
(`ObservedWindow.Changed`), and a watch plans again only then
(`TestCommitObservationWindow_SaysWhetherAnItemSyncLooksAtChanged`).

Known managed shortcuts also use persisted protected-root target metadata
as a same-binding fallback when Graph returns a sparse moved/renamed shortcut
placeholder without `remoteItem` target fields. The parent engine still owns the
observation and mutation; this fallback only keeps the same shortcut binding
classified as parent-declared child work commands instead of treating an empty
placeholder delta as ordinary content or an unavailable new child.

## Local Observation

`LocalObserver` and `Scanner` observe the configured local root through the
drive's compiled `contentFilter`. The filter is product visibility policy only:
`included_dirs`, `ignored_dirs`, `ignored_paths`, `ignore_dotfiles`,
`ignore_junk_files`, and `follow_symlinks`. It is not the owner of provider
structural exclusions or OneDrive admissibility validation.

Full local observation persists the current visible local snapshot to
`local_state`. A filter change causes the watched mount to restart; the
startup/full local observation then rewrites `local_state` under the new
visibility rules. Local observation also uses the filter early to avoid walking,
hashing, watching, and reporting issues for ignored or out-of-include paths.

`admission.go` is the one place that says which entries observation takes:
`admitName` (a link the drive does not follow, a shared folder's own folder, the
filter, protected paths,
OneDrive's names and path length) and `admitInfo` (a FIFO, socket or device, a
file over the size limit). A full scan and the walk that watches a new folder
ask both. An event of the watch asks only the rules that need nothing but a name
(a delete has nothing left to stat): what they leave out marks no change
(`TestAdmission_IsTheSameWhicheverWayAnEntryIsMet`).

Observation reads real names (the walk and the event paths) and stores them
in NFC. A full scan goes back to the filesystem by the spelling on disk
(`synctree.Root.Spelling`, R-2.13.2): on a byte-exact filesystem the stored NFC
spelling of an NFD-named entry does not exist.

Watch mode holds no case-collision state. A collider's create or write is an
event like any other; it wakes the replan, whose full scan is the one
collision detector (`DetectCaseCollisions` over the names on disk), and
deleting one collider lets the survivor sync on the next pass (R-2.12.2).

A watch event says that something changed at one path, and nothing else. It is
late, doubled or about a name another folder has by now, and an event for a path
is no proof of what is there. Every plan starts with a full scan
(sync-engine.md), so the event changes no row and reads no content:
`HandleFsEvent` marks the sync folder as changed, which asks for a plan once the
debounce is over, and brings the watches at and below its path up to date
(`followFolder`). It ignores a change of mode, a path the name rules leave out,
and what is below a shared folder's folder, which that folder's own sync
watches; an event of that folder itself is a mark. A move is two marks, and the
scan that follows sees both places, so no plan sees one half of it. An event that
changed nothing, our own download among them, costs that one scan at most, and
the plan is empty. A scan costs about 1.1 s for 100,000 unchanged files, and
there is one for each quiet period with changes in it, not one for each event.
A scan that lacks a synced item, after a delete or a move or while a delete is
held, reads every folder twice and hashes nothing twice (1.3 s instead of 0.7 s for
100,000 files on a RAM disk on a busy machine, the scan alone).
The one reader of `local_state` between plans is the count of local changes in
`status`, which so counts an edit from the plan's scan on (R-2.10.50). A full scan's
rows are the whole of local truth: a synced item that is gone has no row,
which reads as a local delete, and the scan walks no synced state to
find it (`TestFullScan_DeletedSyncedFileHasNoRow`). 

**How a scan knows what is gone.** Two readings of a tree do not show that something is
nowhere: it can move behind the back of both. A disk changes a folder's change time whenever an
entry comes or goes, so a folder with the change time it was read with held what was read all
that time. When that is so of every folder, the tree looked just like that when the last reading
ended (`treeReadings`). A change time belongs to a folder and a reading to a place, and two folders
made in one go have one change time. So a reading holds only while the folder that was read is
still at its place (`folderReading.isHeld`), and each folder is asked after all that are in it
(`treeReadings.fromLeaves`, `TestFullScan_AFolderIsAskedAfterWhatIsInIt`). What this rests on:

- The first walk reads each folder once. If nothing is missing, nothing was met twice and every
  folder was the one that was met, that is all. Otherwise every folder is read once more, since a change just after a folder's last one can
  leave the same change time. That needs no comparison of the disk's clock with the system's. A
  reading counts only when it began a tick or more after its folder's change time was first seen:
  two seconds where change times are whole seconds, as on FAT, else 20 ms: the system
  clock steps by 1/64 s on Windows, which can be the file server, and by 1/100 s at most on Linux.
  The time between is measured on a clock that nobody sets (`diskClock`).
- Of the folders that still change, only those are read again. All must hold, also when one
  alone is left: a reading of a folder can miss an entry that is renamed in it meanwhile, and
  the change time need not show that within a tick.
- The walk, or the look for a shared folder (`folderLook`), then goes over what was read, with
  the facts of that moment, and decides by its own
  rules what to go into, so filters, links and mounts need none here. A folder it finds that has
  not been read says that the readings are not whole, and all is asked again. What a folder is, and
  whether a disk is mounted there, comes from the same reading as what is in it, since a mount
  leaves the change time of the folder around it as it was.
- After ten rounds of asking and reading again (`settleRounds`) the scan gives up and says so.

A disk that keeps no change times has every folder read twice when something is missing, which
finds one move but not every one. A network disk whose client remembers what a folder held can
show an old state of it, whole, until the client asks the server again. What another machine moved
there meanwhile can look gone. A disk that gave a folder another change time at every look would
have every delete wait; none is known. On a disk that keeps no birth times, a folder is known only by
its disk (`synctree.IsAnother`), since some of these number their folders anew at every look:
there two folders with one change time that swap places during a scan can still hide what is in them.

What is at an item's path and of its type counts as the item, whatever file it is. So when a file
moves into a folder that was read already and another file gets its name, that scan sees an edit.
The next one finds the moved file as a new one. No content is lost; OneDrive's version history of
the first goes on with the second.

A scan holds every path of
the drive until its rows are committed, so it holds each fact once: one row and
one small record of what the walk knows, found by one index (`fullScan`), and
each folder's names as a list that is indexed only when a new or changed entry
there asks for its rivals (`DirNames`, R-6.1.1). What is synced in a folder it asks the
store just before it reads that folder, and drops it with the folder
([sync-store.md](sync-store.md), Reading The Synced State). What sync adds there
meanwhile is then not taken for missing
(`TestFullScan_WhatSyncAddsWhileAFolderIsReadIsNotGone`). A question the store does
not answer ends the scan (`TestFullScan_AQuestionWithoutAnAnswerEndsIt`). When a step
of sync renames a folder after a safety scan listed it, what is in the folder can have
no row in that scan. No delete comes of it: every plan is made from a scan of its own,
while no step runs. The walk that watches a new folder asks what is synced at the
folder's path and in it, not beside it
(`TestHandleFsEvent_ANewFolderAsksForNothingBesideIt`). Local observation reaches the
runtime as full scans on one channel that holds one: every row with the scan's
whole finding set. A scan commits through the one function the
replan's own scan uses (`commitLocalScan`): findings and rows
in one store transaction (`CommitLocalSnapshot`), binding the sync folder
while a bind is pending, so a scan's rows never land without its findings
(`TestLoop_ASnapshotCommitsRowsAndFindingsTogether`). A scan is itself no mark:
the runtime
replans when the commit changes committed truth (a row, R-2.8.17) or the
persisted issue set
(`TestLoop_ASnapshotWhoseLastFindingClearedMarksDirty`). A scan's
change list (the new and changed entries, which the case-collision check
reads) is counted against the synced state, so during a backlog every safety scan
re-reports every change the installed plan already covers. Marking the runtime
dirty for them would retire the admitted plan at every safety scan, and with a
replan slower than the safety interval nothing would ever be dispatched
(R-2.8.21).

An event of the sync folder itself arms the recovery scan (R-2.8.13) and is no
mark. A move ends that folder's watch, and only a scan of the watching observer
makes it again when the folder was away just for a moment; the scan a plan starts
with has no watcher. When the folder is gone, or another one is there, either
scan ends the run, and this one need not wait until a plan is due
(`TestWatch_AChangeOfTheSyncFolderItselfIsLookedAtSoon`).

Watch registration is bookkept per directory in `watchedDirs`, a
`watchRegistry` that records each directory's identity (device and inode) at
registration and indexes registrations by parent, so a directory's registered
subtree is found in time proportional to that subtree. A Create for a
directory already registered with the same identity is a duplicate (fsnotify's
event racing the walk of the new folder it is in); it is a mark and leaves the
watches as they are. When a watched
directory is deleted or renamed away, the observer removes the watch on it and
on every watched directory beneath it, deepest first. inotify watches follow the
inode while fsnotify keys registrations by path, so leaving descendant watches
in place made a renamed tree keep reporting its old paths after it was re-added,
and a tree moved out of the sync root keep reporting changes as if it were
still inside. The event ends those watches even when the path exists again:
fsnotify drops a watch whose folder is renamed or removed. What is at such a path
now is then watched as a new folder is, since its own create event can have come
before, when two folders changed places. A directory
created where watched descendants are still registered replaced one whose delete
event was lost or has not arrived yet, so those stale registrations are dropped
before the new tree is registered.

A folder gets its watch in one place, `watchFolder`. The event of a new folder and
every full scan of a watch ask it for each folder just before they read that
folder, whether the watch set lists the folder or not. A watch starts with such
a scan, which is also what sees the changes made since the bootstrap's scan.
Until one scan has come to its end, any limit on watches ends the watching, and
the scan with it: the runtime falls back to periodic scans, the first at once. So what is written after the reading is an event, and a watch that the set
lists and the kernel has no more lasts until the next full scan at most. For a
folder that has its watch the add changes nothing.

Two observers scan during a watch: the watching one, and one that the engine makes for
each plan. What the plan's scan reads is synced, so it has to be watched, and it can
read a folder that the watching observer never went into. The watch starts with two
folders whose names differ only in their Unicode form, say, so the scan leaves one of
them out. When the other is renamed, the events are about that one alone, and the
plan's scan is the first to go into the folder that was left out. The same holds for a
folder that could not be read, or whose add failed. So a scan says which folders it
read (`ScanResult.Folders`), the engine passes on those of each plan's scan
(`WatchRead`), and the watch loop, which alone changes the watches, watches those that
have none. The plan's scan read them unwatched, so the loop then marks the folder as
changed, and the next plan finds what changed in between. Only a folder that did get
its watch makes that mark. One whose add fails again makes none, nor does one that has
its watch under another name it still has: plans would never end. The first limit met
ends the look, since every other folder would meet it.

The watch belongs to the folder, not to a name. inotify has one watch for a
folder, and fsnotify goes on naming it by the path it was first added at, so a
renamed folder added at its new name would hold the watch of its old one: its
events would carry the old name, and the late rename event would end it. The
set therefore lists the names each folder is registered at, and `watchFolder`
first gives up those that no longer lead to it. That add gets a watch of its
own, and what is late for the old one finds none; that the old name is gone is
an event of the folder it was in. `watchFolder` gives up another folder's
registration at the path too: kqueue would keep the old folder's descriptor,
and fsnotify panics on the removal of a path whose inotify watch went to a
folder that is watched at a second path. While links are followed, one that leads
to the same resolved path gives a folder a second name, which it keeps; inotify reports it under one of
them, and when that name goes the next full scan gives the watch to the other.
kqueue has a descriptor for each path (`oneWatchPerFolder` is false), so an old
name's event ends only the old name's watch. There the old name's watch stays
until that event: it is the only one that says the name is gone, and it comes
after the create event of the new name.

An add that fails for want of open files ends the watching, and a full scan with
it: the scan could not open the folders it has yet to read, and would report
them as unreadable. The runtime closes the watcher and scans without watches at
once.

The set is no record of what the kernel watches, and no scan leaves a folder
out because of it. It answers what fsnotify cannot at a bearable cost: which
watches are below a path that is gone, at which names a folder was watched, and
whether a create event is for a folder that was watched and then read already.

When there can be no watcher, for whatever reason, or a limit ends it --
inotify watches (ENOSPC), open files (EMFILE, ENFILE), kernel memory (ENOMEM) --
the observer returns the error as it is, and the run falls back to full scans
with one warning, which names a limit and its fix (`WatchLimit`, for the words
alone). Only a look that saw no sync folder, or
another one, ends the run (`ErrSyncRootGone`), and every full scan is such a
look, with a watcher or without. The scans without one are the observer's own loop
with no events (`ScanInstead`), so a scan is deferred while the run has not
taken the last one, a first scan that fails runs again after the recovery delay,
and failures are warned about once for each run of them, as with a watcher. Two
things are its own: it ends when it is time to try to watch again, and each
periodic scan waits up to a tenth of the interval more, so that drives that lost
their watchers to one limit do not all scan at once. A scan that could not look, as
when the folder cannot be read or no file can be opened, is tried again. The fallback scans at once
(the stopped watcher's pending marks and recovery scan are gone with it), then
at the safety-scan interval, and retries the watcher after
`LocalWatchRetryInitialDelay` (10 minutes), doubling to
`LocalWatchRetryMaxDelay` (an hour) while that lasts; a watcher that
then ran for an hour or more before failing again starts a fresh episode.
`Watch` resets its registrations and stop reason on every call, so it can be
re-entered after a fallback period. The same applies to a
descriptor-limit failure on a new folder after startup, because on kqueue every
watched directory holds a descriptor and keeping them starves hashing,
transfers and SQLite. A watch or memory limit hit for a new folder after
startup leaves existing watches healthy: it warns once per limit and the
safety scan covers that folder. After each plan's scan the watch is asked for again. A folder that cannot be watched for any other
reason, such as its permissions, is named at Info once while that lasts
(`TestFullScan_SaysOnceThatAFolderIsNotWatched`).

### Hash Reuse Trusts Only Exact Local Facts

`recordedHashIsGood` (`local_hash_reuse.go`) is the one rule by which a full scan
skips reading a file (R-2.2.2, R-2.2.4, R-2.2.8), for the synced hash
(`CanReuseSyncedHash`) and for a hash an earlier scan recorded
(`cachedHashForNewFile`) alike. The hash is trusted only when size, mtime at full nanosecond precision,
ctime and identity (`synctree.SameIdentity`: a birth time counts when both
sides know one) all match what was recorded with it, and both mtime and ctime are
at least a second older than the scan start (the racily-clean guard; Linux
stamps ctime from a coarse clock, so two writes in one tick share it).

- Whole-second truncation (R-6.7.15) is for comparing a local time with
  OneDrive's wire value. Every value compared here is a local observation, and
  truncating them hid sub-second edits.
- ctime is the only timestamp no unprivileged call can set back. `cp -p`,
  `touch -r`, `rsync -t --inplace` and mmap writes followed by `utimes` restore
  size and mtime but move ctime. Reusing the stale hash would write it to
  `local_state` and make it permanent as what the item last had; a later remote edit would then download over the unsynced edit.
- Identity catches a different file renamed over the synced one with the same
  size and mtime.
- A synced row with no ctime or identity proves nothing and is re-read.
- The racily-clean window (`modifiedInRacilyCleanWindow`) takes the modification time as a time, never as its stored
  integer: a file dated 1601 is long settled and its hash is reused, a file
  dated 2300 is after the scan began and is re-read like any future-dated
  file; the subtraction of wrapped integers had re-read the 1601 file on every
  scan. The change time comes from the kernel's own clock, inside the range
  Unix nanoseconds hold, and stays an integer comparison
  (`TestModifiedInRacilyCleanWindow_IsDecidedOnTimes`,
  `TestCanReuseSyncedHash_AFileDated1601IsNotRacyAndItsHashIsReused`,
  `TestCanReuseSyncedHash_AFileDated2300IsRehashedLikeAnyFutureDatedFile`).
- Rows record ctime for regular files only: a folder's ctime moves with every
  child. The ctime a row carries is that of the walk, before the content is
  read, so a write racing the read leaves a newer
  ctime and forces the next re-read rather than hiding behind the recorded one.
- A rolling re-verify budget is not implemented: content that changes
  without any metadata change (bit rot) is still only caught when something
  else forces a read.

A write marks the sync folder as changed only once the file has gone
`writeQuiet` (500 ms) without another (`observer_local_write.go`), since the plan
a mark leads to would upload a file in mid-write. Each write restarts the wait,
but not once `maxWriteWait` (30 s) has passed since the first: writes that
go on are marked too. A file whose content changed `unstableChanges` times within
`unstableWriteWindow` is unstable: its next mark waits
`unstableWriteInitialBackoff`, and after every further change twice as long, up to
`unstableWriteMaxBackoff`; writes during the wait do not move it. Whether the
content changed is what the full scans say: at each burst the observer asks
`local_state` for the hash of that one file (`ScannedLocalHash`) and compares it
with the one it had at the burst before. The wait is for a file that would be
uploaded again and again, so writing the same bytes counts for nothing, and a
change that could not be uploaded counts. The first time a file becomes unstable the observer logs one Info line that suggests
excluding it. What is remembered of a file is watch-loop state, forgotten once it
is quiet for long. The wait delays only that file's own mark: another
change brings a plan whose scan finds this file as it is.

`fsnotifyWrapper` works around two faults of fsnotify's inotify backend, which
its newest release (v1.10.1) and its main branch have. It sends an error while it
holds the lock that `Add`, `Remove` and `Close` wait for, when a watched folder
was moved away and deleted before it read the move: the wrapper takes every
error from it at once and keeps one for the watch loop, since any one has the
loop run a full scan. And `Remove` panics for a path whose watch went to a folder
watched at another path: the wrapper recovers, logs it and returns an error.

fsnotify has no FSEvents backend: on macOS and FreeBSD it uses kqueue, which
holds an open descriptor for every watched directory and every file inside one.
A full scan of a watch therefore counts the entries of each directory it watches
(a watched subdirectory reuses its entry's descriptor, so it is counted once) and
stops with `errDescriptorBudget` once those entries plus the root exceed
`watchDescriptorBudget()`, half of `RLIMIT_NOFILE` (zero, meaning no budget,
on Linux, where inotify watches are not open files). The runtime then falls
back to periodic full scans. An FSEvents watcher behind `FsWatcher` is the
durable fix, not yet a requirement or a plan.

At watch start the observer identifies the sync root's filesystem with statfs
(`localFilesystemKind`, in the platform files). Changes that reach a network or
FUSE filesystem without going through this kernel raise no local events, so on
such a root it warns once and shortens the safety-scan interval to
`networkSafetyScanInterval` (2 minutes). statfs reports one magic for all FUSE mounts, so on Linux the
mount table (`/proc/self/mountinfo`) tells a block-backed `fuseblk` driver
for a local disk (ntfs-3g, exfat-fuse), which is treated as local, from a
network FUSE server such as `fuse.sshfs`.

Raw fsnotify events are not a durable journal. A watcher error, and a full scan
that fails, mark the sync folder as changed, so the next plan scans what was
missed. That scan adds no watches, so after a watcher error the observer also
arms one recovery rescan of its own. So it does at an event of the sync folder
itself (moved, removed, other rights): the scan's look at the folder ends the
drive's run or says why it cannot be read
(`TestWatch_AChangeOfTheSyncFolderItselfIsLookedAtSoon`), and multisync starts
the drive again once the folder is back
(`TestRunWatch_ASyncFolderThatWasAwayIsSyncedAgain`). Further requests coalesce into it and any full scan that starts disarms it (a generation number makes a
timer that fires after Stop harmless). The delay is at least
`recoveryScanDelay` (10 s) and twice the last full scan's duration, doubles
while requests keep arriving before the previous delay has passed since the
last recovery scan ended, and is capped at the safety-scan interval, so a
sustained event storm on a large tree cannot keep the observer rescanning back
to back, and missed changes are still observed well before the safety scan.
A due scan, safety or recovery, that could not be handed over because
the runtime has not taken the last one (its loop is inside a long replan) is
deferred, not run: it requests a
recovery scan, which stays armed at the base delay (a deferral is not a scan
that ended, so it does not double the pace) until the last one is taken, and
the first scan after that covers everything the deferred ones would have.
Running it would hold up the watch's events until the runtime takes it
(R-2.8.21).
Every full scan in a running watch asks for the watch of each folder it reads,
so a folder created while events were lost, or whose `Add` failed, is watched
from then on. A failed `Add` is not remembered, so the next full scan tries
again; one that ends the watching (out of open files) ends the asking too.

The same engine-owned apply path counts the full snapshot replacements for
`status --perf`.

Managed shortcut child subtrees are not configured as ordinary skip dirs.
Parent engines derive protected roots from the record of the shared folders and update their
own observer state internally. A shared folder's engine gets the drive's
`contentFilter` as it is, with the folder's path in the drive
(`ContentFilterConfig.In`): `Visible` puts that path before the one it is asked
about, so each rule says of a file in a shared folder what it says of the same path
in the drive (`TestContentFilter_InAFolderAnswersAsTheDrives`,
`TestRunOnce_APatternHidesOnlyItsOwnPathInASharedFolder`,
`TestRunOnce_APatternFindsASharedFolderInAnother`). A folder that moves has another
filter, so what is hidden in it may change. The lists come from the configuration in
the stored form of the paths (NFC, `contentFilterConfigFor`,
`TestContentFilterConfigFor_ReadsNamesInTheFormTheyAreComparedIn`). As with any change of the filter, that
deletes nothing on either side (`TestRunOnce_WhatComesAndGoesFromSightInASharedFolderStays`).

Full local scans persist `local_device`, `local_inode`, `local_birth_time` and
`local_has_identity` for files and directories on platforms that expose stable
device/inode identity. Unsupported platforms persist `local_has_identity=false`
and keep hash-based file move fallback behavior for files only.

`local_birth_time` is the entry's creation time in Unix nanoseconds, zero when
unknown (R-2.17.1). On Linux the standard stat carries none, so the sync tree's
handle reads `statx(2)` `STATX_BTIME` for every rooted `Stat`/`Lstat` and for
the `Info` of every walked or listed entry (`synctree.withBirthTime`), and
keeps it only when the mask bit is set and statx names the same device and
inode; ext4, xfs, btrfs, f2fs and tmpfs on current kernels report it. The top folder of
an exFAT disk has none on the disk, and Linux makes one up at each mount, which counts as
unknown (`infoFromStatx`, `TestInfoFromStatx_TheTopOfAnExfatDiskHasNoBirthTime`). macOS
and the BSDs read `st_birthtimespec` from the stat itself. Watch mode stats by
absolute path (`synctree.StatFollowed`) and attaches
the birth time there with `synctree.AttachBirthTime`, so the watch set holds
the identity a full scan would record. A birth time both the synced state and the new
path know is what lets a file renamed and edited pair as a move
(`synctree.IdentityProvesSameEntry`, sync-decision.md, Recognize); a missing one leaves
the content proof to decide.

Built-in local observation policy remains:

- validate OneDrive-invalid names before they become upload work
- count the 400-character path limit in UTF-16 code units, the unit OneDrive
  measures (R-2.11.10, `TestFullScan_LongNonASCIIPathWithinTheCharacterLimitIsObserved`);
  counting UTF-8 bytes skipped valid CJK and accented paths
- report invalid names, path length, file size, case collisions, read-denied
  paths, and hash failures as observation issues for visible paths only
- "the same name" means OneDrive's name, decided by `internal/namekey` (R-2.12.3):
  full case folding (`straße`/`STRASSE`), canonical equivalence (an NFD and an
  NFC twin), and supplementary-plane characters ignored (`a.txt` collides with
  `a😀.txt`; the issue detail names both files and says why). The full scan
  every replan runs groups by that key through one type,
  `DirNames`, holding the names on disk. Only an on-disk rival collides, so
  a synced name that is gone (the old name of a case-only rename) is none,
  and an unchanged synced file beside a new collider keeps syncing while the
  new name waits (`TestDirNames_ProbeCorpus`,
  `TestLocalCollisions_ScanJudgesTheNamesOnDisk`,
  `TestFullScan_UnchangedSyncedSiblingKeepsSyncing`,
  `TestFullScan_ModifiedSyncedSiblingOfNewColliderBlocksBoth`,
  `TestDetectCaseCollisions_CaseOnlyRenameIsNotACollision`,
  `TestDetectCaseCollisions_FullCaseFoldingCollides`,
  `TestDetectCaseCollisions_EmojiOnlyDifferenceCollidesAndNamesBothFiles`).
- two spellings with one stored form are one stored path and collide even when
  OneDrive keeps them apart (U+212A KELVIN SIGN, stored as K, beside K;
  `TestFullScan_StoredFormTwinsWithTwoKeysAreACollision`). The walk judges the entries
  of a folder with one stored form together, before it goes into any of them
  (`withoutTwins` in `scan_twins.go`): neither is chosen, the case-collision issue blocks the
  path until all but one have a name of their own, and the walk goes over the synced
  item alone, so the others leave no row, no hash job and nothing of what is in them.
  The synced item is the inode the synced state recorded, or the only
  folder where a folder is synced. When none is it, or nothing is synced there, the walk goes
  over none of them: nothing says which holds the synced content, so the path's
  row keeps the synced state's facts. The issue is a read boundary too when a folder is
  left out, or a synced folder is none of them: what is synced below the path, or was
  moved into that folder, does not read as deleted (unknown is not absent).
  Removing the twin is no
  delete of the stored path, which still names the synced item
  (`TestFullScan_UnicodeFormTwinOfSyncedFileIsACollision`,
  `TestFullScan_UnicodeFormFolderTwinOfSyncedFileIsACollision`,
  `TestFullScan_UnicodeFormFileTwinOfSyncedFolderIsACollision`,
  `TestFullScan_UnicodeFormFolderTwinOfSyncedFolderIsACollision`,
  `TestFullScan_UnicodeFormFolderTwinsWithoutSyncedInodeAreOutOfSight`,
  `TestFullScan_NewUnicodeFormFolderTwinsAreACollision`,
  `TestRunOnce_ANewFolderAndFileOfOneStoredNameHoldUpNothing`,
  `TestRunOnce_WhatMovedIntoATwinFolderIsNotDeleted`, `TestRandomTwins_DeleteNothing`,
  `TestRunOnce_UnicodeFormFolderTwinOfSyncedFolderUploadsNothing`,
  `TestRunOnce_UnicodeFormTwinOfSyncedFileUploadsNothing`,
  `TestRunOnce_UnicodeFormFolderTwinOfSyncedFileFailsNothing`,
  `TestWatch_RemovingAUnicodeFormTwinKeepsTheSyncedFilesRow`)
- a case collision needs both names on disk: a synced name the scan no
  longer finds is the old half of a case-only rename (or a local delete), not
  a collider; the decision orders the remote delete or move of the old name
  before the create of the new one
- skip symlinks by default; when `follow_symlinks=true`, observe at the alias
  path with cycle protection, and record the text of the link that stands there
  (`LocalLink`, `synctree.Folder.LinkAt`; [sync-decision.md](sync-decision.md#symbolic-links)); observed
  facts are the followed target's, and the executor's upload precondition
  re-reads them the same followed way (`sync-execution.md`, Symlink Boundary
  Policy), so with `cross_filesystems` a file beneath a directory alias to
  another disk uploads. Without it such an alias is a mount boundary like a
  mounted folder: the alias alone is left out, never the entries beside it
  (`TestFullScan_AFollowedLinkToAnotherDiskHidesNothingBesideIt`). A link, or
  a folder reached through one, that leads back to a folder the walk is
  already in is kept as an empty folder, noted as one that leads back
  (`LocalStateRow.LeadsBack`), and walked no further: walked on, the
  same files would be found, and uploaded, a second time at a longer path
  (`TestFullScan_AFollowedLinkBackUpEndsThere`). `synctree.Folder` is the one
  place that says so: a full scan, the walk that watches a new folder and the
  look for a shared folder's folder ask it (`enterFolder`), and so does a step
  that reads a path (`sync-execution.md`, Symlink Boundary Policy). Such a folder
  is not watched either: what happens in it is seen where it leads to
  (`TestFolderCycle_IsEnteredByNoTraversal`)
- read every folder in one way (`walkFolder` in `scan_walk.go`), the sync
  folder, one in it and one a followed symlink leads to: what is recorded of an
  entry, and which folders are gone into and watched, does not hang on the way
  to it (`TestFullScan_SaysTheSameOfATreeBehindALink`). Each folder is read
  through a `synctree.Folder`: in the sync folder, or in what the last followed
  symlink on the way led to
- never let unreadable content look deleted (R-2.4.12): a folder or an entry
  that cannot be read, unless it vanished, and a followed symlink whose target is
  missing or unreadable each record a `local_read_denied` read boundary at that
  path (`recordUnreadable`); sync then leaves what is beneath it alone
- keep scanner/watch behavior aligned for hashing; case-collision detection is
  the scan's alone

Ignore invariants:

- product ignore/include policy is symmetric when a look is read
- ignored local items do not enter `local_state`
- remote observation persists raw manageable `remote_state`; reading a
  look applies the filter
- remote delta wake optimization is driven by whether a change's path or old
  path is visible under the current `contentFilter`; hidden-to-hidden changes
  advance raw observation state without waking planning
- if a synced path is absent from both filtered current views, reconciliation
  removes only the synced row

Observation may emit `SkippedItem`s for invalid or unsupported local content.
The engine reconciles those findings through one `ObservationFindingsBatch`
boundary, and `observation_findings.go` is the single constructor path for
those batches. A whole-drive scan's batch replaces the stored findings of
the types it manages; that is the only batch shape (the path-scoped shape
went with single-path observation, `sync-store.md`).

Observation-owned read-denied subtree boundaries stay boundary-scoped. The
durable batch records one boundary issue tagged with the matching read
`ScopeKey`; descendants are made unavailable from that boundary fact during
planning instead of receiving synthetic per-descendant issue rows.

Observation-owned local read findings use these rules:

- unreadable file -> `observation_issue(path, local_read_denied)` only
- unreadable directory boundary ->
  `observation_issue(boundary, local_read_denied)` with boundary `ScopeKey`
  `perm:dir:read:<boundary>`
- invalid or unsyncable local content -> observation issue only

No path is observed on its own for a retry or a trial: the
runtime replans from committed observation in the store and matches
`retry_work` rows against the resulting step set, while staleness is caught
at the side-effect boundary by executor live preconditions.

`Scanner.FullScan()` also returns direct `LocalStateRow` values for every
admissible currently observed local path. `local_state` persistence therefore
comes from current disk truth, not by replaying local change events against
the synced state.

Dry-run uses those same direct `LocalStateRow` values, but commits them, the
observation findings and the hashes it computed only to an isolated scratch store.
The durable runtime store keeps its prior committed snapshots, observation
issues, and block scopes unchanged during preview.

### Unavailable Is Not Absent

`local_state` holds only what the scan could represent, and SQLite reads a
synced path missing from it as deleted. `scanner_unavailable.go` therefore
turns every "could not represent" case into an observation issue on the
*synced* path; the look marks it as unavailable local truth,
and a folder issue is a read boundary (`perm:dir:read` scope) covering the
subtree:

- a synced path now occupied by a symlink sync does not follow, or by a FIFO,
  socket or device: `local_unsyncable_replacement` at that path;
- a synced item renamed to something that cannot go up (R-6.2.14): a name OneDrive refuses,
  a too-long path, an excluded name (a dotfile under `ignore_dotfiles`), a name that
  collides with another here, or a file that is too large. The walk and the collision
  check list each such entry (`leftOut`), and one rule judges them all
  (`recordMovedOutOfReach`): `local_unsyncable_replacement` at the old synced path, found by
  matching the entry's (device, inode) and kind against synced identities
  (`LocalObserver.syncedAs`). The item remembers where it was found so
  (`ScanResult.Away`, `l_away`). An app that saves by a rename puts a new file there,
  with a new number, so an entry that no number tells is the item last seen at its path, and the item is
  known by the new number from then on, as after a save at its place (`reading.takeAnew`), and so is what
  is in a folder that is out of reach and that the scan goes into
  (`TestRunOnce_WhatIsSavedOutOfReachIsTheItem`, `TestRunOnce_WhatIsSavedOutOfReachIsItselfAtAnothersPlace`,
  `TestRunOnce_WhatIsSavedInAFolderOutOfReachIsTheItem`). Another item that came to that path is not
  that (`TestRunOnce_WhatTookAPlaceInAFolderOutOfReachIsItself`). The path
  is right only until a folder in it gets another name or place, from the user or from sync, so the
  item remembers the folders too, by their numbers (`syncdomain.Sighting`), and each scan makes the path
  anew (`fullScan.whereAway`): the item is where the walk met it itself, and else in the lowest of its folders
  that has something of its name and kind, and when none has, where it was seen
  (`TestRunOnce_WhatIsOutOfReachIsLookedForWhereItWasToo`, `TestRunOnce_WhatIsAmongTwinsIsFoundByWhatItIs`). An entry with the number of one item where
  another was last seen may be either, unless a birth time tells, and both are kept
  (`TestRunOnce_WhatIsSavedOutOfReachWithTheNumberOfADeletedFileIsTheItemToo`). A file that is saved there while the scan
  reads it is not known until the next one (`TestRunOnce_WhatIsSavedOutOfReachDuringTheScanIsNotDeleted`).
  It makes no difference whether OneDrive has the folder. In a folder that the scan does not go into, the item is there as long as that
  folder is, as all that was synced in the folder is; in one that it goes into, something must be at the
  path (`TestRunOnce_WhatIsOutOfReachGoesWithItsFolder`,
  `TestWatch_VirtualTime_WhatIsOutOfReachGoesWithItsFolder`,
  `TestRunOnce_WhatIsOutOfReachGoesWithTheFolderAboveItsFolder`,
  `TestRunOnce_WhatIsOutOfReachGoesWithAFolderThatOneDriveRenamed`,
  `TestRunOnce_WhatIsOutOfReachGoesWithAFolderThatNeverWentUp`,
  `TestRunOnce_AnotherFolderIsNotTheOneThatWentWithItsFolder`,
  `TestRunOnce_WhatLeftItsFolderDoesNotGoWithIt`,
  `TestRunOnce_WhatWentWithItsFolderIsDeletedOnceItIsNotInIt`). What the user moves into an ignored folder
  is another question: no scan saw it there, and that the folder is there says nothing of what is in it,
  so it is a delete on OneDrive. The walk has read every
  synced item, and keeps those that are not at their places (`fullScan.elsewhere`), so an entry
  that cannot go up costs no question to the store. An item that only this side has, such as a new file
  that a download-only sync saw, is synced nowhere, so the store is asked for these by the numbers of all
  the entries at once (`SyncedState.OnlyHere`, `TestFullScan_AQuestionWithoutAnAnswerEndsIt`). Such an
  item has no finding, since OneDrive has nothing to keep: it is forgotten, and new wherever it can go up
  (`TestRunOnce_WhatWentWhereItCannotGoUpDoesNotWaitAtItsOldPath`). One that both sides had and that
  OneDrive deleted stays known, since that alone tells it from a shared folder's folder once it is back
  (`TestRunOnce_AKeptOwnFolderThatComesBackToItsNameStaysTheUsersOwn`, and with the folder it is in
  `TestRunOnce_AKeptOwnFolderThatComesBackInItsFolderStaysTheUsersOwn`), until something else gets its
  name (`TestRunOnce_TheOldNameOfAnOwnFolderThatCannotGoUpIsFree`). A synced item
  that the user had moved into such a folder, a synced or a new one, is not gone either
  (`TestRunOnce_WhatWasMovedIntoAFolderWhoseNameCannotGoUpIsNotDeleted`). A finding
  hides its path, so what stands now at the place of an item found elsewhere, or in a folder there,
  cannot go up either, and is judged by the same rule in turn (`fullScan.standingAt`), each entry once
  (`scannedPath.isLeftOut`). What is recorded of a folder that is out of reach stands for what is in it
  there (`fullScan.wentWithFolder`), and for nothing that was in it and is at another place: that is recorded
  for itself (`TestRunOnce_WhatWaitsAtAnothersPlaceIsNotAFileWithItsName`). By number or
  by path, the entry says where an item went only when the item is not at its place
  (`fullScan.isAtItsPlace`), which is judged once the walk has ended. A new file at a synced file's
  place is that file, saved
  anew: an editor renames the old one to a backup, `doc~`, which stays, and held for that, the
  file would not go up as long as it does
  (`TestRunOnce_AFileSavedBesideItsBackupIsTheFile`,
  `TestWatch_VirtualTime_AFileSavedBesideItsBackupIsTheFile`,
  `TestRunOnce_AnotherKindAtThePlaceOfAnItemOutOfReachIsNotTheItem`). Such a file has that very name:
  one at a name that only OneDrive takes for it is another file
  (`TestRunOnce_ANewFileWithANameLikeThatOfOneOutOfReachIsNotIt`). What was in a folder went
  with it, so a new folder at its place is the synced one only when all that was
  synced in it is at its place there
  (`TestRunOnce_AFolderAtTheNameOfOneOutOfReachIsItWhenNothingIsMissing`,
  `TestRunOnce_AnIncompleteFolderBesideWhatCannotGoUpDeletesNothing`). What took the place can be
  another synced item, though (`fullScan.hasOtherAt`), known by its number, or by the path once an app
  has saved it anew. Where a disk records no birth times, the content has to prove a file too
  (`synctree.FileFacts`, R-2.17.1): the number of a deleted file goes to the next new one, and held
  for that, a save would not go up
  (`TestRunOnce_AFileSavedWithTheNumberOfADeletedOneIsNotThatOne`). So another synced file there that
  was written over since is a new file on such a disk. Otherwise what took the place is not the item:
  both are out of reach, and OneDrive keeps both where it
  has them. The name of the second can go up, so its finding says that it waits for the first
  (`TestRunOnce_AnItemOutOfReachOutlivesAnotherAtItsPlace`,
  `TestRunOnce_AFolderWithAnotherItemInItIsNotTheOneOutOfReach`,
  `TestRunOnce_WhatIsSavedAtThePlaceOfAnItemOutOfReachIsTheOneThatTookIt`,
  `TestRandomNamesOutOfReach_DeleteNothing`). That holds too for an app that writes the new file under
  a name that syncs, if that one went up before it took the file's place
  (`TestRunOnce_AFileWhosePlaceAnotherItemTookIsKeptWithItsBackup`), and for a folder with the new one's
  name in another case, or in a folder that was renamed
  (`TestRunOnce_ANewFolderAtThePlaceOfOneOutOfReachDeletesNothing`). One that OneDrive has none of
  yet is a new file (`TestRunOnce_ANewFileThatASyncHasSeenIsTheFileWhosePlaceItTakes`). Of files with
  one stored form, none of which is the synced one, the path's row does not say which file it is, so
  that the synced one is found where it went (`TestRunOnce_AnItemAmongTwinsOutlivesAnotherAtItsPlace`). An item that is at its
  place by a followed symlink, to which the skipped name is a second way, is there too, with
  all that was deleted in it (`TestRunOnce_AFolderThatALinkLeadsToIsAtItsPlace`). The item is
  thus kept as long as something is where it went, and is gone when nothing is, whatever else cannot go up or be
  read, and whatever had the name before
  (`TestRunOnce_WhatIsSavedUnderANameThatCannotGoUpIsNotDeleted`,
  `TestRunOnce_ANameThatCannotGoUpHoldsNothingOnceItsItemIsBack`,
  `TestRunOnce_ANameThatCannotGoUpKeepsItsItemMeanwhile`). A watch gets no event
  for a refused or excluded name, so there the delete goes out with the next plan, or after the
  next safety scan, five minutes later at the most
  (`TestRunWatch_VirtualTime_WhatIsDeletedUnderANameThatCannotGoUpIsDeletedByTheNextScan`). What is renamed
  so and saved anew between two scans was seen by neither: that is a delete on OneDrive (recycle
  bin), and so is such a rename on a disk without file numbers. What is moved into a folder with
  a refused name, which the scan does not go into, is kept, since that folder is a read boundary
  (`TestRunOnce_WhatIsMovedIntoAFolderThatIsNotReadIsNotDeleted`). A disk gives a
  deleted entry's number to the next new one, so where no birth time tells, the
  entry only may be the item. That is enough to hold a delete, which then runs once
  the entry is gone or the user deletes the OneDrive copy, and the message says "may".
  A file is never a synced folder, or a folder a file, so there the delete runs
  (`TestLeftOutEntry_IsASyncedItemOnlyOfItsKind`). For both kinds of
  `local_unsyncable_replacement` the scan did look: the item is known not to be at
  its path, only where it went may be a guess. The look passes that on, of an item that was found
  elsewhere by its number in the store (`Listing.Away`) and of a replaced one by its path (`Entry.Elsewhere`), so
  an item OneDrive has lost too is forgotten, and the
  condition ends with the next scan
  (`TestRunOnce_AnItemMovedOutOfReachEndsOnceItIsDeletedOnOneDrive`). Under every
  other issue here nothing is concluded until the path can be read
  (`TestRunOnce_FilesInAnUnreadableFolderAreJudgedOnceItCanBeRead`). Other hard links
  of a file change nothing: what counts is whether something is at the synced name, and another name that
  is a synced item of its own is not where the first one went
  (`TestRunOnce_AHardLinkedFileOutOfReachIsNotDeleted`). A new name is where the item went only if it can
  go up (`fullScan.hasNewName`): one whose name collides, or that waits, has a row too, but cannot
  (`TestRunOnce_TwoHardLinksThatCollideAreNoNewName`);
- an entry the walk listed but could not stat (any error but ENOENT) and a
  file whose content could not be hashed: a read boundary or a hash error,
  never an empty hash that reads as a change. A file that is not there any more when it is
  hashed (it moved, was deleted, or a folder or a link that sync does not follow took its place,
  `isFileThere`; or it was not found, and an app that saves by a delete and a new file has put one
  there since, `TestRunOnce_AFileThatIsBackAfterItWasHashedIsNoFinding`) has no finding and no row: what was synced at its path, or was that file before
  it moved there, is not known until the next scan (`ScanResult.Lost`, `ScanResult.Unsure`,
  `TestRunOnce_AFileThatIsGoneWhenItIsHashedWasNotEdited`,
  `TestRunOnce_AFileThatIsGoneWhenItIsHashedWasNotDeleted`,
  `TestRunOnce_AFileThatCannotBeHashedWasNotEdited`). When a file is, the scan looks at the sync
  folder again, and ends as unavailable if that has gone
  (`TestRunOnce_ASyncFolderThatGoesWhileItsFilesAreHashedEndsTheSync`). The same goes for a file that is
  another one when it is opened to be hashed (`synctree.OpenFileOf`). The hash error is
  stored as `hash_error`: it covers a panic in a hash worker and any read
  error of a file that is there but "permission denied" (which is
  `local_read_denied`); `status` shows it as the `hash_error` condition, and its truth verdict is unavailable local truth
  (`truthVerdictForIssueType`, sync-store.md);
- the top of a mount: a folder that is in another mount than the folder that has its name
  (`synctree.IsMountTop`, `isMountTop` in `folder_descent.go`). Linux says which mount each is in
  (`STATX_MNT_ID`), which also tells a folder of the same disk that is mounted there too;
  elsewhere, and before Linux 5.8, their devices say it. A followed link to any folder in
  another mount counts, since the disk around that folder can come and go
  (`TestIsMountTop`, `TestIsMountTop_ALinkIntoAnotherMount`,
  `TestRealMounts_TheDiskAroundTheFolderOfALinkComesOrGoes`). Nothing tells that from a link that is
  given another folder there, or from a replaced one, so those wait for the user too
  (`TestRealMounts_AnotherFolderBehindALinkToAnotherDiskIsSyncedAfterAReset`). Unless `cross_filesystems = true` no traversal goes
  into it, the walk that watches a new folder no more than the scan, and the scan records it as
  `local_mount_boundary` (R-6.2.15, `TestMountTop_IsEnteredByNoTraversal`). Its row, and with it
  the synced item, keeps the bit (`LocalMountTop`). The mounts or devices compared are read together and
  kept nowhere, because their numbers are given again. The sync folder is proven to be the
  synced one at the start of every walk (`validateFullScanRoot`). A disk that comes
  or goes between the look at a folder and its listing makes nothing gone: the walk then reads
  another folder than it met, and the folders are read again (`folderReading.isAnother`,
  `TestRealMounts_OneThatComesOrGoesDuringTheScanIsNotDeleted`);
- a scan does not judge whether a folder is the one that was synced at its place: the decision
  does (sync-decision.md, Not seen is not gone), and what it finds is the
  `local_mount_missing` of `status` until the next decision (`saveOutOfSight`,
  `TestRunOnce_MountMissingClearsWhenTheSyncedFolderIsThere`). A type of its own tells it from a mount to
  set `cross_filesystems` for (`TestRunOnce_ADiskThatIsNotMountedIsMissingNotABoundary`). `drive
  rebind-root` changes nothing in it (`TestRunOnce_ARebindKeepsEveryDiskThatIsNotMounted`).
  A synced top of a mount that is missing altogether is no read boundary: what was in it
  reads as deleted, and the hold keeps those deletes for confirmation
  (sync-decision.md, Deletes That Wait for the User,
  `TestRunOnce_ADiskGoneForGoodIsForgottenOnceItsFolderIsRemoved`);
- `local_unsyncable_replacement` and `local_mount_boundary` are managed issue types of the
  local findings batch like the scanner's other findings
  (`LocalObservationManagedIssueTypes`): a
  full scan that no longer reports the path clears the durable issue and its
  read-boundary scope, so a restored file or a folder that is no mount any more syncs again.
  Were they written once and never cleared, a symlink put back as a
  file, or a folder unmounted again, would stay unavailable truth for good and
  its edits would never upload.

Every issue type a local scan reports is a managed type of the local findings
batch: `invalid_filename`, `path_too_long`, `file_too_large`,
`case_collision`, `local_read_denied`, `hash_error`,
`local_unsyncable_replacement`, `local_mount_boundary`
and `local_interrupted_removal`. Every full scan re-reports a finding whose cause
is still there, so the scan that no longer reports one has proven it gone and
clears it; a type left out would keep its condition for good after its cause is
gone, as the report of a leftover `.detach` file would outlive the file. The list is checked
against the scanner's source
(`TestLocalObservationManagedIssueTypes_ManageEveryTypeALocalScanReports`):
every `IssueType` constant named in a production file that builds a
`SkippedItem` must be managed or carry a recorded reason for staying
unmanaged (`local_mount_missing` does: the decision finds it and clears it), and every managed type must be one a local scan
reports, since a full scan would otherwise delete a condition another writer
owns, or carry a recorded reason for being cleared by the scan alone. One
does: `removed_folder_kept`, which a removed shared folder's release records
after the run's last plan (sync-engine.md), so that a release that runs again
records only what is still there and a folder shared again keeps no stale
report. The store enforces the same rule at run time: a batch that reports an
issue of a type it does not manage is refused, naming the type and the path
(`sync-store.md`).

Only a regular file is ever set aside by a removal, so only a regular file
under a `.onedrive-go.*.detach` name is reported as `local_interrupted_removal`.
A folder, FIFO or other entry with such a name is the user's own: the content
filter excludes it like every entry with that name (it is neither synced nor
walked), and nothing is reported.

In watch mode every full scan goes to the engine with its finding set
(`SendScan`), the empty set included, because the
empty set is what clears the last finding. The safety scan, the recovery scan
and the scans while there can be no watcher are one (`runSafetyScan`).

A synced item moved *into* an excluded folder is still invisible: the walk
does not descend excluded folders, so its identity is never seen. That case
remains a delete on OneDrive (recycle bin) until the comparison can carry
skipped identities (see the WS5 comparison work).

In watch mode an event at a name sync leaves out marks nothing. A synced item
renamed to one has an event at the name it had, too, and the scan of the plan
that this one asks for finds the item under the name it has now.

## Logging

What observation decides about an item gets one Debug record naming the path
and the reason; what it finds unchanged is only counted, since a record per
file per scan would fill the log with a large tree's silence.

- **Full scan** (`scan_log.go`). A record for each new folder, new file,
  changed content and skipped entry, and a closing record with the counts
  (rows, unchanged, hashed, hashed with the same content, skipped) and the
  elapsed time. A watch session scans every few minutes and finds the same
  symlinks and excluded files each time, so an entry is logged when a scan
  first finds it in that condition and counted afterwards. Each kind stops at
  `scanNoticeLimit` records. A one-shot scan starts and ends at Info. A
  watch's safety scan reports at Info only when it found a change no scan
  before it had, a missing synced item included, so an idle watch stays silent
  at Info (`TestFullScan_LogsWhatItDecidedAndCountsTheRest`,
  `TestSafetyScan_ReportsAtInfoOnlyWhenItFindsSomethingNew`).
- **Watch events.** Each event's outcome is logged: a row or delete sent, a
  hash scheduled, a write that changed nothing, a delete for a path that still
  exists, an entry skipped. Attribute changes and writes to skipped entries
  are counted in the next safety scan's record, because an application can
  write to an excluded file many times a second
  (`TestWatchHandlers_LogWhatBecameOfEachEvent`).
- **Change list** (`item_converter_log.go`). A record per item left alone or
  reported without all of its facts, and a closing record with the counts
  (`TestFullDelta_LogsWhatTheChangeListHolds`). The store records each item a
  window changed, with where it now is, up to `observedLogLimit`
  (`TestCommitObservationWindow_LogsWhatChanged`).
- **Socket.IO.** Records name the kind of packet and the event, never the
  content: the open and connect packets carry the session ID, and the endpoint
  URL is itself a credential
  (`TestSocketIOWakeSource_LogsPacketsWithoutTheirContent`). Pings and pongs
  are counted in the connection's closing record.

## Watch Prefiltering

Local watch prefiltering has to be
directory-capable before stat/type resolution: when an fsnotify event arrives
with unknown kind, content filtering treats the path as visible if either a file
or a directory at that path could be sync-visible. That preserves timely watch
behavior for exact included directory roots and include ancestors while the later
stat/type-aware observation stage performs the authoritative file-vs-directory
decision.
