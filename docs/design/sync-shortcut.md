# Sync Shortcut

GOVERNS: internal/sync/syncshortcut/protected_roots.go, internal/sync/syncshortcut/shortcut_alias_mutation_types.go, internal/sync/syncshortcut/shortcut_protected_root_types.go, internal/sync/syncshortcut/shortcut_root_planner.go, internal/sync/syncshortcut/shortcut_root_planner_ack.go, internal/sync/syncshortcut/shortcut_root_planner_cleanup.go, internal/sync/syncshortcut/shortcut_root_planner_local.go, internal/sync/syncshortcut/shortcut_root_planner_topology.go, internal/sync/syncshortcut/shortcut_root_state.go, internal/sync/syncshortcut/shortcut_root_status.go, internal/sync/syncstore/store_shortcut_root_status_read.go, internal/sync/syncstore/store_shortcut_roots.go, internal/sync/syncshortcut/shortcut_root_transition.go, internal/sync/syncshortcut/shortcut_topology.go, internal/sync/syncshortcut/shortcut_test_seams.go, internal/sync/syncshortcut/doc.go

Implements: R-2.10, R-2.14

## Overview

This family owns the parent-side shortcut subsystem: the lifecycle state
machine for a shortcut root, its transition table, the deterministic planners
that choose transitions from observed facts, the `shortcut_roots` persistence,
the protected-root vocabulary, and the read-only status projection.

