# Error Model

Implements: R-6.8.16

## Overview

The repository uses one domain error model across configuration, Graph I/O,
sync runtime, durable persistence, and CLI presentation. Each boundary owns
one translation step from raw errors into that shared model. Higher layers may
add context, but they do not invent a second classification scheme.

`internal/errclass` is the executable leaf package that defines the shared
`Class` type. Boundary packages consume that vocabulary rather than re-declaring
local enums.

## Related Projections

The target architecture keeps three related but distinct projections of failure
state:

- `errclass.Class`: the runtime execution contract used by sync routing and
  retry/trial policy
- `sync.ConditionKey`: the shared sync-domain grouping key used for structured
  logs and status rendering
- durable sync authorities: `observation_issues`, `retry_work`, and
  `block_scopes` with its `waiting_work`

These projections intentionally answer different questions:

- runtime class answers "what should the process do next?"
- condition key answers "how should sync-domain state be grouped and
  explained?"
- durable authorities answer "what restart-safe fact or policy decision do we
  need to persist?"

## Canonical Classes

| Class | Meaning | Automatic Follow-Up |
| --- | --- | --- |
| `success` | The operation completed and durable/runtime state should advance normally. | Commit success, clear stale durable rows. |
| `shutdown` | Work stopped because the caller canceled or the process is shutting down. | Stop cleanly; do not invent durable retry or actionable rows just because the process is exiting. |
| `superseded` | The exact runtime action was valid when planned but is obsolete under current execution preconditions or newer truth. | Retire that exact action and its old dependents without success semantics, count one more try in vain in its retry row, and replan in watch mode. |
| `retryable transient` | A specific item failed for a condition expected to clear without human action. | Persist `retry_work` with the next retry time. |
| `scope-blocking transient` | A wider transient condition makes a whole scope unsafe to keep dispatching. | Persist `block_scopes` plus `waiting_work`. |
| `actionable` | Automatic retry is not appropriate; the user must fix content, permissions, or configuration. | Persist the appropriate durable authority for the owning boundary: observation may write `observation_issues`; execution persists `retry_work`, `block_scopes`, or account-auth state and waits for observation to prove durable current-truth issues. |
| `fatal` | The current command or drive runtime cannot continue safely. | Abort the current flow and return an error immediately. |

## Translation Ownership

Each boundary owns exactly one translation step:

- `graph`: normalize wire/auth/API failures into `GraphError` plus sentinels
- `config`: normalize parse, validation, and discovery outcomes into fatal load
  errors or lenient warnings
- `sync`: normalize action completions, observer sentinels, and permission
  checks into `ResultDecision`, retry scheduling, scope decisions, and durable
  authority writes
- `cli`: map fatal/actionable/transient outcomes into exit behavior and
  reason/action text

## Executable Mapping

The docs and code stay aligned through a small number of explicit classifier
entry points:

- `internal/errclass`: the `Class` type
- `internal/sync/syncdomain/issue_table.go`: one row per kind of issue, with
  everything decided and said by the kind alone (sync-domain.md)
- `internal/sync/syncdomain/condition_keys.go`: the condition family and order of a
  stored condition, read from that table
- `internal/config/failure_class.go`: mark failures only the configuration can fix
- `internal/sync/internal/syncexec/executor_preconditions.go`: translate stale live local/remote
  side-effect checks into `ErrActionPreconditionChanged`
- `internal/driveops/local_errors.go`: the one errno-to-domain table for local
  filesystem failures (`ClassifyLocalError`), consumed by the sync classifier
  and CLI presentation
- `internal/sync/syncstore/store.go` (`IsLocalDiskFull`): the store boundary's answer for
  SQLite `SQLITE_FULL`, folded into the same "local disk full" meaning
- `internal/sync/internal/syncexec/completion.go` (`classifyServerAnswer`): the one table
  from (status, Graph code, message) to meaning — quota, refusal, outage,
  throttle, transient conflict, range error — recorded on each completion
  when it is built (`syncexec.Completion.ServerAnswer`) and read by scope
  detection, result classification and issue naming alike
- `internal/sync/engine_result_classify.go`: classify each action completion
- `internal/cli/failure_class.go`: map a command's final error to its exit
  status, straight from the sentinels and types it carries

