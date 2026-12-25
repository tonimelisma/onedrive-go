# Threat Model

Implements: R-6.10.7

## Verified By

| Behavior | Evidence |
| --- | --- |
| Threat-boundary claims are backed by rooted filesystem, Graph redaction, and package-level behavior tests. | `internal/fsroot/fsroot_test.go`, `internal/localpath/localpath_test.go`, `internal/graph/client_test.go` |
| Durable-state and degraded-mode trust assumptions are exercised by sync-store, startup diagnosis, and reset-guidance tests. | `internal/sync/engine_run_once_test.go`, `internal/sync/syncstore/schema_test.go`, `internal/cli/status_test.go`, `internal/cli/sync_runtime_test.go` |

## Assets

The main assets this codebase must protect are:

- OAuth tokens and token metadata
- pre-authenticated upload/download URLs
- sync-root file contents and metadata
- managed state files (config, state DB, session files, cached metadata)
- structured logs
- SQLite sync state

## Trust Boundaries

The architecture relies on explicit trust boundaries instead of ambient access:

- `graph`: all Microsoft Graph and pre-authenticated HTTP traffic
- `fsroot`: managed-state filesystem writes under repo-controlled roots
- `synctree`: runtime filesystem writes under one configured sync root
- `localpath`: arbitrary user-selected local paths outside rooted managed/sync domains
- CLI/config input: flags, environment, and TOML
- SQLite: durable sync state and failure persistence
- logs: structured operator-visible output that must never leak secrets

## Threat Actors And Non-Goals

Threat actors considered here:

- malformed or hostile remote API payloads
- hostile or corrupted local filesystem state
- accidental operator misconfiguration
- local users or software reading logs and managed-state files
- network failures or hostile intermediaries causing truncation, replay, or malformed responses

Explicit non-goals:

- defending against a fully compromised host OS
- confidentiality against a local attacker who already has read access to the user's files and process memory
- making arbitrary remote content trustworthy; remote content is always treated as untrusted input

## Attack Surfaces

| Surface | Primary Risk | Current Guard |
|--------|--------------|---------------|
| Path reconstruction and rename/delete targets | Path traversal or escape from sync root | `synctree` resolves every operation, including mutations, through an open `os.Root` descriptor and never accepts an absolute mutation path; `fsroot` does the same for managed state. `localpath` is deliberately uncontained and treats each supplied path as the trust boundary, so sync-owned callers must assert the symlink-ancestor policy before handing it a path |
| Graph payloads | Missing fields, malformed names, unexpected enum/status combinations | Graph normalization, bounded reads, nil/shape validation |
| Token persistence | Secret leakage or silent corruption | `tokenfile` validation plus managed-root writes |
| Pre-auth URLs | Secret leakage or SSRF-like misuse | redaction, host/scheme validation of every server-supplied URL (`validateDownloadURL`, `validateUploadURL`, `validateCopyMonitorURL`, `validateSocketIONotificationURL`, the `/content` redirect check), one raw dispatch boundary |
| Local observation | Symlink escape, invalid names, watch exhaustion | rooted walk/watch helpers, configurable symlink following with cycle guard, inotify limit detection |
| Unmounted volume, replaced sync folder or mass delete | Every synced file reads as deleted and the deletes propagate | sync state bound to the folder's identity, refused with `drive rebind-root` on mismatch (R-6.2.12); deletes toward an empty side or above max(50, 30 %) held for `sync --confirm-deletes` (R-6.2.5); a local file deleted or replaced only while its content is the synced version, which OneDrive's recycle bin or version history keeps (R-6.4.9) |
| Logs | Token or pre-auth URL disclosure; other local users reading item names and account details | redaction types, structured logging policy, no secret logging, Socket.IO dial failures stripped of their URL before logging, log files `0600` in `0700` directories, the config file `0600`, and every folder the client creates for its own state `0700` |
| SQLite state | Corruption or split-brain state | WAL mode, single durable authority, transactional writes |
| Resource exhaustion | unbounded response bodies, runaway pagination, too many events | response-body caps, page/depth guards, debounced buffering, bounded workers |
| Privileged subprocess / signal / SQL entrypoints | hidden side effects or widened trust boundaries | narrow owner packages, linted runtime imports, and package-level tests |

## Existing Mitigations

- Explicit filesystem trust boundaries are documented in [system.md](system.md) and enforced in code by `fsroot`, `synctree`, and `localpath`.
- Lexical path validation alone is not containment. `filepath.Clean` rejects a literal `..` but says nothing about a symlinked ancestor, so `synctree` treats a lexically joined absolute path as unsafe for any mutation and routes every side effect through a rooted descriptor instead.
- Error classification is treated as part of the boundary: a helper that reclassifies a containment failure as "not found" disarms every caller that branches on absence, so neither `synctree` nor `fsroot` normalizes an escape into `os.ErrNotExist`, and neither reports a create refused for permission, space or a read-only mount as absence.
- Graph error bodies are size-capped and Graph quirks are normalized at the boundary; see [graph-client.md](graph-client.md).
- Token files are validated on read and write, and managed-state I/O stays rooted; see [graph-client.md](graph-client.md) and [config.md](config.md).
- Local observation filters invalid uploads before they become actions, while remote observation remains server-trusting to avoid silent data loss; see [sync-observation.md](sync-observation.md).
- Durable state is transactional and rebuildable; see [sync-store.md](sync-store.md) and [data-model.md](data-model.md).
- Retry, block scopeing, and graceful degradation are explicit runtime behaviors instead of ad hoc loops; see [retry.md](retry.md), [sync-engine.md](sync-engine.md), and [degraded-mode.md](degraded-mode.md).