It is the functional core plus its own durable state. The imperative shell --
the `*Engine` methods that call Graph, mutate the filesystem, and publish child
work to the control plane -- stays with [sync-engine.md](sync-engine.md).
`sync-engine.md` already stated that division ("shortcut-root lifecycle
decisions are expressed as deterministic planner helpers before the engine
shell performs I/O"); this family is that sentence made checkable.

## Ownership Contract

- Owns: shortcut-root lifecycle state, its validated transitions, the
  deterministic planners that pick them, `shortcut_roots` rows, protected-root
  identity and path reservations, and the status view the CLI renders.
- Does Not Own: Graph alias mutation, filesystem projection, child runner
  lifecycle, or multi-mount orchestration.
- Source of Truth: the `shortcut_roots` table in the parent mount's sync store.
- Allowed Side Effects: SQLite reads and writes against its own table, through
  the store's transaction helpers.
- Mutable Runtime Owner: none. The engine shell owns the runtime; this family
  owns values and rows.
- Error Boundary: transition validation rejects illegal lifecycle edges by
  returning an error naming the state and event, rather than silently
  normalizing.

## Why It Is Its Own Family

The subsystem is structurally a
miniature of the whole sync architecture: a deterministic planner, its own
persistence, a state machine with a validated transition table, a
status projection, and an effectful shell. It also accounts for a large share
of what other packages consume from `internal/sync`.

Spread across the store and engine families, it would produce two edges that
look structural and are not: the store would appear to depend on the engine
(sixteen symbols, all shortcut) and observation would appear to as well
(fourteen, likewise). Naming the family removes both.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The lifecycle transition table covers every state and event pair, and rejects edges outside it. | `TestShortcutRootTransitionMatrixEnumeratesEveryStateAndEvent`, `TestValidateShortcutRootTransitionAllowsKnownLifecycleEdges`, `TestValidateShortcutRootTransitionRejectsIllegalLifecycleEdges` |
| Parent shortcut-root state is persisted and rebuilt into parent-owned observation protection. | `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots` |
| A shortcut the parent's content filter excludes leaves no work behind: the child work snapshot the store builds takes the caller's filter, publishes no run command for an excluded shortcut and projects the filter below every other (R-2.4.18). Since no child runs for it, an excluded shortcut that was removed (`removed_final_drain`) would wait for ever for a drain nothing acknowledges: the parent's local lifecycle skips that drain (`PlanExcludedRetiringShortcutRoot`, event `excluded_final_drain_skipped`), hands the record to the child cleanup (`removed_child_cleanup_pending`, which removes only the child's sync data); the folder at the excluded path, with whatever it holds, is left as it is. | `TestSyncStore_ShortcutChildWorkSnapshotProjectsTheParentsFilter`, `TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork`, `TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone`, `TestEngine_ShortcutTheFiltersExcludeIsNotReadAsTheAliasDeleted`, `TestEngine_ARemovedShortcutTheFiltersExcludeDoesNotWaitForADrainForEver`, `TestPlanExcludedRetiringShortcutRootSkipsTheDrainNoChildRuns` |
| A shared folder keeps its own local folder when shortcuts are renamed onto each other's names (R-2.4.19). A fact from OneDrive says where a folder belongs, not that it is there, so every record made from one carries the known folder's identity and the paths it may still be at (`keepShortcutRootLocalFolder`), a blocked or unavailable one included; a path no record protects would sync as the parent drive's own content. Those old paths are kept through every further report of the same name, since a crash before the change list's position is saved has it read again, and are given back to the parent drive once the folder is found at its path (`planShortcutRootLocalReady`); the folder is looked for at each of them (`shortcutRootIdentityCandidates`), so a shortcut moved to another folder on OneDrive takes it along instead of being deleted there as if the user had deleted the folder here; forgotten earlier, the folder at its old name would read as the user's own rename and be put on OneDrive over theirs. The engine reconciles the records in turn: one whose path holds a folder another record remembers waits for the next round, and when a round moved nothing on because folders wait for each other in a circle (`ShortcutRootWaitsInACycle`: a swap, a rotation), one of them is set aside under `.shortcut-alias-set-aside` beside its old place (`setAsideOneOfACycle`), and the round goes on. The temporary name is added to the record's remembered paths before the folder moves there, so whenever the sync is interrupted the folder is at a path its record knows: the parent drive never syncs it, and the next pass moves it to its name instead of renaming the shortcut after it. What still waits is recorded as `other_folder_leaving` (`PlanShortcutRootPathHeldByAnother`), and so is, from the change that names it, a shortcut whose name a record still keeps, a removed one's included (`shortcutRootPathKeptByAnother`): no engine starts for it on the other's folder. Every binding has its own record while it waits, so one renamed again or removed before its turn is followed like any other. Removed records are reconciled first, so the name one of them frees is taken in the same pass. A shared folder removed while its folder is somewhere else than its shortcut's last name, still waiting for it or moved by the user, is drained where the folder is (`PlanRetiringShortcutRoot`); another folder at that name is not its own. | `TestEngine_ASharedFolderTakesTheNameOfOneRemovedInTheSameChange`, `TestEngine_ANewSharedFolderWaitsForTheRemovedOneOfItsName`, `TestEngine_AFolderRemovedWhileItWaitsForItsNameDrainsWhereItIs`, `TestEngine_SharedFoldersRenamedOntoEachOthersNamesKeepTheirOwnFolders`, `TestEngine_ARenameReportedAgainAfterACrashIsNotUndoneOnOneDrive`, `TestEngine_AShortcutMovedToAnotherFolderOnlineTakesItsLocalFolderAlong`, `TestEngine_ASwapOfSharedFoldersInterruptedAnywhereIsFinishedNextTime`, `TestShortcutRootWaitsInACycle_OnlyWhenNoneOfThemCanMoveFirst` |
| A shared folder's engine works only in its own folder (R-2.4.19). The parent moves the local folders after their shortcuts while the engines still run, so another shared folder's folder can be at an engine's path before that engine is stopped: a download finished there would be uploaded to other people. The engine's tree is bound to the identity the parent issued (`synctree.Root.BoundTo`), and every operation checks it. | `TestEngine_ASharedFoldersEngineNeverTouchesAnotherFolderAtItsPath` |
| The parent drive never writes into a shared folder's local folder (R-2.4.21). The user can rename that folder to a name an item of the parent drive has on OneDrive, so the name alone does not tell whose folder it is: a folder create would adopt it, the downloads below would land in it, and the shared folder's engine would upload them to everyone it is shared with. The executor asks the protected roots about each directory on the way to a local write (`IsProtectedRootDirectory`, by identity) and supersedes the action; the next pass has moved the local folder back to its shortcut's name, or the shortcut has taken the new one. | `TestRunOnce_ADrivesOwnFilesNeverLandInARenamedSharedFolder`, `TestExecutor_NoLocalWriteGoesIntoASharedFoldersFolder` |
| A folder at a shared folder's path is that shared folder only by identity (R-2.4.22). The user can delete the local folder and make another with its name between two syncs, or OneDrive can rename the shortcut to the name of a folder the user has here. Taken over, that folder would be compared with the shared folder's baseline: everything it lacks deleted for everyone the folder is shared with, and the user's own files uploaded to them. The delete hold asks first only when the new folder is empty. The record is blocked instead and keeps the identity it knows (`planShortcutRootFolderFound`). `drive rebind-root` forgets the identities (`ForgetShortcutRootFolders`), since a sync folder moved to another disk has new ones throughout. | `TestEngine_AFolderMadeInASharedFoldersPlaceIsNotTakenForIt`, `TestEngine_ARebindRecognizesTheSharedFoldersOfAMovedSyncFolder` |
| A shared folder without a local folder yet takes no folder in use (R-2.4.23). OneDrive can rename or delete the user's folder and give its name to a new shared folder in one step, and the user can have an unsynced folder of that name: taken over, all it holds would be uploaded to other people. What the found folder is (`ShortcutRootOccupant`) is asked of the store and the disk by `shortcutRoots.occupantAt`. The drive's own folder, still where it was synced and gone from there on OneDrive, leaves the record in `own_folder_leaving`, the one waiting state that keeps no path from the parent's plan, because that plan moves or deletes the folder; the next pass makes the shared folder's. When OneDrive deleted it and it holds something unsynced, the folder would stay, so that and every other folder in use is `blocked_path`, kept from the parent's plan. Empty folders are taken, since a create that crashed before it was recorded leaves one, unless the drive synced that very folder at another path (the user moved it here, and OneDrive still has it there), and so is any folder while the store has no sync folder identity, which it gets with its first local scan, after the shared folders were reconciled: a rebuilt store finds the shared folder's files there. A shortcut removed from OneDrive while it has no local folder of its own runs no last sync (`planShortcutRootRemoved`): that sync would run on whatever is at the path, upload it and then delete it here; only its sync data is cleaned up. | `TestEngine_ANewSharedFolderNeverTakesAFolderInUse`, `TestEngine_ARemovedShortcutNeverSyncsTheFolderInItsWay`, `TestShortcutRootStatusMetadataCoversNonActiveStates` |
| Status leaves the family as a display-ready view rather than raw policy columns. | `TestBuildChildStatusDrive_RendersLifecycleState`, `TestShortcutRootStatusMetadataCoversNonActiveStates` |
| A blocked release cleanup is durable `removed_cleanup_blocked` state, not a pass error: the transition is persisted and reported once, unchanged repeats are retried quietly, and neither fails the pass nor ends the watch remote observer. | `TestEngine_ReconcileShortcutRootLocalStatePersistsCleanupBlockedWithoutError`, `TestEngine_ReconcileShortcutRootLocalStateRepeatedCleanupBlockedIsQuiet` |
| A shortcut OneDrive reports again while its released local copy is being taken away (`removed_release_pending`, `removed_cleanup_blocked`) is `active` again without the old folder's identity: that folder's absence is the clean-up's doing and never deletes the alias. | `TestPlanShortcutRootTopology_ARestoredFolderIsActiveWhileItsReleaseIsPending` |
| The parent removes a released alias root only as an empty directory. A root that still holds something goes back to `removed_final_drain` (`projection_not_empty`), so the child that owns the content runs its final drain again; `removed_cleanup_blocked` is only for a root no drain can fix. | `TestPlanShortcutRootReleaseCleanupSendsANonEmptyRootBackToTheFinalDrain`, `TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain` |