## Persistence Mapping

The target durable projection is intentionally small:

- `retryable transient` -> `retry_work`
- `scope-blocking transient` -> `block_scopes` plus `waiting_work`
- `actionable` -> `observation_issues` only when observation or probe proves a
  durable current-truth/content problem; execution-owned actionable results do
  not upsert observation rows directly
- `success` -> synced-state/remote-state commit plus explicit durable cleanup where
  required
- `superseded` -> one more try in vain in the action's `retry_work` row, and no
  block row; the row is due at once, so the next plan decides from current truth,
  until the third try, from which on it waits with a growing delay
- `shutdown` and `fatal` -> returned to the caller unless a higher boundary
  intentionally converts them into one of the durable classes above

This keeps durable state as a record of decisions the engine must recover from,
not a catch-all copy of every raw error string or a mixed reporting table.

For permission-derived conditions, the durable mapping is access-specific:

- observation-owned read denial -> `observation_issues` tagged with the
  unreadable boundary `ScopeKey`
- execution-owned write denial -> `block_scopes` plus `waiting_work`
- raw `403` / `os.ErrPermission` without probe evidence -> no permission block scope;
  fall back to ordinary retry or fatal handling

Permission recovery follows the same ownership split:

- observation-owned read boundaries clear only when a later observation pass
  stops proving the boundary
- execution-owned write scopes clear through normal timed trials, successful
  writes, or with their time once nothing is blocked under them
- block-scope timing lives in the engine/watch retry-trial loop, not in a
  separate permission-maintenance boundary

## Boundary Rules

- Errors cross one classification boundary before being wrapped with local
  context.
- The boundary that understands the invariant owns the classification.
- `ErrActionPreconditionChanged` is the sync executor/worker signal for
  "this exact action is obsolete." Executor live
  preconditions return it; the engine maps it to
  `superseded`, not ordinary retry, before it reads any server answer the
  same error chain carries (a create's 409, an overwrite's 412), so the status
  never turns a stale action into retry work. Transient failures while trying
  to read live precondition truth are not wrapped with this sentinel. Graph
  conditional mutation mismatches surface first as
  `graph.ErrPreconditionFailed` from HTTP 412; the executor translates that
  boundary-specific fact into `ErrActionPreconditionChanged` when it proves a
  post-preflight stale action.
- A read that follows an answer and fails is that read's failure, classified
  by its own answer, never joined to the answer it followed: the listing that
  resolves a create's 409 (a file or a folder) and the lookup of an upload
  whose final fragment may have committed (`driveops`, whose unknown-outcome
  error names the answer in its text only). Joined, a 409 or 412 hid the
  read's outage or throttle behind its status and made sync read the action as
  stale.
- Retry/backoff consumes the classified result; it does not classify on its
  own.
- User-facing messaging consumes the classified result; it does not inspect raw
  HTTP or filesystem payloads directly.
- The sync package owns logging for its classified results.

## Verified By