## Mitigation Evidence

| Mitigation | Evidence |
|------------|----------|
| Rooted filesystem boundaries and atomic replacement writes | `internal/fsroot/fsroot_test.go` (`TestRoot_AtomicWrite_WritesFileAtomically`, `TestRoot_AtomicWrite_CleansTempFileWhenRenameFails`, `TestRoot_AtomicWrite_RejectsRootEscape`, `TestRoot_Remove_RefusesSymlinkedParent`, `TestRoot_Rename_RefusesSymlinkedParent`, `TestRoot_AtomicWrite_RefusesSymlinkedParent`, `TestRoot_Stat_RefusesSymlinkedParent`, `TestRoot_CreateTemp_RefusesSymlinkedDir`, `TestRoot_OpenFile_CreateFailureKeepsItsErrno`) |
| Graph normalization, redaction, and pre-auth boundary discipline | `internal/graph/client_test.go` (`TestDo_DebugLogsNeverExposeBearerToken`, `TestDoPreAuth_ErrorBodyCappedAt64KiB`, `TestDoOnce_401_RefreshSucceeds`), `internal/graph/download_test.go` (`TestDownload_RejectsUntrustedDownloadURL`), `internal/graph/redaction_test.go` (`TestIsSensitiveURL_SocketIONotificationURLs`), `internal/sync/internal/syncobserve/socketio_test.go` (`TestSocketIOWakeSource_DialFailureNeverLogsTheNotificationURL`) |
| Managed token/config file validation and rooted writes | `internal/tokenfile/tokenfile_test.go` (`TestSave_ReplacesTheFileAndLeavesNoTempFile`, `TestLoad_InvalidJSON`), `internal/config/write_test.go` (`TestAtomicWriteFile_WritesFile`) |
| Owner-only config and log files against other local users | `internal/config/write_test.go` (`TestAtomicWriteFile_SetsPermissions`), `internal/logfile/logfile_test.go` (`TestOpen_Permissions`, `TestOpen_CreatesParentDirs`) |
| Observer-side invalid-path and permission containment | `internal/sync/permission_handler_test.go` (`TestPermHandler_HandleLocalPermission_AnUnreadableFolderIsTheFilesOwnDenial`, `TestPermHandler_Handle403_NoPermissionRoot`), `internal/sync/engine_watch_test.go` (`TestHandleObserverExit_LastObserverOutsideShutdownReturnsError`) |
| Sync-root identity binding (R-6.2.12), the delete-safety hold (R-6.2.5) and the check of a file's content before it is deleted (R-6.4.9) stop an unmounted volume, a replaced folder or a mass delete from destroying data | `internal/sync/engine_root_identity_test.go` (`TestRunOnce_EmptiedMountPointPlansNoRemoteDeletes`, `TestRunOnce_SyncRootReplacedWhileEngineRunsIsRefused`, `TestClearSyncRootIdentity_RebindAcceptsReplacedFolder`), `internal/sync/engine_delete_safety_test.go` (`TestDeleteSafety_MassRemoteDeleteIsHeldForConfirmation`, `TestDeleteSafety_EmptiedLocalSideHoldsEvenFewDeletes`, `TestRunOnce_RemoteDeleteLeavesNoCopyBehind`), `internal/sync/internal/syncexec/executor_verified_replace_test.go` (`TestDeleteLocalFile_FileReplacedMidHashSurvives`) |
| Durable state authority and crash recovery | `internal/sync/engine_run_once_test.go` (`TestNewEngine_RequiresResetForNonSQLiteStateDB`, `TestNewEngine_RequiresResetForIncompatibleSchemaStateDB`, `TestNewEngine_RequiresResetForUnsupportedStoreGeneration`, `TestRunOnce_ReconcilesRemoteMirrorDownloadDriftWithoutFreshDelta`, `TestRunOnce_ReconcilesRemoteDeleteDriftWithoutFreshDelta`), `internal/sync/engine_phase0_test.go` (`TestBootstrapSync_ReconcilesRemoteDeleteDriftWithoutFreshDelta`), `internal/cli/drive_reset_sync_state_test.go` (`TestRunDriveResetSyncStateWithInput_ResetsAndRecreatesStateDB`) |

## Residual Risks And Follow-Ups

- Resource-consumption guarantees per component remain a planned follow-up in [system.md](system.md).
- Full lock-ordering documentation is still incomplete; the current work documents ownership, not a finished global lock hierarchy.
- Secret-leak auditing remains ongoing for all log and error-message surfaces.
