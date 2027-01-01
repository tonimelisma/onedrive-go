# Sync Execution

GOVERNS: internal/sync/internal/syncexec/executor.go, internal/sync/internal/syncexec/executor_move.go, internal/sync/internal/syncexec/executor_outcome.go, internal/sync/internal/syncexec/executor_delete.go, internal/sync/internal/syncexec/executor_preconditions.go, internal/sync/internal/syncexec/executor_transfer.go, internal/sync/internal/syncexec/transfer_progress.go, internal/sync/internal/syncexec/unfinished_creates.go, internal/sync/internal/syncexec/worker.go, internal/sync/internal/syncexec/completion.go, internal/sync/internal/syncexec/executor_test_seams.go, internal/sync/internal/syncexec/step.go, internal/sync/internal/syncexec/change_gate.go, internal/sync/internal/syncexec/doc.go, internal/sync/internal/syncsched/*.go

Implements: R-2.2.5, R-2.3.1, R-2.13.2, R-5.10.2, R-2.4.6, R-2.8.6, R-2.8.7, R-2.8.10, R-2.14.2, R-6.2.3, R-6.2.4, R-6.2.12, R-6.2.15, R-6.4.4, R-6.6.17, R-6.8.7, R-6.8.8, R-6.8.9, R-6.4.9, R-6.10.30, R-6.7.37, R-2.12.8, R-2.12.9, R-2.12.10

## Overview

Execution takes the steps of a decision (`StepWork`, `step.go`), runs them on
workers, and reports one `Completion` per finished step, which carries that
step. The worker builds it in one place (`NewCompletion`, `completion.go`). It is where a
Graph failure becomes the facts a completion records -- the status, the
server's Retry-After and the server's answer (`classifyServerAnswer`, the one
table from status, Graph code and message to `syncdomain.ServerAnswer`) --
read once from the error the completion carries; the request-timeout and
unreached families the engine's classifier reads (`IsRequestTimeout`,
`IsServiceUnreached`) live beside it, because the executor is the package that
reads Graph's errors (`TestNewCompletion_RecordsTheServerAnswer`).
The engine makes the decision and its steps (`engine_current_plan.go`,
`engine_step_work.go`), and `engine_runtime_start.go` hands them over
(sync-engine.md, "Carrying Out A Decision").

The executor does **not** own retry policy, durable failure classification, or
scope lifecycle. It performs one step and reports the concrete outcome.

## Ownership Contract

- Owns: worker execution, the checks right before a side effect, and what each step left
- Does Not Own: what to do and in which order, retry scheduling, scope activation policy, or store schema
- Source of Truth: the step of the item that each `StepWork` carries out plus the rooted capabilities injected into the executor
- Allowed Side Effects: sync-root filesystem mutation, Graph transfer calls, and the record of each step
- Store Access: the worker pool sees the store only as `StepRecords` (`step.go`): the note of a step before it runs, taking it back, and the record of what it left
- Mutable Runtime Owner: workers own only step execution. The engine owns
  runtime quiescence, held-work timing, admission and the order of the work
  above the worker pool.
- Graph Access: the executor declares the item calls it makes (`ItemClient`, `executor.go`: the child lookups and the conditional writes); the engine hands its wider `ItemClient` over (sync-engine.md, `engine_graph_seams.go`).
- Cancel Causes: the worker pool declares its own (`ErrStepReturned`, `ErrWorkerPoolStopped`, `worker.go`) over `syncdomain.CancelCauseError`, so a request it interrupts still reads as canceled; the engine's tests name them, so they stay exported.
- Error Boundary: Workers and executor helpers return concrete step outcomes and execution errors; the engine classifies those outcomes into retries, failures, scope transitions, and durable state changes.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The executor's and its worker pools' test seams are one `Hooks` value (`executor_test_seams.go`), passed to `NewExecutorConfig`; its zero value hashes with QuickXorHash, keeps the full detached store-access and outcome-commit bounds and makes every crash point a no-op (R-6.10.29). | `TestHooks_ZeroValueIsProduction` |
| Stopping the worker pool waits for every goroutine it started, so nothing of it runs or logs afterwards (R-6.3.4). | `TestWorkerPool_StopWaitsForEveryGoroutineItStarted` |
| The executor configuration is built whole from `ExecutorInputs` or refused, naming the first missing required input (R-6.10.30). | `TestNewExecutorConfig_RejectsEachMissingRequiredField` |
| A download replaces an existing local file only when its content hashes to the planned version, or to the synced state's local hash when the plan has no hash, so an unsynced edit that kept size and mtime survives (R-2.2.5). | `TestExecutor_Download_LocalContentDiffersFromSyncedIsSuperseded` |
| A remote move whose item already sits at the destination succeeds without a Graph call, also while OneDrive's list still names the old place. | `TestExecutor_RemoteMove_ItemAlreadyAtDestinationSucceedsWithoutMoving`, `TestRunOnce_ALostMoveAnswerIsNotAskedTwice` |
| The eTag a remote move gave a file is recorded with the move when it covers nothing else: the move of a file is conditional, or the item was already at its destination with a hash known equal. Otherwise an edit on OneDrive can be behind it, and the next look reads the item (R-2.17.3). | `TestStepResult_AnETagThatMayCoverAnEditIsNotRecordedAsTheMoves`, `TestRunOnce_ASecondRenameNeedsNoChangeListToFollowTheFirst` |
| Folder eTag churn from descendant changes neither supersedes a folder move nor conditions it, while a file's eTag mismatch still supersedes. | `TestExecutor_RemoteMove_FolderETagChurnFromChildrenDoesNotSupersede`, `TestExecutor_RemoteMove_FileETagMismatchStillSupersedes`, `TestRunOnce_LocalFolderMoveSurvivesFolderETagChurn` |
| A step records observed or proven local facts, keep a pending remote edit visible, and folder creates record local filesystem identity. | `TestStepResult_AMoveHereKeepsWhatIsKnownOfTheFile`, `TestExecutor_CreateLocalFolder_RecordsFilesystemIdentity` |
| Edit/edit and create/create conflicts keep both versions: the file here gets a conflict name, OneDrive's version comes down at the path, and the copy goes up. | `TestRunOnce_ConflictingEditsOfAnNFDNamedFileKeepBoth`, `TestRunOnce_AConflictCopyIsNoRenameWhenTheDownloadAfterItFails`, `TestRunOnce_AConflictCopyAtThePassBoundIsUploaded` |
| A file edited here and deleted on OneDrive goes up again, while a stale local delete ends as superseded, so that the next look decides instead of the executor. | `TestExecutor_Conflict_EditDelete_RecreatesRemoteFromLocal`, `TestExecutor_LocalDelete_HashMismatch_ReturnsStalePrecondition`, `TestExecutor_LocalDelete_NoSyncedHashAndChangedFile_PreservesLocalContent`, `TestExecutor_LocalDelete_SizeAndTimeProveNothing`, `TestExecutor_LocalDelete_NoSyncedEvidence_PreservesLocalContent` |
| Every step of an item is written down before it changes its side, and the worker records what it left before it reports the end, also as the run is being stopped. | `TestWorkerPool_RecordsTheStepsItRan`, `TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled`, `TestStoreItems_ACrashLosesTheRecordNotTheNote` |
| A link that came since the look stops every mutating step beneath it, with the target content outside the sync root left byte-identical. | `TestExecutor_Download_SymlinkedAncestorIsBlocked`, `TestExecutor_LocalMove_SymlinkedAncestorSourceIsBlocked`, `TestExecutor_LocalMove_SymlinkedAncestorDestinationIsBlocked`, `TestExecutor_CreateLocalFolder_SymlinkedAncestorIsBlocked`, `TestExecutor_LocalDelete_SymlinkedAncestorReturnsStalePrecondition`, `TestExecutor_LocalDelete_AliasItselfStillRemovesOnlyTheSymlink`, `TestExecutor_LocalMove_WithoutSymlinkBoundarySucceeds` |
| Uploads read through a followed alias: a file beneath a directory symlink whose target is outside the sync root uploads with the target content, its followed facts are still checked against the plan, the same path still refuses a download, and a path that lexically leaves the root is refused. | `TestRunOnce_FollowSymlinks_UploadsFileInsideDirectoryAliasOutsideRoot`, `TestExecutor_Upload_UnderFollowedDirectoryAliasSucceeds`, `TestExecutor_Upload_UnderFollowedDirectoryAliasDetectsChangedTarget`, `TestExecutor_UnderFollowedDirectoryAlias_UploadReadsButDownloadStaysRefused`, `TestExecutor_Upload_PathLeavingSyncRootIsRefused`, `TestExecutor_Upload_SymlinkAliasSourceUsesFollowedTargetPrecondition` |
| What is deleted or renamed behind a followed link is so on OneDrive too, at the link's name, and nothing is deleted there because a link leads nowhere or elsewhere, or is not followed. | `TestRunOnce_AChangeBehindALinkReachesOneDrive`, `TestExecuteRemoteDelete_BehindAFollowedLink`, `TestRunOnce_ALinkThatLeadsNowhereDeletesNothingOnOneDrive`, `TestRunOnce_ALinkThatLeadsElsewhere`, `TestRunOnce_ALinkDeletedHereLeavesWhatItLedTo` |
| Local deletes and download overwrites act only on the inode they verified, keep a file replaced or written mid-check and one whose synced content is unknown, and leave no copy behind. | `TestDeleteLocalFile_RemovesTheVerifiedFile`, `TestDeleteLocalFile_FileReplacedMidHashSurvives`, `TestExecutor_Download_TargetSavedDuringTheLastCheckIsKept`, `TestExecutor_Download_LocalContentDiffersFromSyncedIsSuperseded`, `TestRemoveVerifiedRegularFile_RemovesTheVerifiedFile`, `TestVerifiedOperations_FileReplacedDuringVerifyIsKept`, `TestVerifiedOperations_InPlaceWriteAfterVerifyIsKept`, `TestRemoveVerifiedRegularFile_PutsBackAFileThatCannotBeRemoved`, `TestRunOnce_RemoteDeleteLeavesNoCopyBehind`, `TestRunOnce_DownloadOverwriteLeavesNoCopyBehind`, `TestFullScan_LeftoverSetAsideFileIsReportedNotDeleted` |
| A recursive remote folder delete refuses to run while the folder holds anything; a remote delete re-checks local absence and the sync folder identity; a local folder delete over only ignored children converges and the folder stays deleted online until it holds something sync sees. | `TestExecuteRemoteDelete_FolderWithUnobservedChildIsStale`, `TestExecuteRemoteDelete_AFolderIsListedUpToItsFirstChild`, `TestRunOnce_LocalFolderDeleteKeepsRemoteChildAddedAfterObservation`, `TestExecuteRemoteDelete_LocalPathReappearedIsSuperseded`, `TestExecuteRemoteDelete_AFileReplacedHereRunsOnlyWhileThePlannedItemHoldsThePath`, `TestDeleteLocalFolder_OnlyIgnoredChildrenConverges`, `TestRunOnce_RemoteFolderDeleteWithIgnoredLocalFileConverges`, `TestRunOnce_FolderRecreatedWhereAKeptFolderWasIsCreatedOnline` |
| Through the engine, a child edited online after observation stops the folder delete and the edit comes back down; a folder back locally before its delete runs stays on both sides; and local absence still holds below a regular file and across a type change, so those remote deletes run. | `TestRunOnce_RemoteFolderDeleteRefusesAChildEditedOnlineAfterObservation`, `TestRunOnce_RemoteFolderDeleteRefusedWhenTheFolderIsBackLocally`, `TestExecuteRemoteDelete_LocalAbsenceHoldsBelowAFileAndAcrossATypeChange` |
| A crash right after a local delete removed the file or right after OneDrive deleted an item, before either outcome commits, recovers: nothing is deleted twice, re-uploaded or downloaded again (crash points `delete.local_done` and `delete.remote_done`). | `TestCrashRecovery_DeleteBoundariesDeleteOnce`, `TestCrashRecovery_EveryCrashPointConverges` |
| A crash after the file at a move's destination was deleted and before the move recovers: the next look finishes the move with no delete on OneDrive, no conflict copy and no upload (R-2.17.9). | `TestCrashRecovery_ReplacingMoveBetweenItsTwoStepsFinishesTheMove` |
| Executor live preconditions reject stale work at the side-effect boundary without mutating local or remote state. | `TestExecuteRemoteDelete_NotFoundPreflightReturnsStalePreconditionAndDoesNotDelete`, `TestExecuteRemoteDelete_ETagMismatchPreflightReturnsStalePreconditionAndDoesNotDelete`, `TestExecuteRemoteDelete_TransientPreflightFailureIsOrdinaryFailure`, `TestExecutor_RemoteDelete_UsesConditionalETagFromPreflight`, `TestExecutor_RemoteDelete_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_RemoteDelete_WrongDrivePreflightReturnsStalePrecondition`, `TestExecutor_RemoteDelete_StalePathPreflightReturnsStalePrecondition`, `TestExecutor_RemoteMove_StaleSourcePreflightReturnsStalePrecondition`, `TestExecutor_RemoteMove_UsesConditionalETagFromPreflight`, `TestExecutor_RemoteMove_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_IntoAFolderThatIsGone`, `TestExecutor_Upload_SourceHashChangedBeforeTransferReturnsStalePrecondition`, `TestExecutor_Download_TargetAppearsBeforeRenameReturnsStalePrecondition`, `TestExecutor_Download_MountRootAllowsGraphDriveRootPath`, `TestExecutor_LocalMove_MissingDestinationParentIsStale`, `TestExecutor_LocalMove_LocallyEditedSourceStillMovesAndKeepsTheEditPending`, `TestExecutor_LocalMove_FolderIdentityChangedReturnsStalePrecondition`, `TestExecutor_LocalDelete_FolderIdentityChangedReturnsStalePrecondition`, `TestExecutor_LocalDelete_SymlinkedAncestorReturnsStalePrecondition` |
| On a byte-exact filesystem every local operation addresses an existing entry by its spelling on disk: an NFD-named file uploads in one pass, a remote edit replaces it in place, a remote delete, rename or move removes or moves it, a conflict copy preserves it, an NFD-named folder receives remote additions inside itself and is deleted, a remote delete is superseded when the NFD-named file is back, and the permission probe reports the stored boundary (R-2.13.2). | `TestRunOnce_LocalNFDNamedFileUploadsInOnePass`, `TestRunOnce_RemoteEditReplacesTheNFDNamedLocalFile`, `TestRunOnce_RemoteDeleteRemovesTheNFDNamedLocalFile`, `TestRunOnce_RemoteMoveMovesTheNFDNamedLocalFile`, `TestRunOnce_ConflictingEditsOfAnNFDNamedFileKeepBoth`, `TestRunOnce_NFDNamedLocalFolderReceivesAdditionsAndIsDeleted`, `TestExecuteRemoteDelete_NFDNamedLocalFileBackIsSuperseded`, `TestPermHandler_HandleLocalPermission_ProbesTheNFDNamedFolder` |
| Workers count the steps a live check superseded, and no failure among them. | `TestWorkerPool_SendResultCountsAStepALiveCheckSuperseded` |
| A worker records what a step left on a context detached from the pool's cancellation and bounded by `OutcomeCommitTimeout`, so a shutdown landing between the transfer and its commit still records the finished work, and after the cancel it still hands the engine every completion its channel has room for, so the stopping run's drain records that result too; one it has no room for is dropped and said at Debug. | `TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled`, `TestWorkerPool_AStoppedPoolDeliversEveryCompletionItHasRoomFor`, `TestWorkerPool_ACompletionDroppedAfterTheStopIsLogged` |
| Watch-mode replan keeps old-runtime work out of dispatch once it is no longer current and keeps the wish for a plan across recoverable local-observation failure. | `TestLoop_RunNonDrainingWatchStepPrioritizesADuePlanOverDispatch`, `TestLoop_QueuePendingReplanRetiresOldOutbox`, `TestLoop_PendingReplanLocalObservationFailureAsksForALaterPlan`, `TestLoop_IdleReplanLocalObservationFailureAsksForALaterPlan` |

## Worker And Dependency Model

The executor configuration and each worker pool are built in one call:
`NewExecutorConfig(ExecutorInputs)` and `NewWorkerPool(WorkerPoolInputs)`.
The configuration's required inputs (item client, downloader, uploader,
transfer manager, sync tree, drive, logger, clock) are refused when zero, naming the field
(R-6.10.30, `TestNewExecutorConfig_RejectsEachMissingRequiredField`);
nothing changes either after it is built, so no worker can see a
configuration half set up. A pool adds its `StepRecords`, where the
steps it runs are written down; an executor no pool runs has none. The engine builds the configuration once in
`newEngine`, and a pool per pass (one-shot) or per watch session, passing its
perf collector and its serialize test seam into the pool's inputs.

Workers run steps concurrently up to the configured worker limit; the engine
hands over a step once nothing it waits for is under way (sync-engine.md,
"Carrying Out A Decision").
The engine owns the worker pool lifecycle and completion drain. In watch mode,
the worker dispatch channel is intentionally unbuffered so not-yet-started
steps remain in the engine-owned outbox until a worker is ready to receive
one. The worker completion channel remains separately buffered so workers can
report completed steps without reintroducing a hidden dispatch backlog.
`WorkerPool.Stop` returns once every goroutine the pool started has ended, the
one that logs the end and closes the completion channel included.
When a replan signal is already ready, the watch loop consumes it before
enabling the dispatch send for the current step, so the old outbox is retired
instead of racing an idle worker receive.

Of each step (`StepWork`, `step.go`):

- Every step of an item is written down before it changes its side
  (`StepRecords.NoteStep`), a move once its checks have passed. The note is the step's
  own (`syncdecide.Begun` on `Step.Before`, `Executor.note`), and the executor
  reads what an earlier try left from it. The note of a create on
  OneDrive gets the new item's ID as soon as OneDrive tells it, and the note of
  a download the identity of the downloaded temporary file before that file is
  renamed over the old one: a crash after the rename finds its own file, also
  when the old one has a second hard link. That note comes before the last check
  of the target (`DownloadOpts.ReadyToPublish`), since a commit of the store takes
  time in which the user can save the file
  (`TestExecuteDownload_ASaveWhileTheStepIsWrittenDownIsKept`). The folder of a
  shared folder is no item: it is made or renamed first and its own record is
  written after, and until then the next scan finds it by its identity
  ([sync-shortcut.md](sync-shortcut.md)).
- A transfer also tells the `ChangeGate` when OneDrive has answered it (`answered`):
  a download at the first byte beyond what was there, an upload when its content is
  asked for, its item and its session being there. That leaves its room in the
  drive's pace to others (sync-engine.md "The pace of a drive").
- A transfer tells the `ChangeGate` when it only moves bytes (`goOut`) and comes
  in again before it changes a side: a download when its file is ready to take its
  name, an upload before the request with its last byte
  (`driveops.UploadOpts.Changes`). While a look is made nobody comes in
  (`TestChangeGate_ALookAndAChangeNeverMeet`). A look settles the notes it finds, so
  a step that one has met writes its note again as it comes in
  (`TestExecutor_WritesItsNoteAgainAfterALook`). One that the new decision does not
  want is ended while it is out, so it changes nothing any more; it ends as
  superseded and may take back the empty item it had made
  (`TestChangeGate_WhatIsEndedStaysOut`). All this belongs to one try of the step,
  which the worker begins and ends (`runStep`): the next try is ended for
  itself, and a read that an earlier one gave up on does not speak for it
  (`TestChangeGate_AnEndedTryStaysEnded`). A try whose note the store refused
  changes nothing more either (`TestExecutor_ARefusedNoteStaysRefused`). A stop of
  the run ends the wait for a look, and what the step has done is recorded all the
  same (`TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled`).
- An operation finds folders on OneDrive by the IDs the step names
  (`StepWork.In` and `Into`), not by a synced state.
- The worker records what a step left (`RecordStep`) before it reports the
  step as done, so an end the engine learns of is always in the store.
- What a step changed here is on the disk before that record. The sync tree sees
  to it: every operation of `synctree.Root` that changes a name flushes the folders
  it changed before it returns, so whoever writes the change down, the worker or
  the placement of shared folders, has nothing to remember. A power loss that undid
  the change and kept its record would leave the old name as one the user gave, and
  a folder just made as one the user deleted
  (`TestRoot_WhatItChangesIsOnTheDiskWhenItReturns`,
  `TestWorkerPool_AChangeHereIsOnTheDiskBeforeItIsRecorded`). An operation that
  could not flush fails; a folder it made is taken away again, or the next try would
  take it for somebody else's
  (`TestRoot_MkdirExact_TakesAwayAFolderItCouldNotSave`).

The step carries what the look saw, and nothing is compared with the store
again before it runs: what changed since is found by the live checks right
before the side effect (Executor Live Preconditions), or by the next look.

A local move's source with a new inode that still holds the synced content
(size and hash) is the synced item: a folder rebuilt with the same files gives
each a new inode (`TestRunOnce_RemoteRenameInsideLocallyRecreatedFolderConverges`).
A file replaced at the path by a different one (new inode, other content) is a
new local entry, never the source of a move
(`TestRunOnce_RemoteMoveOfAFileTheUserReplacedLocallyKeepsBoth`).

A remote move whose item already is at its destination, otherwise unchanged, is
done rather than stale (`StepWork.movedThere`): an earlier attempt got there
and its answer was lost. OneDrive's list can go on naming the old place for a
while, and superseded, the same move would be planned again until the list
catches up (`TestRunOnce_ALostMoveAnswerIsNotAskedTwice`).

A step records only what was observed or proven (R-2.17.3,
`Outcome.Facts`). A move here keeps what is known of the file: the
precondition proved the source, and a rename preserves content, size, mtime and
identity. The one fact a rename changes is a file's inode change time (Linux
filesystems update it), so the executor records the one the rename gave it, which
`Root.Rename` and `Root.RenameNoReplace` read before they flush the folders, when
that entry still has the moved file's identity and, just before the rename, still
had the change time known of it (`isAsKnown`). The move takes a file along that was
edited since the look, and does not vouch for it, so the next scan reads it
(`TestRunOnce_AnEditOfAFileAboutToBeMovedIsUploaded`; `movedHere`,
`TestRunOnce_AppliedMoveLeavesTheSyncedStateCurrent`,
`TestRunOnce_AnEditOfAFileJustMovedIsUploaded`). A move on OneDrive says
nothing about content, so an edit waiting on either side still waits after it.
A download records the size, time and identity its temporary file had before it
took its name, and the change time the rename gave it: the user can save the file from the moment it has
its name, and a look at it after the flush would record the save as the download,
also one that kept the size and set the time back
(`TestRunOnce_ASaveOverADownloadJustPutInPlaceIsUploaded`).

The workers count every step a live check of the executor superseded in one
counter. Which side had changed, and how, is in the step's error, which the log
has at Debug.

Local delete verifies before it destroys, and the verification has to hold
when the synced state carries no hash. The scanner records an empty hash when
hashing a file fails, so an unhashed synced row is a normal state rather
than a corrupt one. Deleting on that row without a check would remove local
content without ever asking whether the user changed it since -- the exact
loss S4 exists to prevent, reached through the gap in S4's own precondition.

The executor therefore deletes only on a hash that matches, and refuses when
there is none. Size and mtime are no proof, since an edit can keep both, and a
destructive step may not run on the absence of evidence. Each refusal is a superseded precondition, so the next look decides again, and a row that later hashes cleanly deletes normally.

The intent of a create upload is the note of its step, written before the
request; the new item is recorded as a pending create through `UploadOpts.OnCreated` before any
content is sent (R-5.6.15). The hook also runs for an item a failure names
(a large file's session request that failed after its create,
`TestSessionUpload_FailedSessionRecordsTheItemTheCreateMade`), and it writes
on a context detached from the step's, bounded by `OutcomeCommitTimeout`,
so a shutdown right after the create cannot drop the record
(`TestUploadNewFile_CreatedItemIsRecordedWhenTheStepIsCanceled`). An
attempt known to have created nothing clears the intent, and so does one
that succeeded without the hook (a zero-byte file is the created item), on a
context detached from the step's and bounded by `OutcomeCommitTimeout`, so
a shutdown landing as it succeeded does not leave the intent of a synced file
(`TestUploadNewFile_ZeroByteCreateLeavesNoPendingRow`). When the cleanup
after a failure reports the created item removed
(`graph.CreatedItemError.Removed`), the attempt drops the item's record the
same way: the item can never receive the content
(`TestUploadNewFile_RemovedPlaceholderLeavesNoRecord`). A note that names the
item an earlier attempt made stays until its content is there or a read says
that the item is gone, however the attempts between end: taken back after one
that only could not read the item, the empty file read as someone else's and
stayed on OneDrive
(`TestWorkerPool_AMadeFileStaysNotedUntilItsContentIsThere`). Two kinds of attempt
are not known to have created nothing: one that was canceled before it
succeeded, whose create may still land after the client stopped waiting
(`TestUploadNewFile_CanceledCreateKeepsItsIntentQuietly`), and one whose
create ended without an answer that says whether it landed
(`graph.ErrCreateOutcomeUnknown`: no response, a 5xx, a 408, a success whose
item could not be read). That is the window the intent covers, so it is kept
until a look finds the file or a retry claims it. It ends without either once
the file is gone here and a listing of OneDrive that began after the attempt
ended does not show the item: a one-shot sync lists before it looks here, and the
watch loop goes by a remote poll that began after the attempt ended
([sync-store.md](sync-store.md), Files begun on OneDrive;
`TestRunOnce_CreateIntentOfAFileRenamedAwayIsDropped`,
`TestLoop_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile`,
`TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll`). A
failed lookup of an upload's created item keeps the create mark, so its 404
is never read as the create's parent being gone
(`TestExecuteUpload_LookupFailureAfterACreateIsNotAGoneParent`).
Kept for good, an intent whose file was renamed away could claim an empty
file a stranger made at that path, and the next pass then deleted it.
An unanswered create that cleared its intent would, when it had in fact
landed, have the next pass read the empty file as someone else's: the user's
file would be renamed aside as a conflict copy and the empty one downloaded
(`TestRunOnce_CreateWhoseAnswerWasLostFinishesIntoItsOwnEmptyFile`).
`uploadNewFile` checks the unknown outcome before the conflict, and
asks the note an earlier attempt left and not its own (`StepWork.lostCreate`:
no item ID, within `PendingCreateIntentTTL`).

The file is on OneDrive, empty, before its content is sent. The content goes
under the eTag the create answered with, so what another device writes into the
file in between refuses it and both versions are kept
(`TestRunOnce_WhatAnotherDeviceDoesToANewFileBeforeItsContentIsSentStays`).

A 409 on the create is resolved, not retried as is (`resolveCreateConflict`).
The children that hold the name come from one read of the name
(`graph.SeekChild`: `GetChildByName`, as OneDrive holds one item per
name), and from the folder's listing only when that read cannot settle it
(not found, as the path route can lag behind the
listing, not addressable, or 400), read a page at a time up to the page that
holds the name as spelled (`graph.NameSeek`), so a refused create costs one
request instead of every page of a large folder (R-6.7.37,
`TestExecutor_Upload_CreateConflictReadsTheNameBeforeListing`,
`TestExecutor_CreateRemoteFolder_ConflictReadsTheNameBeforeListing`). A twin
is in neither answer. One function says what holds the name
(`classifyCreateConflict`, by `namekey.Find`; a child without an item ID is
no candidate and a repeated child counts once): the item the create wanted
(the same OneDrive name and the same stored form), a rival (the same OneDrive
name in another stored form), or nothing it can name. A sibling that only
shares the stored form is another name for OneDrive and is never the wanted
item (R-2.12.3, `TestClassifyCreateConflict_NeverAdoptsATwin`). Two rivals are
a rival, the first listed named in the message; two children of the wanted
tier, which OneDrive never lists, are nothing. By that answer the 409 is
resolved:

- into our own placeholder from an interrupted attempt: upload by ID with
  If-Match on the eTag just read while it is still an empty live file (a
  folder, a deleted item or a package of size 0 is none) at the create's own
  path: the name in NFC, under the create's parent (`graph.Item.IsUnfilledCreate`,
  the one rule for what is still a create's own, by which every removal goes too;
  the drive root's alias `root` names no item, so an item read back for a
  create there is placed by its parent path, and only a location known to be
  elsewhere refuses it). An item renamed or moved online before observation
  took its record along would otherwise receive the user's file under
  another name or in another folder. One that reads back without an eTag gets
  nothing, because the upload could not be conditional
  (`TestFinishIntoPlaceholder_RefusesAnItemThatIsNotAnEmptyLiveFile`). The
  creation eTag does not work, since a canceled upload session moves it
  (`TestRunOnce_UploadOnlyCreateFinishesIntoItsPlaceholderAfterItsETagMoved`);
- into the file of a create whose answer was lost: only with a prior intent,
  and only when the folder lists a file of exactly this spelling, live and
  empty. Its ID and eTag are recorded as the pending create
  (`claimLostCreate`), then it is finished the same way, an empty local file
  included (`TestUploadNewFile_CreateWhoseAnswerWasLostIsFinishedByTheRetry`).
  Content written between the listing and the upload is never overwritten:
  the read by ID sees it, or the If-Match refuses it
  (`TestUploadNewFile_ClaimNeverOverwritesContentWrittenMeanwhile`);
- as a durable name collision when OneDrive holds a differently spelled
  sibling of the same name (`RemoteNameTakenError`, classified as
  `case_collision` with backoff, naming both names). A sibling that the plan knows of is not
  asked about: the create waits (R-2.10.73,
  `TestRunOnce_UploadOnlyCreateOntoADifferentlySpelledRemoteNameIsADurableCollision`);
- as a stale precondition otherwise. A 409 without a prior intent, or on a
  file with content, a folder or another spelling, claims nothing and writes
  nothing (`TestUploadNewFile_ConflictNeverClaimsAFileThatIsNotItsOwnEmptyCreate`).
  When nothing of that name is listed yet, a prior intent is kept for the
  next retry (`TestUploadNewFile_ConflictOnAFileNotListedYetKeepsThePriorIntent`).
  So is a prior intent when a later attempt fails any other way than a 409
  (a 429 or another refusal short of a 409, or a request that never left):
  that attempt made nothing, but the empty file the earlier one may have left is still this client's, and the
  attempt after it claims it
  (`TestUploadNewFile_RefusedRetryKeepsTheIntentOfAnEarlierLostCreate`). Nor
  does a 409, or an answer that was lost, say so to a step that may change nothing
  more when it comes
  (`TestUploadNewFile_AStepThatEndsKeepsTheIntentOfACreateThatMayHaveLanded`).
  The stale precondition keeps the 409 in its error chain, and the engine
  supersedes it all the same and looks again in the same run.

A read that fails while resolving the 409 (the pending-create row, the read
of the placeholder, the read of the name, the folder listing, the record of a claim) is that read's
failure, classified by its own answer: a throttled or failing listing proves
nothing about the plan. Joined to the 409, it read as a stale precondition
under the 409's status
(`TestExecutor_Upload_ListingFailureAfterACreateConflictIsClassifiedByItsOwnAnswer`,
`TestFinishIntoPlaceholder_AReadThatFailsIsThatReadsFailure`; a placeholder
that is gone is no placeholder, and the listing decides).
The same holds for the lookup of an upload whose final fragment may have
committed: driveops reports its failure as an unknown outcome carrying the
lookup's error only, so a final fragment's 409 or 412 before it does not make
`UploadTransferError` read it as stale
(`TestUploadTransferError_AFailedOutcomeLookupIsNotAStalePrecondition`).

A remote folder create resolves its 409 the same way (`adoptExistingRemoteFolder`): a
folder of the wanted name is adopted, a twin never is (beside a rival the name
is taken, alone it is a stale precondition;
`TestExecutor_CreateRemoteFolder_ConflictBesideATwinAdoptsNothing`), a rival
is the same durable collision (as a stale precondition it was
replanned and refused on every pass;
`TestRunOnce_UploadOnlyFolderCreateOntoADifferentlySpelledRemoteNameIsADurableCollision`,
`TestExecutor_CreateRemoteFolder_ConflictWithAnotherSpellingIsADurableCollision`),
and a read of the name or a listing that fails is that request's failure, not recorded under the 409
(`TestExecutor_CreateRemoteFolder_ListingFailureAfterAConflictIsClassifiedByItsOwnAnswer`).

A spelling-only local move (the old and new names are one OneDrive name:
case or Unicode form) accepts a destination that is the source's own inode,
which is what a case- or normalization-insensitive volume reports. Like every
local move it first renames without replacing; only when that rename finds the
destination taken and the destination is the source itself, as on a volume
that folds case, does it rename plainly. A different entry made at the new
spelling after the check is kept and the move superseded: the two names'
entries are compared, and a different file is not the source
(`TestExecutor_LocalMove_DestinationTakenAfterTheCheckIsKept`,
`TestExecutor_RenameLocal_SpellingRenameOntoAnotherFileKeepsBoth`). On a volume
that tells the spellings apart, two hard links of one file named in both
spellings pass that check too, and the plain rename leaves both names. When
the directory still holds the old spelling after the rename (the entry
spelled as the move asks, else the only entry of that OneDrive name, by
`namekey.Find`; two such entries and none spelled so fail the move with an
error naming the folder, which the user sees, instead of renaming one of them
by listing order: `TestExecutor_StoredNameSpelling_TwoKeyEqualEntriesAreAnError`), the move goes
through a temporary sibling with two renames that never replace (R-2.12.4,
`TestExecutor_LocalMove_SpellingOnlyRenameOntoSameInodeIsAllowed`). The sibling
has a name nothing else has, `A.swap-1.txt` for `A.txt`, with the extension kept so that
sync ignores it no sooner than the entry. Before the first rename the step's note says
which name that is, as for an item set aside (`Begun`, `SetAside`), so after a crash
between the two the next look knows the entry by its note and moves it on to its name;
nothing is read from the temporary name itself, and no walk looks for one (R-2.12.8,
`TestSpellingRename_ACrashHalfWayIsFinishedByTheNextSync`). A state database that was
reset in between holds no note: the entry is then an ordinary one of the user's, goes up
under the name it has, and OneDrive's own comes down again
(`TestSpellingRename_AfterAResetTheTemporaryNameIsAnOrdinaryOne`). Accepting the source's own inode
is what lets a remote case-only rename apply on macOS's case-insensitive volume.
A failure of either step through the temporary sibling, the second finding the
new spelling taken included, is the rename's own failure, not a superseded
move (`TestExecutor_LocalMove_SpellingRenameWhoseSecondStepFindsTheNameTakenFails`).
A name left behind once the entry has its new spelling is a rename that
happened, logged with that name, which is recorded as the move's leftover (R-2.12.9)
(`TestExecutor_RenameLocal_SpellingRenameThatLeavesItsTemporaryNameIsDone`).

A local move checks that its destination is absent and then renames with the
sync tree's no-replace rename (`synctree.Root.RenameNoReplace`), which never
replaces an entry at the destination. The check turns an occupied destination
into a stale precondition early; an entry that takes the destination after
the check is kept, the rename refuses, and the move ends the same way,
superseded and replanned from what is there
(`TestExecutor_LocalMove_DestinationTakenAfterTheCheckIsKept`). A file moves
without a window wherever the system has the flag (`RENAME_NOREPLACE` on
Linux, `RENAME_EXCL` on macOS) or hard links: by the flag, or by a link and
an unlink where the flag is refused. A folder has no hard link, so where the
flag is refused (FreeBSD, which the build supports, or a filesystem that
refuses it) the rename checks the destination on its folder's descriptor and
then renames, and so does a file on a filesystem that has neither the flag
nor hard links. That check and rename is the one window left, which only
something outside this program can fill: the decision chose the destination,
the executor found it absent, and the engine lets no other step use that name
meanwhile. A move whose link and unlink placed the entry but
could not remove its old name (`synctree.ErrSourceNotRemoved`) happened, and
the name left is logged (`TestExecutor_LocalMove_OldNameThatCannotBeRemovedIsAMoveThatHappened`).
That name is a second name of the moved file (a copy, where there are no
hard links), which a later pass would read as a new local file and upload a
second time. So a local move, like every step, writes its step down before it renames,
and takes the note back when the rename did not happen
(`TestExecutor_LocalMove_RecordsItsIntentAroundTheRename`). A move that left its
old name records both names (`Result.NameLeft`), and a process that died in
between leaves the note alone. The next look knows the file
under both names as one item, and the item's next step takes away the name that
is one too many (`finishHalfMove`), only while both name one entry and the file
still has the synced content; anything else at the old name is the user's and
syncs as a file of its own (R-2.12.9,
`TestLocalMoveLeftover_TheOldNameIsNeverUploadedAndTheNextStartRemovesIt`,
`TestLocalMoveLeftover_ACrashAfterTheRenameStillRemovesTheOldName`).

A move never replaces its destination. When OneDrive moved an item over a file
it deleted, whose copy here is the synced version, that copy goes first, by a
step of its own and by the local delete rule; the move waits for it. A file that
takes the freed name between the two steps is kept: the rename refuses, the move
is superseded, and the next look gives that file a conflict name and finishes
the move (`TestRunOnce_ReplacingMoveFindingANewFileAtTheFreedNameStillMoves`). A
crash between the two leaves the destination absent and the source at its old
path; the next look finishes the move, with no delete on OneDrive and no
conflict copy (`TestCrashRecovery_ReplacingMoveBetweenItsTwoStepsFinishesTheMove`).

A conflict copy is a local move to a name the decision gives
(`syncdomain.ConflictName`, sync-decision.md): a timestamp to the second, then an
ordinal for the next copy of that second, cut to fit the 255-byte name limit
(R-2.11.11). It takes the name with the same no-replace rename: a plain rename
silently replaces whatever occupies the destination, so a file that appeared
there meanwhile would be destroyed by the operation whose purpose is to preserve
one. A taken name supersedes the copy, and the next look names it anew. The entry
itself moves, never a copy of it, so a program writing to the file keeps writing
to the conflict copy.

The scheduler (`syncsched`) does not define runtime
quiescence: the engine decides when the current runtime is quiescent based on outbox,
running work, and due held entries. When shutdown has already started, the engine still
processes late worker completions for bookkeeping, but it takes up no further
work.

When watch mode has a pending replan, the engine takes up nothing more of the
old plan. It retires not-yet-dispatched old outbox work without completing it as
success. The next
runtime plan is rebuilt from current truth and durable retry/block state. If
local observation fails before replacement runtime installation, retired work
remains retired and the replan is rescheduled for a later
watch replan. Idle replans that fail during local observation preserve
the same replan through that scheduler instead of dropping
the trigger.

## Executor Live Preconditions

A step carries what the look saw, and local files and Graph items can change
after it and before the mutation or transfer actually begins. The executor owns
that last check.
`executor_preconditions.go` is that boundary owner.

It is one question for every operation: does the live item still equal what the
step was decided from? The step carries those facts once
(`syncdecide.Step`, `Before` and `Source`) and no operation has a copy of its
own. `stillThere` asks it of OneDrive (`differsThere` for type, drive and
content, where a folder that became a notebook is of another type, `graph.Item.SitsAt` for the name and the parent folder's ID), `differsHere` and
`otherFile` of the entry here. A fact that either side lacks differs from
nothing. Two operations have a second answer that lets them go on: a move that
is already done (`movedThere`), and a delete whose place another entry has
taken (`StandsAt`). One look at the path answers for the delete, since a step
of sync's own can move that entry aside while the delete asks what it is.

For uploads, the executor validates that the local source path is still inside
the sync root, resolves to a regular file, and still matches planned identity,
size/mtime, and hash facts when those facts are available. Symlink aliases
admitted by local observation are validated against the followed target facts
that observation persisted, not rejected merely because the alias directory
entry is a symlink. That holds for a file beneath a symlinked directory as
well as for a file symlink: `findAsObserved` (Symlink Boundary Policy) finds
the source, and its spelling on disk, as observation did. The transfer manager then reuses the executor-supplied
callback before upload reads so a large file can abort if it changes
mid-session. Expected source-hash mismatches are returned as
`ErrStepPreconditionChanged`.

For downloads, the executor validates the planned destination before transfer
starts and supplies the same callback for the transfer manager to run
immediately before the partial file is atomically renamed into place. If the
plan expected absence and a local file appears, or the plan expected an
overwrite and the existing file no longer matches, the download is superseded
and the partial remains available for ordinary transfer recovery.

For local deletes and moves, the executor rejects missing or changed planned
sources instead of treating them as successful mutation. File sources validate
planned content facts when available; folder sources validate stable local
identity when the sync tree supplied device/inode facts (and the birth time,
where both the plan and the live entry know one: a folder born again under the
planned inode number is not the planned source, R-2.17.1). Local moves also reject
an unexpectedly occupied destination before their rename, which itself never
replaces one (local move, above).

For remote deletes, moves, downloads and overwrite uploads the executor reads
the planned item live (`GetItem`) first. Of the folder a create or a move goes
into it reads nothing: the request addresses that folder by ID, and its own 404
says that the folder is gone (`remoteParentGone`), which supersedes the step and
has the next look ask about the folder
(`TestExecutor_IntoAFolderThatIsGone`). OneDrive's children route can also
answer 404 for a folder just made, even when the folder can be read by path, or 409
`resourceModified`, so the graph client sends a create again on exactly those answers
(`FreshParentPolicy`, about 32 s in all) when sync changed the folder within
`syncstore.ListingLag`, as making it does (`StepWork.IntoIsNew`); into any other folder the first
answer counts (`graph.WithParentNotNew`): a 404 says the folder is gone, and a 409
`resourceModified` is a transient conflict that the engine tries again. Once a step has heard that a folder
is gone, the plan's other steps into it end superseded without asking
(`stepWork.goneThere`, `TestRunOnce_CreatesIntoAFolderThatIsGoneEndAtOnce`,
`TestRunOnce_CreatesIntoAFolderJustMadeWaitForIt`). Whether such a folder can be read
by its ID while its creates are refused is unknown, so no read by ID decides whether
it is new or gone ([graph-api-quirks.md](../reference/graph-api-quirks.md#recently-created-parent-folders-can-lag-child-routes)). After a
folder create, a move or an upload nothing waits for the item's path to be
readable: the answer carries the item, and sync addresses everything on OneDrive
by ID. A live `itemNotFound` result, changed item identity,
drive, item type, eTag, hash, size, name, or parent folder where Graph supplies
that fact is a stale precondition and maps to `ErrStepPreconditionChanged`.
Folder eTags are the exception: OneDrive changes a folder's eTag whenever
anything beneath it changes, so a folder's recorded eTag (often captured when
it was created, before its children were uploaded) is not evidence the folder
changed. Folders are checked on identity, drive, type and path. Remote delete and move also pass the live
preflight eTag to Graph as an `If-Match` condition, except for a folder move, where a concurrent child change does not make the
move unsafe; a folder delete keeps the condition, so a child appearing after
the preflight still stops the delete. If Graph returns 412 after the
explicit preflight, the executor treats that as a post-preflight stale
precondition and does not report ordinary retry
work for that exact old step. An item OneDrive names no eTag for is not
overwritten, deleted or, when it is a file, moved: nothing is sent, and the
step is tried again later (`heldTo`,
`TestExecutor_AnItemReadWithoutAnETagIsNotChangedOnOneDrive`). An overwrite
upload is conditional on the
preflight eTag the same way (R-5.6.2): its 412, a create's 409 resolved as
stale and an invalidated upload session are stale preconditions
(`UploadTransferError`). Their error keeps the Graph answer for the log, and the engine
classifies a stale precondition before any status it carries, so the step is
superseded and replanned in the same run
(`TestRunOnce_AnOverwriteThatMeetsAnEditIsReplannedInTheSameRun`).

A folder delete on OneDrive is recursive, so after the preflight it lists the
folder up to its first child (`validateRemoteFolderIsEmpty`). The decision
deletes a folder only after everything it knows in it is deleted or moved, so a
live child is one no look has seen there: made online, hidden by delta lag, or
a synced item moved in since the plan read OneDrive, which nobody deleted
(`TestRunOnce_LocalFolderDeleteKeepsRemoteChildAddedAfterObservation`,
`TestRunOnce_LocalFolderDeleteKeepsASyncedItemMovedIntoTheFolderOnOneDrive`).
It supersedes the delete, and the next look, which sees the child, decides
again. The folder eTag the preflight read is the `If-Match`, so a child
added after the listing still turns the DELETE into a 412.

A remote delete is planned from local absence, so as the last thing before the
request, after everything it asks OneDrive
(`TestExecuteRemoteDelete_AnEntryBackWhileOneDriveIsAskedIsSuperseded`), it re-checks
that absence (`validateRemoteDeleteLocalAbsence`): the sync folder must
still match the identity the engine validated, and the path must hold what the
look saw there, or nothing. The decision knows by item that the item is gone;
the only question left is whether the world changed since. What the look saw at
a path is read off the items' places, from the sync folder down
(`syncdecide.Work.StandsHere`), so a folder that took the name of the deleted
item's folder answers with its own file of that name, and a file that took it
with itself, since nothing can be below a file. The entry is told by its
identity, and a file by size and time on a disk that numbers no files
(`Standing.isStill`), stated the way observation stated it. A folder without a
number cannot be told from another, so it may be a deleted folder back again; it
is never a deleted file (`TestExecuteRemoteDelete_AFolderWithoutANumberInTheItemsPlace`), unless
the file is back in its place (`TestExecuteRemoteDelete_AFileBackInPlaceOfAFolderIsSuperseded`).
What the look saw there can be the item itself: an empty folder that gives way to another one
goes on both sides, and a run that changes nothing here leaves it
(`TestRunOnce_AnUploadOnlyRunDeletesAnEmptyFolderThatGivesWay`). An entry the look
did not see may be the item back again: it supersedes the delete
(`TestRunOnce_AFolderReplacedByAnotherWithFilesOfTheSameNamesConverges`,
`TestExecuteRemoteDelete_AChangedEntryInPlaceOfAFolderIsNoAbsence`).

A decision has only a part of the drive: a settled item is left out of it, so that it
knows nothing at a path does not say that nothing is there. For that one the store is
asked (`StepWork.StandsAt`, `stepWork.standing`, `SyncStore.StandsAt`;
`TestRunOnce_AFolderReplacedByOneInItGoesOnceOneDriveAnswers`). It answers as the
decision does, with a file above the path too
(`TestRunOnce_AFolderReplacedByOneWithAFileInItGoesOnceOneDriveAnswers`), and with an item
whose name is the same to OneDrive in another spelling: a disk that takes `In` and `in` for
one name shows `In` at the path of `in`
(`TestCaseInsensitiveShim_AFolderReplacedByOneInItKeepsItsCaseVariant`). Such an item is found
only by reading all that is in a folder, 0.2 s for 100,000 items, and a delete of a whole
folder would ask as often as it has files. So the question is asked only where something is
found at the path, which most deletes do not
(`TestExecuteRemoteDelete_WhereNothingIsNobodyAsksWhatStandsThere`), and at
each followed link above it
(`TestRunOnce_AFolderReplacedByALinkInItGoesOnceOneDriveAnswers`). It asks the items, which
are written with the plan and by its steps, and not the rows of the scan: a scan can have
found the deleted item back since, and that would then seem to be known.

Junk in a folder goes with it (`Executor.IsDisposable`), by its name. The folder of a
shared folder is no junk, whatever its name: another engine syncs it (R-2.4.19;
`TestExecuteLocalDelete_ASharedFolderNamedLikeJunkIsNotJunk`).

A local folder delete whose only remaining children are hidden by the content
filter (an ignored directory, a dotfile under `ignore_dotfiles`, junk under
`ignore_junk_files`) or never synced (a symbolic link that is not followed, a pipe, a
socket, a device: `Executor.isNeverSynced`) succeeds without
removing anything: the folder and what is in it stay. The step is
marked `StepWork.Kept`, the plan has nothing left to do with the folder (`Work.KeepFolder`), and the
store records the item in `kept_local_folders`,
so that no decision re-creates it, empty, online: the deletion on OneDrive stands (R-2.17.2).
Once something has come or gone in the folder the delete is tried again, and it
goes when it is empty. Once it holds something sync sees it is ordinary local content again,
and it is created online with that content.
An item's place is compared by its parent folder's ID, never by the path in
`parentReference`, which Graph gives relative to the drive root also inside a
shared folder. Only the drive root's alias names no ID, so an item at the top of
the drive is known by its empty parent path. A transient `GetItem`
failure is not superseded; it remains an ordinary read failure so retry policy
can handle it normally.

A download never replaces a SQLite database an application has open:
`refuseLiveDatabaseTarget` returns `ErrDatabaseInUse` when the target has a
non-empty `-wal` or `-journal` sibling, whether or not the target itself exists yet, both before the transfer and again in
`ReadyToPublish`. It is the retryable per-file condition
`local_database_open`, not a superseded step, because superseding would
replan the same download at once. Only a sidecar that does not exist is "no
sidecar", and one whose name is longer than the disk can hold cannot exist
(`localpath.HasNoEntry`, `TestRunOnce_AFileWithTheLongestNameSyncsAsAnyOther`): one that cannot be checked (permission denied, I/O error) refuses the
replacement too, as an ordinary precondition failure naming the sidecar rather
than `ErrDatabaseInUse`, because the download cannot prove the database closed
(R-2.4.15, `TestExecutor_Download_RefusesToReplaceDatabaseWithLiveWAL`,
`TestExecutor_Download_DatabaseOpenedDuringDownloadIsNotReplaced`,
`TestExecutor_Download_RefusesNewDatabaseBesideALiveWAL`,
`TestExecutor_Download_UncheckableSidecarRefusesReplacement`).

## File And Folder Mutation

### The folder that something is put into

A download, a folder create and a move here put something into a folder, and each
first asks whether that is still the folder the look saw, by its identity
(`validateFolderPutInto`, `StepWork.PutInto`; for the sync folder itself, its own
identity). A download asks again right before its file gets its name, which it
cannot get in another folder than the one its partial file is in. A move asks on
the opened folder that the rename then goes to (`synctree.Root.PuttingInto`). A
folder create asks again after the create: a disk that came or went in between
leaves an empty folder there, which is not taken for the item's and gets nothing.
A disk that
is mounted or unmounted after the look leaves another folder at the path. A file
that came into that one would be missing once the synced folder is back, and be
deleted on OneDrive (R-6.2.15). Another folder, or none, is a stale precondition,
and the next look decides
(`TestRunOnce_ADiskThatComesOrGoesBeforeAStepIsNotWrittenTo`,
`TestRunOnce_ASyncFolderThatGoesBeforeAStepIsNotWrittenTo`,
`TestRoot_PuttingInto_MovesOnlyIntoThatFolder`).

### Uploads and downloads

Execution delegates transfer mechanics to `driveops.TransferManager`.

- downloads use atomic local writes and integrity verification, and write
  through `syncDownloadTarget`, a `driveops.TargetFS` rooted in the sync
  tree: the partial, its fsync and mode, the rename and the directory sync
  never leave the root, and a parent is never created. A missing or
  non-folder parent is a stale precondition and the engine replans
  (`TestExecutor_Download_MissingParentIsStaleAndNotCreated`,
  `TestExecutor_Download_ParentSwappedForSymlinkAfterCheckStaysInRoot`).
  Rule: no executor side effect creates or replaces namespace state the look
  did not observe
- uploads overwrite by item ID when OneDrive has the item
- true creates still use parent-path upload because no remote item identity
  exists yet

### Local folder creates

A local folder create (`createLocalFolder`) makes the folder, in a parent that
is there already (`TestExecutor_CreateLocalFolder_MissingParentIsStaleAndNotCreated`),
through the rooted sync tree, which takes no mode from it:
`synctree.Root.MkdirExact` asks for `localpath.UserTreeDirPerm`, 0777, and the
umask applies, as for every folder the client creates in a user's tree and
for the files downloaded into it (R-5.10.2).  The sync folder itself is not created here, and an
existing folder is never chmodded
(`TestExecutor_CreatedFolderFollowsTheUmask`).

A local folder create never adopts an entry it did not create (R-2.12.10).
`MkdirExact` makes the parents (real folders, a
symbolic link refused) and the folder itself with `mkdir`, which fails on an
existing name; a volume that folds case or Unicode form fails it where
another spelling holds the name. Only then is the parent listed, and the
entry taken for the folder is the one spelled exactly as asked (the folder a
create that crashed before its outcome was recorded left,
`TestExecutor_CreateLocalFolder_AdoptsTheFolderACrashedCreateLeft`), else the
only entry of the name's NFC form (an NFD-named folder, R-2.13.2,
`TestExecutor_CreateLocalFolder_AdoptsTheNFDSpellingOfItsName`); the folder's
time and identity are then set and read at that spelling. Anything else at
the name, a case variant, two entries of one NFC form, a file or a symbolic
link, fails the create with `synctree.ErrTargetExists`, wrapped as
`ErrStepPreconditionChanged`, so the step is superseded and the path is
planned again from what is there, and the entry is left untouched
(`TestExecutor_CreateLocalFolder_CaseVariantOfAnotherFolderIsNotAdopted`,
`TestExecutor_CreateLocalFolder_FileAtTheNameIsRefused`,
`TestRoot_MkdirExact_RefusesACaseVariantOfAnotherFolder`,
`TestRoot_MkdirExact_RefusesAFileOrALinkAtTheName`). A plain
`MkdirAll` would, on a case-insensitive volume, take a user's folder `x2` for
the `X2` it was asked to make, bind the remote folder's synced state to the
user's folder and download its content into it. The decision holds a create
whose case variant it sees waiting (R-2.12.1), but it cannot see a folder
made between the look and the dispatch in watch mode, or an entry its
filters hide, so the create itself has to refuse. On a volume that stores
names byte for byte, mkdir of the stored NFC name succeeds beside the
name's NFD spelling, which OneDrive takes for the same name, and the two
would be one OneDrive name, a local collision (R-2.12.3). So when the name as
spelled is missing, `MkdirExact` lstats the name's other normalization forms
beside it (`namekey.OtherNormalForms`: its NFC and NFD spellings, at most
two, and one too long for the disk is held by nothing;
`synctree.Root.NormalizationTwin`), and an entry under one fails the
create with `ErrTargetExists` as mkdir's EEXIST does on a volume that folds:
the same stale precondition, the path planned again from what is there,
where the observer reads the twin under its stored NFC path
(`TestRoot_MkdirExact_RefusesANormalizationTwinOnAByteExactVolume`,
`TestExecutor_CreateLocalFolder_ANormalizationTwinOnAByteExactVolumeIsRefused`).
The check is constant work per
create and lists nothing, so a first sync that creates N names in one folder
does N checks, not N listings of a growing folder. Case pairs are not
looked for: on a byte-exact volume a case variant is made beside, two local
entries the scanner's collision detection reports
(`TestRoot_MkdirExact_MakesANameNoNormalizationTwinHolds`,
`TestFullScan_CaseCollision_InSkippedNotEvents`). A volume that folds finds
the twin under the asked spelling, so mkdir and the adoption rules above
still decide there. A new file's download is held to the same rule: a
target missing as spelled with a normalization twin beside it is a stale
precondition (`refuseDownloadTargetTwin`), checked before the transfer and
again before the rename, and nothing is fetched or written
(`TestExecutor_DownloadNewFile_ANormalizationTwinOnAByteExactVolumeIsRefused`). A
shared folder's folder is made by the same call (`sync-engine.md`).

The folder an item is in on OneDrive is recorded with the step. The parent of a
change there is found so:

- the folder's own ID, which the engine puts into the step before it runs
  (`stepWork.folderID`, `StepWork.Into`): a folder is made before what goes into
  it. A folder without one is a stale precondition, and the next look decides
  again;
- afterwards the `ParentID` of the item the mutation returned, when it carries
  one.

Execution-time validation is always-on where it matters. Upload overwrite
preflight and similar validation-before-mutate checks are executor-owned and
apply in both one-shot and watch mode; they are not gated on a watch-only
policy flag.

### Local spelling on disk

Every stored path is NFC (R-2.13.1). On macOS the filesystem finds an entry
by either Unicode spelling, but a byte-exact filesystem (Linux ext4, the CI
runners) answers ENOENT for the NFC spelling of an entry whose name on disk
is NFD. By its stored path an NFD-named local file would never be uploaded: each pass
would supersede the upload as "upload source ... is missing" and report success
(R-2.13.2).

The executor therefore turns the step's stored path into a rooted path
spelled as on disk once, at the start of each local operation, and uses that
path for every filesystem call of the step; outcomes, logs and messages
keep the stored path. The resolution is `synctree.Root.Spelling` (see
`system.md`):

- an existing entry (`Spelling`): the upload source, a download over an
  existing file (`downloadTargetSpelling`, chosen when the plan saw a local
  file), a local delete, both endpoints of a local move (an existing
  destination is what a replacing move takes out of the way), a conflict
  copy's source, and a remote delete's local-absence check;
- a new entry (`SpellingOfParent`): a download of a new file, a local folder
  create and a conflict copy's name are written under the stored name inside
  their parents' spellings on disk, and the new entry's own folder is never
  listed for it, so a large initial download does not read its folder once
  per file.

The placement of shared folders (`engine_shortcut_place.go`) resolves the same way
(`shortcutRootOnDisk`) for every folder it looks at, makes, moves or removes. By
the stored spelling, a folder with an NFD name would read as missing, and its
shortcut would be renamed or deleted
(`TestEngine_ASharedFolderWithAnNFDNameOnDiskIsNotARename`,
`TestEngine_ARemovedSharedFolderWithAnNFDNameOnDiskIsRemoved`).
The engine of a shared folder is told the stored path, and every start of it opens
the folder by its spelling on disk (`localRootOnDisk`). A folder that is written
another way while it is watched ends its engine as one that is gone, and the next
start finds it (`TestRunOnce_ASharedFolderSyncsUnderTheNameTheDiskHas`,
`TestEngineMountConfigForMount_FindsASharedFolderAsTheDiskWritesIt`). Where another
folder beside it has the stored spelling, the engine finds that one, sees that it is
not the folder it was given and touches nothing
(`TestRunOnce_ASharedFolderBesideItsNamesOtherFormLosesNothing`).

Absolute paths for transfers and hashing (`driveops` opens upload sources and
hashes through `localpath` by absolute path) come from `Abs` of the resolved
path, so they bypass nothing. The local permission probe stats the resolved
path and reports the boundary it finds in the stored form.

### Local deletes

Local delete keeps the ordinary per-item safety rule:

- if the file is the one the look saw, by its identity, and still hashes to
  the synced hash, delete it
- if another file was put at the name since, keep it, also when it has the same
  content: it is newer than the delete ([sync-decision.md](sync-decision.md)),
  and may be the only one the user has left
  (`TestExecutor_LocalDelete_AnEqualFilePutThereSinceIsKept`). A disk that tells
  no file identities leaves the content alone to judge by
- if the file changed after planning, do **not** delete newer local content;
  return a stale-precondition/superseded outcome so the engine replans from
  current truth without retrying that exact old delete
- a content hash that no longer matches the synced state is a proven change
  (below), so the next look plans the local edit it is, a
  re-upload beside a remote delete, rather than the same delete until it is
  parked (`TestRunOnce_ALocalDeleteRefusedForAnUnseenChangePlansTheLocalEditNext`).
  A refusal for a row with no hash of either side proves
  nothing about content and records nothing

Every check before a step that reads a local file's content, of a download's
target, a delete's or an upload's file and another file found at a move's old name,
has one answer when it finds other content than was known: `LocalContentChangedError`
(`StepWork.holdsOtherContent`). The file's stat facts may not show the change (a
damaged block keeps size, times and identity), so beside superseding the step
the engine clears that synced row's stored change time
(`SyncStore.ForgetSyncedLocalCtime`, in `forgetLocalCtimeProvenChanged`
next to the remote-item-gone record), and the next scan reads the file instead
of trusting the row (R-2.2.4, R-2.2.5). Refused without that, the step would come back at
every pass and each side would keep its own version
(`TestRunOnce_AMissedEditThatACheckFindsIsReadByTheNextLook`).

Verification and removal are bound to one inode. `DeleteLocalFile`
hands `synctree.RemoveVerifiedRegularFile` a verify function that hashes through the
descriptor the tree opened without following links. The tree stamps the file
(size, mtime, ctime) before the check, compares the stamp again just before
setting the file aside under a hidden `.onedrive-go.<random>.detach` sibling,
proves the sibling is the verified inode with the same size and mtime (the
rename itself changes ctime), and only then unlinks it. A file replaced or
written in place while it was being checked is put back by the rename that
replaces nothing (`renameNoReplaceAt`, [system.md](system.md)), and the delete
is superseded, so the new content survives
(`TestRemoveVerifiedRegularFile_PutsBackAFileWrittenOnceSetAside`).

Known limit: on a filesystem that offers neither hard links nor the
no-replace flag (FAT-family: FAT32, exFAT), the put-back's check and plain
rename have a window of microseconds in which a file saved at that name is
replaced by the set-aside version. This behaviour is kept on purpose:
closing the window would mean leaving the file under its hidden temporary
name, which the next sync would read as the user's file deleted, and a lost
save in a microsecond race is the smaller risk than a spurious delete. The
engine says so once, as it starts: `synctree.Root.ProbeNoReplaceSupport` makes
an empty `.onedrive-go.<random>.probe` file in the sync folder (observation
ignores the name, `synctree.IsProbeArtifactName`), links it and renames it
with the flag through the same descriptor calls the renames use, removes what
it made, and when it found neither the engine warns once, naming the sync
folder, that a save landing during a put-back can be replaced
(`warnAboutPutBackWindow`;
`TestEngine_WarnsOnceAtStartWhenAPutBackCanReplaceASave`,
`TestEngine_NoPutBackWarningWhereTheFilesystemHasHardLinks`,
`TestRoot_ProbeNoReplaceSupport_FindsNeitherWhereTheSystemOffersNeither`,
`TestRoot_ProbeNoReplaceSupport_FindsHardLinksAndLeavesNothing`). A probe
that fails decides nothing and is logged at Debug. Only a sync root's engine
probes: a shortcut child's folder lies inside its parent's sync folder, on the
filesystem its parent's engine probed, so it neither probes nor warns again
(`TestEngine_AShortcutChildLeavesThePutBackProbeToItsParent`). Before it makes
its own file, the probe removes every probe file an earlier run that died
inside it left in the sync folder, reading the folder in bounded batches and
leaving any entry that is not a regular file
(`TestRoot_ProbeNoReplaceSupport_RemovesWhatAnEarlierProbeLeft`).

A file the system refuses to unlink once it is set aside (an immutable file)
is renamed back under its own name and the delete fails
(`TestRemoveVerifiedRegularFile_PutsBackAFileThatCannotBeRemoved`). The in-place
check after the set-aside rests on size and mtime alone (the rename changes ctime):
a writer that keeps both, such as `rsync --inplace -t` or a write through an
mmap that does not update mtime, can still slip a change past it.

No copy of the file is kept on this computer (R-6.4.9, ADR 0025): the way back
is OneDrive's recycle bin, or the sharer's folder for a released shared folder.
That makes the content check the whole protection, so it never rests on size
and modification time: the step names the synced content by its hash (a
released shared folder's file by the one OneDrive gave for that version when
none was recorded here, `releaseStep`), and a file without one is kept and
the delete superseded (`TestExecutor_LocalDelete_SizeAndTimeProveNothing`,
`TestReleaseStep_AFileIsNamedByItsSyncedContent`). The crash
point `delete.local_done` sits right after the unlink, before the outcome
commits, and `delete.remote_done` right after a Graph DELETE succeeds
(`docs/design/sync-engine.md`). A `.detach` sibling left by an interrupted run
is never cleaned up: every full scan reports it as `local_interrupted_removal`,
and the first full scan that no longer finds it clears the report.

A download replaces a file by the same rule. Just before the finished download
is renamed over its target, `synctree.VerifyRegularFile` checks the target
through one descriptor and then proves the name still holds that inode,
unwritten since (`TestExecutor_Download_TargetSavedDuringTheLastCheckIsKept`,
`TestVerifiedOperations_FileReplacedDuringVerifyIsKept`). Known limit: a save
that lands between that proof and the rename, microseconds later, is replaced, as
a rename that both replaces and checks does not exist. The version the download was
to replace is in OneDrive's version history; that save is not.

Exchanging the two names and checking what came out would not close that window
safely: until the check ends, the save would exist only under the partial file's name,
which a crash leaves to be removed as a leftover.

A download to a name that was free takes it with the no-replace rename
(`synctree.Root.RenameNoReplace`; `syncDownloadTarget.Rename`), so a file that the user
moves there after the last check stays and the download is superseded
(`TestExecutor_Download_AFileThatTakesTheFreeNameAfterTheLastCheckIsKept`). A
filesystem that refuses the system's flag gets a hard link, which fails on a taken name
too. One that has neither (FAT32, exFAT) gets a check of the name and a plain rename
right after it, and only what arrives between those two can still be replaced.

Both download-target checks hash the existing file and compare it with
the hash of the version the step was decided from (R-2.2.5); without
that hash the download is refused. Size, mtime
and identity alone never prove the file is the synced version, because an
in-place edit can keep all three; ctime is checked too
(`differsHere`), and the upload source precondition applies the same
ctime check, so a file rewritten after it was observed is re-observed instead
of transferred.

Directory delete also preserves non-disposable local content by refusing to
remove directories blocked by non-disposable children. Folder removal uses the
rooted `synctree.RemoveEmptyDirNoFollow` helper for the final delete: it
rechecks the directory after disposable cleanup, then uses an `rmdir` syscall
instead of generic file removal. A concurrent child creation or same-path
replacement therefore fails closed and leaves the new content in place for the
next observation pass instead of deleting content from a stale plan. A file where the
step has a folder, or a folder where it has a file, is another entry and stays.

The local delete is the only way a removed shared folder's release removes
anything (`engine_shortcut_release.go`, sync-engine.md): it drives
`ExecuteLocalDelete` for one synced entry at a time from the entry's synced
row, a file whose remote item still exists included, and keeps what the
delete refuses. Content it keeps that sync does not sync is named in the
folder-not-empty sentence a folder delete gives (`FolderNotEmptyReason`).

## Conflict Execution

A conflict is several steps of ordinary kinds, and the decision gives them
(sync-decision.md): the executor knows no conflict.

### Edit/edit and create/create

Both versions are kept:

1. a `SetAside` here renames the file to `<stem>.conflict-<timestamp><ext>`
2. a `Make` here brings OneDrive's version to the path
3. a `Make` on OneDrive takes the copy up as a file of its own

The download makes a new file (`syncdecide.Make`) and expects nothing at
the path. A file that appears there before the download runs, or before its final
atomic rename, is a stale local-write precondition, and the executor returns
`ErrStepPreconditionChanged` instead of overwriting it.

The copy is the same file on disk as the synced one was, identity included. It is
no rename of the item: the item stays OneDrive's, without a file here until the
download ends, and the copy is an item of its own from the step that named it.

If the download fails, the conflict copy stays and the download is tried again
(`TestRunOnce_AConflictCopyIsNoRenameWhenTheDownloadAfterItFails`).

### Edit/delete

A file edited here and deleted on OneDrive is a `Make` on OneDrive, without an item
ID, which the executor runs as any new file:

1. keep the local file in place
2. upload it to recreate the remote item

No conflict copy is needed for this case, and the executor does not invent the
upload from a stale local delete.

## Mount-Local Execution

For engines rooted below the remote drive root, execution uses the engine's own
mount context:

- `ExecutorConfig.driveID`
- `ExecutorConfig.remoteRootItemID`
- `StepWork.DriveID`

Scope classification uses the step completion's authoritative `DriveID`.

Direct shared-item CLI flows still keep explicit target-scoped behavior above
sync through `driveops.SharedTargetClients(...)` and root-aware
`driveops.MountSession` path operations. That is a transfer/CLI boundary, not
ordinary sync execution.

## Scope Helpers

The scope helpers (`syncsched/active_scopes.go`) are pure functions over the
scheduler's active block scopes; the scheduler (`syncsched`) is their one
caller. It alone holds and changes that list, and whoever asks for it gets a
copy (`TestScheduler_AScopeIsReplacedAndEndedByItsKey`).

Execution itself does not decide whether a step is blocked. The engine asks
those helpers before dispatch and after step completions.

Scope admission evaluates both the step's current path and, for moves, the
source `OldPath`. A move whose source subtree is blocked stays blocked even if
its destination path is outside the blocked subtree.

## Execution Boundary

Execution owns the side effects of a step and reports what it left. The decision
owns what each item should be, conflicts and deletes included, and the engine the
order of the steps and the shared folders' engines.

## Symlink Boundary Policy

`follow_symlinks=true` lets observation walk through a symlinked directory and
record content at the alias path. The executor treats that alias as a
**read boundary, not a write boundary** (R-2.4.6).

Which steps a link forbids is the decision's to say
([sync-decision.md](sync-decision.md#symbolic-links)): none of them reaches the executor, and
`status` lists each as a change that waits (`TestRunOnce_AChangeOnOneDriveIsNotMadeBehindALink`).

A link can still come between the look and the step. So every mutating local step asserts
`validateNoSymlinkBoundary` before acting (in `validateLocalWritePath`, which also refuses a write
into a shared folder's local folder, R-2.4.21: sync-shortcut.md). The check walks the target path one
component at a time, and a link there is a stale plan: the next look sees it.

Covered steps: download, local move (both endpoints), conflict copy, local
folder create, and local delete. An item that is itself a link here is renamed and deleted as the
link, by the folder it is in, and never what it leads to. It has to be the link that the look saw there: the
one with the same text (`isLinkLookedAt`, `synctree.Root.LinkAt`), which says it of a link that leads nowhere
too. One that the user has made lead elsewhere since, an item that became a link, or one that is none any
more, is a stale plan too (`TestRunOnce_OnlyTheLinkThatWasLookedAtIsChangedHere`).

Two deliberate exclusions:

- **Upload is not blocked.** Uploading reads through the alias, and observing
  plus uploading target content is the entire purpose of the setting, for a
  target outside the sync root too. That read opens no write path: every local
  mutation beneath the alias still hits `validateNoSymlinkBoundary` and, below
  it, `synctree` containment.
- **A change on OneDrive is not blocked.** It touches nothing here. A move asks
  nothing of this side, and a delete only reads its path.

`findAsObserved` is the one way to read a path for a step that changes nothing
here: the source of an upload, and the last check before a delete on OneDrive
(`validateRemoteDeleteLocalAbsence`). It goes down the path name by name with
`synctree.Folder`, as the scan does, so that what a link is, where it leads back and
what cannot be read is said once:

| At a name | The scan | The answer |
| --- | --- | --- |
| missing | finds nothing | not there |
| a link, not followed (`follow_symlinks=false`) | keeps what was synced there | stale plan |
| a followed link whose target cannot be read | records a read boundary (R-2.4.12) | stale plan |
| a followed link | records what it leads to, spelled as it is there | goes on in the target |
| a folder that leads back to one it is in | does not go into it | nothing is below it |
| a shared folder's folder | leaves it to that folder's engine | not there (`TestExecuteRemoteDelete_ASharedFolderAtThePathIsNotTheDeletedItem`) |
| a file, with more of the path to come | has nothing below it | stale plan |

A stale plan supersedes the step, and the next look decides. So nothing is
deleted on OneDrive because a link broke. For a delete, each link on the way must
also lead to the folder that the look saw there (`StepWork.StandsAt`, by
identity): a link can lead elsewhere since the look, and an unmounted disk leaves
an empty folder in which everything is missing
(`TestExecuteRemoteDelete_BehindAFollowedLink`, `TestRealMounts_ADiskInsideAnotherBehindALink`,
`TestRunOnce_ALinkThatLeadsNowhereDeletesNothingOnOneDrive`). The link is resolved
once: the folder is opened first, what was opened is compared, and the rest of the
path is looked up in it (`synctree.Folder.Hold`), so an exchange after the comparison
changes no answer (`TestFindAsObserved_LooksInTheFolderThatWasCompared`). Where the disk
numbers no folders that cannot be known, and the delete waits
(`TestExecuteRemoteDelete_BehindALinkToAFolderWithoutANumber`). What a link led to and
goes away while the path is read is unknown too
(`TestFindAsObserved_AFolderThatGoesAwayWhileItIsReadIsUnknown`), and so is what is below
a file or in a sync folder that cannot be read
(`TestFindAsObserved_WhatCannotHoldTheEntryTellsNothing`).

`TestFollowSymlinks_RandomHistories` plays random histories with links into the
sync folder and out of it, disks that come and go, changes between the look and the
delete, and deletes that OneDrive does not answer. It judges each delete on OneDrive by a
walk of its own, demands that no sync takes away anything here, and that both sides end
alike once every link leads somewhere. What stays different then is only what sync would
have to change here through a link, which waits for the user, and what OneDrive has in a
link that leads back to a folder it is in. A delete of what was last seen in such a link is
judged wrong. In `TestFollowSymlinks_RandomHistoriesThatOneDriveMovesThingsIn` OneDrive changes
things too: it moves some out of links that lead back, and they have to be here in the end, or
`status` says that a link is why not. Until one came here, a delete of it on OneDrive is judged
wrong, since nobody here can have deleted it. A file is saved anew or deleted there just while a scan hashes
it. In `TestFollowSymlinks_RandomHistoriesThatOneDriveMovesThingsInto` it also moves what is synced
into such links. `ONEDRIVE_GO_LINK_SEED` plays one seed, `ONEDRIVE_GO_LINK_SEEDS` and
`ONEDRIVE_GO_LINK_SEED_START` a run of them.

This policy is redundant with `synctree`, which already fails such calls closed
at the rooted descriptor, and that redundancy is intentional in exactly one
direction. Download is the case that needs it: `ExecuteDownload` resolves an
absolute path and hands it to `driveops`, which writes through the deliberately
uncontained `localpath` helpers, so the executor is the only layer that can
refuse it. For the remaining steps the executor check converts a
rooted-descriptor error into a stated policy with an actionable message and a
durable classification.

## Logging

Every step a worker runs leaves two Debug records, `step started` with its
inputs (type, paths, item, sides planned from, size) and `step finished` with
its outcome (`succeeded`, `failed`, `superseded`, `canceled` or `panicked`),
duration and bytes
(`TestWorkerLogsStartAndOutcomeOfEveryKindOfStep`). An error is in the
executor's own `step failed` record; the finish record carries it, with the
stage, only when the executor never saw it: the synced state could not be loaded or
the outcome could not be committed
(`TestWorkerLogsHowAnUnfinishedStepEnded`). Between the two, the executor logs
each branch it takes and each change it makes to a local or remote item.

## Transfer Progress

`Executor.executeTransfer` (`transfer_progress.go`) runs an upload or download
between a `TransferStarted` and a `TransferEnded`, the end deferred so that a
transfer that fails or panics ends too: a display would otherwise show it for
the rest of the run. The bytes in between come from `driveops` through the
`Progress` field of `DownloadOpts` and `UploadOpts`. Without
`ExecutorInputs.Progress` listening no event is built.
