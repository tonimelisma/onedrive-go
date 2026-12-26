# Drive Identity

GOVERNS: internal/cli/drive.go, internal/cli/drive_*.go, internal/cli/purge.go, internal/driveid/account_id.go, internal/driveid/canonical.go, internal/driveid/id.go

Implements: R-3.2, R-3.5, R-3.7, R-3.3.12, R-3.3.13, R-6.7.2, R-3.6.4, R-3.6.5, R-6.10.6

## Core Concepts

**Accounts** are what you authenticate with (Microsoft accounts). **Drives** are what you sync. Each drive has a canonical identifier derived from real data — no arbitrary names.

## Ownership Contract

- Owns: Canonical drive-identity formats, parsing/formatting, display-name rules, and CLI drive matching semantics.
- Does Not Own: Config scanning, token resolution, Graph discovery, or sync runtime policy.
- Source of Truth: Canonical IDs derived from authenticated account data plus catalog-backed drive identity; display names are config-owned user-facing labels layered on top of those identities.
- Allowed Side Effects: The leaf `driveid` package is pure. CLI drive commands governed here perform config mutations through the config layer, not through identity types.
- Mutable Runtime Owner: None. Identity values are pure value types and CLI-local state is invocation-scoped.
- Error Boundary: Parsing and matching errors stop at the CLI/config boundary; identity types do not translate transport or filesystem failures.

## Verified By

| Behavior | Evidence |
| --- | --- |
| Canonical drive IDs remain the single typed identity format for personal, business, SharePoint, and shared drives. | `internal/driveid/canonical_test.go`, `internal/driveid/id_test.go` |
| Parse then render is the identity for every accepted drive ID; a SharePoint ID without a site or a library is refused at parse (R-3.2.5). | `TestNewCanonicalID_RendersEveryAcceptedStringUnchanged`, `TestNewCanonicalID_RefusesASharePointIDWithoutItsSiteOrLibrary` |
| An account's ID is the same for every sign-in to it, tells accounts apart, fits a file name and gives nothing away (R-3.2.6). | `TestAccountID_IsTheSameForEverySignInToOneAccount`, `TestAccountID_TellsAccountsApart`, `TestAccountID_FitsNamesAndGivesNothingAway`, `TestAccountID_RefusesWhatNamesNoAccount` |
| CLI drive rendering and matching continue to derive display/match behavior from canonical identity rather than ad hoc strings. | `TestBuildConfiguredDriveEntries_OneDrive_WithSyncDir`, `TestPrintDriveListText_SharedDrive`, `TestDriveListEntry_SharedFieldsJSON` |

## Canonical Drive ID

Format: `personal:accountID`, `business:accountID`, `sharepoint:accountID:site:library` or `shared:accountID:sourceDriveID:sourceItemID`. The account is named by its permanent ID (below). `NewCanonicalID` refuses an ID that lacks a part of its type or has an empty one, so there is no SharePoint drive without a site and a library. Every string the parse accepts renders back unchanged, and the catalog's check of a record key is the parse alone: [config.md](config.md), Catalog JSON Policy, says what happens to a record that fails it (R-3.2.5).

Four drive types:
- `personal:accountID` — one per personal Microsoft account
- `business:accountID` — one per business/work account
- `sharepoint:accountID:site:library` — many per business account (same token)
- `shared:accountID:sourceDriveID:sourceItemID` — explicit standalone shared-folder drives

Rules:
- Constructed from real data: the drive type from the API, the account ID from Graph's user ID
- The account's address comes from the `mail` field with `userPrincipalName` fallback; it is an attribute of the account's catalog record (config.md, Account Addresses) and shown beside the ID, never part of one
- `:` is the separator in display/config form, replaced with `_` in filenames
- Drive type auto-detected from auth endpoint + `driveType` field

Automatic shared-shortcut child mounts are not canonical drives. Their stable
runtime identity is a child `MountID` derived from the parent namespace and
shortcut binding item ID; parent shortcut-root lifecycle is stored in the
parent sync store. Child mounts inherit token ownership from the selected
standalone parent and report through mount identity instead of a synthesized
`shared:` canonical ID.

