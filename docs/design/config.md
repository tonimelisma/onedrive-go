# Configuration

GOVERNS: internal/config/account.go, internal/config/catalog.go, internal/config/catalog_lifecycle.go, internal/config/config.go, internal/config/config_test_seams.go, internal/config/decoder.go, internal/config/defaults.go, internal/config/discovery.go, internal/config/display_name.go, internal/config/drive.go, internal/config/drive_enroll.go, internal/config/env.go, internal/config/failure_class.go, internal/config/holder.go, internal/config/load.go, internal/config/managed_io.go, internal/config/mount_state_path.go, internal/config/mutation_lock.go, internal/config/mutation_lock_file.go, internal/config/paths.go, internal/config/resolved_validator.go, internal/config/resolver.go, internal/config/size.go, internal/config/token_resolution.go, internal/config/toml_lines.go, internal/config/unknown.go, internal/config/validate.go, internal/config/validate_drive.go, internal/config/validated_state.go, internal/config/validator.go, internal/config/write.go

Implements: R-3.7, R-4.1, R-4.1.5, R-4.2, R-4.3, R-4.4, R-4.8.1, R-4.8.2, R-4.8.3, R-4.8.4, R-4.8.5, R-4.8.6, R-4.9.1, R-4.9.2, R-4.9.3, R-4.9.4, R-6.3.4, R-6.6.31, R-6.8.16, R-6.10.6, R-6.10.13

## Clearing The Account Auth Requirement Has One Owner Outside A Login

`ClearAccountAuthRequirement` is the one writer of that field's cleared state
outside a login. A login ends the requirement in the catalog write of its
enrollment transaction (`recordLogin`, see "Transition Summary"), so it never
depends on a second step that could fail alone. `ClearAccountAuthRequirement`
takes no `AuthClearSource`: the catalog records whether a requirement stands,
never how it ended, so a parameter would advertise a boundary the catalog does
not have. Callers name the reason in their own logging, so the log is where the
source lives.

Logout calls that same shared path rather than a copy of it, so one durable
field has one writer, and a logout-driven clear is logged with its source like
every other clear (`AuthClearSourceLogout`).

The requirement belongs to one account record, named by canonical ID.
`MarkAccountAuthRequired`, `ClearAccountAuthRequirement`,
`hasPersistedAccountAuthRequirement` and the sync engine's startup check find
it with `AccountByCanonicalID`, never by address: a personal and a work or school
account can share an address, and a lookup by address lands on whichever record
sorts first. Every caller passes the account whose sign-in it used. The sync
engine passes its token owner (`EngineMountConfig.AccountCanonicalID`), a CLI
proof the owner of the token its client signed in with, `status` the owner of
the token it asked OneDrive with, logout the owner of the token it deleted, and
a login its own account
(`TestAccountAuthRequirement_TwoAccountsAtOneAddressAreMarkedReadAndClearedApart`,
`TestRunOnce_TheSignInRequirementIsTheSyncedAccountsAloneOfTwoAtOneAddress`,
`TestLogin_EndsTheSignInRequirementOfTheAccountItSignedIn`,
`TestLogout_EndsTheSignInRequirementOfTheAccountWhoseTokenItDeleted`,
`TestExecutePlainLogout_ClearsPersistedAuthRequirement`).

CLI account views are one per catalog account, named by canonical ID
(`buildAccountViews`). With two accounts at one address, each has its own
view, and so its own `status` row, `drive list` `accounts_requiring_auth`
entry and logout choice: its names,
saved login, requirement, configured drives and state databases, all found by
the account ID in their names
(`TestBuildAccountViews_TwoAccountsAtOneAddressHaveAViewEach`,
`TestStatus_TwoAccountsAtOneAddressAreTwoRowsAndTwoAuthEntries`). The live
`status` overlay asks each view's drives with that view's own token, so a
drive never shows the other account's quota. `--account` takes an address or
an account's canonical ID; logout refuses an address two accounts share and
names the canonical IDs, and with a canonical ID removes that account's token,
drive sections, purged stores and catalog records alone
(`TestLogout_RefusesAnEmailTwoAccountsShare`,
`TestLogout_ACanonicalIDSelectorRemovesOnlyThatAccount`,
`TestApplyPurgeLogout_LeavesTheOtherAccountAtTheSameAddress`; R-3.5.2).
`status --account`, `drive search --account`, `shared --account` and the
shared-folder search of `drive add --account` read the selector through the
same rule (`resolveAccountSelector`, `accountTarget`): a shared address is
refused naming the canonical IDs, and a canonical ID shows that account's
row and drives, or searches with that account, alone
(`TestStatus_AccountSelectorPicksOneOfTwoAccountsAtOneAddress`,
`TestDriveSearch_AccountSelectorPicksOneOfTwoAccountsAtOneAddress`,
`TestSharedList_AccountSelectorPicksOneOfTwoAccountsAtOneAddress`).
`ApplyPurgeLogout` takes the account's canonical ID.

## Overview

TOML configuration with flat global settings and per-drive sections. Drive sections are identified by `:` in the section name (e.g., `["personal:4x4liijxfons"]`).

## Ownership Contract

- Owns: Config-file schema, catalog schema, durable lifecycle mutation rules for config/catalog-managed inventory, child state DB path derivation, override resolution, path discovery, drive-section resolution, token-path resolution, and validation policy.
- Does Not Own: OAuth exchange, Graph request behavior, sync runtime orchestration, or durable sync-store contents.
- Source of Truth: The loaded `Config` snapshot plus derived `ResolvedDrive` values at the config/CLI selection boundary. `Holder` is the single in-process source of truth for reloadable config state; sync orchestration receives `multisync.StandaloneMountConfig` values compiled at the CLI edge, and runtime session/engine construction consume mount-owned identity compiled above their boundaries.
- Allowed Side Effects: Reading and writing config and managed inventory/state files through `fsroot`, plus statting arbitrary user-selected local paths through `localpath`.
- Mutable Runtime Owner: `config.Holder` owns the current `*Config` pointer behind `Holder.mu`. The package starts no background goroutines, owns no long-lived channels, and uses no timers; its only wait is the bounded lock poll of a config or catalog change (`mutation_lock.go`), which runs in the caller's goroutine.
- Error Boundary: `config` translates parse/load/validation outcomes into either fatal errors or warnings before callers act, following [error-model.md](error-model.md).

## Verified By

