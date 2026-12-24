# Sync Domain

GOVERNS: internal/sync/syncdomain/actions.go, internal/sync/syncdomain/condition_keys.go, internal/sync/syncdomain/content_filter.go, internal/sync/syncdomain/core_types.go, internal/sync/syncdomain/domain_baseline_view.go, internal/sync/syncdomain/crash_points.go, internal/sync/syncdomain/domain_clock.go, internal/sync/syncdomain/domain_debug_events.go, internal/sync/syncdomain/domain_delete_safety.go, internal/sync/syncdomain/domain_server_answer.go, internal/sync/syncdomain/domain_observation_mode.go, internal/sync/syncdomain/domain_path_kind.go, internal/sync/syncdomain/domain_path_relation.go, internal/sync/syncdomain/domain_runtime_decision.go, internal/sync/syncdomain/domain_worker.go, internal/sync/syncdomain/enums.go, internal/sync/syncdomain/errors.go, internal/sync/syncdomain/issue_types.go, internal/sync/syncdomain/permission_capability.go, internal/sync/syncdomain/retry_work_key.go, internal/sync/syncdomain/scope_block.go, internal/sync/syncdomain/scope_key.go, internal/sync/syncdomain/scope_semantics.go, internal/sync/syncdomain/tracked_action.go, internal/sync/syncdomain/worker_result.go, internal/sync/syncdomain/domain_conflict_stem.go, internal/sync/syncdomain/domain_file_change_time.go, internal/sync/syncdomain/domain_item_type.go, internal/sync/syncdomain/domain_local_hash_cache.go, internal/sync/syncdomain/domain_observation_findings.go, internal/sync/syncdomain/domain_observation_state.go, internal/sync/syncdomain/domain_pending_create.go, internal/sync/syncdomain/domain_poll_interval.go, internal/sync/syncdomain/domain_remote_item.go, internal/sync/syncdomain/domain_stored_time.go, internal/sync/syncdomain/domain_sync_root_identity.go, internal/sync/syncdomain/domain_row_types.go, internal/sync/syncdomain/domain_truth_status.go, internal/sync/syncdomain/domain_local_rules.go, internal/sync/syncdomain/doc.go

Implements: R-2.1

## Overview

This family owns the sync domain model: the vocabulary every other sync family
speaks. `Action` and its action types, `ScopeKey` and the scope taxonomy,
`ItemType`, `BaselineView`, `BaselineSnapshot` and `BaselineEntry`, `RetryWorkKey`, the condition and
issue keys, `SyncMode`, the content filter, the runtime decision vocabulary,
the engine clock capability, and the vocabulary of the engine's debug event stream
(`domain_debug_events.go`: the event, its type, the kinds the observers
report and the remote observer's name). The engine owns the stream's sink,
its own event kinds and the local observer's name (sync-engine.md,
`engine_debug_events.go`); the vocabulary sits here because the watch
observers, a lower family, report the inputs they drop into the same stream.

It is a leaf. It performs no I/O, holds no mutable runtime state, and depends on
no other sync family.

## What Belongs Here

An identifier lives here only when two or more sync families name it, or it
is a member of an enum they share; one family's own vocabulary is that
family's. The engine holds its debug event kinds, the Graph
seams it is configured with (`engine_graph_seams.go`), the one-shot pass's
cancel causes, the cancellation-echo check, the runtime condition key, the
held-delete counts, the remote findings batch, the rebind hint and the
block-scope row conversion; each consumer declares the Graph calls it makes
(syncobserve: `DeltaFetcher`, `SocketIOEndpointFetcher`, `ItemReader`;
syncexec: `ItemClient`), so no seam carries a method no consumer calls; the
executor and the observers hold their own sentinels (the worker pool's cancel
causes over the shared `CancelCauseError`, the path-escape, sync-root and
watch sentinels); items, steps and what is decided about them are the
decision's ([sync-decision.md](sync-decision.md)); and the rule that
names a download's partial file is synctree's (`IsOwnedTransferArtifactName`),
so this package imports nothing of `driveops`.

Some identifiers stay although one family names them in production, each for
a reason: the members of a shared enum stay with it; the encoding pairs
(`StoredTimeNano` and `RemoteModTime`, which decodes it) stay together; a
decision over every member of `IssueType` or `ConditionKey`
(`IssueTypeIsRootReadFailure`, `ConditionClearsAutomatically`) stays with the
enum and its completeness test; the two retry-work key derivations
(`RetryWorkKeyForAction`, `RetryWorkKeyForCompletion`) must agree, so they
share one helper here; what the e2e suite reads (`ConflictStemExt`) stays
where it can import it, beside the rule that names a conflict copy
(`ConflictName`); and the names of what a Graph failure means
(`ServerAnswer`) are read by the engine, the scheduler and the completion
record. Reading that meaning off an error is not the vocabulary's: the
executor, the package that talks to Graph, reads it once when it builds a
completion (`syncexec.CompletionFromTrackedAction`, the one production
constructor) and records it as `ActionCompletion.ServerAnswer`, beside the
status and Retry-After it read from the same error; no one changes a
completion's error after that. Tests build their completions through
`syncexec.CompletionForTest`, which reads the answer the same way. This
package imports neither `internal/graph` nor any other transport for it: the
410's resync flavor is read by the remote observer
(`syncobserve.ResyncKindOfGone`) and handed to `NewDeltaExpiredError`.
`internal/retry` stays imported for one reason, the jitter source of
`RealClock`.

