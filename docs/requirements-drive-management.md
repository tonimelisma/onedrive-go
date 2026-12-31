# R-3 Drive Management

Authentication, account management, drive types, and shared drive support.

## R-3.1 Authentication [verified]

- R-3.1.1: When the user runs `login`, the system shall authenticate via device code flow (default). [verified]
- R-3.1.2: When `--browser` is passed, the system shall use PKCE authorization code flow with localhost callback, and print the sign-in address whether or not the browser opens. [verified]
- R-3.1.3: When the user runs `logout`, the system shall remove the authentication token and configured drive sections while preserving retained state databases and the managed catalog inventory for that account, and shall trigger a config reload when a watch daemon is running, also when only the token was removed. [verified]
- R-3.1.4: When `--purge` is passed with logout, the system shall also delete retained state databases and remove the purged account and owned drives from the managed catalog. `--purge` shall work after a prior non-purge logout. Logout shall tell a running watch after removing the drives' config sections, and a purge shall delete each state database only then, keeping one a sync still has open and naming the rerun that finishes. [verified]
- R-3.1.5: When the user runs `status`, the system shall display all known accounts, including accounts with zero configured drives. Each account card shall include account identity when known, configured-drive status rows, and a sign-in-required reason/action only when authentication needs attention. Healthy account authentication state shall be omitted. Status live overlay shall use `/me` only for account display/sign-in proof and shall not enumerate `/me/drives` into the output. [verified]
- R-3.1.6: When `--json` is passed to `status`, the system shall output structured JSON account cards using `accounts[].drives`, nested `shared_folders`, optional `sign_in_required`, optional configured-drive `storage`, and an overall summary with `total_drives` plus `total_shared_folders` when nonzero. By default it shall not expose `user_id`, `auth_state: ready`, `live_drives`, canonical IDs, mount IDs, namespace IDs, projection kinds, or remote drive IDs. `--verbose` and `--debug` add `state_debug_detail` to a drive or shared folder that has one: the raw cause of its state, as the text output shows it with these flags, which can name a drive by its ID. Every drive and nested shared-folder row shall carry `mount_ref`: a stable, opaque per-mount reference that identifies one mount across runs and between sibling rows without revealing any of the identifiers above. [verified]
- R-3.1.7: When `logout` runs without `--account`, account auto-selection shall use the durable validated account view rather than only configured drives. Plain `logout` shall auto-select only when exactly one known account has a usable saved login. When multiple accounts have usable saved logins, `--account` is required. When no known account has a usable saved login, plain `logout` shall not auto-select an account. [verified]
- R-3.1.8: Degraded discovery is a command-local overlay, not a durable account state. It shall not be persisted to config, catalog inventory, or state DBs, and it shall clear automatically on a later successful discovery command. [verified]

## R-3.2 Drive Types [verified]

The system shall support all four drive types:

- R-3.2.1: OneDrive Personal (consumer Microsoft accounts). [verified]
- R-3.2.2: OneDrive Business (Microsoft 365 / Azure AD work accounts). [verified]
- R-3.2.3: SharePoint Document Libraries (via `drive add`, which asks OneDrive for the library's drive ID and records it: the site is read by its path under `/sites/` or `/teams/`, and one elsewhere is found as far as the site search gives it; a library it cannot find, whose site it cannot list, or that shares its site's and its own name with another is not added, with an error that says so). [verified]
- R-3.2.4: Shared Folders (folders shared by other users, synced as separate drives). [verified]
- R-3.2.5: A drive ID is accepted only as onedrive-go writes it: every accepted spelling renders back unchanged, and a SharePoint ID that lacks a site or library or has an empty one (`sharepoint:7qk2m5vxj3wd:site`, `sharepoint:7qk2m5vxj3wd::Docs`, a trailing colon) is refused with an error that names it on the command line, as a `config.toml` section, where the error says to correct, complete or remove the section, and as an account's record in the catalog. A drive's record under such an ID is passed over with one warning per command, and no other drive or sign-in is affected by it. [verified]
- R-3.2.6: An account has a permanent ID, twelve lower-case letters and digits derived from the user ID Microsoft Graph gives the account and the type of its primary drive: every sign-in to the account gives the same ID, on every computer and after a purge, no two accounts share one, and it reveals neither the user ID nor the address. [verified]
- R-3.2.7: The account's permanent ID, never its address, shall be what drive IDs, `config.toml` sections, sign-in files, state databases, upload sessions and mount IDs name it by, so two accounts at one address share nothing. A new `config.toml` section shall carry the address as a comment for the reader, and a section named by an address shall be refused saying where the IDs are shown. An address, given to `--account` or `--drive`, shall name its account while one account has it; an address two accounts have shall be refused with the IDs that tell them apart, naming neither. [verified]