| Behavior | Evidence |
| --- | --- |
| The config file is written owner-only, because the comments on its sections name the signed-in accounts (R-6.8.23). | `TestAtomicWriteFile_SetsPermissions` |
| Drive resolution applies pause semantics consistently, including expired timed pauses. | `TestResolveDrives_ExcludesPausedByDefault`, `TestResolveDrives_IncludePausedWhenRequested`, `TestClearExpiredPauses_ClearsExpired` |
| `buildResolvedDrive` owns defaulting and per-drive override materialization for sync callers. | `TestBuildResolvedDrive_GlobalDefaults`, `TestBuildResolvedDrive_NoPerDriveOverridesBeyondDriveFields`, `TestBuildResolvedDrive_TimedPauseExpired` |
| A standalone shared-folder drive is the drive and folder its canonical ID names, whatever its catalog record says. | `TestBuildResolvedDrive_SharedCanonicalSetsRootItem`, `TestBuildResolvedDrive_ASharedDriveIsTheFolderItsIDNames` |
| Mount-root delta capability is resolved in config from the type of the account a shared drive is reached through before sync engine construction. | `TestBuildResolvedDrive_SharedBusinessOwnerDisablesFolderDelta`, `TestBuildResolvedDrive_SharedUnknownOwnerDefaultsFolderDeltaCapable`, `TestStandaloneMountSelectionFromResolvedDrives_PreservesMountBoundaryFields` |
| Managed shortcut children keep stable child mount IDs and retained state DB paths without becoming synthetic configured drives. The lifecycle state of a shared folder lives in the parent's record beside its sync store, while multisync owns child-artifact purge using config path/catalog primitives only. | `TestMountStatePath_UsesManagedMountPrefix`, `TestRunOnce_ParentCleanupRequestPurgesShortcutChildStateArtifacts`, `TestPurgeShortcutChildArtifacts_IgnoresExplicitMountID`, `internal/multisync/shortcut_child_work_test.go`, `internal/sync/shortcut_root_state_test.go` |
| Token-owner resolution stays config-owned for shared and business-derived drives. | `TestTokenAccount_OfEveryDriveKind` |
| Control-socket path derivation keeps the socket under the data dir when possible, falls back to a stable hashed runtime dir when necessary, and fails explicitly when neither path can satisfy the Unix socket length budget. | `TestControlSocketPath_UsesDataDirWhenShortEnough`, `TestControlSocketPath_UsesShortRuntimePathWhenDataDirIsTooLong`, `TestControlSocketPath_ReturnsErrorWhenFallbackStillExceedsLimit` |
| Child mount state DB path derivation is stable, collision-resistant, and bounded by common basename limits. | `TestMountStatePath_UsesManagedMountPrefix`, `TestMountStatePath_EncodesManagedMountIDWithoutCollisions`, `TestMountStatePath_LongIDUsesBoundedFilename` |
| State-database discovery treats a missing data directory as empty and an unreadable one as a Warn plus an error naming the directory, never as "nothing found". | `TestDiscoverAccountStateDBs_ReadDirError` |
| Config writes are locked across processes, and an append refuses a section that is already there. | `TestAppendDriveSection_CrossProcessCreatesPreserveAllSections`, `TestAppendDriveSection_RefusesASectionThatIsThere` |
| The catalog is refused whole when an account's key is no drive ID, with an error naming the file and the record and saying how to recover; a drive's record under such a key is passed over, and the drives beside it stay usable without a sign-in (R-3.2.5, R-4.1.4, R-4.1.5). | `TestDecodeCatalog_RefusesAMalformedAccountID`, `TestDecodeCatalog_PassesOverADriveRecordThatNamesNoDrive`, `TestSync_AnIncompleteDriveIDOf278CostsNoOtherDrive`, `TestUpdateCatalog_RefusesToStoreAMalformedCanonicalID`, `TestDecodeCatalog_AcceptsWhatTheWritersWrite` |
| The config structs' `toml` tags are the one list of config keys and value kinds (`tomlFields`): the reader, its suggestions for an unknown key and the section writer read it, and tests hold the first-login template, the user documentation and the field reference below to it, the defaults included. Drive-section values are written as the kind the `Drive` struct gives their key, a value the key cannot hold is refused with the file unchanged, and a section name keeps a quote or a backslash through append, find, set and delete (R-4.2.2). | `TestSetDriveKey_StringKeyGivenTrueLoadsBackAsAString`, `TestSetDriveKey_RefusesAValueItsKeyCannotHold`, `TestTOMLFields_ReadsEmbeddedStructs`, `TestConfigDocs_NameExactlyTheKeysAndTheirDefaults`, `TestDriveSection_NameWithQuoteAndBackslashRoundTrips`, `TestParseSectionHeader_ReadsEveryHeaderForm`, `TestTOMLString_EveryValueLoadsBackUnchanged` |
| Enrolling a drive (`AddDrive`, for `drive add` and `login`) is one transaction under the config lock and then the catalog lock: a failure at any step, a held lock included, leaves config and catalog as they were; a failed catalog restore is reported and leaves what a rerun completes; a rerun completes each partial state and reports it; a complete enrollment writes nothing; a shared folder's section is one write; two processes adding one drive add one section; one directory for config and data is one lock; a config that would not load is never written (R-3.3.5, R-3.3.1, R-4.4.4). | `TestAddDrive_FailureAtEachStepLeavesConfigAndCatalogUnchanged`, `TestAddDrive_FailedCatalogRestoreLeavesWhatARerunCompletes`, `TestAddDrive_RerunCompletesEachPartialState`, `TestAddDrive_CompleteEnrollmentWritesNothing`, `TestAddDrive_SharedSectionIsOneWrite`, `TestAddDrive_CrossProcessSameDriveAddsOneSection`, `TestAddDrive_SameDirectoryForConfigAndDataDoesNotSelfDeadlock`, `TestAddDrive_RefusesAConfigThatWouldNotLoad` |
| A config or catalog change waits at most `configLockTimeout` (10 s, polled every 50 ms) for another holder and then fails with `ErrConfigLocked` naming the locked directory, without running the change; a holder that lets go within the wait is waited for; catalog read-modify-writes run under the same lock, so concurrent updates from two processes both survive (R-4.4.4). A directory whose filesystem cannot flock (flock answers one of the errnos `filelock.IsUnsupported` names, ENOLCK, EOPNOTSUPP or ENOSYS among them: some NFS and FUSE mounts) takes the lock file `.onedrive-go.lock` instead (`mutation_lock_file.go`): created with `O_CREATE|O_EXCL`, which NFS version 3 and later and FUSE carry out atomically, so one process creates it; it records the holder's pid, host and start, is private to the user, and is removed when the change is done; nothing is written unlocked. A lock file another process holds is waited for the same `configLockTimeout` and never taken over, not even one whose holder has stopped, because two processes that both judged it stale could each remove the lock the other had just taken; the wait ends with `ErrConfigLocked` naming the holder and, for a process of this host that no longer runs (signal 0), the file to remove. The sync engine's own locks take another choice (warn and run, `engine_locks.go`) because they guard no file write. | `TestWithConfigMutationLock_AFilesystemWithoutFlockChangesUnderTheLockFile`, `TestWithConfigMutationLock_AHeldLockFileIsWaitedForAndNamesItsHolder`, `TestWithConfigMutationLock_ALockFileRecordsItsHolder`, `TestWithConfigMutationLock_HeldLockTimesOutWithTheDirectoryNamed`, `TestWithConfigMutationLock_AcquiresWhenTheHolderReleases`, `TestSetDriveKey_CrossProcessHolderIsNotWaitedForForever`, `TestUpdateCatalog_CrossProcessUpdatesAreNotLost` |
| Every config and catalog writer takes the caller's context, and the lock wait ends as soon as it ends (a context already ended makes no attempt), without running the change (R-4.4.4). | `TestWithConfigMutationLock_CanceledContextEndsTheWait`, `TestWithConfigMutationLock_EndedContextMakesNoAttempt` |
| `SetDrivePause` writes `paused` with its end, or removes the end of an earlier pause, in one locked write (R-2.6.5). | `TestRunPause_WithoutADurationReplacesATimedPause` |
| An expired timed pause leaves the file in one locked write per drive for both `paused` and `paused_until` (R-2.6.1, R-4.4.4). | `TestClearExpiredPauses_OneLockedWritePerDrive` |