## Why This Is A Family And Not A Bag Of Types

The repo's own guardrails warn against "fake intermediate boundaries" and
against abstraction without authority, and a vocabulary that is only a struct
bag would be exactly that. This family clears that bar because the types own
their invariants rather than merely carrying fields.

`ScopeKey` is the clearest case: it decides `PersistsInBlockScopes()`,
`BlocksAction()`, `CoveredPath()`, `IsGlobal()`, and its own human rendering --
policy that would otherwise be duplicated across the store
and the runtime. `ActionType` answers `IsMember()` and `Value()`.
`PermissionCapability` answers `IsLocal()`. Moving these apart from their data
is what would produce an anemic model.

`ActionType` (`enums.go`) is held by the `exhaustive` linter: every switch on
it names every member and none carries a `//nolint:exhaustive`, so lint
passes only once a new member is decided in each. `IsMember()` is the
membership list; `Value()` refuses a value outside it, and
`parseActionType` refuses a stored name outside it, so no store row carries
one, and the engine makes an action only from a step it knows (`checkStep`,
[sync-engine.md](sync-engine.md), R-6.2.16). No decision can
therefore meet such a value. Where one returns a plain value, its default
panics with `OutsideTheEnum`; where one returns an error, its default is one
built with `OutsideTheEnum`. The linter sees only the member lists, so
`TestActionTypeSwitches_EveryDefaultRefuses` holds the defaults: it reads the
package's product files, takes every switch whose case clauses name a
constant of `ActionType` or `FolderCreateSide`, and fails when its default
does not end in a panic or a return that calls `OutsideTheEnum`, or when it
has none; `String()` and `IsMember()` are its named exceptions. The local observer reports the rows it stores,
`LocalStateRow` values; the remote side reports `RemoteItem` values.

`IssueType` (`issue_types.go`) names every sync condition: the issue type of
an observation issue, the condition type of a retry_work row, a scope's
default condition, and the condition of a runtime result decision, including
the transient ones (`request_timeout`, `transient_conflict`, ...) that no
store keeps. A member's value is the persisted string. `IsMember()` is the
membership list. Every decision made per issue type is a switch that names
every member, its `default` answering only a value outside the enum, so the
exhaustive linter fails until a new member is decided in each: membership
(`IsMember`), truth
availability (`truthVerdictForIssueType`, sync-store.md), the condition family
(`ConditionKeyForIssueType`), the retry curve (`retryDelayForCondition`), the
permission boundary scope (`scopeKeyForPermissionEvidence`), the
block-scope activation wording (`blockScopeActivationWording`), whether an
observation issue leaves a file unsynced, which fails a one-shot sync
(`IssueTypeLeavesFileUnsynced`, R-6.6.28: every member does except
`deletes_held`, a deliberate hold, `local_interrupted_removal`, a report
about a leftover at an internal name sync never syncs, and
`removed_folder_kept`, what a removed shared folder's release kept: content
sync does not sync, a synced folder that cannot be written to or a synced
entry the local delete could not delete, both already
synced, or a change that can no longer be sent to the shared folder, each
of which holds the folder's local copy through the release's own report.
The change that could not be sent still fails the run, counted from that
report and not from its row (`LeftWork.NotUploaded`, sync-engine.md);
`TestIssueTypes_EveryTypeIsClassifiedForOneShotExit`), and whether an issue
at the root read scope is the read failure of a whole tree
(`IssueTypeIsRootReadFailure`, only `remote_read_denied` and
`remote_root_not_found`;
`TestIssueTypeIsRootReadFailure_EveryMemberIsDecided`). None of them
carries a `//nolint:exhaustive`, so no member can fall through to a default.
Each switch has a test that reads the members
from `issue_types.go` and states every member's verdict, and each states a
verdict for a value outside the enum, which only a programming error can
make: unavailable truth on both sides of its path,
`ConditionUnexpectedCondition` (under any scope, rather than the scope's own
condition), the durable curve, no boundary scope, the generic line, a file
left unsynced.

`ConditionKey` is held the same way. Whether a condition clears without the
user (`ConditionClearsAutomatically`, here: throttling and an outage) is one
switch over every key; the block-scope line takes its level from it through
the issue type's family, and the watch condition summary reads it to stay
below a warning, so the two cannot disagree. A key outside the set is not
known to clear by itself. Each key's console label is a switch over every key
too (`conditionLabelText`, sync-engine.md). Their tests read the keys from
`condition_keys.go` (`stringConstantsOfType`).