## Account ID (`driveid.AccountID`)

The permanent ID of an account (R-3.2.6): the first 12 characters of the
lower-case base32 of a SHA-256 over a fixed label, the type of the account's
primary drive and Graph's user ID, normalized like a drive ID because Graph
spells both the same loose way.

- Derived, not random: a sign-in on another computer, after a purge or after a
  lost `catalog.json` gives the same ID, so nothing has to recognize the
  account first.
- A digest, not Graph's ID: file names and log lines get pasted into issues,
  and a personal account's user ID opens its public profile.
- The type is hashed in, so an ID alone names one account, and a
  `shared:accountID:...` ID says whose sign-in reaches the folder.
- It holds only lower-case letters, digits and single inner hyphens
  (`checkAccountID`), so it needs no escaping in a file name, where `_`
  separates it from its neighbors, or in a config section name. An address
  never fits, so none can become part of an ID
  (`TestCanonicalID_RefusesAnAccountThatIsNoID`).

## ID Type (`driveid.ID`)

Normalized API drive identifier. Lowercase, zero-padded to 16 chars (handles Personal driveId truncation where leading zero is dropped); an empty ID and one of zeros alone are the zero value, so IDs compare with `==`. Pure value type — no business logic.

## CanonicalID Type (`driveid.CanonicalID`)

Config-level identifier. Parsed from/to string form. Provides `DriveType()`, `AccountID()` and accessors for the SharePoint site and library and the shared source IDs. Pure identity — no config or business logic imports.

## Shared Item Selectors

The CLI also takes `shared:<account ID>:<remoteDriveID>:<remoteItemID>` as a
selector for shared files and shared folders discovered by the `shared`
command. It is a `driveid.CanonicalID`, and for a folder the very ID the
folder has once it is a drive. Automatic child shortcut mounts use `MountID`,
not `shared:` drive IDs.

Shared folders may flow into `drive add` from either selector form or the
original raw share URL. A URL is resolved to its `shared:` ID before any
config mutation happens. Shared files never become drives and are rejected by
`drive add`.

The selector says which account the item is shared with. `newSharedTarget`
(`shared_target.go`) finds that signed-in account once, when the target is
read, and refuses an `--account` that names another; a link says nothing of an
account, so `sharedLinkAccount` takes `--account` or the only saved login. The
Graph clients and `drive add` use the account the target carries
(`TestSharedTarget_TwoAccountsAtOneAddress`,
`TestSharedTarget_AnUnknownAccountAsksForASignIn`).

## Display Names

A drive is shown by its section's `display_name`, or by a default computed
each time it is shown (`DefaultDisplayName`):
- Personal/business: the account's address
- SharePoint: "site / library"
- Shared: "Shared from {address}"; `drive add` writes the shared folder's own
  name into the section as its `display_name`

`status`, which knows whose account it is, words the default of a personal or
work drive by its owner or organization; a `display_name` comes first there
too (`TestBuildStatusAccountsFromViews_DisplayNameNamesTheDrive`).

Used in CLI output, `--drive` matching, error messages, and logs. Because the
default is never stored, it always shows the present address (R-3.7.2).

## Drive Matching (`--drive`)

Resolution order (`config.MatchDrive`): exact canonical ID → exact display
name, the default one included (case-insensitive) → a part of the ID or of the
display name. So an account's address selects its own drive. An address two
accounts share, like any selector more than one drive matches, selects none
and the error lists their IDs (R-3.2.7,
`TestTwoAccountsAtOneAddress_ShareNothingAndTheAddressNamesNeither`,
`TestMatchDrive_ADisplayNameTwoDrivesHaveSelectsNeither`).

## CLI Drive Command (`drive.go`, `drive_*.go`)