Transfer validation behavior is not user-disableable. The config surface intentionally has no `disable_download_validation` or `disable_upload_validation` escape hatches; transfer correctness policy lives in the transfer and observation layers, not in mutable config toggles.

## Logging

What a load, a drive resolution and an enrollment decided is
logged here, because only this package knows it: "account catalog loaded",
"drive selector resolved" (a sharing link cut to its host), "drive settings
resolved" and "drive enrollment planned" at Debug. The writers that
take no logger (`SetDrivePause`, `DeleteDriveSection` and the catalog updates)
stay silent: their callers log the change they asked for.

## Override Chain

Four-layer resolution: defaults → config file → environment → CLI flags. CLI flags replace (never merge) config values.

Only two environment variables: `ONEDRIVE_GO_CONFIG` (config path override) and `ONEDRIVE_GO_DRIVE` (drive selection). All other configuration uses the config file or CLI flags.

## File Locations

Platform-specific paths following XDG (Linux) and Application Support (macOS) conventions. Config and data may share the same directory on macOS. A relative `XDG_DATA_HOME` or `XDG_CONFIG_HOME` is ignored like an unset one, as the XDG Base Directory specification asks ("relative paths are invalid and should be ignored"): the client never keeps its data below whatever folder a command runs in, and a development build counts such a root as missing (`TestDefaultDirs_IgnoreARelativeXDGRoot`).

A command that finds no place for the configuration or the data, because `HOME`
is not an absolute path and the two XDG roots do not stand in for it, is refused
before it starts (`CheckFolders`, called by the root command). So every path
below is a real one, and no caller asks whether there is a data directory
(`TestCheckFolders_RefusesWithoutAPlaceForConfigAndData`,
`TestRootCommand_RefusesWithoutAHomeFolder`).

Dev builds (`version == "dev"`) require full XDG isolation before any command
bootstrap can proceed: `XDG_DATA_HOME` and `XDG_CONFIG_HOME`, the two roots the
client reads, must both be set. Partial isolation is rejected because a single
missing root can fall back to production config or token/state locations. The
client keeps no cache, so no cache root is asked for. `scripts/dev-env.sh` is
the canonical local helper for setting those roots.

`ControlSocketPath()` normally places the Unix control socket under
`DefaultDataDir()`. Unix socket path length is platform-bounded, so when the
full data-dir socket path is too long the config layer derives a stable,
hash-named runtime directory under `os.TempDir()` and places only the socket
there. Durable state, tokens, logs, and catalog/state artifacts remain under the normal
config and data roots.

`ControlSocketPath()` returns `(path, error)`, not an empty-string sentinel.
The config layer revalidates the hashed runtime fallback against the same Unix
socket soft limit as the primary path. If neither path fits, it returns an
explicit error describing both candidates. Callers then decide policy at their
own boundary: sync-owner startup treats the error as fatal because the socket
is the single-owner lock, while some CLI mutation/reload flows can intentionally
degrade when the derivation proves no daemon can exist.

`config` uses two filesystem boundaries, not ad hoc `os.*` calls:

- `fsroot` for repo-managed state selected by the config layer: config files, catalog, tokens, and state DB path discovery
- `localpath` for arbitrary local paths supplied by the user or derived from config semantics: `sync_dir` existence/type validation

Config entrypoints still accept full path strings, so `managed_io.go` establishes the managed root per call via `fsroot.OpenPath` or `fsroot.Open`. This keeps the path trust boundary explicit without broad `gosec` carve-outs.

## Persisted Facts And Lifecycle

`config.toml` persists drive sections only. It never contains account sections.
Durable account, drive, and sync-state facts are split across managed files:

- `config.toml`: configured drive sections keyed by canonical drive ID
- `catalog.json`: durable account inventory, drive inventory, profile cache, ownership, and account-level auth requirement
- `token_*.json`: saved login owned by the account
- `state_*.db`: retained configured-standalone-drive sync state
- `state_mount_*.db`: retained managed-child-mount sync state

`config` owns both the persistence mechanics and the durable lifecycle rules
that coordinate config/catalog/token path artifacts. CLI commands may still own
Graph/OAuth flows, token deletion, and user interaction, but they do not
hand-edit `CatalogAccount` or `CatalogDrive` records directly for product
behavior. Automatic shortcut lifecycle is not a config-owned durable fact: the
parent engine stores parent shortcut-root lifecycle in its sync store and
multisync compiles runtime work from ephemeral parent-declared child work
snapshots.

The config file itself is durable even when it has zero drive sections. Removing
the final configured drive or logging out the final configured account leaves
`config.toml` in place with only the global template/comments that remain after
text-level edits.

### Derived Account States

An account is in one of these situations, read from the durable facts above
(`accountView`); the names are this document's, no code spells them:

| State | Durable facts |
| --- | --- |
| logged in, drives configured | usable saved login + at least one configured drive |
| logged in, no drive configured | usable saved login + zero configured drives |
| sign-in missing | known account metadata/state remains but no usable saved login exists |
| sign-in unusable | token file exists but what it holds is no login (`invalid_saved_login`), or the token file cannot be read (auth reason `saved_login_unreadable`, whose action names the data directory rather than `login`) |
| sign-in rejected by a sync | usable saved login plus a persisted catalog auth requirement |
| absent | no durable account facts remain |

### Derived Drive Inventory States

Drive surfaces derive inventory state per canonical drive ID. Authentication
remains account-scoped; drive inventory is separate from whether its owning
account currently has a usable saved login.

| State | Durable facts |
| --- | --- |
| configured | drive section exists in `config.toml` |
| state kept | no drive section, but a retained state DB still exists |
| known to the catalog alone | the catalog knows the drive, but no config section or retained state DB exists |
| absent | no durable drive fact exists |

### Transition Summary