## R-3.3 Drive Management Commands [verified]

- R-3.3.1: When the user runs `login`, the system shall auto-add the account's
  primary drive to the configuration: `personal:<accountID>` for consumer Microsoft
  accounts, `business:<accountID>` for work/school accounts. Re-login shall refresh
  the token and metadata without duplicating the drive section, and complete a
  drive section that is configured but not fully set up, reporting it as
  completed. Login shall validate that the resolved sync directory is absolute
  and materialize it before reporting success. If saving the token or
  enrolling the drive fails, login shall leave the config and the drive
  inventory as enrollment found them (a sync directory it already created
  stays, empty) and restore the previous token (or remove the new one when
  there was none). Login shall request a control-socket
  reload when a watch daemon is running.
  [verified]
- R-3.3.2: When the user runs `drive list`, the system shall show two drive sections plus account-level warnings when needed. Section 1 ("Configured drives") shall list every drive in config with display name, sync directory (the default it syncs into when the section sets none, in the `~/...` form `login` would write), operational state (ready or paused), and auth status. Section 2 ("Available drives") shall list all not-yet-added drives discovered from authenticated accounts — personal and business drives, SharePoint document libraries (business accounts only, capped at 10 sites), and shared folders (all account types). Drives already in config shall not appear in the available section. If account discovery cannot proceed because authentication is required, the command shall surface that as an account-level warning instead of silently omitting the account, with the reason `status` gives for the same failure: an expired login reads as expired, not as rejected. Two accounts at one address each keep their own warnings. If `/me/drives` is temporarily unavailable after exhausting its transient retry budget, the command shall keep the account visible under `accounts_degraded`, fall back to `/me/drive` for the primary personal/business drive when possible, and continue independent shared-folder and SharePoint discovery. [verified]
- R-3.3.3: Available drives in `drive list` that retain a state database from a
  previous configuration shall be marked as such, indicating they can be
  re-added without a full re-sync or purged with `drive remove --purge`.
  [verified]
- R-3.3.4: When `--all` is passed to `drive list`, the system shall remove the
  SharePoint site discovery cap and show all discoverable drives. [verified]
- R-3.3.5: When the user runs `drive add <canonical-id>`, the system shall add
  the specified drive to the configuration, provided a valid token exists for
  the account. This works for any drive type: personal, business, SharePoint,
  or shared — including re-adding a default drive previously removed via
  `drive remove`. If the drive is already configured, the system shall report
  it as such without creating a duplicate. A drive that is configured but not
  fully set up (a section without `sync_dir`, a shared folder's
  `display_name`, its inventory record or its sync directory, as a section
  written by hand or by an earlier version of the client can be) shall be
  completed and reported as completed, in text and in
  `--json`. Drive add shall materialize the configured sync directory only after
  validating that the resolved path is absolute. If any step fails, drive add
  shall leave the config and the drive inventory unchanged; a sync directory it
  already created stays, empty. A process stopped part way leaves at most an
  empty sync directory and an inventory record without a section, which
  running the command again completes. Drive add
  shall request a control-socket reload when a watch daemon is running.
  [verified]
- R-3.3.6: When a search term without `:` is passed to `drive add`, the system
  shall match against shared folder names using case-insensitive substring
  search across the authenticated shared-discovery account set, honoring
  `--account` when present. A single match auto-adds the drive. Multiple
  matches display a numbered list with canonical IDs. Zero matches return an
  error that still suggests `drive list`, while also surfacing any
  auth-required or degraded accounts that prevented shared discovery from being
  complete. [verified]