Implements: R-6.2.18, R-3.3.2, R-3.3.3, R-3.3.4, R-3.3.5, R-3.3.6, R-3.3.7, R-3.3.8, R-3.3.9, R-3.3.12, R-3.3.13, R-3.3.14, R-3.6.1, R-3.6.2, R-3.6.3

`drive list`, `drive add`, `drive remove`, `drive search`. `internal/cli/drive.go` owns Cobra wiring and flag parsing; sibling `drive_*.go` files own catalog discovery, shared-target normalization, add/remove workflows, and output rendering. Drive add enrolls the drive through `config.AddDrive`, one transaction that writes the catalog record and then the config section with its sync_dir (and a shared folder's display_name) in one write; a failure leaves config and catalog as they were (a sync directory already created stays, empty), and an existing section that lacks something is completed and reported as completed (`docs/design/config.md`, Persisted Facts And Lifecycle). `drive_add.go` keeps only the token precondition, the shared folder's display-name lookup and the output; it rolls nothing back. It accepts canonical drive IDs, shared selectors, raw shared-folder URLs, and shared-folder name search terms; raw URLs and selectors are normalized to canonical shared drive IDs before config writes. Shared-folder name search uses the same shared-discovery projection as `shared` and the shared-folder portion of `drive list`, and it honors `--account` when present. Drive list annotates available drives with state DB presence (R-3.3.3), supports `--all` to remove the SharePoint site cap (R-3.3.4). Drive remove `--purge` works on unconfigured drives with orphaned state (R-3.3.8) and only purges drive-owned state; account-owned token/profile files remain until logout. A purge removes the config section, tells a running watch, and only then deletes the state DB's whole file family (`purge.go` `deleteStateDB`) under the engine's own locks (`syncengine.LockDriveForOfflineChange`); a store an engine still has open is kept, the command fails naming `drive remove --purge --drive <id>` as the finish, and the drive's catalog record stays until then (cli.md, Control Socket; `TestDriveRemovePurge_KeepsTheStateWhileAnEngineHoldsIt`, `TestDriveRemovePurge_NotifiesTheWatchBeforeDeleting`, `TestDeleteStateDB_RemovesTheWholeFamily`).

`drive list` and `drive search` name every SharePoint source that did not
answer (R-3.3.14). A site whose `SiteDrives` call fails goes into
`sites_unlisted` with the account that asked, the site's display name (its
URL name when it has none) and a reason `sharePointGapReason` chooses from a
closed set by the kind of failure: a sign-in, a read-only window, access
denied, not found, throttled, a server problem, `OneDrive answered HTTP <n>`
for any other status, a timeout, a failed connection, or "the request failed".
No text of the answer (its body, message, code or request id) or of the
request (a URL) reaches the reason. The Debug log lines keep the whole
error; the Warn line of a failed site search, which the default console
level shows, carries the account and the same plain reason, and the whole
error goes to a Debug line beside it
(`TestSharePointDiscovery_AFailedSiteSearchWarnsWithThePlainReason`). A
failed site search goes into `site_search_error` as `<account>: <reason>`, in
`drive list`, which goes on with the drives that need no site search, and in
`drive search` beside another account's results. A `drive search` whose
searches found no result fails on the first search failure and exits 1; with
several business accounts it first prints the note of each failed search and
of each site another account could not list, sorted by account, then site,
but no incomplete-listing note, as it prints no listing. Both commands sort
the gaps by account, then site, print one stderr note per source and one
saying the listing is incomplete, in the form `status` uses for an account
whose live details did not arrive, in text and `--json` mode alike and under
`--quiet`, which keeps them as it keeps warnings, list what did answer, and
exit 0. When no matching site could be listed, `drive search` says so instead
of "No SharePoint sites found". With every source answering the output is as
before, with `sites_unlisted` `[]` and no `site_search_error`. A stop
(Ctrl-C, SIGTERM) during discovery is not a source that did not answer: the
site loops stop asking, nothing is named or printed, and the command ends with
the cancellation, which exits 130. The Debug and Warn log lines stay at their
levels, and the Warn line is not written for a stop
(`TestDriveList_NamesASiteWhoseLibrariesCouldNotBeListed`,
`TestDriveSearch_NamesASiteWhoseLibrariesCouldNotBeListed`,
`TestDriveList_SaysAFailedSiteSearchAndListsTheOtherDrives`,
`TestDriveSearch_NamesAFailedSearchBesideAnotherAccountsResults`,
`TestDriveSearch_FailingStillNamesEverySourceThatDidNotAnswer`,
`TestDriveSearch_NoSiteListedIsNotNoSiteFound`,
`TestDriveListAndSearch_AnUnrecognizedAnswerIsNamedByItsStatusAlone`,
`TestSharePointGapReason_SaysTheKindOfFailureInItsOwnWords`,
`TestDriveListAndSearch_NameASiteWithoutADisplayNameByItsURLName`,
`TestDriveListAndSearch_NameTheUnlistedSitesInOneOrder`,
`TestSortSharePointGaps_OrdersByAccountThenSite`,
`TestDriveListAndSearch_QuietKeepsTheNotes`,
`TestDriveListAndSearch_AStopNamesNoSiteAndEndsWithTheCancellation`,
`TestSharePointDiscovery_AStopIsNoGapAndEndsTheSiteLoop`,
`TestDriveListAndSearch_EverySiteAnsweringPrintsWhatItDidBefore`).

