# CLI

GOVERNS: main.go, internal/cli/*.go, internal/logfile/logfile.go, internal/logfile/rotate.go, internal/loglevel/loglevel.go, internal/sdnotify/sdnotify.go

Implements: R-1, R-6.2.17, R-6.2.18, R-2.3.3, R-6.3.6, R-2.5.5, R-2.5.6, R-2.5.9, R-2.8.3, R-2.9, R-2.10.4, R-2.10.47, R-6.6.8, R-6.6.11, R-6.6.17, R-6.6.18, R-6.6.19, R-6.6.20, R-6.6.21, R-6.6.22, R-6.6.23, R-6.6.24, R-6.6.25, R-6.6.26, R-6.6.27, R-6.6.28, R-2.6.5, R-6.6.5, R-6.6.29, R-6.6.39, R-6.6.40, R-6.6.41, R-6.6.31, R-6.6.32, R-6.6.36, R-6.6.33, R-6.6.37, R-6.8.16, R-2.10.50, R-6.3.9, R-6.3.10, R-6.8.28, R-6.8.31

## Overview

`main.go` is a thin entrypoint. `internal/cli` owns:

- Cobra command wiring
- CLI bootstrap and shared flags
- user-facing rendering
- control-socket client logic
- dependency composition for Graph-facing command runtimes

The CLI is a presentation and composition boundary, not a second sync policy
engine.

Durable account and drive inventory mutation is not CLI-owned. Commands may
discover account/drive facts, delete token files, and invoke config entrypoints
that edit `config.toml`, but `internal/config` owns how `catalog.json` records
are inserted, updated, pruned, and validated.

## Ownership Contract

- Owns: command grammar, output shaping, reason/action copy, control-socket client routing, and command-scoped runtime assembly
- Does Not Own: Graph wire semantics, sync planning/execution policy, SQLite schema rules, or durable catalog lifecycle mutation rules
- Source of Truth: parsed args/flags plus lower-layer domain results
- Allowed Side Effects: stdout/stderr output, log-file setup, control-socket RPCs, and ordinary command-layer calls into lower packages
- Mutable Runtime Owner: `CLIContext` owns command-scoped mutable state for one invocation, including logger replacement, status writer error state, and test seams. Long-lived daemon runtime state remains owned by `internal/multisync` and `internal/sync`.
- Error Boundary: CLI commands translate lower-layer failures into user-facing guidance and command exit errors, but transport, store, and engine packages remain responsible for their own domain error semantics.

## Verified By

| Behavior | Evidence |
| --- | --- |
| A log file and any directory `logfile` creates for it are owner-only, because logs carry item names and account details (R-6.8.23). | `TestOpen_Permissions`, `TestOpen_CreatesParentDirs` |
| Status JSON identifies each mount with a stable opaque `mount_ref` and still withholds canonical, mount, namespace, and remote drive IDs. | `TestStatusJSON_MountRefIsOpaqueAndDoesNotLeakIdentifiers`, `TestStatusJSON_MountRefDistinguishesSiblingChildren`, `TestMountRef_MatchesStateFileDigest`, `TestMountRef_IsStableUniqueAndOpaque`, `TestMountRef_EmptyForBlankMountID`, `TestStatusOutputGoldenJSON` |
| `status` stays read-only and remains the only sync-health command surface. | `TestStatusOutputGoldenText`, `TestStatusOutputGoldenJSON`, `TestQuerySyncState_UsesReadOnlyStatusSnapshotHelper`, `TestStatusCommand_JSONSurfacesSyncAuthRejectedOffline`, `TestStatusCommand_UnreadableStateStoreIsReportedAsUnavailable`, `TestStatusCommand_UncheckableStateDatabaseIsReportedAsUnavailable`, `TestStatusCommand_PermissionDeniedStateDatabaseIsReportedAsUnavailable`, `TestStatusCommand_UnreadableDataDirIsReported`, `TestManagedPathExists_DistinguishesAbsentFromUnreadable`, `TestInspectSavedLogin_UnreadableTokenIsNotMissingLogin`, `TestStatusCommand_NoAccountsDoesNotMutateManagedState`, `TestFilterStatusSnapshot_IntersectsAccountAndDriveSelectors`, `TestBuildChildStatusDrive_FinalDrainGuidesAccessRestore`, `TestPrintMountStatus_RendersGuidedShortcutRecovery`, `TestStatusRuntime_SummaryJSONWithActiveOwner`, `TestStatusRuntimeOverlayApplyAndSummary`, `TestPrintDriveStatus_ShowsRuntimeState`, `TestE2E_FileOps_RoundTrip` |
| `trash list/restore/empty` read and change one configured drive's local trash offline, together with the trash of each of its shortcut children (R-6.4.12; a child is a mount, not a selectable drive, and each entry names its sync folder); restore never overwrites, never re-creates a sync folder that is gone and then names where the file is in the trash, and creates the file's missing folders with the user-tree folder mode (R-5.10.2); empty needs `--confirm`. `trash list` words each reason by one exhaustive switch over the declared reasons (`trashReasonText`): `released` says the file's shared folder was removed from this account, and a reason outside the set is listed with its stored word (R-6.4.13). | `TestTrashCommands_ListRestoreAndEmpty`, `TestTrashRestore_NeverOverwrites`, `TestTrash_RestoreRefusesAMissingSyncFolder`, `TestTrash_RestoreCreatesMissingFoldersThatFollowTheUmask`, `TestTrashCommands_TheDrivesTrashCoversItsShortcutChildren`, `TestTrashList_ReleasedEntrySaysItsSharedFolderWasRemoved`, `TestTrashRestore_IntoASyncFolderThatIsGoneNamesWhereTheFileIs`, `TestTrashReasonText_NamesEveryDeclaredReason` |
| `get` of a shared folder downloads through the tree download every folder `get` uses (`driveops.DownloadTree`, `drive-transfers.md`), listed by item ID; a shared file `get` into a folder lands under its remote name there, as a drive path's does, through the same downloader (R-1.2.5, R-1.2.6). Given no local path or a local folder, a file `get` takes the remote name as the file's name only when it is one plain local name, and otherwise refuses before anything is written and asks for a local file (R-1.2.7). The sync folder `login` and `drive add` create is the one folder the client makes in user space on its own initiative: it is private, 0700 (`syncRootDirPerms`). | `TestRunGet_SharedFolderDownloadsItsTree`, `TestRunGet_SharedFileDownloadsIntoTheGivenFolder`, `TestLocalFileTarget_DownloadsIntoDirectories`, `TestLocalFileTarget_RefusesAnUnsafeRemoteName`, `TestRunGet_SharedFileWithAnUnsafeNameIsRefused` |
| `drive rebind-root` shows the remembered and present file counts, needs `--yes` or a typed REBIND, clears the recorded sync-folder fingerprint, keeps the rest of the state (recorded mount points included, so a disk that is not mounted stays unavailable truth), needs `--drive`, and refuses while a sync owner holds the drive. | `TestRunDriveRebindRoot_RequiresDrive`, `TestRunDriveRebindRoot_KeepsStateAndReportsRebind`, `TestRunDriveRebindRoot_RequiresConfirmationWithoutYes`, `TestRunDriveRebindRoot_RefusesLiveSyncOwner` |
| `drive forget-mount <path>` forgets one recorded mount point whose folder now holds the disk's content as a plain folder of the sync folder's own disk (a whole-tree restore), so the next sync compares that content with OneDrive instead of reporting "Disk not mounted"; nothing is deleted (R-6.2.18). It takes the folder relative to the sync folder, as `status` names it, or its absolute path; needs `--drive` and `--yes` or a typed FORGET after it shows the folder's file count; refuses, changing nothing, a folder that is not recorded (listing the recorded ones), missing or empty (a disk that is not mounted, whose content forgetting would let the next sync delete on OneDrive), still on another device, or outside the sync folder; and refuses while a sync owner or an engine holds the drive (`changeDriveStateUnderLock`). | `TestRunDriveForgetMount_ForgetsAPlainFolderWithContent`, `TestRunDriveForgetMount_TakesAnAbsolutePathAndReportsJSON`, `TestRunDriveForgetMount_RefusesWhatCouldLoseContent`, `TestRunDriveForgetMount_RefusesLiveSyncOwner`, `TestNewDriveCmd_HasForgetMount` |
| `drive reset-sync-state` remains the only destructive sync-state recreate surface and requires explicit drive selection plus confirmation. It and `drive rebind-root` refuse while a sync owner holds the drive, and also while any engine holds the drive's sync folder or its state store (R-6.3.9). `drive remove --purge` and `logout --purge` remove the config sections, tell a running watch, and then delete each state store under the same locks, keeping one an engine still has open and naming the command that finishes (R-3.3.8, R-3.1.4). | `TestNewDriveResetSyncStateCmd_HasYesFlag`, `TestRunDriveResetSyncStateWithInput_RequiresDrive`, `TestRunDriveResetSyncStateWithInput_RequiresInteractiveConfirmationWithoutYes`, `TestRunDriveResetSyncStateWithInput_ResetsAndRecreatesStateDB`, `TestRunDriveResetSyncStateWithInput_RefusesLiveSyncOwner`, `TestOfflineStateChanges_RefuseWhileAnEngineHoldsTheDrive`, `TestDriveRemovePurge_KeepsTheStateWhileAnEngineHoldsIt`, `TestLogoutPurge_KeepsTheStateWhileAnEngineHoldsIt`, `TestDriveRemovePurge_NotifiesTheWatchBeforeDeleting`, `TestLogoutPurge_NotifiesTheWatchBeforeDeleting` |
| `pause` and `resume` remain CLI-owned config mutations rather than direct sync-store writes. | `TestPauseCommand_PersistsTimedPause`, `TestResumeCommand_ClearsPausedKeys`, `TestClearPausedKeys_RemovesBothKeys` |
| After a config change the CLI says what the running watch did with it: picked up, being applied (`reload_in_progress`), busy (the sync owner's `busy` or the client's deadline, on the probe or the reload), or rejected (`reload_failed`); the reload's client timeout outlasts the sync owner's waits; `status` says when the running sync did not answer, and says nothing about it when the user stopped `status` (R-2.9.3). | `TestNotifyDaemon_BusySyncSaysItWillPickTheChangeUp`, `TestNotifyDaemon_ReloadInProgressSaysSo`, `TestDecodeControlJSONResponse_BodyTimeoutReadsAsDidNotAnswer`, `TestRunStatusCommand_PerfProbesTheSocketOnce`, `TestNotifyDaemon_ReloadRejectedByRunningSyncIsAWarning`, `TestProbeControlOwner_ClassifiesOutcomes`, `TestControlSocketClientReloadAndPostJSON`, `TestControlSocketErrorClassification`, `TestRunStatusCommand_SaysWhenTheRunningSyncDidNotAnswer`, `TestRunStatusCommand_AStoppedStatusSaysNothingAboutTheRunningSync` |
| Both logs are on by default, bounded by rotation, shared safely between processes, and never stop a command when they fail (R-4.7.4 to R-4.7.8). | `TestFile_RotatesAtTheLimitAndKeepsTheNewestRotations`, `TestFile_ARecordLargerThanTheLimitIsWrittenWhole`, `TestFile_FollowsARotationAnotherProcessMade`, `TestFile_WritersOfOnePathLoseNoLineWhenTheyRotateAtOnce`, `TestFile_ARotationThatFailsKeepsLoggingAndSaysSoOnce`, `TestFile_ALogThatIsNotARegularFileIsNeverRotated`, `TestActivityLog_RecordsARunFromStartToEnd`, `TestActivityLog_LeavesOutWhatADryRunOnlyPlanned`, `TestActivityLog_RecordsWatchTransitionsAndTheStop`, `TestActivityLog_AFailedOpenWarnsAndTheSyncGoesOn`, `TestActivityLog_AFailedWriteWarnsOnce`, `TestActivityLog_IsOffWhenTheConfigSaysSo`, `TestActivityLog_DrivesRecordAtOnceWithoutMixingLines`, `TestMainWithWriters_LogsToTheDefaultFileAtDebugLevel`, `TestMainWithWriters_AnEmptyLogFileTurnsTheLogOff`, `TestMainWithWriters_AnUnreadableConfigStillLogsToTheDefaultFile` |
| Watch and one-shot sync command wiring stays inside the CLI composition boundary and delegates runtime ownership to the sync daemon/orchestrator seam. | `TestDryRunFlagSurfaceOnlySyncCommand`, `TestRunSyncCommand_UsesConfigDryRunWhenFlagUnset`, `TestRunSyncCommand_DryRunOpensLogFileAndWarnsOnFailure`, `TestRunSyncCommand_DryRunFailsWhenControlSocketPathCannotBeDerived`, `TestRunSyncCommand_WatchRejectsEffectiveDryRun`, `TestRunSyncCommand_PassesMissingSyncDirToRunOnce`, `TestRunSyncCommand_DryRunPassesMissingSyncDirWithoutCreatingIt`, `TestRunSyncCommand_PassesPausedInvalidDriveToRunnerAsPaused`, `TestRunSyncWatch_UsesInjectedRunner`, `TestRunSyncDaemonWithFactory_CallsOrchestrator`, `TestSyncConsole_MultiDriveNamesEachDrive`, `TestSyncConsole_WatchingEveryDrivePausedSaysWhatItWaitsFor` |
| `sync` names every finished file, summarizes in human units, prints errors once, and renders console logs as human or journal text. | `TestSyncConsole_NamesEveryCompletedFile`, `TestSyncConsole_FailuresGoToStderrAndRetriesOnlyWhenVerbose`, `TestSyncConsole_SummaryInHumanUnits`, `TestSyncConsole_SingleDriveErrorIsLeftToTheReturnedError`, `TestSyncConsole_WatchLinesAreTimestampedAndAnnounceStartAndStop`, `TestConsoleLogHandler_JournalLinesCarryPriorityAndNoTimestamp`, `TestConsoleLogHandler_DefaultConsoleShowsOutageAndItsRecoveryPlainly`, `TestConsoleLogHandler_JournalFilesNoticeAtNoticePriority`, `TestWithConsoleTimestamps_StampsHumanLinesOnly`, `TestNotice_SitsBetweenInfoAndWarn`, `TestReplaceLevelName_PrintsNoticeInStructuredOutput`, `TestCommandLogger_PerfSummaryInLogFileNotDefaultConsole`, `TestCommandLogger_SyncSchemaFieldsOnlyInLogFileAndVerboseConsole`, `TestMainWithWriters_SkipConfigCommandLogsPerfSummaryToLogFile`, `TestMainWithWriters_BootstrapRecordsFollowTheCommandLogger`, `TestCommandErrorText_NetworkFailureIsOnePlainLine`, `TestUnauthorizedAuthReason_DistinguishesExpiredLogin` |
| Shortcut child lifecycle status is formatted from sync-owned `ShortcutRootStatusView` values, and the CLI supplies the managed data directory to multisync rather than letting the control plane derive ambient paths. | `TestBuildChildStatusDrive_RendersLifecycleState`, `TestBuildChildStatusDrive_SurfacesProtectedPaths`, `TestRunSyncDaemonWithFactory_CallsOrchestrator` |
| The first SIGINT/SIGTERM cancels the command context cooperatively, the second forces exit, and the stop function releases the signal goroutine and its registration whether or not a first signal arrived (R-6.3.6). | `TestShutdownContext_FirstSignalCancels`, `TestShutdownContext_SecondSignalForcesExit`, `TestShutdownContext_ParentCancelStopsGoroutine`, `TestShutdownContext_CancelReleasesSignalGoroutine`, `TestShutdownContext_StopAfterFirstSignalReleasesSignalGoroutine`, `TestRunSyncWatch_FirstSignalCancelsWatchRunner`, `TestRunSyncWatch_FirstSignalCancelsDaemonOrchestrator` |
| A watch that stops with an error writes the reason to the log file at Error and shows it on the terminal once: the record carries `log_file_only` (`logFileOnly`), which the console handler leaves out, because main prints the presented error (R-6.6.35). | `TestRunSyncDaemonWithFactory_StopErrorReachesTheLogFileAndTheTerminalOnce` |
| `status` names a state database another version wrote instead of calling it unreadable: older is `not_synced` (the next sync rebuilds it), newer is `unavailable` with the newer version and then the reset as its action; neither is a Warn, and status changes nothing (R-2.5.9). | `TestStatusCommand_StoreFromAnOlderVersionSaysTheNextSyncRebuildsIt`, `TestStatusCommand_StoreFromANewerVersionNamesTheNewerVersion` |
| A recovered panic's `stack` attribute stays in the log file and the `--verbose` console; the default console prints the Error line without it. | `TestCommandLogger_PanicStackOnlyInLogFileAndVerboseConsole` |
| A one-shot `sync` exits 1 when a drive it ran left a file unsynced, and 0 when none did: a failed action, work kept for retry, an issue that keeps a file from syncing, or a change kept from a removed shared folder because it could not be uploaded (counted with the files still not synced). What `status` lists without a file left unsynced (held deletes, a leftover of an interrupted removal, what a removed shared folder's local copy keeps for another reason) does not fail the run. The text summary, the JSON summary and the exit status take their numbers from one method (`Report.LeftWork`), which counts the run's last pass, each file once, and a drive error's 77, 78 or 65 still wins (R-6.6.28). | `TestRunSyncCommand_FailedActionsExitNonZero`, `TestRunSyncCommand_StillOpenConditionsExitNonZero`, `TestRunSyncCommand_MultiDriveCountsTheDrivesThatLeftWork`, `TestRunSyncCommand_ADriveErrorWinsOverLeftWork`, `TestSyncConsole_StillOpenAddsTheIssuesToTheRunsOwnCounts`, `TestSyncConsole_LeftWorkComesFromTheReportAlone`, `TestSyncConsole_AChangeThatCouldNotBeUploadedFailsTheRun`, `TestReport_LeftWorkCountsAChangeTheReleaseCouldNotUpload`, `TestRunOnce_APauseThatRefusesItsTrialAgainLeavesEachFileOnce`, `TestSyncConsole_SummaryCountsWorkAThrottleLeftForTheNextSync`, `TestRunOnceResultError_ADriveWithAnErrorAndAReportIsADriveError`, `TestRunOnce_ReportCountsUnresolvedWork`, `TestRunOnce_RetryRowsThePlanDoesNotActOnAreGone`, `TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync` |
| Command failures map into the shared error classes, and the exit status is chosen from typed errors: 65 saved sync state needs the user, 77 sign-in required, 78 invalid config, 2 usage, 130 user stop, 1 everything else, a recovered panic and a one-shot sync that left work included. | `TestClassifyCommandError`, `TestCommandExitCode`, `TestCommandExitCode_EveryFailureClassHasAStatus`, `TestMainWithWriters_ConfigErrorExits78`, `TestMainWithWriters_SignInRequiredExits77`, `TestFormatWatchStartupError_ExitStatusFollowsSharedCause`, `TestConfigFailuresAreTaggedInvalidConfig` |
| A panic ends a command with exit 1 and never Go's 2 (R-6.3.10): on the command's goroutine through the last line of defense in `mainWithWriters` (the log file and stderr both get the stack), in the signal handler, the systemd keepalive or the performance logger through the command's context, and in a one-shot helper as its unit's failure; a watch a panic ended sets its failure `STATUS=`. In a folder `get` or `put`, a panic in one file's transfer is that file's failure, and a panic while the command renders an event fails the command (`drive-transfers.md`). | `TestMainWithWriters_PanicExitsOne`, `TestMainWithWriters_APanicOnTheCommandsGoroutineWritesOnePerformanceSummary`, `TestFormatWatchStartupError_KeepsAPanicTheErrorCarries`, `TestWithCommandPanic_AHelpersPanicIsTheCommandsError`, `TestShutdownContext_HandlerPanicCancelsTheCommandWithTheError`, `TestShutdownContext_HandlerPanicStopsTheRequestInFlight`, `TestRunSyncDaemon_WatchdogPanicEndsTheWatchWithItsError`, `TestRunSyncDaemon_WatchdogPanicStopsTheWorkInFlight`, `TestRunSyncDaemon_LoopPanicSetsTheFailedStatusAndExitsOne`, `TestSession_UpdatePanicEndsTheCommandWithThePanic`, `TestSession_UpdatePanicStopsTheRequestInFlight`, `TestSession_CompleteReleasesTheCommandContext`, `TestDiscoverAvailableDrives_APanicIsThatAccountsDegradedNotice`, `TestDownloadTree_APanickingTransferFailsOnlyThatFile`, `TestDownloadTree_APanickingReportFailsTheRun` |
| `sync --watch` reports READY/STATUS/RELOADING/STOPPING/WATCHDOG to systemd through `internal/sdnotify`, and nothing outside systemd. | `TestRunSyncDaemon_NotifiesSystemdOfLifecycle`, `TestRunSyncDaemon_SignInFailureSetsStatusAndExitCode`, `TestRunSyncDaemon_NoDrivesIsAConfigFailure`, `TestSyncNotifierWatchingStatus`, `TestOpenSyncNotifier_BadSocketWarnsAndContinues`, `TestNotifier_SendsProtocolMessages`, `TestOpen_AbstractSocket`, `TestOpen_WatchdogInterval`, `TestRunWatch_ReportsLifecycleTransitions` |
| The watchdog keepalive goes out only while the watch loop's heartbeat shows progress; a silence is logged once at Error and the keepalive resumes when the loop beats again (R-6.6.36). | `TestSyncNotifier_KeepaliveOnlyWhileTheLoopMakesProgress` |
| User-facing output agrees across commands: `drive list` and `status` derive a configured drive's state through one function (`configuredDriveState`); `stat` prints local times like `ls`; `ls` on a file lists that file; every transport failure, before or while reading the response, and every sign-in outcome is one plain line; health checks do not log a token load. | `TestBuildConfiguredDriveEntries_StateMatchesStatus`, `TestFormatExactTime_IsLocalWithZone`, `TestLs_OnAFileListsThatFile`, `TestCommandErrorText_EveryTransportFailureIsPlain`, `TestCommandErrorText_AStalledAnswerAndALostConnectionAreKnownByType`, `TestCommandErrorText_SignInOutcomesSayRunLoginAgain`, `TestInspectSavedLogin_DoesNotLogATokenLoad` |
| Every runnable command honors `--json` (one document on stdout, or JSON lines for `sync`) or refuses it as a usage error; the mutating commands report their result as JSON. | `TestCommandTree_EveryLeafHonorsJSON`, `TestDriveAdd_JSONWithoutSelectorIsAUsageError`, `TestPauseCommand_JSONReportsDriveAndEndTime`, `TestResumeCommand_JSONReportsEveryDriveOutcome`, `TestDriveRemove_JSONReportsWhatWasRemoved`, `TestDriveAdd_JSONReportsAddedThenAlreadyConfigured`, `TestLogoutCommand_JSONNamesAccountAndDrives`, `TestRecycleBinEmpty_JSONListsDeletedAndFailedAndStillFails` |
| Every byte of `--json` output is encoded in `json_output.go`, with HTML escaping off, and an encoding failure and a write failure are told apart; a list prints `[]`, never `null`, and `accounts_requiring_auth` is always present; a `sync --json` line that cannot be written is reported once on stderr and the sync goes on (R-6.6.33, R-6.6.28, R-3.3.10, R-3.3.11). | `TestWriteJSONDocument_Format`, `TestWriteJSONLine_Format`, `TestWriteJSONOutput_WriteFailureIsNamed`, `TestJSONOutputTypes_NoListPrintsNull`, `TestListDepth_FindsTheDeepestList`, `TestJSONOutputCalls_PrintDeclaredTypesWithTheirListsFilled`, `TestCommandTree_EveryLeafHonorsJSON`, `TestGetFolderJSONOutput_EmptyErrors`, `TestGetFolderJSONOutput_Golden`, `TestPutFolderJSONOutput_Golden`, `TestPrintDriveListJSON_NilSlicesRenderAsEmptyArrays`, `TestPrintDriveSearchJSON_EmptySlice`, `TestSyncConsole_EmitJSONFailureIsReported` |
| Command-level side-effect contracts are tested at the CLI boundary: read-only commands do not mutate managed state, and mutating commands fail selector/path validation before remote mutation. | `TestRunLs_DoesNotMutateManagedState`, `TestRunRm_RequiresExplicitPathBeforeGraphMutation` |
| `status` asks every account's live details at the same time under one budget (`statusLiveBudget`, 10 s, for all accounts together); an account whose answers did not arrive, or whose profile request failed for a reason other than sign-in, shows its local state with one stderr note naming the reason, `--json` stdout stays one document, and the command exits 0; a 401 still marks the account as needing sign-in, and a stopped command adds no note; the budget covers each request's token refresh and retry waits, so the note names the answer OneDrive gave when it gave one; one account's throttle never reaches another account, and a failure of Microsoft sign-in is named as that (R-6.8.28). | `TestStatus_PrintsLocalStateWhenOneDriveDoesNotAnswerInTheBudget`, `TestStatus_AsksAccountsAtTheSameTime`, `TestStatus_StorageCutShortByTheBudgetIsNoted`, `TestStatus_SaysWhyOneDriveGaveNoDetails`, `TestStatus_AStorageServerErrorIsNoted`, `TestStatus_ASlowTokenRefreshIsCutByTheBudget`, `TestStatus_OneAccountsThrottleLeavesTheOtherAlone`, `TestStatus_ASignInConnectionFailureIsNamedInTheNote`, `TestStatus_ASignInFailureStillMarksTheAccount`, `TestStatus_AStoppedCommandAddsNoNote` |
| The account identity check never fails or stalls a command: a failure other than sign-in leaves the stored identity and the command goes on, the check ends at its 5 s budget, it is asked only when due (24 hours after an answer or a sign-in, 15 minutes after a failure, at once for a record without the time or one a clock that went back left), a check the command's own stop cut short records nothing, an email change it learns of is still applied, and several accounts are checked at the same time with each record kept; `drive list` runs its drive discovery and shared search side by side (R-6.8.31). | `TestSession_AFailedIdentityCheckDoesNotFailTheCommand`, `TestSession_AnIdentityCheckThatDoesNotAnswerEndsAtItsBudget`, `TestSession_ASignInFailureFromTheIdentityCheckStillFailsTheCommand`, `TestProbeAccountIdentity_SkipsWhileNotDue`, `TestProbeAccountIdentity_AsksWhenDue`, `TestProbeAccountIdentity_AFailureIsRetriedAfterFifteenMinutes`, `TestProbeAccountIdentity_AnEmailChangeIsStillAppliedWhenDue`, `TestProbeAccountIdentity_AnInterruptedCheckRecordsNothing`, `TestAccountViewSnapshot_AsksEveryAccountAtOnceAndKeepsEachRecord`, `TestSharedTarget_AFailedIdentityCheckDoesNotFailTheCommand`, `TestDriveList_ASlowIdentityAnswerDoesNotDelayTheListing`, `TestLogin_RecordsTheIdentityCheck` |
| Every account-level Graph client a command builds (identity probe, `drive list` and `drive search` discovery, shared discovery, the `status` live overlay, shared-drive naming, share-URL bootstrap) comes from the command's session runtime, which also picks the Graph base URL in one place (`CLIContext.runtime`); only login holds a token source of its own, the one the sign-in produced, until it installs the sign-in and hands that source, moved to the final path, to the runtime (R-6.8.27). The command's setup builds no runtime of its own: the runtime is built when the command first needs it, and a data command's is built over its resolved config (a runtime built before the resolution is handed that config's holder, `SessionRuntime.UseHolder`), so a command holds one runtime. | `TestCLIBootstrapClientsUseTheSessionRuntime`, `TestCLIContextSession_ProbeAndSessionShareOneTokenSource`, `TestPersistentPreRunE_ADataCommandBuildsOneSessionRuntime` |

## Log Files Are Owner-Only

`logfile.Open` creates the log file `0600` and any missing parent directory
`0700`, and re-applies the file mode on an existing file. Logs name the files
being synced and the accounts they belong to, and the threat model counts
other local users reading them as an actor; `0644` logs handed that to every
account on the machine. A directory the user already owns keeps its mode.

## Two Logs, On By Default

[ADR 0024](../adr/0024-logs-on-disk-by-default.md) decides that both exist and
are on. The **log file** (`log_file`) is every record of the command logger, for
finding out why. The **activity log** (`activity_log.go`, `activityLog`) is one
JSON line per run, drive, file outcome and watch transition, for finding out
what. It wraps the hooks the sync console already hears
(`activityLog.Hook`, `activityLog.Lifecycle`) and records before it passes the
event on, so `--quiet`, a repeated refusal the console suppresses, or a stdout
that stopped working costs no record. Its lines are the `sync --json` events
(`activityJSONEvent`, `summaryJSONEvents`) with the time, the run id and the
whole error chain; the log file's "sync run started" record carries the same id.
A nil `*activityLog` is a log that is off or could not be opened, and does
nothing.

A config that cannot be read still logs, to the default place
(`attachConfiguredLogging`). A development build is refused before any log is
opened (`config.CheckDevSafe`), and the package's tests run in their own data
folder (`TestMain`), so neither writes to an installed client's logs.

## Logging

The log file alone must say what a command did (R-6.6.42):

- **Start and end.** "command started" (Info) names the command, its flags and
  arguments, the version, the platform, the process ID and the config, data and log paths;
  "command finished" (Info) names the exit code, the error, whether a signal
  stopped it, and the duration. A usage error, `--help` and a refusal made
  before the command context exists have no log to write to.
- **Decisions.** Each command logs, at Debug, the branch it took and why: how
  a drive or shared item was found, what the destination of a move is, what
  the control socket answered, which error a plain sentence for the user
  stands for. A change to an account, a drive, the sync state or the trash
  leaves an Info record of its outcome; a state change that needs
  confirmation also logs that it was confirmed, and whether by `--yes`.
- **Failures** a command returns are not logged where they happen: "command
  finished" has the whole error.
- **Signals** are logged at Info with `logFileOnly()`, since the console
  prints its own stop notice. The signal handler starts before the command's
  logger exists, so it reads the logger from a slot in the context that
  `replaceCommandLogger` fills.
- **The running sync.** `probeControlOwner` logs what it found, and the control
  client each other request with its duration; the notifier logs each message
  systemd accepted, except the watchdog keepalive.
- **Secrets.** Flags, arguments, drive selectors and the final error pass
  through `sharedref.RedactLinks`, which keeps only the host of a sharing
  link. A copy's monitor address, sign-in addresses and codes are never
  logged. The terminal screen and the renderers only display, and log nothing.

`TestMainWithWriters_LogsTheCommandsStartAndItsEnd`,
`TestMainWithWriters_NoSharingLinkReachesTheLog` and
`TestCpForce_LogsEachStepAndNotTheMonitorAddress` hold these.

## Log Rotation

`logfile.File` rotates before a write that would pass `Limits.MaxBytes`: the log
becomes `.1`, each rotation moves one on, the oldest is dropped. A watch and
every other command append to one log at once, so once a second, and before it
rotates, a File compares the file it holds with the one the path names and
reopens when they differ, which also follows logrotate. A record written in
between lands in the file just rotated. Comparing before every record cost
146 us a record against about 5 us now (`BenchmarkFile_Write`), which a debug
log cannot afford. Only
the holder of a lock file beside the log (`.<name>.lock`) renames; one that
finds it taken writes where it is and follows at its next check, so logging
never waits. A rotation that fails is recorded in the log itself, once, and
tried again after a quarter of the limit.

## Log Retention Deletes Only Its Own Logs

`log_file` can be any path the user chooses, so the directory it lands in may be
shared -- a home logs directory, or a system one. Retention therefore deletes only the configured log file and its
rotations, the name followed by `.` and a number
(`TestOpen_CleansOwnOldLogsOnly`).

Deleting every `*.log` in that directory would remove files this program never
created and knows nothing about. That is not retention; doing it quietly, on a
best-effort path that ignores its own errors, would make it worse. Nothing else in the product deletes outside
what it owns, and a log directory is not owned merely by being written to.

Retention no longer ignores its own errors. `logfile.RemoveExpired` runs
before `logfile.Open` (an expired current log is removed and the open starts
it afresh), goes on past every failure, and returns each listing, age check
and removal it could not do, joined; a folder that does not exist yet has
nothing to remove. It returns them rather than logging them because it runs
before the logger exists, and they are not the open's failures, because the
log works without retention. The CLI logs them once at Warn ("could not
remove expired log files") through the logger it has just built, so a log
that cannot be removed no longer grows unseen
(`TestRemoveExpired_ReportsWhatItCannotListOrRemove`,
`TestRemoveExpiredEntries_ReportsAnEntryItCannotStat`,
`TestBuildLoggerDualWithStatusWriter_ReportsAnExpiredLogItCannotRemoveOnce`).

## Account Names Are Untrusted Input

Account names reach the CLI from the config file and the catalog, both of which
the user can edit by hand. Building a canonical ID from one with a `Must`
constructor treated a hand-edited name as a programmer error: an empty account,
or one containing a colon, panicked `status` and the auth health check with a
stack trace instead of reporting a problem.

Token fallback now constructs the canonical ID through the checked constructor
and degrades to the zero value, which every caller already treats as "no login
for this account" -- `DriveTokenPath` returns an empty path and
`ResolveAccountNames` returns empty names. The degraded answer is the correct
one: a name that cannot form a canonical ID cannot have a token on disk.

## Signal Handling

Signal handling is installed once, at the process entry point, so every command
is interruptible rather than only `sync`. The first SIGINT/SIGTERM cancels the
command context and the command unwinds through its own cleanup; the second is
the escape hatch for a stuck process.

Without a handler, a signal during a command would kill the process outright
and nothing deferred would run. Interrupting a transfer would leave its
temporary state on disk with no opportunity to clean up, and recovery would
depend entirely on the next run noticing.

The handler is per invocation, not per process, so the returned stop function
must be called when the command finishes: it cancels the context, stops the
signal goroutine and unregisters the handler. A test binary that runs the CLI
repeatedly is the case that makes this matter.

The stop function releases the goroutine in both of its states. Before any
signal it is waiting on the context, which stop cancels. After a first signal
it is waiting for the second one, and nothing else it could watch fires when
the command completes: the context is already canceled, and the parent is
`context.Background()` at the real entry point. So stop also closes a release
channel that second wait selects on. Before that, a command interrupted once
left its goroutine and its `signal.Notify` registration behind for the rest
of the process (R-6.3.6).

The signal logger writes to the status stream because the configured command
logger does not exist yet when the handler is installed -- log configuration is
resolved from flags after the command starts. It renders plain lines
("Stopping... (press Ctrl-C again to force quit)"), not log records, because
the person who pressed Ctrl-C is its reader. For the same reason a panic in
the handler, which cancels the command with the panic as the cause (Exit
Status), is logged on the console, and its stack reaches the user under the
error main prints rather than the log file.

## Exit Status

`commandExitCode` (`failure_class.go`) is the one place that turns a command's
final error into the process status (R-6.6.31). The values are a contract for
scripts and service managers:

| Status | Meaning | Chosen by |
| --- | --- | --- |
| 0 | success (also `sync --watch` stopped by a signal: the watch finishes cleanly, including one that idled because every drive was paused), unless stderr refused a write or a refreshed sign-in is still unsaved | `err == nil` and no refused stderr write recorded |
| 1 | any other failure, transient or not, a one-shot `sync` that finished but left a file unsynced, a `sync` (one-shot or a stopped watch) that did its work but whose stdout refused a line of its report (R-6.6.37), a recovered panic, also one that ended a stop the user asked for or travels with a sign-in or configuration failure, a command that worked but could not write to stderr, and a command (a stopped watch included) that worked but holds a refreshed sign-in it could not save | default (`errSyncLeftWork` carries no sentinel); `panicguard.ErrPanic` is checked first, before usage, sign-in, configuration and cancellation; a refused stderr write turns 0 into 1 (`exitCodeAfterStatusStream`); an unsaved sign-in replaces a nil or canceled result (`withTokenSaveFailure`) |
| 2 | command-line mistake | `*usageError` |
| 65 (EX_DATAERR) | a drive's saved sync state needs the user: a newer version wrote it, it is damaged, or nothing says which version wrote it (an older one is rebuilt and never gets here, R-2.5.9) | `syncstore.IsStateStoreIncompatible` |
| 77 (EX_NOPERM) | sign-in required | `graph.ErrNotLoggedIn` or `graph.ErrUnauthorized` (`ErrLoginExpired` travels with it) |
| 78 (EX_CONFIG) | invalid configuration | `config.ErrInvalidConfig` |
| 130 | stopped by the user | shutdown context done and the error is a cancellation |

65, 77 and 78 mean "running again unchanged fails the same way", so a unit can
set `RestartPreventExitStatus=65 77 78` (`contrib/systemd/onedrive-go.service`
does). `sync --watch` keeps a drive's cause only when every drive that could
not start failed for the same one of the three (`startupFailureError`). A sign-in the user declined or let expire
during `login` exits 1: rerunning `login` is the fix.

A refreshed sign-in that could not be written to its file is an error once the
command's work is done (R-6.8.26): `mainWithWriters` asks every session runtime
the command built (`CLIContext.newSessionRuntime`, which the root command, a
data command's resolved config and both `sync` flows go through) for its
token sources' save failures, and `withTokenSaveFailure` makes them the
command's error, "couldn't save the refreshed sign-in to <file>; the next run
may ask you to sign in again: <cause>", exit 1, or joins them to a failure the
command already had, which keeps its own status. A failure a later write
cleared is no error. A watch stopped while a save is failing therefore exits 1,
not 0; with `Restart=on-failure` systemd does not restart a unit it was asked
to stop, and the unit shows as failed until it next starts
(`TestCommandExitCode`, `TestCLIContext_TokenSaveFailureIsTheCommandsError`).

What the CLI could not tell the user changes the exit status, as it does for
the GNU tools when standard error fails: `Statusf`, `warnf`, `Progressf`,
`ProgressDone`, the watch's warning that a drive did not start, every
stderr line `sync` writes through `syncConsole` (a failed or retried file
action, a drive's error, held deletes, the warning that stdout refused a
line; R-6.6.37) and main's final error record the first write stderr refused
(`recordStatusError`), and `mainWithWriters` gives that record once to the
command logger at warn level, the log file included, and ends a command that
worked with exit 1; a command that failed for its own reason keeps its
message and status
(`TestMainWithWriters_AStatusStreamThatFailsAWriteFailsAWorkingCommand`,
`TestMainWithWriters_AFailedCommandKeepsItsStatusWhenTheStatusStreamFails`,
`TestRunSyncDaemonWithFactory_AStartWarningThatCannotBeWrittenIsRecorded`,
`TestSyncConsole_AStderrLineThatCannotBeWrittenIsRecorded`,
`TestMainWithWriters_ARefusedFinalErrorIsRecordedInTheLogFile`). main writes
the final error before it closes the log file, so its refusal reaches the
log. Two of main's last lines come after the close, because only the close
tells whether they are needed, and a refused write of theirs is dropped: the
warning that the log file did not close, and the final error of a command
whose only failure was that close; both are written only for a command whose
exit status is not 0 already. A broken pipe on stderr never reaches the
record: the CLI does not ask for SIGPIPE, so Go ends a program that writes to
one on descriptor 2 with that signal.

Classification is by sentinel only. `internal/config` tags every failure at its
exported read/parse/validate/resolve entrypoints (`Load*`, `Validate*`,
`ResolveDrive(s)`, `MatchDrive`, the config-vs-catalog check of
`LoadValidatedState`) with `ErrInvalidConfig` through a wrapper whose
`Error()` is the original text, so messages are unchanged; catalog and
token-file I/O are not config errors. "No drives configured" is raised in the
CLI and carries the same sentinel. Composed messages keep their cause through
`presentedError`. A watch whose drives all failed to start keeps the drives'
causes only when every one is sign-in, every one is config or every one is a
saved sync state that needs the user (`startupFailureError`): with a mix, restarting can still bring a drive up, so
it exits 1. One-shot `sync` keeps its first drive failure as the cause
(`runOnceResultError`), so a drive error that exits 77, 78 or 65 wins
(`TestRunSyncCommand_ADriveErrorWinsOverLeftWork`). With no drive failure,
a drive that left work (Console Output, `Report.LeftWork`) fails the command with
`errSyncLeftWork`, exit 1: "sync left N files unsynced; run 'onedrive-go
status' for details" when the run has one startup result, otherwise a count
that names drives and the shared folders below them apart, because a shared
folder is not one of the drives the user selected: "N of M selected drives",
"N of M shared folders in K selected drives" when only shared folders left
work, or both joined by "and", then "left files unsynced (see above)"
(R-6.6.28, `TestRunOnceResultError_CountsSharedFoldersApartFromDrives`). A
drive failure is counted the same way, "... failed or were skipped (see
above)", with "was" for a count of one and a result that names no mount
counted once by its selection index
(`TestRunOnceDrivesError_CountsSharedFoldersApartFromDrives`). The
selected drives are `StartupSelectionSummary.SelectedDriveCount`, each drive
once although a drive whose shared folders could not be set up has a second
result; whether lines need names is `StartupResultCount`. `RunOnceResult.Stuck` is
joined to either: a drive whose engine did not close within its bound after
the pass fails the command with `multisync.ErrSyncStuck` even when every
drive synced, exit 1 also on a user's stop, so the process exits and the
engine's locks go
(`TestRunOnceResultError_AnEngineThatDidNotCloseFailsAPassThatSynced`).

A panic never ends the process with Go's exit status 2, which would read as a
usage error and leave nothing in the log file (R-6.3.10). Every panic is
recovered at its goroutine's boundary through `panicguard.Recovered`
(system.md) and travels as an error wrapping `panicguard.ErrPanic`, which
exits 1, also when it travels with a sign-in, configuration or state-store
failure that alone would exit 77, 78 or 65 (a one-shot pass's drive error joined with a panic
in `RunOnceResult.Stuck`, a helper's panic joined with the command's own
error):

- A panic on the command's own goroutine that nothing below recovered meets
  the last line of defense, a deferred recover in `mainWithWriters`
  (`reportMainPanic`): logged once through the command logger (the log file
  when there is one; the signal logger before the command logger exists),
  the command's performance session completed with the panic's error, so
  the log file holds one summary that reads "error" as for a helper's panic
  (a session already completed is not completed again), the log file closed
  so the records are on disk, exit 1
  (`TestMainWithWriters_PanicExitsOne`,
  `TestMainWithWriters_APanicOnTheCommandsGoroutineWritesOnePerformanceSummary`).
- A helper goroutine of the command has no error result, so it cancels the
  command's context with the panic as the cause: the signal handler
  (`shutdownContext`'s context), the systemd watchdog keepalive (the watch's
  own context in `runSyncDaemonWithFactory`) and the performance logger (the
  context `perf.NewSession` returned). `withCommandPanic` makes the cause the
  command's error, in place of the cancellation it caused or the nil of a
  command that finished regardless, and `runSyncDaemonWithFactory` does the
  same for its own context, which main cannot see: a watch that drained on
  that cancellation returns the panic, and one that also failed on its way
  out returns both, so the watch logs it and sets its failure `STATUS=`.
  A watch whose start failed is presented from its drives' startup results
  (`formatWatchStartupError`), which keeps a panic the error carries
  (`panicCarriedBy`) joined to the presented message, so its message and
  stack survive and the status is 1, never the sign-in or config status the
  drives alone would give
  (`TestWithCommandPanic_AHelpersPanicIsTheCommandsError`,
  `TestShutdownContext_HandlerPanicCancelsTheCommandWithTheError`,
  `TestPanicCarriedBy_FindsThePanicInAJoin`,
  `TestFormatWatchStartupError_KeepsAPanicTheErrorCarries`,
  `TestRunSyncDaemon_WatchdogPanicEndsTheWatchWithItsError`,
  `TestRunSyncDaemon_WatchdogPanicJoinsTheFailureTheWatchEndsWith`,
  `TestRunSyncDaemon_LoopPanicSetsTheFailedStatusAndExitsOne`). Each hands
  the cancel `panicguard.AsCancelCause` of the panic's error: a request or a
  wait the cancel interrupts carries the cause in place of `context.Canceled`,
  so the cause answers to `context.Canceled` as well as to `ErrPanic`, and the
  interrupted work, a sync action included, ends as at a stop (R-6.8.29)
  while the command still ends with the panic
  (`TestAsCancelCause_AnswersToThePanicAndToTheStop`,
  `TestShutdownContext_HandlerPanicStopsTheRequestInFlight`,
  `TestRunSyncDaemon_WatchdogPanicStopsTheWorkInFlight`,
  `TestSession_UpdatePanicStopsTheRequestInFlight`; for a sync action,
  `TestRunOnce_AHelperPanicOfTheCommandEndsTheActionInFlightAsAShutdown`:
  no failure and no retry work, and the next sync redoes it).
- A command's one-shot helpers recover into their unit's existing result: a
  drive listing that panicked is that account's degraded notice
  (`TestDiscoverAvailableDrives_APanicIsThatAccountsDegradedNotice`), a `get`
  file's panic is that file's error in the list (the command still fails), a
  shared item's lookup leaves the item unenriched, a panic while `status`
  asks for an account's live details is that account's note beside its local
  state
  (`TestStatus_APanicAskingOneAccountLeavesItsLocalStateAndTheOthersDetails`),
  and the sign-in callback server's panic is the login's callback error.

Whatever the path, the error main prints for a command that ended with a
recovered panic is followed by the panic's stack (`commandFailureText`,
`panicguard.Stack`): a command run without a log file has nowhere else to
keep what the bug report needs, and under the journal every line of it
carries the err priority.

## systemd Notify

`internal/sdnotify` owns the process's only access to `$NOTIFY_SOCKET`,
`$WATCHDOG_USEC` and `$WATCHDOG_PID` (R-6.6.32). It speaks the datagram
protocol with the standard library: one connected `unixgram` socket, a path or
an abstract `@name` (Go maps the leading `@` to the abstract namespace), a
bounded write per message, `STATUS=` flattened to one line, and
`MONOTONIC_USEC=` from `CLOCK_MONOTONIC`. A nil `*Notifier` is the no-op used
outside systemd, so callers do not branch.

`runSyncWatch` opens the notifier (through the `notifyGetenv` seam, `os.Getenv`
in production) and closes it; an unusable socket logs one warning and sync
continues. `runSyncDaemonWithFactory` hands `syncNotifier.lifecycle` to
`multisync.OrchestratorConfig.WatchLifecycle`, which the watch loop calls on
its own goroutine:

- `WatchReady` (all startable drives are running watchers) sends `READY=1` with
  `STATUS=Watching <roots>` plus "sign-in required for <drive>" or "N drives
  could not start" for the drives that did not start.
- `WatchReloading` sends `RELOADING=1` and `MONOTONIC_USEC=`; `WatchReloaded`
  always sends `READY=1` again. Its status follows the outcome the event
  states (`Reload`): the new drive set for `ReloadApplied`, the previous
  status plus "kept the previous settings" for `ReloadKeptPreviousSettings`.
  It is never inferred from `Err`
  (`TestSyncNotifier_ReloadStatusFollowsTheStatedOutcome`).
- `WatchStopping` sends `STOPPING=1` before the runners drain.
- `WatchSignInSaveChanged` (the watch's reconcile tick found the set of
  sign-in files with an unsaved refreshed sign-in changed) sends `STATUS=`
  with the ready status followed by "couldn't save the refreshed sign-in to
  <file>"; every later ready status carries that suffix until the event with
  no files clears it (R-6.8.26,
  `TestSyncNotifier_StatusNamesAnUnsavedSignInWhileItIsSet`).

A watch that ends with an error sets a final `STATUS=` ("Sign-in required: run
'onedrive-go login'", "Invalid config: ...", "Failed: ..."). When the unit sets
`WatchdogSec=`, a goroutine owned by `runSyncDaemonWithFactory` sends
`WATCHDOG=1` at half the timeout until the watch returns, but only while
`multisync`'s `LoopAlive` reports that the watch loop is making progress
(R-6.6.36). A loop silent past its limit gets no keepalive and one Error line
naming the step it was in, so systemd kills the process at its deadline and
`Restart=on-failure` starts a fresh one. A false alarm costs a restart, not
data: the restart is the same stop and start a crash or a reboot causes,
which every store write already survives. Before the orchestrator exists and
after `RunWatch` has returned there is no loop to judge, and the keepalive is
sent. Drive health is in `STATUS=` and `status`, not in the keepalive. A panic in the keepalive ends the watch
with the panic (Exit Status): a watch that stopped proving it is alive would
be killed at systemd's next deadline anyway, with nothing in the log. Reloads
are started by the control socket (`pause`, `resume`, `drive add`, `login`),
by an edit of `config.toml`, and by SIGHUP, which the unit's `ExecReload`
sends; the unit is `Type=notify` with that `ExecReload`, not
`Type=notify-reload`. An example user unit is
`contrib/systemd/onedrive-go.service`.

## Console Output

Rules: [cli-output-guidelines.md](../reference/cli-output-guidelines.md).

`sync` output is owned by `syncConsole` (`internal/cli/sync_console.go`).
One policy covers a stdout that refuses a line, text and `--json`, one-shot
and watch (R-6.6.37): the sync goes on, the first refusal is kept
(`syncConsole.outputErr`) and said once on stderr, "Warning: sync output is
incomplete: <cause>", the later lines are still attempted, and the command
returns it (`OutputError`, a `*syncOutputError`) when the run ended with no
other error, so it exits 1 and main's final error names it again; a run that
failed or left work returns its own error. main names a `syncOutputError` as
itself, never through the cause under it, which on a stdout redirected to a
full disk is ENOSPC and would read as the sync's own disk being full. A
closed pipe never reaches the console: the CLI does not ask for SIGPIPE, so Go
ends the process on a write to a closed stdout
(`TestSyncConsole_ATextLineStdoutRefusesIsSaidOnceAndIsTheOutputError`,
`TestSyncConsole_NoOutputErrorWhenStdoutTookEveryLine`,
`TestRunSyncCommand_AStdoutThatRefusesTheReportFailsAWorkingRun`,
`TestRunSyncCommand_StdoutOnDevFullFailsTheRun`,
`TestRunSyncDaemonWithFactory_AStdoutThatRefusesALineFailsAWatchThatStopsCleanly`).
A stderr line the console cannot write is recorded through the command
context (Exit Status).

The console prints:

- before a one-shot run, one line per drive: "Syncing ~/OneDrive with
  user@example.com..." (R-6.6.19)
- one line per finished file action, fed by the engine activity listener through
  `OrchestratorConfig.ActivityHook` (R-6.6.18). Successes and dry-run plans go
  to stdout, because for `sync` they are the command's output; failures that
  need the user go to stderr; failures the engine keeps as retry work appear
  only with `--verbose`. A failure the engine records under a condition only
  the user can clear carries that condition on the activity
  (`Activity.ConditionKey`, `Activity.ConditionType`; `failureAwaitsUser` in
  `internal/sync`) and is said on stderr, in the words `status` uses for it
  (`describeStatusCondition`), e.g. "Can't create folder deep: Path too long.
  …", when the condition starts, and by each run the first time it sees the
  path refused: the durable curve's retries of the same path print nothing.
  The engine marks a refusal as the condition starting
  (`Activity.ConditionStarts`, `conditionStartsWith`) when the action's retry
  work did not hold that condition yet, which a path whose retry work the plan
  dropped meets again with no activity in between. The console keeps, per
  path, the condition it last said and drops it when an activity of the path
  names no condition, so a path that synced or failed another way and is
  refused again is said again, and it says every refusal the engine marks as
  starting, also within one `sync --watch`, whose console lives for the whole
  watch (`syncConsole.conditionReportDue`,
  `TestSyncConsole_AConditionTheUserMustClearIsSaidOnceInStatusWords`,
  `TestSyncConsole_AConditionIsSaidAgainOnceItsPathSyncedInBetween`,
  `TestSyncConsole_AConditionThatStartsAgainWithNoActivityBetweenIsSaidAgain`,
  `TestRunOnce_ARefusalAfterItsRetryWorkWasDroppedStartsTheConditionAgain`,
  R-2.10.71). Because the console says a condition that starts, the engine
  logs its own "Not syncing <path>" line for such a failure at INFO, not WARN
  (`activitySaysConditionStarts`)
- one summary line per drive in human units, plus a "Held back by
  --download-only" line for work a one-way mode skipped (R-6.6.19). The line
  is built from the activity feed's tally (`activityTally`): once
  `ActivityHook` has wired the feed (`syncConsole.hooked`; the one-shot flow
  and the watch runtime both hand the orchestrator `console.ActivityHook()`,
  never the `Activity` method itself), a mount without
  activity summarizes as nothing done rather than from the planner's counts
  (`TestSyncConsole_SummaryDoesNotPromiseARetryOfWorkTheRunFinished`,
  `TestSyncConsole_SummaryWithAWiredFeedAndNoActivityDoesNotUsePlannerCounts`).
  The tally is display only. What the drive left (R-6.6.28) is the report's
  `Report.LeftWork` (`internal/sync`), the one source of the text line, the
  JSON `summary` line and the exit status: three counts of the run's last
  pass, each file once, that add up: `Failed`, the last pass's failed
  actions the engine does not retry by itself; `WillRetry`, its failures
  kept for retry plus `LeftForNextSync`; and `StillOpen`, `UnsyncedIssues`,
  the observation issues that keep a file unsynced, plus
  `LastPassAwaitingUser`, the last pass's failures a condition only the user
  can clear refused, which `status` lists under that condition and which are
  therefore not in `Failed`. A file an earlier pass
  failed and a later pass of the same run finished, or no longer needed, is
  in none of them, and the file events printed during the run change none of
  them (`TestSyncConsole_LeftWorkComesFromTheReportAlone`,
  `TestSyncConsole_StillOpenAddsTheIssuesToTheRunsOwnCounts`). Retry work is
  not read from the store, because every retry row a live pass leaves
  belongs to an action of that pass's plan and is already in `Failed`,
  `WillRetry` or, through `LastPassAwaitingUser`, `StillOpen`. The line adds "; N still not synced (see 'onedrive-go
  status')" for `StillOpen`, and a drive that left anything is never "Up to
  date". A dry run leaves nothing. `syncConsole.Summary` returns each mount's counts, the
  ones it printed, to `runOnceResultError`. A delete is worded by what it
  removed, files and folders apart ("deleted 3 files and 1 folder locally",
  "Would delete 1 folder on OneDrive"): the engine marks an activity whose
  planned view is a folder (`Activity.Folder`, from
  `syncdomain.ResolveItemType`, which `ActionCompletion.ItemType` carries to
  the completion), and a plan's folder deletes are counted apart for a dry
  run (`Report.LocalFolderDeletes`, `Report.RemoteFolderDeletes`). A folder
  with files is one activity per file and one for the folder, since the
  planner deletes children before their parent. A deleted folder's own line
  ends with `/`, and under `--json` its `activity` line carries
  `"folder": true` and the `summary` a `folder_counts` map of how many of
  `counts` were folders; `counts` keeps meaning every item
  (`TestSyncConsole_SummaryCountsDeletedFoldersAsFolders`,
  `TestSyncConsole_ADeletedFolderLineEndsWithASlash`,
  `TestSyncConsole_JSONSummaryCountsDeletedFoldersApart`,
  `TestActivity_AFolderDeleteIsMarkedAsAFolder`)
- watch mode: a startup line per folder and account, the Ctrl-C hint on a
  terminal, time-of-day prefixes off the journal, and "Stopped." (R-6.6.20)
- `--quiet` keeps only failures

Errors print once (R-6.6.22). For a single drive the console prints nothing
for its error and `main` prints the returned error through
`commandErrorText`: sign-in problems become the auth message, unreachable
network becomes one plain line naming the cause, the full chain is added with
`--verbose`/`--debug`. A failed request on the control socket is a
`controlRequestError` and is worded as the running sync's
(`controlFailureText`), before the network wording, which any `net.OpError`
would match. Messages composed for display wrap their cause in
`presentedError` so classification still sees it; flattening them with `%s`
would hide `ErrNotLoggedIn` and double the output. With several drives,
each drive's error is printed under its name and the command error only counts
them.

Console logging (R-6.6.21): with `log_format = "auto"` the console is never
JSON. Default verbosity uses `consoleLogHandler` ("Warning: msg (k=v)"),
`--verbose`/`--debug` use timestamped key=value, and when stderr is the
journal (`isWriterJournal`, `$JOURNAL_STREAM` matched against stderr's
device:inode) each line carries a `<N>` priority prefix and no timestamp. A
`sync --watch` on a terminal stamps its own lines with `[HH:MM:SS]`, and
`withConsoleTimestamps` gives the human log handler the same stamp (the log
file and the journal keep their own timestamps), so a warning in a
long-running watch says when it happened.

The command logger is one console handler and, when `log_file` is set, one
JSON file handler, each with its own level (R-6.6.2, R-6.6.3). The console
level comes only from the flags: NOTICE by default, INFO with `--verbose`,
DEBUG with `--debug`, ERROR with `--quiet`. NOTICE (`internal/loglevel`, between
INFO and WARN, journald priority 5, printed as `NOTICE` in the log file) is the
all-clear after a warning, such as "Checking OneDrive for changes works again"
(R-6.6.30): logged at INFO, a recovery never reached the default console, so a
watched outage looked permanent. The file level comes only from
`log_level` (INFO by default). INFO records are operational history -- the
performance summaries (R-6.6.14, which `devtool bench` reads back from the log
file), plan counts, runner lifecycle -- so they reach the log file always and
the console only with `--verbose`/`--debug`. What a person must see at default
verbosity (activity, summaries, startup lines) is written by the command
itself (`syncConsole`), not logged, so the split hides nothing they need. At
default verbosity `consoleLogHandler` also drops the R-6.6.13 schema
identifiers other than `path` (`run_id`, `action_id`, `action_type`,
`condition_key`, `failure_class`, `log_owner`, `scope_key`,
`trial_scope_key`, `drive_id`, `http_status`), plus the diagnostic
`supersede_streak`, `consecutive_errors` and `error_detail` (a raw error chain
with item IDs, kept for the log file while the line itself carries a plain
`reason`); the log file and
`--verbose`/`--debug` keep them, and so does the journal under
`--verbose`/`--debug`.
An `error` attribute logged as an error value renders at default verbosity as
`plainErrorReason` (the network or sign-in wording, else the innermost cause);
the log file and `--verbose`/`--debug` keep the full chain. Every `error`
attribute in production code is logged that way (`slog.Any("error", err)`):
flattened with `err.Error()` it was shown as given, so the remote observer's
outage warning printed the whole chain, delta URL and cursor included. The
`devtool verify` output-boundary check rejects `slog.String("error",
x.Error())` in production code; a stored message with no error value left
(a result's `ErrMsg`) may still be logged as text.

`initializeCLIContext` attaches the configured log file before any command
work, for every command (`attachConfiguredLogging`, a lenient best-effort read
of the logging settings). Without it, commands that skip the strict config
load -- auth, `drive`, `status`, `sync`, `pause`/`resume`, `perf`, shared
targets -- would keep the flag-only bootstrap logger, and their performance
summary and graph logs would never reach the log file. `useLoggingConfig` is the one
place that builds the command logger; a later call with the same settings
(strict drive resolution, `sync` re-reading its config) keeps the logger, so
the file is opened and its warnings printed once. The few records logged
while the config file is still being found go to a `bootstrapLogBuffer` and
are replayed through the command logger once it exists, so they follow the
same console rules and `log_format`, and reach the log file too.

Right after the logger is attached, and before the shared-target bootstrap
or any config resolution, `initializeCLIContext` finishes an account email
change an earlier command was cut short in (`finishInterruptedEmailChange`,
`config.CompleteEmailChange` with the `syncengine.MoveStateDBs` mover; R-3.7.3,
config.md): with no journal that is one stat. A finished change, like one
`reconcileGraphUser` makes, remaps this invocation's exact old IDs in
`--account`, `--drive` and `ONEDRIVE_GO_DRIVE` (which used to keep the old ID)
and prints the "Account email changed" line once, so a command run with a
drive's old name resolves it under the new one
(`TestInitializeCLIContext_FinishesAnInterruptedEmailChangeBeforeTheCommandResolvesItsDrive`,
`TestApplyEmailReconcileResult_RemapsEveryExactSelectorOfTheInvocation`).
Right after, the command's config file is caught up from the former emails
the catalog accounts keep (`catchUpConfigFromFormerEmails`,
`config.CatchUpConfigFromFormerEmails`): a section another config file's
change left under an old address is renamed, said in one line, and the
selectors remapped (R-3.7.5,
`TestInitializeCLIContext_ASecondConfigFileIsCaughtUpFromAFormerEmail`). A
change applied or finished, or a file caught up, asks a running `sync
--watch` to reload (`tellRunningWatchOfEmailChange`), except from the watch
itself (`isWatchCommand`).
An email change the identity probe applies (`applyAccountIdentity`, under
every caller of `probeAccountIdentity` and `probeAccountIdentities`) also
flushes the command's session runtime's token cache, since the sign-in file
moved: a drive session, the shared-target clients and the shared bootstrap
client built after the probe load the moved file, and no source cached under
the old name lives on (`TestSharedTargetClients_FlushTheTokenCacheAfterARename`,
`TestCLIContextSession_ReconcilesEmailChangeAndReloadsDrive`).
A change that cannot be finished fails the command with the reason, because
every name it would resolve may be half renamed. The commands cobra adds
itself need no account and skip the whole CLI context
(`commandNeedsNoAccount`): `help`, `completion <shell>` and the hidden
completion requests a shell makes read and write nothing of onedrive-go's, so
they work whatever state the data is in, an unfinishable change included;
`--help` and `--version` never reach the hook. They used to go through the
strict config load and failed without a configured account
(`TestInitializeCLIContext_AChangeThatCannotBeFinishedFailsOnlyCommandsThatUseAnAccount`).

`login` (R-6.6.24) shows the code, its expiry, the account to use, a passkey
hint, and that it is waiting; success says where files will sync and what to
run next. A refresh token rejected with `invalid_grant` is `ErrLoginExpired`
(which also matches `ErrUnauthorized`) and is presented as sign-in required
everywhere (R-6.6.23). A canceled or declined sign-in and an expired sign-in
code are one line that says to run `login` again. `drive list` and `status`
take a configured drive's state from the same `configuredDriveState`: paused,
"not synced yet" without a state database, or with one that has not completed
a sync (`DriveStatusSnapshot.NeverSynced`: no delta cursor and an empty
baseline, as right after a reset; "syncing" when a watch is bootstrapping it,
`TestFinalizeStatusDriveState_NeverSyncedStoreIsNotSyncedYetOrSyncingUnderAWatch`),
then issues or pending changes as
the state database records them (R-6.6.25). The auth health check behind both
only checks the token file (`graph.CheckSavedLogin`); the command's real load
is the one that logs "loaded saved token".

Transport failures are recognized whether they happen before the response
(`*url.Error`) or while reading it (`*graph.ResponseReadError`, set on every
response body by the Graph client): timeouts, including a response-header
timeout, and an answer the Graph client abandoned because its body brought no
byte for the stall window (`graph.ErrResponseStalled`, read by type: it has no
`Timeout`, and over HTTP/2 it carries a closed body's "http2:" text), are
"OneDrive did not answer in time"; certificate, TLS record and TLS alert
failures are "the secure connection to OneDrive failed"; EOF, unexpected EOF,
resets, closed connections, a connection whose health-check ping went
unanswered (`graph.ErrConnectionLost`, read by type) and the HTTP/2 stream or
connection errors net/http does not export (matched by their fixed
"stream error:"/"http2: " text, the one place text is read) are "the
connection to OneDrive was interrupted"
(`TestCommandErrorText_AStalledAnswerAndALostConnectionAreKnownByType`). A disk
error io.Copy returns during a download carries neither mark and is never
described as a OneDrive problem. When the failed request was one to Microsoft
sign-in (a token refresh, or a login flow's request), which the graph client
marks with `*graph.SignInRequestError`, every one of these names that service
instead (`failedService`): "Microsoft sign-in did not answer in time", "the
secure connection to Microsoft sign-in failed (...)", "the connection to
Microsoft sign-in was interrupted", "can't reach Microsoft sign-in (...)". The
presentation layer compares no host names. An answer the sign-in service gave
(an expired or refused sign-in) is a sign-in problem as before, with its exit
status. `status`'s note and the sync console use the same words, through
`plainErrorReason` (`TestCommandErrorText_ASignInFailureNamesMicrosoftSignIn`,
`TestCommandErrorText_AnExpiredSignInStillSaysSignInAgain`,
`TestCommandErrorText_AGraphTimeoutStillNamesOneDrive`,
`TestStatus_ASignInConnectionFailureIsNamedInTheNote`). The innermost cause
in such a sentence follows an error that wraps several through the last one,
past marks such as a request not sent (`innermostErrorText`).

`ls` on a file lists that one file, as ls(1) does: when OneDrive refuses to
list a path's children with HTTP 400/422, `ls` looks the path up once and
prints it if it is a file; any other failure is reported unchanged.

File commands wrap failures in `remoteOpError` (action, path, cause) instead
of `fmt.Errorf("<action> %q: %w")`; its `Error()` text is unchanged, but
`commandErrorText` uses the path to print one plain sentence for the Graph
failure classes and missing or unreadable local files (R-6.6.26). Answers
for one path that name different folders for it (`graph.ErrPathAnswersDisagree`,
recognized with `errors.Is`, so the end of a visibility wait, whose
`driveops.PathNotVisibleError` carries it as its cause, is caught too) are one
sentence that names the command's path once (the wait's path when the command
recorded none), says the answers do not agree on which folder holds it and
that this usually settles: it says nothing about whether anything changed,
since a wait that confirms a delete, a move or a new folder meets it after the
change landed; the folders' item IDs are only in `--verbose`'s details
(`TestCommandErrorText_DisagreeingAnswersForAPathAreOneSentence`). A name with `:`
is read through its parent folder's listing (R-6.7.38), so a command that
does not find it names the path once with the `ls` of its folder, as any
missing path does (`TestCommandErrorText_ANameAPathCannotCarryIsOneSentence`).
`graph.ErrNameNotPathAddressable` no longer reaches a command: every path
read that could refuse a name is preceded by `graph.NameIsPathAddressable`
(`driveops` walks such a path by name instead), and every read of one name
under its parent lists the parent on that refusal (`FindExistingChild`, the
executor's `childrenHoldingName`, the listing fallback of
`ListChildrenPages`), so the command error text has no sentence for it.
Command-line
mistakes become `usageError` through cobra's flag-error hook, a wrapper on
every command's `Args` validator, and a flag-group check that runs before
`initializeCLIContext`. A command that declares no `Args` rule takes none, set
where the wrapper is, so an argument is never accepted and ignored; a group
given a subcommand it does not have is reported by `unknownSubcommandError`.
`main` prints them with a `--help` pointer and exits 2.
Only a stop the user requested (the shutdown context is done) is silent and
exits 130; `context.DeadlineExceeded` from anything else is an error. Under
the journal, `writeCommandError` prefixes each line with `<3>` (R-6.6.27).

Commands never report success for work they skipped (R-6.6.28). One-shot sync fails
when a drive could not sync, and exits 1 when a drive it ran left a file
unsynced as the run's last pass ended: a failed action, work queued to retry
or left for the next sync (the follow-up work of the plan the run ends on
included), or an observation issue that keeps a file unsynced
(`Report.UnsyncedIssues`, read by the engine from the snapshot `status`
reads, sync-engine.md One-Shot Sync). Each file counts once, and a file an
earlier pass failed and a later pass of the same run finished is not left
(`TestRunOnce_AFailureALaterPassFinishesIsNotLeft`,
`TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft`). Retry work is not
read from the store: each retry row a live pass leaves is an action of that
pass already counted as failed or left. The exit status therefore says
what `status` says on every run, including the later runs of a write into a
read-only shared folder, which hold the upload under the write block and
leave it for the next sync.
While a watch runs, `sync --confirm-deletes` does not refuse as another sync
would: it reads each selected drive's held set from its state store, shows it
with the command that confirms exactly it
(`onedrive-go sync --confirm-deletes --held-set <count>-<token>`), and
confirms nothing (exit 1, `errHeldDeletesNotConfirmed`). With `--held-set` it
finds the drive whose held set the value names, refuses at once when none
does (the set changed since it was shown; the sets held now are listed), and
otherwise sends the set to the watch (`POST /v1/confirm-deletes`), whose own
refusal of a set that changed in between is reported with its reason; only a
taken confirmation prints that the watch applies it in its next pass
(R-6.2.17; `TestConfirmDeletesToRunningWatch_ShowsTheHeldSetAndConfirmsNothing`,
`TestConfirmDeletesToRunningWatch_SendsTheNamedSetToTheWatch`,
`TestConfirmDeletesToRunningWatch_RefusesASetThatChanged`). The held-deletes
condition of `status` says so in its action.

Work a one-way mode held back, deletes held for `--confirm-deletes`, conflict
copies, a paused drive beside a drive that ran, and a dry run are not work
left (`TestRunSyncCommand_FailedActionsExitNonZero`,
`TestRunSyncCommand_WorkLeftForNextSyncExitsNonZero`,
`TestRunSyncCommand_StillOpenConditionsExitNonZero`,
`TestRunSyncCommand_PlanInvariantViolationExitsNonZero`,
`TestRunSyncCommand_DeferredByModeExitsZero`,
`TestRunSyncCommand_HeldDeletesExitZero`,
`TestRunSyncCommand_ConflictCopiesExitZero`,
`TestRunSyncCommand_DryRunExitsZero`,
`TestRunSyncCommand_PausedDriveBesideASyncedDriveExitsZero`). Folder `get`/`put` go through
`bulkTransferError`, which lists each failed item on stderr and fails the
command (under `--json` the failures stay in the document, and only the exit
status changes). A folder `get` or `put` that a stop or a deadline ended still
prints its summary and every item it left, then ends with the cancellation,
so a stop the user asked for exits as one, like every other command: a
canceled folder `get` exits 130 on a stop, as a canceled folder `put` does.
A stop that lands before the root folder was listed (`get`) or made (`put`)
has nothing to summarize and ends with the root's error alone
(`TestFolderTransferReport_ACanceledRunReportsThenEndsWithTheCancellation`,
`TestRunPut_CanceledFolderReportsThenEndsWithTheCancellation`,
`TestRunPut_FolderWithAFailingFileUploadsTheOthers`).
`sync --json` swaps the console's text for JSON lines
(`sync_console_json.go`); a drive's `summary` line takes its `failed`,
`will_retry` and `still_open` from `Report.LeftWork`, and its `status` is
`incomplete` when the drive left work (R-6.6.33,
`TestSyncConsole_JSONWritesOnlyJSONLines`,
`TestSyncConsole_JSONSummaryOfADriveThatLeftNothingIsDone`). An `activity`
line for a failure a condition only the user can clear refused has the
status `still_open` and a `condition` field holding the condition as
`status --json` names it in `type`, printed when the text line is. The
summary counts the file in `still_open` when the run's last pass refused it;
a last pass that only held it until its retry is due counts it in
`will_retry` (`TestRunOnce_ARefusalOnlyTheUserCanClearIsLeftAsItsCondition`).
`status --json`
prints an empty document instead of prose.

### JSON Output Everywhere

`--json` is a persistent root flag, so it reaches every command; a command that
ignored it would hand a script prose where it asked for JSON (R-6.6.33). Each
runnable command therefore does one of two things:

- **Prints its result as JSON.** One document on stdout, written once at the
  end through `writeJSONDocument` (`sync` streams JSON lines, each written
  through `writeJSONLine`). The prose confirmation ("Removed drive ...", "Token removed for
  ...") is dropped: helpers that print it take `CLIContext.resultWriter()`,
  which is `io.Discard` under `--json`. Warnings, prompts (the
  `reset-sync-state` RESET prompt, the sign-in code) and errors stay on
  stderr. When a bulk command partly fails (`resume` across drives,
  `recycle-bin empty`), the document lists what succeeded and what failed, and
  the exit status still reports the failure.
- **Refuses `--json` as a `usageError`** (exit 2) before any side effect, when
  that form has no result to print: today only `drive add` with no drive,
  which prints guidance and points at `drive list --json`.

One encoder writes every byte of that JSON. `json_output.go` holds the only
two functions that print it: `writeJSONDocument` (one document, indented by
two spaces, ending in one newline) and `writeJSONLine` (one compact line and a
newline). Both go through `writeJSONOutput`, which encodes the value into
memory and then writes it in one call, so the escaping is set once, a value
that cannot be encoded writes nothing, and the two failures read differently:
`encode JSON output: ...` for a value the encoder refused, `write JSON output:
...` for a stdout that would not take the bytes, such as a closed pipe
(`TestWriteJSONOutput_WriteFailureIsNamed`). HTML escaping is off: the
readers are scripts, so a name holding `&`, `<` or `>` prints that character
as itself rather than as a Unicode escape sequence. The forbidigo rule whose
message is "encode command output only through writeJSONDocument or
writeJSONLine" (`.golangci.yml`) refuses a direct call of `json.NewEncoder`,
`json.Marshal` or `json.MarshalIndent` in the non-test files of
`internal/cli` other than `json_output.go` and `control_request.go`, so such
a call added to any other file, `control_client.go` included, fails lint.
The one other encode in the package, the request body the CLI sends to the
running sync over the control socket, is not output; `control_request.go`
holds it and nothing else, and its `encodeControlRequest` takes only
`synccontrol.PerfCaptureRequest`, so no other value passes through it.

A list never prints as `null`: an empty list prints `[]` in every document and
every line. Each output type that can hold a list has one normalizing step
that turns each nil list into an empty one, and its printer hands the value
over through it: the type's `withEmptyLists` method, called as
`out.withEmptyLists()`, or for the status document `newStatusOutput`, which
builds the whole document once and fills a nil account list and each nil
drive list. The status model itself holds one field per fact: the builder
(`buildStatusAccountsFromViews`) fills the public fields of each account and
drive (name, folder, kind, state, shared folders) and derives each account's
sign-in requirement and each drive's final state once; the live, runtime and
perf overlays update those same fields, keyed by the private `InternalID`
(the mount ID), and the printers only read them. The two private facts a
printer or overlay reads, `InternalID` and a shortcut child's `NamespaceID`,
are tagged `json:"-"`. A construction site does not fill a list the step fills again. The
folder forms of `get` and `put` print one generic document type,
`folderTransferJSONOutput`, with one `withEmptyLists`; its two golden files
pin both documents byte for byte (`TestGetFolderJSONOutput_Golden`,
`TestPutFolderJSONOutput_Golden`). A `put` to a drive path prints a remote
path in one form, `putPrintedPath`: the cleaned path (`CleanRemotePath`, which
drops the slashes at its ends and the empty names between doubled ones, so
`a//b` prints as `/a/b`) with one leading slash (`/Backup/a.txt`), whatever
form it was typed in (`Backup`, `/Backup/`), for a single file and for each
file of a folder alike, and in a single file's text line
(`Uploaded /Backup/a.txt (3 B)`) as under `--json`
(R-1.3.4, `TestPut_JSONPrintsEachPathWithOneLeadingSlash`,
`TestPut_TextNamesEachPathAsJSONDoes`,
`TestRunPut_FolderReportsEveryFileAsTextAndJSON`,
`TestFileCommands_OnASharedFolderAPathWithEmptyNamesIsThePathWithoutThem`); a `put` to a shared
target prints the target's selector as `path`. A list tagged
`omitempty` is still left out when empty, and a map or pointer absent by meaning keeps its `omitempty`.
`accounts_requiring_auth` is always present, as a list, in every document
that carries it (`shared`, `drive list`, `drive search`).
`TestJSONOutputCalls_PrintDeclaredTypesWithTheirListsFilled` finds every value
the package hands to the encoder, reads its type from the source, and fails
unless the command's `--json` contract case declares that type and, for a type
that can hold a list, the value comes through the step the declaration names;
it also fails for a JSON-tagged type no declared type holds.
`TestJSONOutputTypes_NoListPrintsNull` probes every declared type with its
lists nil at each depth down to its deepest list, which `listDepth` finds by
walking the type with no depth limit; a type holding a list no probe can
reach (inside a recursive type, or under a map not keyed by strings) fails
the test (`TestListDepth_FindsTheDeepestList`). A `sync --json` line that
cannot be written is reported once on stderr, and the sync goes on
(`TestSyncConsole_EmitJSONFailureIsReported`); the text console does the
same, and the run's exit status follows (Console Output, R-6.6.37).

The mutating commands' documents:

| Command | Document |
| --- | --- |
| `login` | `account`, `drive`, `drive_type`, `organization` (business), `sync_dir`, `added` (false on a re-login), `completed` (true when the drive was configured but not fully set up and this login finished it) |
| `logout` | `account`, `token_removed`, `purged`, `drives` |
| `pause` | `drive`, `paused`, `paused_until` (UTC; omitted for an open-ended pause) |
| `resume` | `drives[]` of `drive`, `result` (`resumed`, `expired_pause_cleared`, `not_paused`, `failed`), `error` |
| `drive add` | `drive`, `display_name`, `sync_dir`, `added` (false when already configured), `completed` (true when the drive was configured but not fully set up and this run finished it) |
| `drive remove` | `drive`, `removed_from_config`, `purged` |
| `drive reset-sync-state` | `drive`, `reset` |
| `drive rebind-root` | `drive`, `rebound`, `synced_files`, `files_in_folder` |
| `drive forget-mount` | `drive`, `path`, `forgotten`, `files_in_folder` |
| `trash list` | `drive`, `entries[]` (the drive's own and its shortcut children's) of `id`, `path`, `sync_root`, `reason` (`deleted`, `replaced`, `released`), `size`, `trashed_at`, `state` (`committed`, `pending`, `orphan`) |
| `trash restore` | `drive`, `id`, `restored_to`, `warning` (what failed after the file was put back; the command then exits 1 although the file is at `restored_to`; omitted for a clean restore) |
| `trash empty` | `drive`, `removed` |
| `recycle-bin list`, `recycle-bin restore` | `id`, `name`, `size`, `type`, `modified` (Graph has no time of deletion), per item and for the restored one |
| `recycle-bin empty` | `deleted[]` and `failed[]` of `id`, `name` (and `error`) |

`TestCommandTree_EveryLeafHonorsJSON` walks the real command tree, runs every
runnable leaf with `--json` against fakes (an in-memory Graph drive, a fake
control socket, the sync runner seam) and asserts stdout is exactly one
document of the type the case declares, opening with `{` or `[` as that type
says, indented by two spaces, ending in one newline and holding no `null`
where the type has a list (or compact JSON lines of the declared type, each
ending in a newline), or that the flag is refused. A new command without a
case fails the test. Two seams exist only so this can run offline:
`completeLogin` is everything after the Microsoft sign-in exchange, and
`cliSeams.cpAwaitCopy` stands in for polling the copy monitor, whose URL must
be HTTPS on a Microsoft host. Cobra's generated `completion` and `help`
commands are outside the tree the test walks; they print shell scripts and
help text and ignore `--json`.

`pause` parses its duration before writing `paused = true`, and `pause`/`resume`
resolve `--drive` through `config.MatchDrive`, the same selector rules as
`sync`. `drive remove` and `drive reset-sync-state` use
`resolveExactDriveSelector`, which accepts an exact canonical ID (so leftovers
of an unconfigured drive can still be purged) or a display name, never a
partial match (R-2.6.5). Human-readable output shows local time (`ls`
compactly, `stat` exactly with the zone name); `--json` timestamps are always
UTC.

Transfer progress goes through `CLIContext.Progressf`, which redraws one line
at most ten times a second on the terminal screen (Progress Display) and prints
nothing without one; `Statusf`, a warning (`warnf`) and main's final error clear
it first (R-6.6.29). `get` and `put` of one file draw a bar
(`CLIContext.fileProgress`, `TestFileProgress_ABarOnATerminal`). A folder
`get` or `put` shows a running count, `Downloaded N files` or `Uploaded N
files`, and no total: its
transfers start before the tree is listed (`drive-transfers.md`, "Recursive
Transfer Concurrency"). Its final line keeps its counts, `Downloaded N files,
M folders (size)`; a count of one reads `1 file` and `1 folder`. A folder
`put` prints no line per file and no per-file byte progress, since four
files upload at once (`folder_transfer.go`,
`TestRunGet_FolderReportsEveryFileAsTextAndJSON`,
`TestRunPut_FolderReportsEveryFileAsTextAndJSON`, `TestCountOf_OneIsSingular`).
Every count the CLI prints, on stdout, stderr or in the systemd `STATUS=`
line, is worded by `countOf` (`format.go`), singular for one; a string with a
number verb straight before a plural noun fails
`TestCLIStrings_EveryCountIsWordedByCountOf`.

### Progress Display

**One owner of the terminal** (`terminal_screen.go`, R-6.6.40). A redrawn area
survives only if every write to that terminal knows about it. Sync's lines, the
log handlers, the signal notice, startup warnings and main's final error each
have their own writer and lock, so the owner sits below them all:
`mainWithWriters` replaces the process's stdout and stderr with two
`terminalStream`s of one `terminalScreen`, and each write takes the area off,
writes and puts it back under the screen's lock. No caller changes, and none
can forget. `withTerminalScreen` decides once whether there is a screen; when
there is none the writers stay as they were and no control character is ever
written. The area holds plain lines, cut to one column less than the terminal's
width so none wraps, and the last ones that fit its height; its rows are
counted at the width of the moment it is erased, since a terminal made narrower
has wrapped them. While the last write ended inside a line (a prompt) nothing
is drawn. The tests read a small terminal emulator's screen, not the byte
stream (`TestTerminalScreen_LinesGoAboveTheArea`,
`TestTerminalScreen_FitsTheTerminal`,
`TestTerminalScreen_LeavesAPromptAndTheShellAlone`,
`TestTerminalScreen_ConcurrentWritersNeverMix`,
`TestWithTerminalScreen_OnlyWhereItCanRedraw`).

**`sync`'s progress** (`sync_progress.go`, R-6.6.39). `syncProgress` is fed by
`OrchestratorConfig.ProgressHook` from every transfer worker, for every buffer
moved, so `Report` only counts under a mutex that is never held across a write.
One goroutine, owned by `StartProgress`'s stop, draws four times a second; a
slow terminal delays the drawing and not a transfer, and a panic in it ends the
display and is logged, while the sync goes on. The engine's events are described
in `sync-engine.md`, Progress Hook. A total for a one-shot run is measured
against its plan; a watch's plan also holds work that waits for a retry or for
the user, so its total is what it moved since it was last idle. The speed is
measured over ten seconds. Under `--quiet` and `--json` there is no
`syncProgress` and the engines report nothing. No TUI library is used: the area
needs two control sequences (`TestSyncProgress_AOneShotRunOnATerminal`,
`TestSyncProgress_AWatchOnATerminal`,
`TestSyncProgress_WithoutATerminalOneLineAMinute`,
`TestSyncProgress_LinesFitAnyTerminal`,
`TestSyncProgress_StopTakesTheAreaOff`).

**Names** (`printableName`, R-6.6.41) are escaped where sync's text lines are
made, so a name from someone else's shared folder cannot write to the terminal
(`TestSyncConsole_AFileNameCannotWriteTheTerminal`).

### Commands Must Consume The Command Context

Installing the handler is only half of the contract. A command that calls
`context.Background()` on its own behalf silently opts out of cancellation: the
signal still fires, the command context is still canceled, and the work the
command is actually doing never learns about it.

`status` did exactly that. It read `cmd.Context()` only to recover the
`CLIContext` from it and then discarded the context itself, so the account
snapshot load, the live overlay (which performs an OAuth token refresh and
Graph calls), the runtime overlay, and the perf overlay all ran under a
detached background context. Interrupting `onedrive-go status` could not stop a
token refresh already in flight.

The rule is therefore stated positively: a command entry point threads
`cmd.Context()` into its command function as the first parameter, and every
helper that performs I/O takes that context through. `context.Background()`
belongs only at the process entry point in `root.go`, where the root context is
created and the signal handler is attached to it.

This is a behavioral requirement rather than a style preference, which is why
R-6.3.6 is now evidenced by a test asserting the command's context reaches the
live overlay, not only by a test asserting the handler cancels the context it
owns. The two are independently falsifiable and the second does not imply the
first.

## Command Surface

| Command family | Purpose |
| --- | --- |
| `login`, `logout` | auth and account session lifecycle |
| `ls`, `get`, `put`, `rm`, `mkdir`, `mv`, `cp`, `stat` | file operations |
| `drive` | drive management and explicit per-drive sync-state reset |
| `shared*` | shared-item discovery and add flows |
| `sync`, `pause`, `resume` | sync control |
| `status` | read-only account and sync health |
| `perf` | live owner perf view and capture |
| `recycle-bin` | recycle-bin operations |

Sync intent is derived from observation snapshots and planner reconciliation,
then applied by the sync executor through concrete file and remote side effects.

`sync` refuses to run as root (effective UID 0) unless `--allow-root` is
given (R-6.3.7): a root sync writes root-owned files into the user's folder that
the user's later syncs and editors cannot change. The refusal is a usage
error raised before config is read (`refuseSyncAsRoot`,
`TestSync_RefusesRootWithoutAllowRoot`).

A `mv` destination that resolves to the source item itself (OneDrive matches
names without regard to case or Unicode form) is a rename in place to the
requested spelling and needs no `--force` (R-1.7.5); `resolveDest` checks the
resolved item's ID against the source before anything else.

A folder as the destination takes the item under its own name, so
`resolveDest` also reads that name in the folder: a file there needs `--force`
like any existing destination, a folder is an error, and the source itself is
a move that changes nothing
(`TestMvAndCp_IntoAFolderThatHoldsTheName`,
`TestMvForce_IntoAFolderThatHoldsAFolderOfTheName`).

`cp --force` and `mv --force` replace an existing destination file through
`replaceDestination` (`replace_destination.go`): the existing file is renamed
aside to `.onedrive-go-replacing-<unix-ns>-<name>` (trimmed to 255 bytes on a
rune boundary), the copy or move runs (for `cp`, until the monitor reports
`completed`), and the aside file then goes to the recycle bin through
`DeleteResolvedPath`, an already-missing one counting as done. If that cleanup
still fails after the replacement landed, the command succeeds and warns,
naming the leftover file. On any failure of the operation, a canceled
context included, the aside file gets its name back under a 30-second bound.
Graph has no atomic replace for either operation, and deleting first left a
user whose copy failed with neither file.

A process killed between the rename aside and the cleanup leaves a
`.onedrive-go-replacing-*` sibling. Every later `--force` run to that name
lists the destination folder and prints a one-line note naming any such
sibling, so the previous version can be recovered by renaming it.

A completed file copy is then PATCHed with the source's modification time,
and every monitor status other than `inProgress`/`notStarted`/`waiting`/
`updating` ends the poll (`TestCpForce_FailedCopyRestoresTheOriginal`,
`TestCpForce_SuccessReplacesAndKeepsSourceMtime`,
`TestCpForce_CleanupFailureWarnsAndSucceeds`,
`TestCpForce_HintsAboutAnInterruptedReplacement`,
`TestMvForce_ReplacesWithoutDeletingFirst`,
`TestReplaceDestination_CanceledOperationStillRestores`,
`TestReplaceDestination_RestoreIsBounded`, `TestCopyStatusOutcome`).

Configured standalone mount-root mounts keep `/` anchored at the configured
mount root, not the backing drive root. Path-oriented file operations such
as `mkdir` therefore walk and mutate only inside that configured subtree.

## Status And Read-Only Sync State

`status` is intentionally read-only and account-centric. It is the only
sync-health command. The public presentation is account -> configured drives ->
shared folders. Internal runtime concepts such as mount IDs and stored
condition keys remain private implementation details.

- account identity comes from the validated config+catalog snapshot, enriched
  by `/me` when authentication succeeds
- configured drive rows come only from config/catalog; status never enumerates
  unconfigured Microsoft Graph drives into the output
- shared folder shortcuts discovered by a parent engine render as nested
  `Shared folders` under that configured parent drive
- sync-state snapshots come from store-owned raw authority reads
- a state database that cannot be checked or read renders the drive as
  `unavailable` with `state_reason` `sync_state_unreadable`, the plain reason
  and action, and `sync_state.read_error`; it is never "up to date" with zero
  files, and never "not synced yet" (see Absent Versus Cannot Check below)
- a state database another onedrive-go version wrote is named for it, with
  `sync_state.store_version` `older` or `newer` and no Warn
  (`markStatusDriveSyncStateProblem`): an older one is `not_synced` with
  `sync_state_from_older_version`, whose action says the next sync rebuilds
  it and deletes nothing; a newer one is `unavailable` with
  `sync_state_from_newer_version`, whose action names the newer version and
  then the reset (R-2.5.9)
- an account whose token file cannot be checked carries the auth reason
  `saved_login_unreadable`, whose action points at the data directory, not at
  `login`: signing in again would write to the same unreadable place
- why a sign-in failed has one owner: `signInFailureReason` maps the error of a
  token load or a request to a reason, and `authstate.PresentationForReason`
  words it, for `status`, `drive list`, `drive search`, `shared`, the
  `Issues:` section and the error a command ends with. A notice is merged by
  account, its address and its kind, so two accounts at one address keep theirs
- the CLI translates sync-owned stored condition groups into public `Issues:`
  sections and JSON `issues`, with user-facing titles, reasons, actions,
  scope labels, ordering, and path sampling
- `status_sync_state.go` only assembles the high-level sync-state payload;
  `status_condition_descriptors.go` owns the public issue presentation while
  still keying descriptors from sync-owned `ConditionKey` values
- the caller says what a store's root is (`statusStoreRoot`): a configured
  drive's own root, or a shared folder below a drive (a shortcut child,
  `buildChildStatusDrive`). OneDrive's refusal to read a shared folder's root
  is told as the shared folder's: `remote_root_not_found` is "Shared folder
  gone" (deleted by its owner or no longer shared with this account; removing
  its shortcut ends the report), `remote_read_denied` at that root is "Shared
  folder cannot be read" (no permission any more; ask the owner or remove the
  shortcut). At a drive's own root `remote_root_not_found` is "Synced folder
  not found", with no guess at why, and `remote_read_denied` anywhere but a
  shared folder's root keeps "Remote read blocked"
  (`TestBuildSyncStateInfo_RootReadFailureSaysWhatTheRootIs`,
  `TestBuildChildStatusDrive_ReadsTheStoreAsASharedFolder`,
  `TestConfiguredDriveState_ReadsTheStoreAsADrive`)
- live account overlay fetches `/me` only for account display/sign-in proof, and
  fetches storage only for configured drives (`/me/drive` for the configured
  primary personal/business drive, or a narrow drive-by-ID lookup for a
  configured non-primary drive that already has a known remote drive ID)
- the live overlay only decorates local state, so it has a budget
  (`statusLiveBudget`, 10 s, R-6.8.28): `loadStatusLiveOverlay` asks every
  account at the same time on one context that ends with the budget (cause
  `errStatusLiveBudgetSpent`), and waits for each request it started, which
  ends with its answer or with that context. The budget covers the whole of
  each request: its token refresh, which runs under the request's context
  (R-6.8.27), and its retry ladder, which never starts a wait that would end
  after the budget and returns OneDrive's answer instead (R-6.8.8). Tests
  replace that context through the `statusLiveBudgetContext` seam and end the
  budget themselves while the request they are about is in flight, so none
  waits for the clock or races it; a test of the retry ladder's deadline rule
  gives that context a deadline far past the test and shorter than the
  `Retry-After` its fake OneDrive sends, so the header alone decides. An
  account whose `/me` failed for a reason other than sign-in, or whose
  storage lookups the budget cut short or OneDrive throttled or failed with a
  server error, keeps what did arrive and carries `Unanswered`, the reason in
  plain words: an answer OneDrive gave first (a throttle, "OneDrive had a
  temporary server problem", OneDrive's own message for a refusal), then
  "OneDrive did not answer within 10 s" when the budget ran out, otherwise
  `plainErrorReason`. `runStatusCommand` prints one stderr line per such
  account ("Note: showing what is known locally for <account>: <reason>."),
  and the error chain is logged at INFO for `--verbose`. A 401 is an answer:
  the account is marked as needing sign-in as before. Any other storage
  failure (a shared drive's owner quota, for one) leaves that drive's storage
  out at DEBUG. A stopped command adds no note
  (`TestStatus_SaysWhyOneDriveGaveNoDetails`,
  `TestStatus_AStorageServerErrorIsNoted`,
  `TestStatus_ASlowTokenRefreshIsCutByTheBudget`). `status` never reaches
  `probeAccountIdentity`: it loads the account snapshot without the identity
  refresh. The identity check the other commands make is bounded the same
  way (R-6.8.31): `probeAccountIdentity` asks `GET /me` only when the
  account's check is due (24 hours after an answer or a sign-in, 15 minutes
  after a failure), waits at most `identityCheckBudget` (5 s, the retry
  ladder included), and turns no failure but a sign-in failure into the
  command's; callers that check several accounts check them at the same
  time under one budget (`probeAccountIdentities`). Apart from that check,
  no command decorates local state with a live request: `drive
  list` discovery, `drive search`, `shared`, `drive add`, `login` and the file
  commands answer with the live request itself and keep the retry ladder, and
  `status --perf`, `perf`, `pause` and `resume` ask only the control socket
- live runtime ownership comes from the active control socket when reachable;
  it may contribute summary/runtime perf facts but does not expose mount IDs in
  public status JSON
- live perf comes from the active owner over the control socket when requested

When both `--account` and `--drive` selectors are present, `status` applies
them as an intersection. `--drive` still selects configured standalone parent
drives, but each selected parent row automatically includes its attached shared
folder shortcut rows. The CLI does not widen the result to the union of independently
matched accounts and configured drives.

The JSON surface follows the user model:

- `summary.total_drives` counts configured top-level drive rows
- `summary.total_shared_folders` is present only when nested shared folders are
  displayed
- accounts use `accounts[].drives`
- shortcut projections use `shared_folders`
- sync-state issue groups use `issues`
- healthy account auth omits auth fields; `sign_in_required` appears only when
  the user needs to sign in
- public JSON omits `mount_id`, `namespace_id`, `canonical_id`,
  `projection_kind`, `drive_id`, `user_id`, `auth_state: ready`, and
  `live_drives`

Drive rows expose `kind`, `name`, `folder`, `state`, optional `storage`,
optional lifecycle fields, optional `sync_state`, and optional
`shared_folders`. User-facing states are `up_to_date`, `syncing`, `pending`,
`paused`, `not_synced`, `issues`, and `unavailable`, and the summary counts each. Text output uses `Folder`, `Storage`,
`Files`, `Local changes`, `Remote changes`, `Retrying`, and `Issues` labels
(`local_changes` and `remote_changes` in JSON; either count makes a drive
`syncing` while a sync owner runs and `pending` otherwise, R-2.10.48,
R-2.10.50; the remote count is read under the drive's content filter,
`syncStateQuerier.QuerySyncState` taking `contentFilterConfigFor(&drive.DriveFilterConfig)`,
the same construction the engine gets, so a drive limited by `included_dirs`
is not `pending` for the rest of the account, R-2.10.48; `TestFinalizeStatusDriveState_LocalDriftIsNotUpToDate`,
`TestBuildSyncStateInfo_CarriesLocalDriftAndRendersIt`). It never prints an
empty healthy issue section, never prints "No active conditions", and never
prints a healthy `Auth: ready` line.

Child lifecycle rows expose `state`, `state_reason`, `state_detail`,
`protected_current_path`, `protected_reserved_paths`, typed
`issue_class`/`recovery_class`, `recovery_action`, `auto_retry`, and, only
under `--verbose` or `--debug`, `state_debug_detail`, from sync-owned
`ShortcutRootStatusView` values plus child sync-state snapshots. `state`,
`state_reason`, `issue_class` and `recovery_class` are stable machine tokens;
`state_detail` (the view's `Reason`) and `recovery_action` are one plain
sentence each in user vocabulary (shared folder, folder, OneDrive), per
[cli-output-guidelines.md](../reference/cli-output-guidelines.md);
`state_debug_detail` (the view's `Detail`) is the raw diagnostic recorded with
the state, such as a Graph or filesystem error chain. Text output prints
`Status: <plain label>`, `Reason: <state_detail>` and `Action:
<recovery_action>`, never the machine tokens, and adds `Detail:` only under
`--verbose`/`--debug`; `runStatusCommand` drops the debug detail otherwise,
for text and JSON alike. The CLI does not read raw `shortcut_roots` fields
such as protected-path bookkeeping, blocker detail, or waiting replacement
internals; sync owns that projection and its copy table
(`shortcutRootStatusMetadata`). Evidence: `TestBuildChildStatusDrive_RendersLifecycleState`,
`TestStatusOutputGoldenText`, `TestStatusOutputGoldenTextVerbose`,
`TestDropStatusDebugDetail_ClearsNestedRawDetailOnly`,
`TestShortcutRootStatusView_SeparatesReasonFromRawDetail`.

For `removed_final_drain`, status must make the retry/discard choice explicit:
the child keeps retrying, with a growing wait of up to 5 minutes, while its
state DB owns dirty content state; the user
can restore access to the shared folder for normal retry, or delete its local
folder to discard the changes that have not synced and let parent release
cleanup purge the child state automatically.

Shortcut child status distinguishes the recovery class rather than collapsing
all failures into one blocked row: target unavailable, local root unavailable,
unsafe/blocked path, cleanup blocked, and retryable final-drain work use
distinct `state_reason`/`state_detail` values. Retryable final drain and
cleanup states set `auto_retry=true`; cleanup or purge failures keep the child
visible until the next reconciliation succeeds. If the user deletes the local
shortcut projection to discard it, parent release cleanup removes the child row.

The target `status` surface projects the full sync model directly from:

- `observation_issues`
- `retry_work`
- `block_scopes`
- `baseline` / `remote_state` counts and drift facts
- account/auth/degraded overlays
- optional live perf

`status` is the single read-only sync-health surface. It renders current
issues, drive/shared-folder state, sign-in-required overlays, and optional live
perf; handled sync work is represented by current planning and execution state
rather than a separate history-only status section.

Minimal-config direct file-operation coverage keeps that contract explicit:
the full-suite `TestE2E_FileOps_RoundTrip` status check asserts that healthy output
omits auth/debug lines and empty issue sections, and rejects any reintroduced
`Last sync:` history line.

## Control Socket

The control socket is JSON-over-HTTP over a Unix domain socket. The CLI uses
it for:

- owner/status probing
- `status --perf`
- `perf capture`
- watch-owner `reload`
- watch-owner `stop`

One-shot owners expose status/perf and reject live control mutations. Watch
owners expose the remaining daemon controls above.

The control-socket protocol is now mount-shaped:

- `GET /v1/status` returns `mounts`, not `drives`
- `GET /v1/status` may include transient `shortcut_cleanup_failures` from the
  current owner so debug/status clients can distinguish child artifacts still
  remaining from artifacts already purged but not acknowledged by the parent
  owner; those transient rows are cleared when a retry succeeds or when the
  current parent snapshot no longer contains cleanup work for that source
- `GET /v1/perf` returns per-mount live snapshots keyed by mount ID
- the CLI status/perf overlay matches those mount IDs against the runtime mount
  rows it renders
- `status --perf` renders stale-work, local-observation, and replan-idle
  aggregate lines only when those counters are nonzero; the text remains
  path-free and ID-free.

The socket is runtime control and read-only observation only. Sync intent comes
from observation, planner reconciliation, and executor side effects; clients
cannot submit sync decisions over the socket.

Client timeouts (`control_client.go`): the owner probe and `status --perf`
wait `controlClientTimeout` (2 s); a capture waits its duration plus 10 s; a
reload waits `controlReloadClientTimeout`, the sum of the sync owner's waits
(`synccontrol.LoopAcceptTimeout` + `ReloadAnswerTimeout` +
`ReplyWriteTimeout`) plus a 2 s margin, so the client hears `busy` or
`reload_in_progress` instead of giving up first. The probe classifies an
owner that holds the socket but answered `busy`, or did not answer before the
client's deadline, as `controlOwnerStateUnresponsive`: a live owner, never
"no sync" (`controlOwnerDidNotAnswer`). A deadline that cuts short the body
of a 2xx answer reads the same: `controlResponseReadError` returns the
decode's timeout (a `context.DeadlineExceeded`, an `os.ErrDeadlineExceeded`,
or any `net.Error` whose `Timeout()` is true) wrapped with `%w` rather than
an `internal_error`, and every other decode or close failure stays an
`internal_error` whose causes are reachable through `controlDaemonError`'s
`Unwrap` (`TestDecodeControlJSONResponse_BodyTimeoutReadsAsDidNotAnswer`,
`TestDecodeControlJSONResponse_AnInternalErrorKeepsItsCause`). Only a watch owner can be busy, since
a one-shot owner answers status in the handler. `drive reset-sync-state`
refuses on it as on any probe that could not tell. A one-shot `sync`
refuses on it too, before its "Checking ..." banner and with the same
"another onedrive-go sync is already running" error a watch or one-shot
owner gets (`answerOrRefuseForRunningOwner`): it is a live sync of unknown
mode, so starting would only fail later on the ownership lock after the
banner read as a run that began, and a `--confirm-deletes` cannot be handed
to an owner that does not answer
(`TestRunSyncCommand_UnresponsiveOwnerRefusesBeforeTheBanner`). A probe that
failed in another way is not read as a running sync; the ownership lock
(R-2.9.4) decides.

The probe sees only an owner that holds the control socket. After the
confirmation, `drive reset-sync-state`, `drive rebind-root` and
`drive forget-mount` all run
their change through `changeDriveStateUnderLock`, which holds the locks an
engine with that store open holds (`syncengine.LockDriveForOfflineChange`,
the engine's own `flock`s, in its order: the folder now at the sync path,
then the store) for the length of the change. They refuse with
`ErrSyncRootInUse` or `ErrSyncStoreInUse` ("cannot ...; stop that sync
first") while an engine still has the drive's store open: one still draining
or closing after its owner stopped answering, one run by another
configuration that shares the data directory, and one that started before
its folder was moved or replaced, which is the case a rebind exists for. The
store lock finds all three, with nothing recorded about the folder; the
folder lock keeps a new engine of this configuration from starting
mid-change. These two are the only commands behind the owner probe
(`resolveDriveForStateChange`).

`drive remove --purge` and `logout --purge` delete state stores in a fixed
order. The drive's config section goes first, then the running watch is told
(`notifyDaemonIfRunning`; its reload retires the drive's runner, which closes
the store, within the runner stop bound), and only then is the store's whole
file family deleted under the same locks (`deleteStateDB`, folder lock from
the drive's sync folder as the config named it, none for orphaned state).
While an engine still has the store open (a runner that did not stop in
time, another configuration's engine), the store is kept and the command
fails, through the error path main prints, with what was done, what was
kept and why, and the command that finishes once that sync has stopped:
`onedrive-go drive remove --purge --drive <id>` (which purges the drive's
orphaned state) or `onedrive-go logout --purge --account <email>` (which
finds the account's remaining stores by email). The other drives of a
logout are purged anyway, and the logout still removes the account and its
drives from the catalog; `drive remove` keeps a kept drive's catalog record
until the finishing purge prunes it. Deleting first, as before, removed a
store under a runner still writing it. Plain `logout` tells the watch too,
after removing the sections, and so does a logout that removed only the
saved login: the reload drops the watch's token sources, so none goes on
refreshing the removed sign-in (`TestLogout_NotifiesDaemon`). Logout deletes
the sign-in file under its lock (`graph.Logout`), and a purge removes the
lock file too; `login` installs its pending sign-in under the same lock
(`tokenfile.Install`) and undoes it under the lock on a failed enrollment
(`TestLogin_InstallsTokenUnderLock`; graph-client.md, Refresh Across
Processes, R-6.8.30). The login's own token source was built over the
pending file; once the enrollment succeeds, the command's runtime adopts it,
moved to the final path (`graph.MovedSignIn`, `SessionRuntime.AdoptSignIn`),
so a refresh later in the process writes the installed file and never the
pending one, and the process keeps one source for the sign-in
(`TestCompleteLogin_TheRuntimeHoldsTheSignInAtItsFinalPath`,
`TestMovedSignIn_ARefreshWritesOnlyTheNewPath`).

`status` says, on stderr, when a sync holds the socket but its live state is
missing: "the running sync did not answer in time" for an unresponsive owner,
"could not read the running sync's live state (...)" for another probe
failure. It used to drop the overlay silently, so a drive the watch was
syncing read as pending with no reason given. `status` probes the control
socket once (`runStatusCommand`) and gives the probe to both overlays, the
runtime one and, with `--perf`, the performance one, so a watch too busy to
answer costs one probe timeout, not two
(`TestRunStatusCommand_PerfProbesTheSocketOnce`). `status --perf` shows the
per-mount snapshots of `GET /v1/perf` only; the owner aggregate the same
answer carries is `onedrive-go perf`'s to show, a decision recorded here so
status keeps one row per drive.

## Pause / Resume

`pause` and `resume` remain config mutations owned by the CLI. After writing
config, the CLI asks a running watch owner to reload (`notifyDaemonWithOptions`,
also used by `drive add`, `drive remove`, `login` and `logout`) and says what happened,
one sentence per outcome:

| Outcome | Message |
| --- | --- |
| reloaded | The running 'sync --watch' picked up the change. |
| `reload_in_progress` (202) | The running 'sync --watch' is applying the change. |
| `busy`, or no answer in time (probe or reload) | The running 'sync --watch' is busy; it will pick up the change when it is free. |
| `reload_failed` | Warning: the sync owner's message (it kept its previous settings) |
| socket gone mid-request | ... stopped before it could be told; the change applies when sync next starts. |
| no watch, one-shot owner, unusable socket path | the change applies the next time sync runs |
| any other probe or reload failure | the error, and that a running watch picks the change up from its config file |

The busy sentence is true because the change is already saved and a running
watch rereads its config file on its own (`watch_config_file.go`). "Applies
when sync next starts" is said only where no running watch will apply it;
before, any error that was not "socket gone" said so, while the daemon was
alive and about to apply the change.

## Logout Recovery

`logout --purge` is also the recovery path when local config/catalog state is
damaged. The CLI first tries validated state, but if that fails it falls back
to best-effort config and catalog loads, logs warnings, resolves the selected
account from the recoverable durable facts, and continues the purge instead of
refusing all cleanup. The config's warnings are those of the recovery's own
lenient load, logged once: the failed validated load read the same file
(`TestLogout_AnUnreadableCatalogWarnsOfTheConfigOnce`).

## State DB Handling

The CLI owns the only recreate surface for per-drive sync state,
`onedrive-go drive reset-sync-state --drive <drive>`; the purges above are the
only other commands that delete it.

- `--drive` is mandatory and must resolve to exactly one configured drive
- the default flow requires typing `RESET`; `--yes` is the non-interactive bypass
- the command refuses to run while that drive has a live sync owner, or while
  any engine holds the drive's sync folder or its state store
- the command deletes only the selected drive's state DB family and recreates a
  fresh canonical DB immediately

`status` remains read-only. A missing DB is an empty sync snapshot for that
drive (it has never synced here: "not synced yet"); a DB that exists but
cannot be checked or read is `unavailable` with `sync_state_unreadable`, one
Warn naming the path, and the raw error under `--verbose`/`--debug`. One
another version wrote is named for that version, never rebuilt by status: the
store's inspector refuses it with the `older_version` or `newer_version`
reason before it reads a table (R-2.5.9). Status does not mutate state and
does not become a DB health control surface.

### Absent Versus Cannot Check

Every "is this managed file there" question in the CLI goes through
`managedPathExists` (`cleanup.go`), which answers `(exists, error)`. Only a
missing file or a missing parent (including a parent, or any folder above it,
that is a file, which `fsroot` itself reports as absent) is absent.
Permission denied, an I/O error or a symlink loop is an error that
each caller handles as "cannot check", never as absent, because reading those
as absent made an unreadable data directory look like one with no login
("Run 'onedrive-go login'"), no state database ("Not synced yet") and nothing
to add (`drive add`: "no token file"). The callers: status renders the drive
unavailable; `inspectSavedLogin` reports `saved_login_unreadable`;
`drive add`, `drive list` (`annotateStateDB`) and
`logout --purge` return the error. Token and state-database discovery in
`config` follows the same rule for the directory listing itself: a data
directory that does not exist yet has nothing in it, one that cannot be read is
a Warn and an error naming the directory, so a command says "cannot read the
data directory" instead of "No accounts configured". In practice the catalog
load reports an unreadable data directory first, since every managed read
opens the directory through `fsroot`; the discovery error is the backstop.

`sync` and `sync --watch` auto-delete an existing DB only when an older
version wrote it, and then rebuild it (R-2.5.9, `sync-store.md`). When startup
sees an unreadable, incompatible, or unsupported existing DB, the CLI renders
the same guidance in one-shot and watch flows: pause that drive first, rerun
with `--drive` selecting only other drives, or run `drive reset-sync-state
--drive ...`. A DB a newer version wrote gets its own guidance, because a
reset does not fix it: run the newer onedrive-go that wrote it, pause the
drive to keep syncing others meanwhile, or reset only to start the drive's
state over with this version. One-shot renders startup-ineligible drives through the shared startup
message path, reports completed runs separately, and exits non-zero after
reporting any affected drives. Watch mode warns immediately about each skipped
drive and continues healthy mounts unless none can start. Paused drives are
not skipped drives: `sync --watch` with every selected drive paused starts,
prints each drive as `(paused)` and "All drives are paused; waiting until one
is resumed", reports READY with the status "All drives are paused; run
'onedrive-go resume' to continue", and idles until the config reload (a
`resume`, an expired timed pause, a config edit) starts a drive or it is
stopped (R-3.4.2). It used to exit 1, which made a `Restart=on-failure` unit
restart it every interval until the resume. One-shot `sync` with every
selected drive paused still refuses: there is nothing to do once, and the
message names `resume`.

That standalone-drive guidance is never rendered for managed child mounts. A
child startup or state-store warning names the child `mount_id`, may include the
child state DB path for diagnosis, and states that control belongs to the
parent drive or the OneDrive shortcut. It must not suggest `--drive ''`,
`--mount`, child pause/resume, or child reset commands.

One-shot sync resolves the full selected drive set, but it validates only
runnable non-paused drives before startup. Paused drives remain in the startup
summary as skipped drives; an invalid paused drive must not block unrelated
runnable drives from executing.

For `sync` and `sync --watch`, the CLI/config composition boundary passes the
managed data directory into `multisync.OrchestratorConfig`. Lower layers use
that explicit value for child state DBs, catalog, transfer scratch, and upload
session cleanup. `internal/multisync` must not call `config.DefaultDataDir()`,
`config.MountStatePath(...)`, or derive child runner/cleanup paths from ambient
process state.

Login and `drive add` materialize the configured `sync_dir` when they enroll or
repair a drive. The CLI validates the post-tilde `sync_dir` is absolute before
creating any directory, so stale relative config cannot create directories
under the caller's current working directory. If login cannot materialize the
sync root after moving the token and recording catalog metadata, it rolls those
login side effects back to the pre-login token/catalog/config state before
returning the failure. One-shot sync, watch startup, dry-run, and
control-socket reloads never create a missing root. They compile resolved
drives into mount configs and let engine startup report a missing root as a
per-mount `ErrMountRootUnavailable`, so a missing `sync_dir` on one drive does
not prevent other runnable mounts or reload changes from proceeding.

Dry-run one-shot sync resolves the dry-run decision before setup only so watch
mode can reject an effective dry-run before doing work. `sync --dry-run` is the
only command-line dry-run flag surface; config `dry_run=true` is still honored
for one-shot sync and rejected for watch unless the user explicitly passes
`sync --watch --dry-run=false`. Valid dry-run one-shot sync then follows the
same bootstrap as a live one-shot run: sync-bootstrap email/config
reconciliation, normal OAuth token sources with refresh persistence, `log_file`
open/create, and control-socket ownership all remain active. The command
resolves selected drives and delegates preview reporting to multisync/engine
with `DryRun=true`; lower layers use that flag to suppress plan execution and
sync-progress commits, not CLI/process setup. The dry-run product contract is
limited and explicit: no local sync-tree content mutation and no remote
OneDrive content mutation. Operational side effects from command setup,
authenticated Graph access, managed state open/checkpoint, and scratch
planning are still allowed.

`login`, `logout`, `drive add`, and `drive remove` ask a running watch owner to reload
configuration through the control socket after successful config mutation. The
daemon process is not restarted; `internal/multisync` diffs the new mount set
and starts, stops, or keeps per-drive runners in place.

Generated follow-up commands in startup messages are shell-safe. Canonical IDs
and other user-controlled values are single-quoted before they are rendered
into suggested `pause` or `drive reset-sync-state` commands.

## CLI Boundary

The CLI owns command parsing, configuration mutations, presentation, and control
requests to a running sync owner. Sync decisions come from sync-owned
observation, planning, execution, and store transactions; the CLI does not write
planner decisions or executor outcomes directly.