- R-3.3.7: When the user runs `drive remove --drive <id>`, the system shall
  remove only the drive's config section. The account token is preserved (the
  account remains logged in), the state database is preserved (so a future
  `drive add` avoids a full re-sync), and the sync directory is preserved (the
  user's files remain on disk). After removal, the drive appears as "available"
  in `drive list` and can be re-added with `drive add`. Removing the final
  configured drive leaves `config.toml` in place with zero drive sections. When
  a watch daemon is running, removal requests a control-socket reload so the
  live runner set drops the drive without restarting the daemon process.
  [verified]
- R-3.3.8: When `--purge` is passed to `drive remove`, the system shall also
  delete the state database. This works both for configured drives (removing
  config section and state database) and for available drives that retain a
  state database from a previous removal (deleting only the state database).
  The account token and sync directory are always preserved; the catalog
  record of a SharePoint library or shared folder is removed, that of an
  account's own drive stays. The
  state database is deleted, with its whole file family, only after the config
  section is removed and a running watch was told; one a sync still has open
  is kept, and the command fails naming the rerun that finishes.
  [verified]
- R-3.3.9: When the user runs `drive search <term>`, the system shall search SharePoint sites by name across all business accounts, returning up to 50 matching sites with their document libraries and canonical IDs. When `--account` is passed, the search is restricted to that business account. Business accounts that cannot be searched because authentication is required shall be reported as account-level auth-required results instead of being silently skipped. [verified]
- R-3.3.10: When `--json` is passed, `drive list` shall output structured JSON with `configured`, `available` and `accounts_requiring_auth` arrays, and an `accounts_degraded` array that is left out when it is empty. Configured drive entries shall include auth status when authentication is required. [verified]
- R-3.3.11: When `--json` is passed, `drive search` shall output structured JSON with `results` and `accounts_requiring_auth` arrays. [verified]
- R-3.3.12: When the user runs `drive add shared:<accountID>:<remoteDriveID>:<remoteItemID>` and the selector resolves to a shared file instead of a shared folder, the system shall reject it with guidance to use direct file commands (`stat`, `get`, `put`) instead of configuring it as a drive. [verified]
- R-3.3.13: When the user runs `drive add <raw-share-url>` and the URL resolves to a shared folder, the system shall normalize that link to the canonical shared drive ID and configure the shared folder as a drive without depending on search or `sharedWithMe` discovery. Shared-file links shall continue to be rejected with the direct file-command guidance. [verified]
- R-3.3.14: `drive list` and `drive search` shall not read as complete when a SharePoint source did not answer. Each site whose document libraries could not be listed shall be named with its account and the failure's reason, in plain words that carry nothing of OneDrive's answer, on stderr and in `--json` (`sites_unlisted`, `[]` when every site answered), and stderr shall say that the listing is incomplete, under `--quiet` too; a failed site search shall be said the same way (`site_search_error`, left out when every search answered) in `drive list`, and in `drive search` beside another account's results. What did answer is still listed, and the command exits 0, as `status` does when an account's live details did not all arrive. A stop is not a source that did not answer: the command names none and ends with the cancellation. [verified]

## R-3.4 Multi-Account [verified]

- R-3.4.1: A single config file shall hold multiple drive sections. [verified]
- R-3.4.2: A single `sync --watch` process shall sync all non-paused drives simultaneously. With every selected drive paused it shall start, report the paused state (console and service status) and idle until a drive is resumed, a timed pause expires or it is stopped, rather than exit, and a reload that pauses the last running drive shall report the same; a one-shot `sync` with every selected drive paused refuses with a message naming `resume`. [verified]
- R-3.4.3: SharePoint drives shall share the business account's OAuth token. [verified]

## R-3.5 Drive Selection [verified]

- R-3.5.1: When `--drive` is passed, the system shall match by canonical ID, display name, or substring. A display name or substring that more than one configured drive has shall be refused with the IDs it matches, selecting none; `drive remove` and `drive reset-sync-state` take no substring. [verified]
- R-3.5.2: When `--account` is passed on auth commands, the system shall select by address, or by an account's ID (`personal:<accountID>`, `business:<accountID>`). A personal and a work or school account can share an address; each shall then have its own `status` row and its own `drive list` sign-in entry, and `logout`, `status --account`, `drive search --account`, `shared --account` and the shared-folder search of `drive add --account` shall refuse the shared address with a message that names the two account IDs to use instead, deleting, showing and searching nothing; given an account ID, `status` shall show that account's row and drives alone and `drive search`, `shared` and `drive add` shall search with that account alone. `logout --account <account ID>` shall delete only that account's saved login, drive sections and (with `--purge`) state databases and catalog records, also when this device does not know that account. A shared item named by a `shared:` selector or a share URL shall be opened with a signed-in account: a selector with the account its ID names, an `--account` that names another being refused, and a share URL with the account `--account` names, or without it the only account signed in. [verified]
- R-3.5.3: `--drive` shall be repeatable for sync/status to select multiple drives. [verified]

## R-3.6 Shared Drive Discovery [verified]

- R-3.6.1: When the user runs `drive list`, the system shall show available shared folders. [verified]
- R-3.6.2: The system shall use non-deprecated search API for shared item discovery (SharedWithMe deprecated Nov 2026). [verified]
- R-3.6.3: When adding or listing a shared drive, the system shall derive a display name from the sharer's identity when available, and shall fall back to a deterministic remote-identity name when owner identity remains unavailable after enrichment. Shared-folder presentation shall explain that the owner identity is unavailable from Microsoft Graph and that retrying later may recover it. [verified]
- R-3.6.4: When discovering shared items via the Search API, the system shall enrich actionable results by making secondary `GET /drives/{driveId}/items/{itemId}` calls to retrieve fuller identity data. Actionable shared items shall remain visible even when enrichment still cannot recover owner identity. In that case the CLI shall surface an explicit item-level owner-identity status rather than relying on omitted fields or bare `unknown` placeholders. [verified]
- R-3.6.5: Shared-drive discovery shall use best-effort live search only. If live search fails for an otherwise authenticated account, the CLI shall surface that account under degraded discovery instead of silently omitting it. If live search returns `unauthorized`, the CLI shall surface that account under `accounts_requiring_auth` with the sync-auth-rejected reason rather than degrading it. If live search succeeds but Microsoft Graph still omits an external or cross-organization shared folder, the CLI shall explain the platform limitation clearly and point the user at discovery commands that show what the API actually exposed. [verified]
- R-3.6.6: When the user runs `shared`, the system shall list files and folders shared with the authenticated account set, using generated `shared:<accountID>:<remoteDriveID>:<remoteItemID>` selectors as actionable targets because Graph discovery does not reliably expose the original inbound share URL. Accounts that cannot be queried because authentication is required, including live search returning `unauthorized`, shall be reported instead of being silently omitted. [verified]
- R-3.6.7: When `--json` is passed to `shared`, the system shall output structured JSON with `items`, `accounts_requiring_auth`, and `accounts_degraded`. Each item shall include the shared selector plus the discovered shared item metadata needed for follow-on commands, including an explicit owner-identity availability status for shared-owner enrichment results. [verified]

## R-3.7 Account Addresses [verified]

- R-3.7.1: The system shall keep an account's address as one attribute of its catalog record, beside the user ID Microsoft Graph gives the account. [verified]
- R-3.7.2: When OneDrive reports a new address for an account, the system shall record it in one write of the catalog and rename and move nothing, also while a sync has the account's state open. The default name of a drive shall show the present address; a name the user gave shall stay. [verified]
- R-3.7.4: When a saved sign-in answers as another user than its account's, the system shall keep the account's address and log a warning naming the account. [verified]
- R-3.7.5: A running `sync --watch` shall be told at once of a new address. No sync, a single one included, shall start for an account the catalog no longer holds, nor for a folder shared with it. [verified]

## R-3.8 Migration [future]

- R-3.8.1: When the user runs `migrate`, the system shall auto-detect abraunegg/onedrive or rclone configs. [future]
- R-3.8.2: The system shall convert filter rules and sync settings to equivalent config. [future]
- R-3.8.3: The system shall NOT migrate auth tokens (different OAuth app ID; re-auth required). [future]