| Boundary | Evidence |
| --- | --- |
| Shared failure classes | `internal/errclass/errclass_test.go` (`TestClassString`), `internal/cli/failure_class_test.go` (`TestCommandExitCode`) |
| Shared condition-key normalization, ordering, shared stored-condition projection, and CLI rendering tables | `internal/sync/syncdomain/condition_keys_test.go` (`TestConditionKeyForStoredCondition_RepresentativeMappings`, `TestConditionKeyLess_UsesCanonicalDisplayOrder`, `TestConditionKeyForStoredCondition_ValueOutsideTheEnumIsUnexpectedUnderAnyScope`), `internal/sync/syncdomain/issue_table_test.go` (`TestIssueTable_OneRowPerKind`), `internal/sync/issue_kinds_test.go` (`TestIssueKinds_WhatSyncDoesAndSaysForEachKind`), `internal/sync/syncstore/condition_projection_test.go` (`TestProjectStoredConditionGroups_MergesDurableAuthorities`), `internal/cli/status_test.go` (`TestQuerySyncState_PreservesConditionScopeContext`, `TestPrintSyncStateText_KeepsSameSummaryGroupsSeparatedByScope`, `TestQuerySyncState_CountsAuthAndRemoteBlockedScopesAsConditions`, `TestPrintSyncStateText_WithConditions`), `internal/cli/status_golden_test.go` (`TestStatusOutputGoldenText`, `TestStatusOutputGoldenJSON`) |
| Sync result classification foundations | `internal/sync/engine_result_classify_test.go` (`TestClassifyResult_SuccessAndShutdown`, `TestClassifyResult_HTTPPersistenceAndScopeRouting`, `TestClassifyResult_LocalPersistenceAndScopeRouting`), `internal/sync/engine_runtime_completion_test.go` (`TestEngineFlow_ProcessNormalDecision_SupersededIsNoSuccessAndNoFailure`, `TestEngineFlow_ProcessTrialDecision_SupersededDiscardsTheEmptyScope`), `internal/sync/engine_run_once_results_test.go` (`TestOneShotEngineLoop_SupersededCompletionIsNoSuccessAndNoFailure`), `internal/sync/engine_retry_trial_test.go` (`TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly`, `TestReleaseDueHeldRetriesNow_DoesNotConsultDurableRetryRowsWithoutHeldRuntimeEntry`, `TestReleaseDueHeldTrialsNow_ReleasesFirstHeldScopeCandidateAsTrial`, `TestReleaseDueHeldTrialsNow_AScopeNothingWaitsForEndsWithItsTime`, `TestReleaseDueHeldTrialsNow_TriesNothingForASavedRowAlone`, `TestClearRetryWorkOnSuccess_RemovesResolvedRetryRow`, `TestClearRetryWorkOnSuccess_StoreFailureIsReturned`), `internal/sync/engine_runtime_lifecycle_test.go` (`TestEngineFlow_ATrialThatMeetsAFullDisk_RehomesDiskScopeRetryWork`), `internal/sync/syncstore/store_scope_admin_test.go` (`TestPruneBlockScopesWithoutWork`) |
| Local errno table and disk-full folding | `internal/driveops/local_errors_test.go` (`TestClassifyLocalError_Table`, `TestDownloadToFile_WriteOutOfSpaceReturnsErrDiskFull`), `internal/sync/engine_result_classify_test.go` (`TestClassifyResult_LocalErrnoTable`), `internal/sync/syncstore/store_disk_full_test.go` (`TestIsLocalDiskFull_RecognizesRealSQLiteFull`), `internal/cli/error_presentation_test.go` (`TestCommandErrorText_LocalFilesystemConditionsArePlain`) |
| A stale precondition is classified before any server answer; a failed follow-up read is never joined to the answer it followed | `internal/sync/engine_result_classify_test.go` (`TestClassifyResult_StalePreconditionIsSupersededWhateverStatusItCarries`), `internal/sync/internal/syncexec/executor_create_test.go` (`TestExecutor_Upload_ListingFailureAfterACreateConflictIsClassifiedByItsOwnAnswer`, `TestExecutor_CreateRemoteFolder_ListingFailureAfterAConflictIsClassifiedByItsOwnAnswer`, `TestUploadTransferError_AFailedOutcomeLookupIsNotAStalePrecondition`), `internal/driveops/transfer_outcome_unknown_test.go` (`TestUploadFile_FailedLookupAfterAnUncertainFinalFragmentIsAnUnknownOutcome`, `TestSessionUpload_FailedLookupAfterAnUncertainFinalFragmentIsAnUnknownOutcome`, `TestSessionUpload_FailedLookupAfterAnUncertainResumeIsAnUnknownOutcome`) |
| Server-answer table | `internal/sync/engine_result_classify_test.go` (`TestClassifyResult_ServerAnswerTable`), `internal/sync/internal/syncsched/scope_test.go` (`TestScope_FiveRefusalsSetNoServiceScope`, `TestScope_QuotaRecognizedOutsideStatus507`), `internal/sync/internal/syncexec/completion_test.go` (`TestScopesProvenBy_TheScopeAnAnswerCloses`), `internal/sync/engine_trial_answer_test.go` (`TestEngineFlow_WhatAFailedTrialSaysOfItsScope`), `internal/graph/errors_classification_test.go` (`TestIsQuotaExhaustedAndIsNotSupported`), malware (`TestClassifyResult_MalwareIsPerFileNotReadDenied`) |