An action's item type has one rule (`domain_item_type.go`). `ResolveItemType`
reads the side the action works on, which its step names in the view:
OneDrive's, then the one here, then what a move here checks the entry against.
Across a type change the two sides differ, and the action's own side decides
(`TestResolveItemType_ReadsTheSideTheActionWorksOn`).

`hash_error` is what the scanner records for a panic in a hash worker and for
a file it could not read to hash, and users see it as the condition of the
same name (`ConditionHashError`). The store
converts to and from the stored string at their own boundary and refuse a
value that is not a member (sync-store.md); elsewhere a value becomes a plain
string only as a log attribute or in CLI output.

## Ownership Contract

- Owns: the sync domain vocabulary and the invariants those values enforce.
- Does Not Own: persistence, decisions, observation, execution, or
  runtime orchestration.
- Source of Truth: none -- these are values, not state.
- Allowed Side Effects: none. The one capability here, `SyncClock`, is an
  interface; its production implementation reads the wall clock and starts
  goroutines (`Go`), and those are the only effects any file in this family
  performs.
- Mutable Runtime Owner: none.
- Error Boundary: sentinel errors are declared here so callers across families
  can branch on one identity; no file here produces an error from I/O.

## Why It Exists

Every other family needs `Action`, `ScopeKey` and `BaselineView`. Were the
vocabulary kept in one of them, the others would depend on that family for
words alone. Apart, it makes the order a strict downward chain. Each family is a package, and the
compiler and depguard enforce the chain. See the layering
section in [system.md](system.md).

## Verified By

| Behavior | Evidence |
| --- | --- |
| An action's item type is that of the side it works on. | `TestResolveItemType_ReadsTheSideTheActionWorksOn` |
| Scope keys own their own blocking, path-coverage, and rendering policy rather than exporting raw fields for callers to interpret. | `TestScopeKey_BlocksAction`, `TestScopeKey_CoveredPath`, `TestScopeKey_Humanize`, `TestScopeKey_IsGlobal`, `TestDescribeScopeKey_Service` |
| Every decision on the action type panics on a value outside the enum instead of answering it, and every one that returns an error refuses such a value with one (the row value, worker dispatch). | `TestActionTypeDecisions_PanicOnATypeOutsideTheEnum`, `TestExecutorActionTypeDecisions_PanicOnATypeOutsideTheEnum`, `TestEngineActionTypeDecisions_PanicOnATypeOutsideTheEnum`, `TestActionTypeSwitches_EveryDefaultRefuses` |
| Every declared `IssueType` constant is a member and parses back to itself, with no two sharing a value; any other stored string, the empty one included, does not parse. | `TestIssueType_EveryDeclaredConstantIsAMemberAndParses`, `TestParseIssueType_RefusesAValueNoMemberHas` |
| Every issue type, read from source, has a stated condition family or none (the transient runtime members, whose retried results then carry no `condition_key` rather than the unexpected one); a value outside the enum is the unexpected condition under any scope, never "no family"; every declared condition key has a display rank of its own. The engine's per-issue-type decisions are held the same way (sync-engine.md). | `TestConditionKeyForIssueType_EveryMemberIsDecided`, `TestConditionKeyForStoredCondition_ValueOutsideTheEnumIsUnexpectedUnderAnyScope`, `TestRuntimeConditionKey_TransientConditionsHaveNoFamily`, `TestConditionKeyRank_EveryDeclaredKeyHasItsOwnRank`, `TestConditionClearsAutomatically_EveryKeyIsDecided` |
| Code outside the store holds the baseline as `BaselineView`, whose lookups return entries by value, so no holder can change what another reads; the store alone writes its cache (`baselineCache`: unexported maps and mutators), and an immutable `BaselineSnapshot` owns copies of the entries it was built from. The cache copies entries under its read lock, so an observer can read them while workers commit outcomes (R-6.3.4). The baseline holds no name index: case collisions are judged against the names on disk (`syncobserve.DirNames`). | `TestBaselineSnapshot_HandsOutValuesItOwns`, `TestBaselineCache_GetByPathCopyIsSafeAgainstAConcurrentReload` |
| The bundled junk list (`IsBundledJunkName`, on by default through config, R-2.4.14) covers OS metadata, editor/IDE temporaries, Office `~$` owner files and SQLite `-wal`/`-shm`/`-journal` sidecars of databases whose name has an extension, so ordinary names such as `travel-journal` keep syncing. The `4913`, `~*` and `*~` rules match only a file leaf (`IsBundledJunkFileName`), never a folder or a path component. | `TestContentFilter_ExtendedJunkList`, `TestContentFilter_FileOnlyJunkRulesKeepFolders` |
| The runtime arms its timers through the engine clock, so a test clock controls retry, trial, and refresh timing coherently. | `TestEngineFlow_ProcessNormalDecision_FileLevelLocalPermissionArmsRetryTimerInWatchMode`, `TestHandleRemoteObservationBatch_MountRootEnumerateClampRearmsRefreshTimerImmediately`, `TestCancelPendingTimers` |
