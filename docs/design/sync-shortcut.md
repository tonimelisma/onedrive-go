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

The subsystem is 3,672 lines across thirteen files and is structurally a
miniature of the whole sync architecture: a deterministic planner, its own
persistence, a thirteen-state machine with a validated transition table, a
status projection, and an effectful shell. It also accounts for a large share
of what other packages consume from `internal/sync`.

Spread across the store and engine families, it would produce two edges that
look structural and are not: the store would appear to depend on the engine
(sixteen symbols, all shortcut) and observation would appear to as well
(fourteen, likewise). Naming the family removes both.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The lifecycle transition table covers every state and event pair, and rejects edges outside it. | `TestShortcutRootTransitionTableCoversStates`, `TestShortcutRootTransitionMatrixEnumeratesEveryStateAndEvent`, `TestValidateShortcutRootTransitionAllowsKnownLifecycleEdges`, `TestValidateShortcutRootTransitionRejectsIllegalLifecycleEdges` |
| Parent shortcut-root state is persisted and rebuilt into parent-owned observation protection. | `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots` |
| A shortcut the parent's content filter excludes leaves no work behind: the child work snapshot the store builds takes the caller's filter, publishes no run command for an excluded shortcut and projects the filter below every other (R-2.4.18). Since no child runs for it, an excluded shortcut that was removed (`removed_final_drain`, or `same_path_replacement_waiting`) would wait for ever for a drain nothing acknowledges: the parent's local lifecycle skips that drain (`PlanExcludedRetiringShortcutRoot`, event `excluded_final_drain_skipped`), hands the record to the child cleanup (`removed_child_cleanup_pending`, which removes only the child's sync data) and promotes a replacement it held back; the folder at the excluded path, with whatever it holds, is left as it is. | `TestSyncStore_ShortcutChildWorkSnapshotProjectsTheParentsFilter`, `TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork`, `TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone`, `TestEngine_ShortcutTheFiltersExcludeIsNotReadAsTheAliasDeleted`, `TestEngine_ARemovedShortcutTheFiltersExcludeDoesNotWaitForADrainForEver`, `TestPlanExcludedRetiringShortcutRootSkipsTheDrainNoChildRuns` |
| A shared folder keeps its own local folder when shortcuts are renamed onto each other's names (R-2.4.19). A fact from OneDrive says where a folder belongs, not that it is there, so every record made from one carries the known folder's identity and the paths it may still be at (`keepShortcutRootLocalFolder`), a blocked or unavailable one included; a path no record protects would sync as the parent drive's own content. The engine reconciles the records in turn: one whose path holds a folder another record remembers waits for the next round, and what still waits when a round moved nothing on is recorded as blocked (`PlanShortcutRootPathHeldByAnother`). Swapped names are not resolved through a temporary name: they stay blocked until one shortcut is renamed. | `TestEngine_SharedFoldersRenamedOntoEachOthersNamesKeepTheirOwnFolders` |
| The parent drive never writes into a shared folder's local folder (R-2.4.21). The user can rename that folder to a name an item of the parent drive has on OneDrive, so the name alone does not tell whose folder it is: a folder create would adopt it, the downloads below would land in it, and the shared folder's engine would upload them to everyone it is shared with. The executor asks the protected roots about each directory on the way to a local write (`IsProtectedRootDirectory`, by identity) and supersedes the action; the next pass has moved the local folder back to its shortcut's name, or the shortcut has taken the new one. | `TestRunOnce_ADrivesOwnFilesNeverLandInARenamedSharedFolder`, `TestExecutor_NoLocalWriteGoesIntoASharedFoldersFolder` |
| A folder at a shared folder's path is that shared folder only by identity (R-2.4.22). The user can delete the local folder and make another with its name between two syncs, or OneDrive can rename the shortcut to the name of a folder the user has here. Taken over, that folder would be compared with the shared folder's baseline: everything it lacks deleted for everyone the folder is shared with, and the user's own files uploaded to them. The delete hold asks first only when the new folder is empty. The record is blocked instead and keeps the identity it knows (`planShortcutRootFolderFound`). `drive rebind-root` forgets the identities (`ForgetShortcutRootFolders`), since a sync folder moved to another disk has new ones throughout. | `TestEngine_AFolderMadeInASharedFoldersPlaceIsNotTakenForIt`, `TestEngine_ARebindRecognizesTheSharedFoldersOfAMovedSyncFolder` |
| Status leaves the family as a display-ready view rather than raw policy columns. | `TestBuildChildStatusDrive_RendersLifecycleState`, `TestShortcutRootStatusMetadataCoversNonActiveStates` |
| A blocked release cleanup is durable `removed_cleanup_blocked` state, not a pass error: the transition is persisted and reported once, unchanged repeats are retried quietly, and neither fails the pass nor ends the watch remote observer. | `TestEngine_ReconcileShortcutRootLocalStatePersistsCleanupBlockedWithoutError`, `TestEngine_ReconcileShortcutRootLocalStateRepeatedCleanupBlockedIsQuiet` |
| A shortcut OneDrive reports again while its released local copy is being taken away (`removed_release_pending`, `removed_cleanup_blocked`) is `active` again without the old folder's identity: that folder's absence is the clean-up's doing and never deletes the alias. | `TestPlanShortcutRootTopology_ARestoredFolderIsActiveWhileItsReleaseIsPending` |
| The parent removes a released alias root only as an empty directory. A root that still holds something goes back to `removed_final_drain`, or to `same_path_replacement_waiting` when a replacement waits (`projection_not_empty`), so the child that owns the content runs its final drain again; `removed_cleanup_blocked` is only for a root no drain can fix. | `TestPlanShortcutRootReleaseCleanupSendsANonEmptyRootBackToTheFinalDrain`, `TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain` |