| Operation | Durable mutation |
| --- | --- |
| `login` | write saved login, then one enrollment transaction: upsert account/primary-drive catalog records (ending the account's persisted auth requirement), append (or complete) the primary drive section |
| `drive add` | one enrollment transaction: register the drive in the catalog and append (or complete) one drive section |
| `drive remove` | delete one drive section only |
| `drive remove --purge` | delete one drive section, then (after a running watch is told) drive-owned retained state under the store lock; prune the catalog drive record, except that of the account's own drive, and keep it while a kept store remains |
| `logout` | delete saved login and all configured drive sections for the selected account |
| `logout --purge` | `logout` durable mutations plus delete retained state DBs (after a running watch is told, under the store lock) and purge the selected account/drives from the catalog, using best-effort recovery when validated state cannot load |
| external token deletion | removes saved login only; catalog/state may still keep the account known |
| invalid/unreadable token file | keeps the saved-login file path but makes the account's sign-in unusable; a token file that cannot be read is the same situation with reason `saved_login_unreadable` |
| persisted catalog auth requirement creation | keeps other durable facts intact but marks its sign-in rejected by a sync |
| successful authenticated proof | clears the persisted catalog auth requirement and returns the derived account state to the matching logged-in state |

Degraded discovery is intentionally outside this lifecycle model. It is a
command-local discovery overlay, not a persisted account or drive state.

Enrolling a drive is one transaction owned by `config` (`AddDrive`,
`drive_enroll.go`); both `drive add` paths (an account's own drive and a shared
folder) and `login` call it, and `internal/cli` rolls nothing back. The CLI
keeps what is not durable inventory: selector resolution, the token
precondition, the lookups of a shared folder's display name and of a SharePoint
library's drive ID (Graph requests, made
before the transaction; the transaction never replaces a configured name), the
token install and output. Under the config lock and then the catalog lock (one
lock when both files live in one directory, compared with `os.SameFile` after
both directories exist), the transaction reads `config.toml` and `catalog.json`
once and decides everything from that snapshot: the drive's display name, its
`sync_dir` (`chooseDefaultSyncDir` over the other drives' directories and the account
names in the catalog as this enrollment will leave it), the catalog record
(`registerDrive`, or for login `recordLogin`, which
also writes the account), and the config text. The account record a login
writes holds no auth requirement: the sign-in it records works, so a
requirement that stood ends in this catalog write, never in a second step
that could fail alone
(`TestAddDrive_LoginEndsTheSignInRequirementInItsOneCatalogWrite`,
`TestLogin_EndsTheSignInRequirementOfTheAccountItSignedIn`). A new section carries `sync_dir`
and, for a shared folder, `display_name` in one append, which refuses a section
that is already there; an existing section gets only the keys it lacks, and its
existing values are never replaced. The new config text must pass the strict
load (so two drives can never be left sharing a sync directory) before anything
is written. Then, in order: the sync directory is created (the CLI's
`materializeDriveSyncDir`, passed as `MakeSyncDir`), the catalog is written if
it changed, and the config is written once if it changed, which is the commit
point. When the config write fails, the catalog bytes read under the lock are
written back (or the catalog file removed when this run created it), still
under the lock; when that also fails, both errors are returned. A failure
therefore leaves config and catalog as they were. A failure after the sync
directory was created also leaves that directory, empty: it is not removed,
since it may be a folder the user already had. A kill leaves at most an empty
sync directory and a catalog record without a section. Running the same
enrollment again completes it. An enrollment whose section exists but lacks
something (its `sync_dir`, a shared folder's `display_name`, its catalog record
or for login the account's, or its sync directory on disk), which a section
written by hand or by an earlier version of the client can, is completed and
reported as completed (`AddDriveResult.Completed`, `completed` in the commands'
JSON); one that is complete writes nothing (a login still refreshes the
account's catalog facts). Login installs the new token before the transaction
and, when the transaction fails, puts the previous token back (or removes the
new one when there was none); a catalog failure during login is an error, not a
warning.

`logout --purge` is intentionally recovery-oriented. When validated config and
catalog state cannot be loaded together, callers may still fall back to the
best recoverable config, token, and catalog inputs and perform durable cleanup
against those facts instead of hard-failing before any purge happens.

## Internal Organization

`config` stays one package, but the responsibilities are separated internally so each layer has one job:

- `load.go`: the two config loads over one read, which returns the config and its problems
- `decoder.go`: the drive sections, read once for strict and lenient loads
- `failure_class.go`: `ErrInvalidConfig`, the mark of a failure that lasts until somebody changes the configuration, and the judgment of a failed read
- `resolver.go`: config-path selection plus single-selection and multi-selection resolution
- `validator.go`: whole-config validation orchestration
- `resolved_validator.go`: post-override resolved-drive validation against the local filesystem
- `validate.go` and `validate_drive.go`: field- and drive-specific validation rules

The public API stays stable (`Load*`, `Resolve*`, `Validate*`), but those entrypoints delegate into these internal collaborators instead of re-mixing decode, resolution, and validation logic in one file.

## Field Reference

This table is the authoritative config-package view of the current schema.
`Command class` names the current consumer boundary at a coarse level:
`sync`, `sync --watch`, `transfer commands`, `all CLI`, or `display`.

### Global Fields

| Key | Type | Default / effective default | Valid range / shape | Command class | Notes |
| --- | --- | --- | --- | --- | --- |
| `transfer_workers` | `int` | `8` | `4..64` | `sync`, `transfer commands` | Shared transfer worker-pool size. |
| `check_workers` | `int` | `4` | `1..16` | `sync` | Parallel local hashing worker count. |
| `min_free_space` | `string` | `1GB` | parseable size string; `0` disables | `sync`, `get`, shared download commands | Disk reservation floor for downloads. |
| `poll_interval` | `string` | `5m` | duration `>= 30s` | `sync --watch` | Remote observation fallback poll cadence. The minimum is `syncdomain.MinPollInterval`. |
| `websocket` | `bool` | `false` | boolean | `sync --watch` | Enables Socket.IO remote wakeups where supported. |
| `dry_run` | `bool` | `false` | boolean | `sync` | Config-owned default for dry-run sync. CLI flag may override. |
| `log_level` | `string` | `debug` | `debug`, `info`, `warn`, `error` | `all CLI` | File-log verbosity; `loglevel.Names` lists the names. Console verbosity is owned by `--verbose`, `--debug`, and `--quiet`. |
| `log_file` | `string` | `<data dir>/logs/onedrive-go.log` | path string; `~/` is expanded | `all CLI` | Where the log file goes (`LoggingConfig.LogFilePath`). Empty disables file logging. |
| `log_format` | `string` | `auto` | `auto`, `json`, `text` | `all CLI` | Console log format. `auto` is human text: plain "Warning: …" lines at default verbosity, timestamped key=value with `--verbose`/`--debug`, and `<N>`-prefixed lines under the systemd journal. `text` forces key=value, `json` forces JSON. File logs are structured JSON. |
| `log_retention_days` | `int` | `30` | `>= 1` | `all CLI` | Log rotation retention window. |
| `activity_log` | `bool` | `true` | `true`, `false` | `sync`, `sync --watch` | Keeps the activity log at `<data dir>/logs/activity.jsonl` (`ActivityLogPath`). |

`dry_run = true` is only a config-owned default for one-shot `sync`; it is not
a global app mode and it does not make watch mode dry-run capable. When the
effective one-shot value is true, the CLI follows the same bootstrap contract
as any other one-shot sync: sync-bootstrap reconciliation, token refresh
persistence, log-file open/create, and control-socket ownership still happen.
Dry-run changes only the sync execution/commit semantics after setup.

### Per-Drive Fields

| Key | Type | Default / effective default | Valid range / shape | Command class | Notes |
| --- | --- | --- | --- | --- | --- |
| `sync_dir` | `string` | computed by `chooseDefaultSyncDir()` when omitted | absolute or `~/...`; if present, must be a directory | `sync` | Login and `drive add` materialize the configured path. Sync does not create a missing path; engine startup reports that as a per-mount failure. File-operation commands require only the section, not this field. |
| `paused` | `bool?` | unset / inherited as not paused | boolean when present | `sync`, `pause`, `resume`, `status`, `drive list` | `Drive.IsPaused()` is the single source of truth. |
| `paused_until` | `string?` | empty | RFC3339 timestamp when present | `sync`, `pause`, `resume`, `status`, `drive list` | Timed pause expiry owned by config resolution. |
| `display_name` | `string` | derived by `DefaultDisplayName()` when omitted | string | `display`, selector matching | Human-facing label for status and drive selection. |
| `ignored_dirs` | `[]string` | empty | normalized root-relative directory paths; no absolute paths, `..`, root, or globs | `sync` | Excludes exact directory subtrees from local and remote sync visibility. |
| `included_dirs` | `[]string` | empty | normalized root-relative directory paths; no absolute paths, `..`, root, or globs | `sync` | Empty means whole drive. Non-empty narrows sync to listed directories, descendants, and required ancestor containers. |
| `ignored_paths` | `[]string` | empty | normalized root-relative slash globs; no absolute paths, `..`, or root pattern | `sync` | Excludes matching files or directories from local and remote sync visibility; a directory match excludes its subtree. |
| `ignore_dotfiles` | `bool` | `false` | boolean | `sync` | Excludes any path with a component beginning with `.`. |
| `ignore_junk_files` | `bool` | `true` | boolean | `sync` | Excludes bundled OS/editor/IDE/browser junk, Office `~$` owner files and SQLite sidecars from local and remote sync visibility (R-2.4.14). On unless set to `false` (R-2.4.14); stored as `*bool` so an explicit `false` survives (`DriveFilterConfig.JunkFilesIgnored`). |
| `follow_symlinks` | `bool` | `false` | boolean | `sync` | When false, local symlinks are ignored. When true, local observation may project symlink target content with cycle and delete-safety rules. |
| `cross_filesystems` | `bool` | `false` | boolean | `sync` | When false, a folder inside the sync folder that is a mount point for another filesystem is not crossed: it is recorded as a `local_mount_boundary` read boundary, so a disk that is not mounted never reads as deleted files. When true, local observation descends into it like any folder. With either value another folder in place of a synced one, where a mount is or was, is a `local_mount_missing` read boundary (R-6.2.15), at every mount when the filesystem gives its top folder another identity each time; the synced folder coming back ends it, or `drive reset-sync-state` (R-6.2.18). |

## Config File Manipulation

The config file is read with a TOML parser (`BurntSushi/toml`) but written with line-based text edits (`toml_lines.go`). This preserves all comments — both the initial defaults template and user additions. No TOML round-trip serialization. Every drive-section value is written as the kind the `Drive` struct (`tomlFields`, `unknown.go`) gives its key: a bool key takes only `true` or `false`, written bare; a string key is always a TOML basic string (`tomlString`), so a display name `true` stays a name; a list key cannot be set to one value; and a key the schema does not have is refused, leaving the file as it was. Section headers are written and read by one pair, `renderSectionHeaderLine` and `parseSectionHeader`, as TOML strings with their escapes undone, so a quote or a backslash in a SharePoint library's name finds its section again; a header may also be a literal string or carry a trailing comment.

The first-login template is generated from the same default constants the
runtime uses, so commented-out defaults stay aligned with the real schema.

All authoritative config/account/drive-metadata writes go through
`fsroot.Root.AtomicWrite`. The config package does not leave temp-file and
rename choreography to callers. The file is written `0600`
(`configFilePermissions`): the comments on its sections give the
signed-in accounts' addresses, and the threat model counts other local users reading
managed files as an actor. A folder these writes create (the config folder,
the data folder the catalog lives in, any missing one above them) is `0700`
(`configDirPermissions`), as the XDG base directory rule asks of a directory
created where none existed; `0755` would let every account on the machine list
the folder that names the signed-in accounts. A folder that
already exists keeps its mode (`TestAtomicWriteFile_CreatesItsFoldersOwnerOnly`).

A section is named by its drive's ID, which holds the account's permanent ID
([drive-identity.md](drive-identity.md)) and so never changes. A person reads
the section by the comment the client writes at the end of its header, the
account's address, `["personal:4x4liijxfons"] # user@example.com`
(`driveSection`): nothing reads that comment
(`TestAddDrive_ANewSectionCarriesTheAccountsAddressAsAComment`). A section
named by something that holds no account ID, an address for one, is refused at
load, saying that `onedrive-go drive list` shows the IDs
(`TestLoad_NamesEveryProblemInOrder`).

## Drive Sections

Implements: R-3.4.1, R-3.4.3

Each drive section contains per-drive settings (`sync_dir`, paused state,
display metadata, and sync visibility filters). When a drive section omits `sync_dir`,
`buildResolvedDrive` computes the deterministic default local path for that
canonical ID before command-specific validation runs. Drive resolution
(`ResolveDrive`) matches by exact canonical ID → exact display_name
(case-insensitive) → substring. Ambiguous matches produce an error with
suggestions.

A `shared:<account ID>:<drive ID>:<item ID>` drive takes both its drive ID and
its `RemoteRootItemID` from the canonical ID. Every other drive's ID on
OneDrive is in its catalog record, and stays empty while the record has none.

`buildResolvedDrive` also resolves `ResolvedDrive.RemoteRootDeltaCapable`.
That boolean is derived once from token-owner identity facts through the shared
helper `RemoteRootDeltaCapableForTokenOwner(...)`:

- personal owner account -> folder delta capable
- business/sharepoint owner account -> enumerate only
- an account the catalog does not have -> default to capable and let runtime
  fallback prove otherwise

The sync engine consumes that resolved boolean directly for configured
standalone drives, while managed child mounts derive the same capability from
their explicit token-owner identity. Runtime startup does not reload catalog
metadata just to rediscover mount-root delta support.

`websocket` is a live watch-mode control. When `websocket = true`, watch mode
fetches a OneDrive Socket.IO endpoint and establishes an outbound websocket
wake source. The wake source does not replace delta: it only interrupts the
normal wait so the remote observer runs delta sooner. `poll_interval` remains
the fallback poll cadence even when websocket is enabled.

### Pause State

`Drive.IsPaused(now time.Time) bool` is the single source of truth for whether a drive is currently paused. All callers (CLI commands, the multi-drive control plane, drive resolution) use this method instead of checking `Paused`/`PausedUntil` fields directly. Logic: nil/false → not paused; true without expiry → indefinite; true with future expiry → active; true with past expiry → expired (not paused); true with unparseable expiry → indefinite (safe default).

`ResolvedDrive.Paused` is expiry-aware: `buildResolvedDrive` calls `IsPaused(time.Now())`, so `ResolveDrives(includePaused=false)` correctly includes drives with expired timed pauses.

`ClearExpiredPauses(ctx, cfgPath, cfg, now, logger)` is config-level housekeeping: removes stale `paused`/`paused_until` keys from config for drives whose timed pause has expired. Updates both in-memory config and on-disk file. Called by the control-plane reload path before resolving drives, with the watch's context. Both keys of a drive go in one locked write (`ClearDrivePause`, which `resume` uses too), so a stuck holder delays a reload by one bounded wait per expired drive, not two; the wait ends early when the watch stops; when it fails, including with `ErrConfigLocked`, the pause still ends in memory, a Warn names the file that still lists it, and the next reload tries the delete again.

Default sync directories are computed deterministically from the canonical ID + cached metadata using a two-level collision scheme: base name → + display_name → + account ID, which never changes, so a default folder never moves. `chooseDefaultSyncDir()` is the single entry point. The names it is given come from one place, `syncDirNames`, for a drive's own default (`defaultSyncDir`) and for the other drives' collision list (`otherSyncDirs`) alike: the account's org and display names from the catalog, and for a shared drive, which has no account record of its own, its section's `display_name` (what `drive add` writes), so a shared drive with a `display_name` and no `sync_dir` is `~/OneDrive-Shared/<display_name>` both for itself and for the others (`TestDefaultSyncDir_ASharedDriveIsOneFolderForItselfAndForTheOthers`). `EffectiveSyncDir` gives a drive's folder in the one form commands show it: as the config writes it, or as `login` would write the default (`~/...`). Only what opens, locks or checks the folder expands it. The refusal of a configured drive missing from the catalog names the config file the load was given, which `--config` can make any file (`TestLoadValidatedState_TheMissingDriveRefusalNamesTheConfigGiven`).

## Token Resolution

`DriveTokenPath()` determines which OAuth token file a drive uses. Shared and SharePoint drives share their account's primary token. The drive's ID holds the account's ID; only a shared drive needs the catalog read, for the type of its account.

`TokenAccountCanonicalID()` is the authoritative token-owner lookup for
runtime callers that need the owning account identity itself instead of only
the token file path. Both go through `Catalog.OwnerOf` (`account.go`), the one
place that says which account a drive is reached through: a SharePoint
library's is the work or school account of its ID, a shared folder's the
account of its ID the catalog has, and none when the catalog has none
(`TestTokenAccount_OfEveryDriveKind`).

## Account Addresses

Implements: R-3.7.1, R-3.7.2, R-3.7.4, R-3.7.5

An account's email address is the `email` field of its catalog record and of
nothing else. No key, file name, state database, upload session or mount ID
holds it, so a new address is one catalog write: `RecordAccountIdentityCheck`,
or the enrollment write of a sign-in (`recordLogin`), sets the field under the
catalog lock and touches no other file, whether or not a sync is running
(`TestRecordAccountIdentityCheck_ANewAddressChangesTheCatalogRecordAlone`).

- The answer of a sign-in is the account's own only when the account ID made
  from the user OneDrive names (`driveid.AccountID`) is the account's. Another
  user's answer changes no address; the CLI logs a Warn naming the account
  (`IdentityCheck.OtherAccount`,
  `TestRecordAccountIdentityCheck_KeepsTheAddressWithoutTheAccountsOwnAnswer`,
  `TestProbeAccountIdentity_AnotherUsersAnswerIsNotTheAccounts`).
- A drive without a `display_name` of its own shows a name computed from the
  present address each time (`DefaultDisplayName`, `Catalog.AccountLabel`),
  never a stored copy (`TestDriveDisplayName_ShowsTheAddressTheAccountHasNow`).
- Two accounts can have one address. They have two IDs and share nothing on
  disk; only what a person types can be ambiguous, and `Catalog.AccountsWithEmail`
  returns both, so the selector is refused with the IDs that tell them apart
  (R-3.2.7, `TestTwoAccountsAtOneAddress_ShareNothingAndTheAddressNamesNeither`).
- A running `sync --watch` uses the address to read who may write in a shared
  folder, so the command that records a new one asks the watch to reload
  (`recordAccountIdentity`, `notifyDaemonIfRunning`;
  `TestProbeAccountIdentity_ANewAddressIsRecordedForTheSameAccount`).

Commands learn of a new address from the CLI's account identity check, which
is a freshness step and never a precondition (R-6.8.31). The catalog account
record carries when that check is next due (`identity_check_due_at`, RFC 3339
in UTC): `RecordAccountIdentityCheck` writes it in the same write as the
address, 24 hours (`IdentityCheckAnsweredInterval`) after an answered check
and 15 minutes (`IdentityCheckUnansweredInterval`) after one OneDrive did not
answer, and a login records the 24 hours in its own catalog write
(`TestLogin_RecordsTheIdentityCheck`). `CatalogAccount.IdentityCheckDue`
treats a record without the time, an unparsable one and one further ahead
than 24 hours (a clock that went back) as due. The address is a label, so
learning of a new one up to a day late breaks nothing.

### State Databases Of An Account

Config owns the state DB file family, `StateDBFamily` (the `-wal`, `-shm` and
`-journal` sidecars, then the database), beside
`DriveStatePath`/`DriveStatePathForDataDir` and `MountStatePathForDataDir`;
`internal/sync`, `internal/multisync` and the CLI delete stores by it. The record of
a drive's shared folders (`SharedFoldersPath`) is beside the database and not of its
family, so a reset or a rebuild keeps it and only a purge deletes it.
`DiscoverAccountStateDBs` returns the stores of one account: those whose file
name has the account's ID as its whole second field. An account ID holds no
`_`, so a SharePoint site or library that reads like an ID is never taken for
one (`TestStateDBAccountID`). It finds a store by any file of its family and
returns it once, by its database path, whether or not the database file is
there, so a record of shared folders, a log or a journal that outlived its database is retained state
`logout --purge` deletes (`TestLogoutPurge_RemovesALoneSidecarOfTheAccount`).

### Catalog JSON Policy

`catalog.json` is the durable authority for accounts and drives, so nothing in
it is guessed:

- `schema_version` is required
- only the exact supported version is accepted; another is refused before any
  other field is read, naming the file and saying to remove it and run
  `onedrive-go login` for each account
  (`TestLoadCatalog_RejectsAFileItDoesNotKnow`). It costs everybody their
  logins, so the version changes only when an older file cannot be read right,
  or for a new field that must survive a write by an older version
- a field this version does not know is left unread, and the next write leaves
  it out (`TestLoadCatalog_KeepsEveryLoginOfAFileWithFieldsItDoesNotKnow`).
  Only the program writes the file, so such a field is no misspelling a person
  has to be told of (in `config.toml` it is), but a fact another version wrote;
  refusing it would stop every command
- the decoder must reach EOF after the first top-level object, so trailing JSON
  or garbage is rejected
- every account and drive key must be a drive ID as `driveid.NewCanonicalID`
  accepts it, because every lookup goes by one. An account's key that is not
  refuses the whole catalog, with an error naming the file and the record and
  saying to correct or remove that entry, or remove the file and run
  `onedrive-go login` for each account (`checkCanonicalIDs`): the record says
  who is signed in. A drive's record is left out of the loaded catalog instead
  (`passOverDrives`), and the file has it until its next write. It holds only
  the drive's ID on OneDrive, which `drive add` or a sign-in asks for again, and
  no lookup could find it. Version 0.1.278 wrote such records, for a SharePoint
  ID without its site or library, and `drive remove` kept them
  (`TestSync_AnIncompleteDriveIDOf278CostsNoOtherDrive`). `Catalog.PassedOver`
  names them, and each command logs one warning of them
  (`TestMainWithWriters_WarnsOnceOfDriveRecordsPassedOver`). A write that would
  store either kind of key fails and leaves the file as it was. Readers parse a
  record's ID in one place (`parseCatalogID`) and never meet one they would have
  to skip
- a record holds only what nothing else in the file says. Its key is its ID,
  and with it the type of the drive and the account it belongs to; an account's
  own drive is the drive record under the account's key, which alone holds the
  drive's ID on OneDrive
  (`TestAddDrive_LoginRecordsAccountAndPrimaryDrive`)
- every save is a full atomic rewrite of the file
- every read-modify-write (`UpdateCatalog`, `UpdateCatalogForDataDir`, and so
  every catalog writer in the CLI and the running sync) loads, updates and
  saves under the bounded lock on the catalog's directory (see Auto-Creation);
  drive enrollment (`AddDrive`) writes the catalog under the same lock, which
  it holds inside the config lock,
  so a CLI command and a running sync updating the catalog together cannot
  lose either update; reads take no lock, since the atomic rewrite means a
  reader always sees one whole version

Runtime callers do not silently accept future or partially shaped catalog
files. A malformed or unsupported catalog is treated as an actionable local
state error that must be repaired explicitly.

`MountStatePath(mountID)` gives each managed child mount a stable retained-state
DB path independent of configured drive canonical IDs. Configured standalone
drives still use `DriveStatePath(...)`; managed child mounts now own their own
durable store namespace instead of pretending to be synthetic configured drives.
The filename uses a fixed-length SHA-256 digest of the managed mount ID encoded
with raw URL base64 under the `state_mount_*.db` prefix. That keeps every
managed child state filename below common filesystem basename limits while
preserving collision-resistant separation for IDs that differ only by path or
punctuation characters.

Automatic child mount IDs are stable across placeholder rename or move because
they are derived from `(NamespaceID, BindingItemID)`, not from the local
path or the content-root identity. A shortcut can therefore move
inside the parent namespace without losing its retained child mount state DB.
Parent engines own the record of where the shared folders are
([sync-shortcut.md](sync-shortcut.md)); config only derives its path and the child state
DB path.

When multisync releases a managed shortcut child, config provides only the
stable state path, wired once into multisync's child artifact cleanup
executor. The parent snapshot supplies the exact child
mount ID and local-root cleanup scope; multisync must not reconstruct that
scope from parent namespace facts. The control plane owns deleting child-owned
artifacts: the `state_mount_*.db` SQLite file family and upload sessions
tagged with the child mount scope. This purge is guarded by the child-mount ID
shape (`parent|binding:<id>`) so parent drive state is not removed by shortcut
lifecycle cleanup. A child mount has no catalog record: the catalog holds only
canonical drive IDs, which a child mount ID is not.

## Optional Catalog Fields

Catalog-backed account and drive records may omit cached presentation fields
such as display name, org name or remote drive ID.
Missing optional catalog fields are normal input, not exceptional control flow.

Callers branch on the presence of the specific catalog field they need instead
of treating absent optional state as a load failure.

## Validation

Implements: R-4.8.1, R-4.8.2, R-4.8.3, R-6.4.3

Unknown config keys are fatal errors (`unknown.go`). The toml tags of `Config` and `Drive` are the one list of keys, and one function, `decodeTable`, reads both the top of the file and each drive section by it: it sets each field from the key in the key's own letter case and names every other key. The TOML decoder would also take `LOG_LEVEL`, so a file could hold one setting twice and the writers would not find it (`TestLoad_AKeyInAnotherCaseIsUnknown`); a key it names sets nothing, so the lenient load reads the same from such a file every time (`TestLoadLenient_ANameInAnotherLetterCaseSetsNothing`). An unknown table is named once, whatever it holds (`TestLoad_AnUnknownTableIsNamedOnceWhateverItHolds`). There are no delete-threshold keys: the delete-safety hold uses fixed policy (`TestLoadOrDefault_UnknownKey_DeleteSafetyThresholdsAreNotConfiguration`). Per-drive validation checks sync_dir, filter patterns, size parsing, and drive-specific constraints. Global validation checks log level, transfer workers, and safety thresholds. `checkSyncDirsApart()` refuses two drives whose sync directories are one folder or hold one another; `/` holds every other one (`TestValidateDrives_FilesystemRootOverlapsEveryOtherSyncDir`). `checkSyncDirMeetsNoManagedFolder()` refuses a sync directory and the data directory or the configuration directory, resolved the same way, that are the same folder or contain one another: inside a sync folder the client would upload its own sign-ins and sync state; inside the data folder a sync folder would lie among them. Both ask `nestingOf`, which decides by the resolved paths' text, component by component, and, for a folder that exists, also by what it is (`os.SameFile` against each existing folder above the other path, which need not exist yet), so another spelling of a folder on a volume that ignores letter case is still found (`TestValidateDrives_SyncDirSpelledInAnotherCaseStillMeetsTheDataFolder`, `TestValidateDrives_OneFolderInTwoSpellings`, `TestCheckSyncDirsApart_ComparesWhatTheFoldersAre`, `TestNestingOf_ComparesAnExistingFolderWithAPathNotMadeYet`). The message names both paths, says which holds which and what to change; no ignore rule stands in for it (`TestValidateDrives_SyncDirAndManagedFolderHoldingOneAnotherAreRefused`). Config load checks every configured `sync_dir`, and `ValidateResolvedForSync` checks the folder a resolved drive syncs into, so a drive without a `sync_dir` is checked on its default folder (`TestValidateResolvedForSync_DefaultSyncDirHoldingTheDataFolderIsRefused`). Validation runs at both config load and control-plane startup. `LoadValidatedState`, the lenient load of the commands that print config warnings (`status`, `drive list`, `drive search`, `shared`, `drive add` when it adds a shared folder by name, and `logout`), runs the same check on the default folder of each drive that sets no `sync_dir`, computing the default from the catalog it has just validated, and returns what it finds as warnings in the words of the refusal; a configured `sync_dir` is left to validation, so each drive is warned about once (`TestLoadValidatedState_WarnsOnceAboutASyncDirHoldingTheDataFolder`, `TestStatusCommand_WarnsOnceAboutASyncDirHoldingTheDataFolder`).

`validateResolved` and `ValidateResolvedForSync` treat only `os.ErrNotExist` as an acceptable sync-dir stat result. If the local path is unreadable or the filesystem returns another error, validation fails instead of silently accepting a broken path; that failure is `ErrInvalidConfig` when it is about the path itself (`MarkFailedRead`, `TestASyncDirThatCanBeNoFolderIsInvalid`). `localpath.CheckDir` tells a folder from anything else for them and for the start of the drive.

### Validation Tiers [verified]

Implements: R-4.8.4

Two loading paths: strict (`LoadOrDefault`) for data commands, lenient (`LoadOrDefaultLenient`) for informational commands. Both return defaults when the file does not exist.

**Strict path** (default): unknown keys, validation errors and a section whose name is no drive ID are fatal for every drive, and the error names each and says what to do. Used by `sync`, file operations, `drive add`, `drive remove`, `pause` and `resume`.

**Lenient path**: TOML syntax errors remain fatal (can't produce Config). Unknown keys, validation errors, and drive section issues (type mismatches, unknown drive keys) are collected as `ConfigWarning` values. Malformed drive sections are skipped — other drives remain usable. Used by `drive list`, `status`, `shared`.

Both are one read (`readConfig`, `parseConfig`): it returns the config it could make and the list of everything wrong with the file, drive sections first, in the order of their names. The strict load fails with that list, the lenient one shows it as warnings and keeps the drives it can read, so both name the same problems in the same order on every run (`TestLoad_NamesEveryProblemInOrder`). Each drive table is decoded from the document's `toml.Primitive` (`PrimitiveDecode`), so a type error reports the line in `config.toml` where the bad value is (R-4.1.5). Lenient-load warnings go through `LogWarnings(path, …)`, which puts the config path and the problem in the message itself.

A failure matches `ErrInvalidConfig` (`failure_class.go`) when it lasts until
somebody changes something, and is tagged where that is decided: the parse and
the validation of the config, the decoding of the catalog
(`TestACatalogThatWasReadAndRefusedIsInvalid`), the checks of the two against
each other, the drive match and the check of a resolved drive. The tag wraps
the error without changing its text or hiding its chain, and is idempotent. The
CLI exits 78 (EX_CONFIG) on it so a service manager stops restarting a run that
would fail the same way (R-6.6.31).

A failed read says nothing about the content, so it is not tagged and the
service tries again (`TestAFailedReadSaysNothingAboutTheConfig`). Only an answer
about the path itself is, since it lasts until somebody changes it: a denied right
(`TestADeniedReadLastsUntilSomebodyChangesIt`), something else in the place of the
file or folder or on the way to it
(`TestAFolderWhereAFileBelongsLastsUntilSomebodyChangesIt`), a link to itself
(`TestALinkToItselfLastsUntilSomebodyChangesIt`), and a name that no file can have.
`MarkFailedRead` alone judges
this, for the config file and the catalog through `readManagedFileIfExists`, for
a sync folder, and for a saved sign-in where a session or `drive add` loads it.
`internal/tokenfile` has sentinels for a token file that is absent and for one that
was read and holds no login, which need a sign-in; a failed read carries none.

**Sync-specific validation** (`ValidateResolvedForSync`): enforces that the resolved `sync_dir` is set and absolute, and that an existing path is a directory. That validation happens after `buildResolvedDrive` has already applied either the explicit per-drive `sync_dir` or the deterministic runtime default for drives that omit it. Non-existent paths are accepted by validation because engine startup owns root availability and reports a missing root as a per-mount `ErrMountRootUnavailable`. Login and `drive add` own creating sync roots when they enroll or repair drives; one-shot sync, watch startup, dry-run, and reload never create them. The CLI compiles resolved drives into `multisync.StandaloneMountConfig`; malformed per-drive sync settings become mount startup failures instead of aborting the whole selection. File operations do not require an explicit `sync_dir` in config.

## Config Holder

`config.Holder` wraps `*Config` + immutable config path behind an `RWMutex`. The sync command shares one with `multisync.OrchestratorConfig`. On control-socket reload, multisync reloads the config file, uses the CLI-supplied standalone-mount compiler, then one `holder.Update(newCfg)` call atomically updates config for all consumers.

## Runtime Ownership

`config` has one long-lived mutable runtime structure: `Holder`.

- `Holder.mu` guards exactly one field: the current `*Config` snapshot.
- `Holder.path` is immutable after construction and intentionally read without locking.
- Reload callers own goroutine lifetime outside the package. `config` exposes synchronous load/update operations only.
- The package owns no channels or timers. Control-socket request handling lives in the control plane; `config` only provides the atomic snapshot swap. The one wait it performs, the bounded config/catalog lock poll, is synchronous in the caller's goroutine.

## Auto-Creation

`login` creates the config file from a template string with all global settings as commented-out defaults. Drive sections are appended. Subsequent `login` calls add new drive sections without disturbing existing content, and repair an existing drive section that is missing `sync_dir` by writing the deterministic default. Config read-modify-write mutations run under an advisory `flock` on the config directory when that parent directory exists, while config creation paths create the parent directory before taking the same lock; concurrent processes must preserve all successfully appended sections. The lock is taken by polling a non-blocking `flock` every `configLockPollInterval` (50 ms) for at most `configLockTimeout` (10 s), never by a blocking `flock`: a stopped or stuck holder (SIGSTOP, a hung filesystem, a foreign program holding the lock) would otherwise hang every config-writing command, and the watch daemon's reload, for as long as it lived. When the wait runs out the change is not made, and the error wraps `ErrConfigLocked` and names the directory (R-4.4.4). Every config and catalog writer (`AddDrive`, `SetDrivePause`, `ClearDrivePause`, `DeleteDriveSection`, `UpdateCatalog`, `UpdateCatalogForDataDir` and the catalog helpers over it, `AddDrive`, `ClearExpiredPauses`) takes the caller's context, and the wait also ends when it does: an ended context is checked before every attempt and ends the pause between attempts, and the error then wraps the context's error, not `ErrConfigLocked`. The 10 s bound stays for callers whose context lives on. A writer that records what already happened (the sync engine's mark that sign-in is required after a 401) passes a context detached from the run's cancel (`context.WithoutCancel`), so a shutdown does not lose the record; it is still bounded by the timeout. The lock is a `flock` on the directory's descriptor; whether a FUSE or NFS mount refuses it has not been probed on a host with such a mount, so there is no lock-file fallback (a refused lock fails the change with the errno). The catalog takes the same lock on its own directory, the data directory; on macOS that is also the config directory, so there the two are one lock. `flock` locks belong to an open file description and every acquisition opens the directory afresh, so a locked callback must never call another locking function: it would wait on its own caller and fail after the timeout. Every locked callback only reads and rewrites its own file, with one exception: drive enrollment (`AddDrive`, used by login and `drive add`) holds the config lock and, inside it, the catalog lock (`withConfigAndCatalogLocks`), always in that order and as one lock when both files are in one directory (see Persisted Facts And Lifecycle). Nothing takes them in the other order. Enrollment reads account names from the catalog snapshot it read under the lock, never token files.

Removing a drive or logging out an account deletes the relevant drive sections
through `DeleteDriveSection()`, but it does not delete `config.toml` itself.

A config without a drive is `ErrNoDrives` for every command and for `sync`. Its
text names both ways to get a drive, `drive add` and `login`, and guesses
neither from the sign-in files: that one lies there does not say that its
account is signed in (`TestMatchDrive_NoDrives`).

`DiscoverAccountStateDBs` (`discovery.go`) distinguishes a data directory that does not exist yet, which has nothing in
it, from one that cannot be listed, which is reported once at Warn and
returned as an error naming the directory. Callers never read that error as
"no state databases": the CLI account snapshot fails with it.

### Rationale

Decision records: [ADR 0017](../adr/0017-config-flat-toml-text-edits.md), [ADR 0026](../adr/0026-accounts-have-a-permanent-id.md).

- **Flat structure** (no `[filter]` sub-sections): simpler to read/write/manipulate. Drive sections are the only nesting.
- **Text-level writes**: TOML libraries strip comments on round-trip. Users care about their comments.
- **Global defaults with per-drive overrides**: shared defaults keep common policy centralized, while drive sections can still diverge when a specific library or account needs different exclusions.
- **Fatal on unknown keys**: prevents silent misconfiguration from typos.