Shared-folder discovery is best-effort live search via
`GET /me/drive/root/search(q='*')` to satisfy `R-3.6.2`. Search hits are only
actionable when they expose both `remoteDriveID` and `remoteItemID`; hits
without those remote identities are logged and skipped rather than converted
into unstable selectors. For actionable hits, the CLI enriches owner metadata
through `GET /drives/{driveId}/items/{itemId}`. If owner identity still
remains unavailable after enrichment, `drive list` keeps the folder visible
with a deterministic display name
`"{folderName-or-'shared item'} (shared {remoteDriveID}:{remoteItemID})"`.
The shared-discovery projection also carries explicit owner-identity status:
`available` when name or email is present, `unavailable_retryable` when the
item is actionable but Graph still omitted owner identity after the enrichment
attempt. `shared` and `drive list` present the retryable gap as plain-language
guidance ("owner unavailable from Microsoft Graph; try again later") instead
of bare `unknown` placeholders or ambiguous omitted fields. JSON output keeps
owner name/email optional, but the owner-identity status field is the
authoritative machine-readable signal for this state.

`internal/cli` owns one shared-discovery pipeline for this slice. `shared`,
the shared-folder portion of `drive list`, and name-based `drive add` all
consume the same normalized actionable-target set plus the same
account-warning projection. Saved-login/auth-required accounts are reported
from the offline account view before any live search is attempted. The
owning account-view snapshot load is also where the best-effort `/me` identity check runs for
this slice, so shared discovery itself only consumes the refreshed catalog and
does not issue a second account-identity probe. Caller-owned account filtering
stays outside the shared-discovery core: `shared` and name-based `drive add`
pass a filtered catalog when `--account` is part of the command contract,
while `drive list` passes the full catalog for a consistent inventory. An
account has one saved login, named by its canonical ID. Search failure for an
otherwise authenticated account becomes caller-level degraded discovery
(`shared_discovery_unavailable`) rather than a fallback to the deprecated API.
If live search returns `unauthorized`, the account moves to
`accounts_requiring_auth` with the sync-auth-rejected reason instead of being
degraded. If live search succeeds but Graph still omits an external or
cross-organization share, the CLI reports that as a platform limitation
instead of claiming the share is categorically undiscoverable.

Exact shared selectors do not rediscover themselves through search. `drive add
shared:<account ID>:<driveId>:<itemId>` resolves display naming from the
authoritative `GET /drives/{driveId}/items/{itemId}` response so shared-target
bootstrap stays independent of live discovery quality.

Shared-drive add resolves the signed-in account the folder is shared with and
its display name (from the search result, or from the item that said the target
is a folder: one Graph request answers both, `TestDriveAdd_SharedTargetFolderAddsCanonicalSharedDrive`) before it calls `config.AddDrive`, which
writes the catalog record and the section in the same transaction. A config write that fails puts back the catalog bytes the
transaction read, so a pre-existing catalog record from an earlier session
survives a failed add (`TestAddSharedDrive_ConfigWriteFailurePreservesPreExistingCatalogDrive`).

`drive reset-sync-state` (`drive_reset_sync_state.go`) and `drive rebind-root`
(`drive_rebind_root.go`) change a drive's store with no engine running: the
store is described in [sync-store.md](sync-store.md), the recorded root in
[data-model.md](data-model.md), `observation_state`, and the lock and the
next run's use of both in [sync-engine.md](sync-engine.md).

`drive forget-mount <path>` (`drive_forget_mount.go`) follows `drive
rebind-root`'s pattern: it resolves one `--drive`, refuses while a sync owner
holds it, shows what it accepts and asks for a typed FORGET (or `--yes`), and
runs its change under the engine's own locks (`changeDriveStateUnderLock`),
with `--json` output. It forgets one recorded mount point, and only one whose
folder is a plain folder of the sync folder's own disk that holds files, the
whole-tree-restore case `status` would otherwise report as "Disk not mounted"
for ever; a missing or empty folder (a disk that is not mounted) or one still
on another device is refused, because forgetting its record would let the
next sync delete the disk's content on OneDrive or cross the disk unseen
(R-6.2.18, cli.md Verified By).

## Logging

`driveid` and `sharelink` are deterministic and log nothing; the drive commands
log how a selector was read, how many shared folders a name matched, what the
listing and the searches found, and the outcome of each add, remove, rebind,
reset and forgotten mount. `sharelink.Redact` owns how a sharing link is
written to a log: its host, never its path or query, which grant access.

## Design Constraints

- `driveid` stays pure value logic. Runtime drive-ID resolution is config-owned:
  shared drives recover the source drive ID from the canonical shared selector,
  while personal/business/SharePoint drives use catalog-backed drive identity
  managed by the config layer rather than token-file side metadata.
- SharePoint document libraries have their OWN drive_id, different from the business account's primary drive. Its canonical ID
  names it by its site's URL name and its own name only, so `drive add` looks the
  drive ID up (`findSharePointLibrary`: the sites at `/sites/{name}` and
  `/teams/{name}`, which are read by path, and what the site search adds, for a
  site below another one; then the libraries of the sites of exactly that name, told apart by their
  drive IDs, `TestDriveAdd_ASiteInTwoSpellingsHasOneLibrary`) and `AddDrive` records it with the drive. A record that has
  it is not asked for again
  (`TestDriveAdd_RecordsTheDriveIDOfASharePointLibrary`,
  `TestDriveAdd_FindsALibraryWhoseSiteTheSearchDoesNotGive`,
  `TestDriveAdd_AddsNoSharePointLibraryItCannotTell`).
- A drive whose record holds no drive ID cannot be opened
  (`driveops.UnknownDriveError`). The error names the drive and the one command
  that records the ID: `login` for an account's own drive, `drive add` with the
  library's ID for a library
  (`TestUnknownDriveError_NamesTheDriveAndTheCommandThatSetsItUp`).

### Rationale

Decision records: [ADR 0018](../adr/0018-driveid-leaf-and-config-owned-resolution.md), [ADR 0026](../adr/0026-accounts-have-a-permanent-id.md).

- **`driveid` is a leaf package** (stdlib only): parsing, construction, formatting. No business logic, no config imports.
- **Token resolution in `config`**, not `driveid`: the type of the account a shared drive is reached through, and so its token file, is in the catalog — that's business logic.
- **Display names replace aliases**: one field, one purpose. The account's address is the default for personal/business.
- **Per-drive filter scoping** (DP-8): different drives have fundamentally different content. Global defaults create confusing inheritance.
