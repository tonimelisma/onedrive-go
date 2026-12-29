# Graph API Quirks

Known bugs, inconsistencies, and undocumented behaviors in the Microsoft Graph API discovered through this project and the abraunegg/onedrive community. These are observations that cannot be found in official documentation.

## DriveId Inconsistencies

### DriveId Truncation (Personal Accounts)

Personal account driveIds are 16 hexadecimal characters. The API intermittently drops leading zeros, returning 15-character values. Example: `0123456789abcd03` (correct) → `24470056f5c3e43` (truncated). This occurs in delta responses, shared folder parent references, and folder creation responses. The bug is documented in [onedrive-api-docs#1890](https://github.com/OneDrive/onedrive-api-docs/issues/1890) but remains unfixed.

Without normalization, this causes FOREIGN KEY constraint failures, assertion crashes, and database consistency errors that cascade into infinite resync loops.

### DriveId Casing Inconsistency

The same driveId is returned as uppercase in some contexts and lowercase in others (e.g., `0123456789abcd04` vs `0123456789ABCD04`). This occurs across delta responses, folder creation responses, and item ID prefixes. Affects primarily Personal accounts but can occur on any account type.

Item IDs: [onedrive-api-docs#1902](https://github.com/OneDrive/onedrive-api-docs/issues/1902) reports that on Personal drives, since June 2025, `id`, `parentReference.driveId` and `item.id` come back in different letter case for one drive, `/delta` among the endpoints. This project has not recorded it: every Personal item ID in [live-incidents.md](live-incidents.md) and in this file has its drive ID in uppercase, whatever the answer (upload, copy, delta, shared discovery), and there is no pair of answers that spell one item in two ways. Which answers differ is therefore not known. The same records show OneDrive taking item IDs in that uppercase form in requests, beside the lowercase drive ID in the route. Whether it takes the lowercase form is not known.

### Normalization Requirement

Every driveId from any API response must be lowercased and zero-padded to 16 characters before storage or comparison. This is enforced by the `driveid.ID` type at construction time.

The drive ID at the front of an item ID is uppercased where an answer is read (`itemID` in `internal/graph/items.go`), so an ID goes back to OneDrive in the form it is known to take. It is not padded. An item ID whose drive ID lacks its leading zero is reported for a shared folder ([abraunegg/onedrive#3136](https://github.com/abraunegg/onedrive/issues/3136)), but not that the same item also comes with the zero, so a padded ID might name nothing. What follows the `!`, and the IDs of Business drives, stay as they are.

## Hash and Content Integrity

### Bogus Hashes on Deleted Items

Delta responses include QuickXorHash, SHA1, or SHA256 hashes on items marked as deleted. These hashes are stale (from the item's last live state) or entirely bogus. Nobody reads the hash of a deleted item: the sync store takes only its ID from such a report (`treeWindow.remove`, R-6.7.7).

### A Deletion Need Not Say What Was Deleted

On a Personal drive the change list gives a deleted item its `folder` or `file` field, and
no name: the nightly of 2026-12-28 saw it for a folder and a file that were there before
the change list's position and for a pair made after it. Every nightly logs it again
(`TestE2E_Delta_FieldsOfDeletedItems`, `e2e/deleted_item_fields_full_e2e_test.go`). A
Personal drive has also reported a deletion without a name or a parent (R-2.4.17), with its
other fields not recorded, and work drives were not looked at, so sync does not count on the
kind being there.

The kind matters for a folder that nobody here saw: a friend makes a folder, moves a synced
file into it and deletes it between two polls. The change list names the folder alone, and
only a full listing shows that the file went too. So a deletion of what is not known to be a
file, by its report or because it was seen here, brings the next full listing forward
(R-2.17.2, [sync-observation.md](../design/sync-observation.md)). An answer without either
field is decoded as one that does not say (`Item.TypeFacetMissing`).

### Deletion Ordering Within A Delta Batch

A delta batch can contain a deletion and a creation at the same parent, from a
rename-then-recreate, in either order. Items are kept by ID, so a creation
never meets the item it replaces; the sync store applies a whole window's live
items first and its deletions last, so that what moved out of a deleted folder
stays (R-6.7.1, [sync-store.md](../design/sync-store.md)).

This is a per-parent partition, not a sort. A sort needs a comparator that
calls items with different parents equal, and that is not a valid ordering: a
delete and a create at parent P are ordered with respect to each other, yet
each compares equal to an unrelated item at parent Q, so transitivity fails.
A stable sort given such a comparator silently does nothing whenever another
parent's item sits between the two -- which, in a batch spanning folders, is
the normal case rather than the exception.

### Remote Hashes Are Not Guaranteed To Share The Local Algorithm

OneDrive can describe a file with quickXor, SHA-256 or SHA-1 digests. Local
files are always hashed with QuickXorHash, so it is the only one the client
reads: a file with SHA digests alone has no hash to compare, and its size is
the evidence. Both live test accounts are OneDrive Personal, where change lists
carry quickXorHash (28 characters of base64).

### Files Without Any Hash

Some Business/SharePoint files have no hash values at all. Microsoft confirmed this is a known issue: for enumeration/delta scenarios, hash generation may be "too expensive" for certain files. Zero-byte files consistently have no hash.

Runtime policy:
- the Graph boundary preserves the file's size, mtime, and eTag even when every hash field is empty
- the synced state persists that metadata per side instead of collapsing it into one shared file record
- remote equality falls back to `size + mtime + eTag` only when both remote-side hashes are absent
- local equality falls back to `size + mtime` only when both local-side hashes are absent
- missing hashes are never equality by themselves; unknown metadata stays conservative

### iOS HEIC File Metadata Mismatch

`.heic` files uploaded from iOS via the OneDrive app have metadata (size, hash) that doesn't match the actual download content. The API reports the original file size but serves a post-processed (smaller) version. Example: API reports 3,039,814 bytes, actual download is 682,474 bytes. Filed as [onedrive-api-docs#1723](https://github.com/OneDrive/onedrive-api-docs/issues/1723), unresolved.

Runtime policy: accept the download rather than failing validation, so the
sync loop does not thrash. Because the server serves the same processed bytes
on every request, a `.heic` whose size and hash both disagree with the
metadata is accepted on the first download (no hash retries), and the known
mismatch is logged at Debug as an owned OneDrive/iOS metadata bug rather than
as a per-photo warning.

### SharePoint File Enrichment

SharePoint injects metadata into uploaded files, changing the hash and size post-upload. This can cause infinite upload/download loops if upload validation compares against the original local file. Filed as [onedrive-api-docs#935](https://github.com/OneDrive/onedrive-api-docs/issues/935).

### Upload Plus Mtime PATCH Creates Double Versions (Personal and Business)

Uploading a file and then PATCHing its `fileSystemInfo` (to preserve local timestamps) creates two versions, doubling storage consumption. This was documented for Business/SharePoint; live probe 7 (2026-10-25) showed a simple upload plus PATCH makes 2 versions on Personal too, and live probe L-01 showed a session carrying `fileSystemInfo` makes 1. The fix is to include `fileSystemInfo` in the upload session creation request, setting timestamps atomically with the content. Modified file re-uploads still create an extra version (unfixed API bug, [onedrive-api-docs#877](https://github.com/OneDrive/onedrive-api-docs/issues/877)).

Runtime policy: every non-empty upload goes through an upload session whose
creation carries `fileSystemInfo` (the same request count as PUT plus PATCH);
only zero-byte files, which a session cannot carry, are PUT and then PATCHed.
The client accepts the remaining modified
re-upload extra version as a server bug, and relies on per-side hashes
to prevent re-upload/download loops instead of attempting version-history
cleanup workarounds.

### Simple Upload Cannot Set Metadata

Simple upload (PUT `/content`) sends raw binary — there's no way to include `fileSystemInfo` in the same request, so the file gets the server receipt timestamp. The client now uses it only for zero-byte files, followed by a PATCH to `UpdateFileSystemInfo`. When that PATCH keeps failing, the content has still landed: the graph boundary returns the uploaded item with `MtimeNotAppliedError` and callers record the upload instead of re-sending it.

That immediate follow-on PATCH can itself briefly race the new item's
item-by-ID visibility and return `404 itemNotFound` even though the upload
response already returned a concrete item ID. Runtime policy: the graph
boundary owns a short exact retry for the post-simple-upload mtime PATCH only;
the rest of the system still treats simple-upload finalization as one outcome.

### A Rename Resets The Modification Time (Personal, Probed)

Live probe L-09: a PATCH that changes an item's `name` sets both the top-level
`lastModifiedDateTime` and `fileSystemInfo.lastModifiedDateTime` to the time of
the rename; `createdDateTime` is unchanged. A move to another parent did not
change it again, and renaming a parent folder leaves its children's times
alone (their eTag changes, their cTag does not). A PATCH that carries `name`
(or `parentReference`) together with `fileSystemInfo` keeps the sent time.

Runtime policy: every move or rename the client makes carries the item's
current modification time in the same PATCH (`graph.MoveOptions.KeepModified`,
`MoveItem`'s `keepModified`). The sync executor takes it from the live item its
move preflight already read; `mv` from the resolved source, and `--force` from
the destination it sets aside and may restore (R-2.17.5, R-1.7.4). A
rename made in the OneDrive web UI still resets the time; the hash is unchanged,
so the comparison treats it as a metadata-only change, not new content.

## Delta Response Quirks

## Socket.IO Watch Endpoint Shape

### Graph Returns A Pre-Auth Notification URL, Not A Ready-To-Dial WebSocket URL

`GET /drives/{driveID}/root/subscriptions/socketIo` returns a sensitive
pre-authenticated `notificationUrl`. The client cannot dial that value as-is.
Runtime policy:

- treat `notificationUrl` as sensitive credential material and redact it from logs/errors
- transform it to `/socket.io/?EIO=4&transport=websocket` on the same host/query before dialing
- preserve Graph-supplied query parameters during that transform

### Engine.IO Open Precedes Namespace Join

After the websocket connect succeeds, the server first sends an Engine.IO open
packet (`0{...}` with a Socket.IO session ID). Only after receiving that open
packet should the client send Socket.IO namespace connect frames (`40` and
`40/notifications`).

### Ping/Pong Is Transport Liveness Only

Engine.IO ping (`2`) and pong (`3`) frames are transport keepalive, not change
data. Missing or malformed ping/pong handling drops the session but must not
mutate delta-token state.

### `notification` Events Are Wake Signals Only

Socket.IO `notification` events do not carry authoritative remote item state.
They are only a low-latency wakeup telling the client to run the ordinary
delta pipeline. The delta feed remains the sole source of remote truth.

### Socket.IO Notification Latency Is Variable

Live `e2e_full` coverage on April 5, 2026 showed that a websocket watch
session can connect immediately and still receive the first
`42/notifications,["notification", ...]` packet tens of seconds after the
remote mutation. In the same account and drive, captured successful runs
delivered the first notification roughly 19s, 32s, and 36s after the socket
handshake. Another run kept the session connected but produced no notification
within a 45s test window before the test aborted.

Runtime policy:
- treat Socket.IO as a low-latency wake path, not a hard real-time guarantee
- keep ordinary delta polling as the authoritative fallback
- full E2E websocket tests should allow a wider notification window and assert
  the end-to-end file arrival stays well below the 5-minute polling fallback,
  rather than assuming every notification arrives inside 45s
- full E2E websocket tests should seed the watched subtree before daemon
  startup, then time websocket-specific mutations only against that already
  materialized subtree instead of coupling the assertion to fresh parent
  creation plus immediate delta visibility

### Deletion/Creation Ordering

When a file is renamed and a new file is created with the old name, the delta response may list the creation before the deletion. See Deletion Ordering Within A Delta Batch.

### Duplicate Items in Single Batch

The same item can appear multiple times in a single delta response page or across pages. The last occurrence of an item ID holds. The Graph client hands every report on; `treeWindow.apply` and `itemConverter.isShortcut` go by the last word over the whole window (R-6.7.10).

### Item Names Are Not URL-Encoded

Item names come back literally. A live probe on Personal (2026-10-25) created `a%20b.txt`, `test%46.txt`, `x%2Fy.txt`, `plus+sign.txt` and `pct%.txt`; the create response, `GET` by ID, `/children` and `/delta` all returned the literal names. No response URL-encodes names, so decoding them would rename `a%20b.txt` to `a b.txt` after one round trip and turn `x%2Fy` into a subfolder. Names are opaque (R-6.7.8). `parentReference.path` is not encoded either (L-32).

Upgrade note: a name with a literal `%XX` sequence that an earlier build decoded on the way down (a folder `a%20b` that became `a b` locally) is renamed back to its real name, `a%20b`, on the first full enumeration after the upgrade.

### OneNote Package Items

Items with a `package` facet (`type: "oneNote"`) have no `file` or `folder`
facet. Database schemas expecting every item to have a type will fail. Current
product boundary: Graph normalization keeps package items as provider truth for
direct file operations. Sync records a package and what is in it, and leaves
both alone. Items in a package name it as their parent, so `Item.HoldsItems` in
`internal/graph` counts it with the folders.

The Personal Vault is a folder whose `specialFolder.name` is `vault`. The answer
about an item in a vault or a notebook says only which folder it is in; what that
folder is takes a read of the folder. Sync takes it that an item moved into one
keeps its ID, so that a request by ID reaches it there; no live probe has shown
whether one moved into the vault does. `Item.SpecialKind` is the one place that tells a
vault, a package and a bundle from an ordinary folder.

### Delta Endpoint Consistency Lag

The delta endpoint (`/drives/{driveID}/root/delta`) aggregates changes from a different consistency domain than REST item endpoints. After a mutation (e.g., `DELETE /items/{id}`), a direct `GET` on the item returns 404 within seconds, but the delta endpoint may not include the change for 5-60+ seconds. This causes the delta response to lag behind the observable state of individual items.

Microsoft acknowledges this: "Due to replication delays, changes to the object do not show up immediately [...] You should retry [...] after some time to retrieve the latest changes."

Runtime and test policy:

- incremental one-shot sync treats this as normal eventual consistency rather
  than spinning hidden settle loops after every observed mutation
- a direct REST item read succeeding elsewhere is not proof that the current
  incremental delta pass is stale or incorrect
- the explicit one-shot strong-freshness path is `sync --full`, which
  enumerates remote truth instead of trusting one incremental delta pass
- delta-sensitive live tests assert eventual user-visible convergence
  (downloaded file appears locally, local delete propagates, conflict resolves)
  rather than first-pass delta visibility after a direct REST read
- scheduled/manual verifier runs measure this consistency window explicitly in
  the shared E2E `timing-summary.json` artifact, while the sibling
  `quirk-summary.json` artifact records the repo-owned retry/fallback
  classifications that fired during those waits, so CI can track remote write
  visibility, remote delete disappearance, scope-transition readiness,
  sync-convergence p50/p95, and the exact quirk families that were absorbed
  instead of treating the lag as opaque noise

### Folder-Scoped Delta Readiness Lag

On Personal drives, a newly created folder can become path-resolvable before
its folder-scoped delta feed is ready. A direct `GET /drives/{driveID}/root:/path:`
can return `200` for the folder while the immediate first
`GET /drives/{driveID}/items/{folderID}/delta` still returns HTTP 404
`itemNotFound`. This showed up in the fast E2E lane on April 6, 2026 for a
fresh separately configured shared-folder mount bootstrap: the selected folder
existed and contained files, but initial scoped delta still lagged the folder
lookup path.

Runtime policy:
- treat this as a Graph readiness quirk, not as proof the configured path is invalid
- when a personal mount-root bootstrap already resolved the folder by path but
  folder-scoped delta still fails, fall back to recursive subtree enumeration
  for that root instead of failing the whole sync pass
- keep retrying scoped delta on later passes once the folder feed becomes ready

### Ephemeral Deletion Events

Delta deletion events are delivered **exactly once**. If the client's token window advances past a deletion (including via a zero-event response that returns a new token), the deletion is permanently missed. A subsequent incremental delta call will never report that deletion again. Fresh delta (no token) enumerates only existing items — it never reports deletions. This means incremental delta is the **only** way to learn about deletions, and it has exactly one chance to deliver each one.

The combination of consistency lag (above) and ephemeral deletions creates a window where: (1) a deletion is performed, (2) the client calls delta before the deletion propagates to the change log, (3) delta returns zero events + new token, (4) the client saves the new token, permanently skipping the deletion.

Mitigation requires both a zero-event token guard (don't advance token on empty responses) and periodic full remote refresh (list every item, then ask about each remembered one that is missing).

### An Expired Position

OneDrive answers a change-list position it cannot continue from with HTTP 410.
The code in the answer says what a listing made afterwards means:
`resyncChangesApplyDifferences`, what it lacks was deleted;
`resyncChangesUploadDifferences`, OneDrive lost it and wants it again.

What sync relies on beyond that. None of it was seen live: no loss can be
brought about in a test account, and no 410 is in the live incidents.

| Assumed | If it is not so |
| --- | --- |
| After a loss OneDrive refuses every position it gave before the loss, at once. | A full check that asks before the refusal starts takes the loss for deletes: what is lost is deleted here, up to the large-delete hold. |
| The refusal answers the request made with the saved position, not a later page of the same window. A full check reads that one page only. | A full check would take the loss for deletes. A poll, which reads every page, takes a 410 on any of them for an expiry. |

Runtime policy: `sync-engine.md`, "An Expired Token Is A Full Refresh".

### Personal Phantom System Drives

Every Personal account has 2-3 hidden system drives (face crops, albums) created by Microsoft for the Photos app. They report `driveType: "personal"` and share quota numbers with the real OneDrive, but return HTTP 400 `ObjectHandle is Invalid` when accessed. `GET /me/drive` (singular) returns the real drive. `GET /me/drives` (plural) returns all drives in non-deterministic order.

Runtime policy:
- Authentication/bootstrap uses `GET /me/drive` directly for the primary drive.
- General drive discovery still starts with `GET /me/drives` so business and document-library entries are preserved, but any returned personal entries are replaced with the single authoritative `GET /me/drive` result before the list reaches callers.
- The client does not currently synthesize a missing personal drive if `/me/drives` omits it entirely; that would require repo-local evidence before adding another normalization rule.

## HTTP Protocol Violations

### Transient 404 on Valid Resources

`GET /drives/{driveID}/items/root/children` returns HTTP 404 with Graph code `itemNotFound` on drives that have existed for months. The token is valid, the drive ID is correct, and subsequent requests succeed. Caused by cross-datacenter lookup timeouts on the load balancer. This is a server-side failure misreported as a client error. Frequency: ~1% of requests.

### Transient 404 on Fresh Download Metadata by Item ID

After a file is newly created, `GET /drives/{driveID}/items/{itemID}` can
return HTTP 404 with Graph code `itemNotFound` even though the same file is
already visible through delta and path-based lookup. This shows up most
clearly in download flows: sync sees the new item in delta, then the immediate
item-by-ID metadata fetch used to obtain `@microsoft.graph.downloadUrl` still
fails briefly.

Observed local evidence on April 5, 2026 during `go run ./cmd/devtool verify default`:

- `mkdir` succeeded for `/e2e-sync-dl-1775446530960515000`
- `put` succeeded for `/e2e-sync-dl-1775446530960515000/download-test.txt`
- `stat /e2e-sync-dl-1775446530960515000/download-test.txt` succeeded
- the following `sync --download-only --force` pass observed the file in delta
- the worker then got `GET /drives/0123456789abcd01/items/0123456789ABCD01!invented013xxxxxxxxxxxxxxxxxxxxxx = 404 itemNotFound`
  with request ID `67e72d16-ea0c-4c25-aa82-3ece389a8c8e`

Runtime policy:

- `graph.Client.Download()` and `DownloadRange()` own the exact quirk retry
- retry remains narrow: only item-by-ID metadata fetches used to obtain the
  pre-authenticated download URL, only HTTP 404, only Graph code
  `itemNotFound`
- the current production retry budget is 6 total attempts with 250ms base, 2x
  multiplier, no jitter, and 4s max
- transfer-manager callers and sync workers do not add their own second retry
  loop for this quirk; the graph boundary is the single owner

### Pre-Authenticated Download URL 401

Graph can return a fresh `@microsoft.graph.downloadUrl` that immediately
responds with HTTP 401 when the client uses it without an Authorization header.
This has been observed for a shared-folder sentinel after the item metadata and
parent child listing both returned HTTP 200, so the item was discoverable while
the pre-authenticated content URL itself was unusable.

Runtime policy:

- authenticated Graph requests keep their ordinary 401 token-refresh behavior;
  this is not treated as evidence for a general post-refresh 401 retry
- `graph.Client.Download()` and `DownloadRange()` own the exact recovery path
- recovery is narrow: only pre-authenticated download content requests, only
  HTTP 401, and only one metadata refetch to obtain a fresh download URL
- HTTP 403 remains a permission failure; the client does not refetch metadata
  or retry content downloads for forbidden shared files

### Transient Failures on Immediate Post-Simple-Upload Mtime Patch

After a small-file simple upload succeeds, the immediate
`PATCH /drives/{driveID}/items/{itemID}` used to restore
`fileSystemInfo.lastModifiedDateTime` can return HTTP 404 with Graph code
`itemNotFound`, or a transient 502/503/504 server failure, even though the
upload response already returned that item ID.

Observed local evidence on April 8, 2026 during `go run ./cmd/devtool verify default`:

- `put /onedrive-go-e2e-1775667044557991000/perm-test.txt` used simple upload
  and received item ID `0123456789ABCD02!invented005xxxxxxxxxxxxxxxxxxxxxx`
- the immediate follow-on `PATCH /drives/0123456789abcd02/items/0123456789ABCD02!invented005xxxxxxxxxxxxxxxxxxxxxx`
  returned HTTP 404 `itemNotFound` with request ID
  `c597aa4d-e4c5-4c89-8888-fa9a07ab36db`
- the cascading fast-suite failure later surfaced in
  `TestE2E_FileOps_RoundTrip/rm_permanent` only because the preceding `put` had already
  failed on that false negative
- local `go run ./cmd/devtool verify e2e-full --classify-live-quirks` on
  April 23, 2026 hit the same boundary again in
  `TestE2E_SyncWatch_FileDeletion`
- the simple upload itself succeeded and returned item ID
  `0123456789ABCD01!invented007xxxxxxxxxxxxxxxxxxxxxx`, but the immediate
  follow-on `PATCH /drives/0123456789abcd01/items/0123456789ABCD01!invented007xxxxxxxxxxxxxxxxxxxxxx`
  returned HTTP 504 `UnknownError` with request ID
  `0bb61a88-1a17-44e0-bed9-e92c3b6bc0b7`
- the later watch deletion failure was secondary: the file content already
  existed remotely, but the failed finalization PATCH left the upload in a
  false-failed state that blocked the later upload-only delete from being
  planned as a remote delete

Runtime policy:

- only the immediate post-simple-upload mtime PATCH gets the retry
- retry remains narrow: only HTTP 404 `itemNotFound` or transient 502/503/504
  server failures, and only on the simple-upload finalization path
- the budget is `retry.VisibilityPolicy()`, the one of every wait for a change
  to show
- direct `UpdateFileSystemInfo()` calls outside simple-upload finalization stay
  strict; callers should not assume all metadata PATCH paths are retried

### Transient 404 on Server-Side Copy Into a Freshly Visible Destination

After a destination folder has become readable by path, the immediate
`POST /drives/{driveID}/items/{itemID}/copy` can still return HTTP 404 with the
message `Failed to verify the existence of destination location`. This means
Graph's copy verifier can lag behind ordinary path reads for the same folder.

Observed local evidence on April 10, 2026 during `go run ./cmd/devtool verify e2e-full`:

- `mkdir /e2e-cp-folder-1775879036248706000/dest` succeeded
- `GET /drives/0123456789abcd01/root:/e2e-cp-folder-1775879036248706000/dest:` returned `200`
- the immediate `POST /drives/0123456789abcd01/items/0123456789ABCD01!invented004xxxxxxxxxxxxxxxxxxxxxx/copy`
  still returned HTTP 404 with request ID `f7f79148-fe82-4350-8bc7-a620c0598a1b`
  and message `Failed to verify the existence of destination location`

Runtime policy:

- only the copy start request gets the retry
- retry remains narrow: only HTTP 404, only when the Graph message contains
  `destination location`
- the budget is `retry.FreshParentPolicy()`, the one of a new file's create in a
  new folder: 9 total attempts with 250ms base, 2x multiplier, no jitter, and
  8s max
- post-success listing/readback still belongs to normal path-convergence or
  caller polling; the graph boundary owns only the start-copy false negative

### Folder Create Can Return Success Status With An Empty Body

Graph can return HTTP success for `POST /drives/{driveID}/items/{parentID}/children`
and still provide an empty response body. That leaves the client in an
ambiguous state: replaying the create is not safe because the first request may
already have committed, but blindly trusting success would lose the created
item ID and can surface a false `mkdir` failure even when the folder appears
seconds later.

Observed evidence on April 8, 2026 during `go run ./cmd/devtool verify
e2e-full --classify-live-quirks`:

- `mkdir /e2e-cp-file-1775671921484525000` in `TestE2E_Cp_File` got HTTP 200
  from `POST /drives/0123456789abcd01/items/root/children`
- the response body was empty enough that `CreateFolder()` failed on
  `decoding create folder response: EOF`
- the request ID on that ambiguous success response was
  `4b1bc4e6-0a58-4d5c-bda6-95c14326203f`

Runtime policy:

- `CreateFolder()` treats only an empty or whitespace-only success body as
  ambiguous success
- it never retries the `POST`; instead it re-lists the parent collection under
  the bounded post-mutation visibility budget and returns the matching folder
  once it becomes readable
- if the folder still is not discoverable after that budget, the operation
  fails loudly so callers do not report success without authoritative item
  identity

<a id="post-mutation-visibility-lag"></a>
### Post-Mutation Path Reads Can Lag Successful `mkdir`, `put`, `mv`, And Sync-Created Writes`

Graph can acknowledge a metadata-changing mutation and still return
`404 itemNotFound` on an immediate follow-on path lookup for the destination.
This is a different consistency gap from the item-by-ID download metadata
misfire above: the mutation itself succeeded, but the path-based read model has
not converged yet.

Observed evidence on April 5, 2026 during `go run ./cmd/devtool verify
e2e-full`:

- `put /e2e-sync-ee-1775448127403708000/conflict-file.txt` completed after the
  remote edit step of the historical nightly E2E
  `TestE2E_Sync_EditEditConflict_ResolveKeepRemote` (since removed; see
  [live-incidents.md](live-incidents.md#historical-test-names))
- the immediate follow-on `stat /e2e-sync-ee-1775448127403708000/conflict-file.txt`
  kept returning HTTP 404 `itemNotFound` with request ID
  `0d76a7d9-c2b4-4eec-acd2-de29e5aec5c7` until the test's 30s poll window
  expired

Runtime policy:

- CLI mutation commands own a bounded post-success visibility wait
- `put` also resolves an already-expected parent path through the same bounded
  visibility gate before uploading a child, so a transient parent-path 404
  after a prior successful command is treated as the same convergence family
- when the exact path route still lies during that visibility wait, the client
  confirms the path by exact-name parent/ancestor listing before spending more
  retry budget on the same stale path lookup
- `mkdir`, single-file `put`, and `mv` retry destination-path reads on exact
  `itemNotFound` using a deterministic schedule that ramps
  `250ms`, `500ms`, `1s`, `2s`, `4s`, `8s`, `16s`, then holds the `32s` cap
  for three capped sleeps, which yields about `95.75s` of scheduled wait
  before request overhead and roughly a two-minute wall-clock budget
- if the destination path still is not readable after that budget, the command
  returns `ErrPathNotVisible` instead of claiming success prematurely

Observed extension trigger on April 5, 2026:

- `put /e2e-sync-bidi-1775450238168612000/data/info.txt` in
  `TestE2E_Sync_BidirectionalMerge` succeeded at the upload/PATCH layer, but
  the immediate post-success path check still got 7 consecutive `GET by path =
  404 itemNotFound` responses under the older `250ms, 500ms, 1s, 2s, 4s, 8s`
  schedule
- request IDs from that failed old-budget run:
  `7664d8e9-3236-43bb-bd7f-10a1cb0bb877`,
  `3f7b9699-68b1-4401-805f-c1cc26ba9c2a`,
  `ee928458-b335-4fe7-be53-425f4c9b6ab6`,
  `5200b5b8-7236-46fc-87d8-9f2a4cd2b60d`,
  `346757be-67cf-4363-bfa1-aedf0f51f634`,
  `c4e63564-7be3-4e33-b62d-0633d13ee42f`,
  `0d54bce7-4842-4831-b246-617223a0fe71`
- the production schedule was therefore first extended to include the final
  `16s` step before surfacing `ErrPathNotVisible`

Observed extension trigger on April 9, 2026 during `go run ./cmd/devtool verify
default`:

- fast E2E `TestE2E_FileOps_RoundTrip/rm_permanent` proved the same family could
  outlive the old ~32-second total budget after earlier substeps had already
  created, listed, and partially cleaned up `/onedrive-go-e2e-1775753944282690000`
- the follow-on `put /onedrive-go-e2e-1775753944282690000/perm-test.txt` kept
  failing parent resolution for `/onedrive-go-e2e-1775753944282690000` through
  repeated exact-path `404 itemNotFound` plus root-children listings that still
  omitted the folder; representative late request IDs from that failing run
  included `54cd8b32-1efd-4927-8583-faa972d45e7a` and
  `38ebde5b-9ff5-487a-89db-45b85f704e4b`
- the production schedule was therefore widened again to keep the `32s` cap for
  three capped sleeps, which yields about `95.75s` of scheduled wait before
  request overhead and roughly a two-minute wall-clock budget before surfacing
  `ErrPathNotVisible`
- fast E2E helpers mirror that split: generic fixture seeding waits for
  user-visible availability, while exact-route assertions (`stat` or other
  exact-path probes) use dedicated exact-route waits so unrelated tests do not
  overassert the stricter read model

### Delete-By-ID Can Lag A Successful Path Lookup

Graph can also disagree with itself in the opposite direction: a path lookup
can succeed, then the immediate delete by that item ID can still return
`404 itemNotFound`. The user-facing intent for `rm` / forced overwrite is the
path, not the first resolved ID, so the CLI cannot fail immediately on that
delete-route inconsistency.

Observed evidence on April 5, 2026 during `go test -tags='e2e e2e_full' ./e2e
-run '^TestE2E_Sync_EdgeCases$|^TestE2E_Sync_BidirectionalMerge$'`:

- cleanup for `TestE2E_Sync_EdgeCases/concurrent_uploads` resolved
  `/onedrive-go-e2e-edge-1775450932112095000/concurrent-1.txt` successfully by
  path
- the immediate `DELETE /drives/0123456789abcd01/items/0123456789ABCD01!invented010xxxxxxxxxxxxxxxxxxxxxx`
  still returned HTTP 404 `itemNotFound`
- Graph request ID for the failed delete: `335ea56d-e3a9-4d2f-8b4c-742da9088eec`

Observed extension on April 7, 2026 during the historical isolated repro for
`TestE2E_Sync_DeleteSafetyThreshold` (since removed with the delete-safety
threshold; see [live-incidents.md](live-incidents.md#historical-test-names)):

- repeated sibling deletes in `/e2e-sync-bigdel-1775633571947871000` reached a
  state where `rm /e2e-sync-bigdel-1775633571947871000/file-10.txt` failed
  before the delete route, because the initial exact path lookup returned
  `GET .../root:/e2e-sync-bigdel-1775633571947871000/file-10.txt: = 404
  itemNotFound`
- the same setup had created `file-10.txt` successfully earlier in the run,
  so one-shot exact-path resolution was not trustworthy enough to declare the
  delete target gone
- runtime now treats that as the same delete-convergence family: delete intent
  stays authoritative on the path, and the session may need to consult the
  parent collection before deciding whether the file still exists

Runtime policy:

- CLI path-oriented deletes use path-authoritative recovery, not one-shot
  item-ID authority
- `rm` first resolves its target through
  `driveops.MountSession.ResolveDeleteTarget()`
  instead of a one-shot exact path lookup
- `rm`, `mv --force`, and `cp --force` delete through
  `driveops.MountSession.DeleteResolvedPath()` /
  `PermanentDeleteResolvedPath()`
- when the initial exact path lookup or later delete returns exact
  `404 itemNotFound`, the session:
  - first retries target resolution through the parent collection when the
    exact path route says `itemNotFound`
  - if that parent-path collection route also lies with `itemNotFound`, it
    resolves the parent folder through ancestor collections and then lists the
    parent's children by item ID instead of trusting the first parent path miss
  - accepts a now-missing path as success only when both the exact-path route
    and parent collection miss
  - retries delete against the current resolved item when the path still exists
  - treats a final parent-list-only hit that still deletes as `itemNotFound`
    as stale positive evidence and returns success only after the bounded
    convergence schedule exhausts
  - uses the same bounded deterministic convergence schedule as
    post-success path visibility
- `rm` additionally waits for the non-root parent path to become readable again
  before printing success, but once delete intent has already proved the
  target path is gone it downgrades a pure bounded parent `PathNotVisibleError`
  to a warning instead of surfacing a false failure
- live tests that assert remote existence after a successful write-producing
  sync pass must use the longer remote-write visibility budget rather than the
  generic 30-second poll helper
- live-test fixture setup is intentionally split:
  - fixture `put` retries may absorb only the documented command-window
    fresh-parent create and parent-resolution lag families that the failing
    CLI `put` itself observed
  - generic fixture readiness waits prove user-visible availability (exact stat
    success or parent listing visibility), not exact-route convergence; when
    exact stat still lags behind a visible parent listing they record the
    `post_mutation_destination_visibility_lag` recurrence from that follow-on
    wait instead of attributing it to the earlier `put`
  - tests that are explicitly validating exact-path reads must still poll the
    exact route directly instead of inheriting the looser fixture-seed contract

<a id="strict-auth-preflight-quirks"></a>
### Transient 403 on `/me/drives` (Discovery/Auth Projection Lag)

`GET /me/drives` can return HTTP 403 with Graph code `accessDenied` while
`GET /me` succeeds with the same saved login. Earlier evidence pointed at token
propagation after refresh, but later CI and local verifier evidence broadened
the observed shape: Graph's drive-discovery/auth projection can lag behind
other authenticated surfaces such as `/me` even when the caller did not just
refresh the token.

Observed CI evidence:

- scheduled `e2e_full` run on April 5, 2026 (`23999446320`) got `GET /me = 200`
- the same test then got 3 consecutive `/me/drives` failures over about 3.1
  seconds under the old production retry budget
- a later `whoami` command in the same run succeeded again roughly 10-12
  seconds later, so the failure window was transient rather than a durable
  auth rejection
- local `verify default` on April 8, 2026 hit the same family in
  `TestE2E_AuthPreflight_Fast/drive-1`: `/me`
  succeeded, then 10 consecutive `/me/drives = 403 accessDenied` responses
  exhausted the strict 30-second preflight window
- request IDs from that failed strict-preflight window:
  `312b53d7-f478-48c4-9f36-363067a2c1b6`,
  `b58ff5b7-6764-4223-9c83-ceb6f1ca3222`,
  `b0cec41d-7b15-4c81-8391-312edf2239d0`,
  `1cf97115-e2ab-4330-9706-c39df8294dcb`,
  `03c81db2-eb2f-4d77-b142-1a1b481f0cd9`,
  `0db09ec7-3a42-4ae7-aba0-fbf45beeb6fc`,
  `9c3ff205-3eaf-4dc8-83fa-8b80afdd9d02`,
  `69c9fbf9-ffa8-49e8-94f0-558cea646da9`,
  `24529051-0dd1-49a9-a908-f0c1b53930e4`,
  `a7fe6793-d731-4c0d-b6f5-a424e9de2d45`
- an immediate isolated rerun of the same preflight later passed for that
  account in about 1.4 seconds, confirming the strict preflight can still
  lose a transient consistency race even when the account recovers quickly

Runtime policy:

- `graph.Client.Drives()` owns the exact quirk retry
- retry remains narrow: only `/me/drives`, only HTTP 403, only Graph code
  `accessDenied`
- the current production retry budget is 5 total attempts with 1s base, 2x
  multiplier, ±25% jitter, and 60s cap
- after that budget is exhausted, CLI discovery surfaces degrade explicitly
  instead of misclassifying the account as auth-required:
  - `status` keeps the authenticated account visible and falls back to
    `/me/drive` when possible
  - `drive list` keeps configured/offline state, uses `/me/drive` fallback for
    the primary drive, and continues independent shared-folder and SharePoint
    discovery
- retry exhaustion now also carries per-attempt request IDs, HTTP statuses,
  and most-specific Graph codes in a typed `graph.QuirkRetryError`, so CLI
  degraded-mode logs and incident triage can preserve the exact observed
  projection-lag evidence without changing runtime behavior
- callers that only need those facts project them through
  `graph.ExtractQuirkEvidence`; the quirk wrapper remains the behavior-bearing
  error so retry classification does not leak into a second generic error model
- a preflight that still fails is red in every lane: nothing reruns it
- required live lanes use a longer repo-owned auth-preflight endpoint budget
  than ordinary 30-second polls, and graph integration tests use a test-only
  drive-discovery policy scoped to the integration timeout, so CI can observe
  recovery without changing the production `graph.Client.Drives()` retry budget

### Transient 504 `ProfileException` on `/me` During Strict Auth Preflight

Local verifier evidence on April 9, 2026 broadened the
auth-preflight quirk family: `GET /me` returned HTTP 504 `GatewayTimeout` with
message `ProfileException` for
`TestE2E_AuthPreflight_Fast/drive-2`, request ID
`446dc036-f752-4805-9c33-d637eb70975d`, and an immediate rerun later passed.

Repo policy:

- product runtime is unchanged; this did not become a new graph-client
  semantic retry rule
- the repo-owned strict auth preflight now gives `/me` its own bounded retry
  window for transient 502/503/504 or transport-read failures
- durable auth failures such as 401/403 on `/me` still fail the strict
  preflight immediately
- `/me/drives` keeps its broader bounded poll because the documented discovery
  projection lag can manifest as repeated `403 accessDenied` rather than a
  single transient transport/service failure
- strict-preflight failure output now includes the retry decision for each
  attempt (`retry=true|false` plus a stable reason string such as
  `transient_gateway_status` or `drive_catalog_projection_lag`) so verifier
  artifacts can be read directly without reconstructing the classifier from raw
  bodies, and the shared E2E `quirk-summary.json` artifact preserves those
  typed reasons alongside request IDs/statuses for later incident triage

### Slow/Stalled Metadata Response Headers

Ordinary Graph metadata requests can sometimes connect successfully and then
stall for tens of seconds before sending response headers. This was observed
in the scheduled `e2e_full` CI run on April 3, 2026 during setup for the
delete-safety protection test: a normal metadata/path-resolution request hung
long enough that a client-wide 30-second timeout misclassified it as canceled
work even though later attempts succeeded. The same family showed up again in
GitHub Actions integration on April 5, 2026: a plain `GET /me` request stalled
for roughly 60 seconds before the caller budget expired, while the rest of the
live Graph suite completed normally.

Runtime policy:

- Graph-facing metadata clients do not use `http.Client.Timeout`
- metadata transports use connection-level deadlines such as
  `ResponseHeaderTimeout` so a stalled attempt returns a transport timeout
  rather than canceling the caller context
- interactive CLI metadata requests may retry that transport failure
- sync metadata requests remain single-attempt and return the failure to the
  engine for normal classification

This is documented as a transport-shape problem, not as evidence for a new
Graph semantic retry rule.

### No General Ordinary-Request Post-Refresh 401 Quirk (Current Evidence)

The repository does **not** currently have captured evidence for a general
"ordinary Graph request returns a spurious 401 after the client already
refreshed the saved login and retried once" quirk. Because that evidence is
absent, runtime handling remains narrow:

- ordinary authenticated requests refresh and retry once on 401
- if the retried request still returns 401, the graph boundary returns
  `ErrUnauthorized`
- sync treats that as fatal for the current pass/watch and does not trial or
  back off 401

If recoverable payload evidence or a reproducible ordinary-request post-refresh
401 incident is captured later, targeted graph-boundary handling can be added
then.

### HTTP 308 Without Location Header

Webhook subscription renewal (PATCH to `/v1.0/subscriptions/{id}`) returns HTTP 308 (Permanent Redirect) without a `Location` header, violating RFC 7538. Observed on Personal accounts migrated to the new backend, specifically in the West Europe data center. Filed as [onedrive-api-docs#1895](https://github.com/OneDrive/onedrive-api-docs/issues/1895).

### Personal Async Copy And Upload Hosts

Personal-account pre-auth URLs can use `*.microsoftpersonalcontent.com` rather than Graph or SharePoint hosts. This is now observed on both async-copy monitor URLs and upload-session URLs. The client treats this host family as trusted for those pre-auth flows only. This host is still not trusted for Graph base URLs.

### Historical HTTP 400 "ObjectHandle is Invalid" Incident

One multi-hour Microsoft-side backend incident was observed returning HTTP 400 with message text such as `"ObjectHandle is Invalid"` across Graph API calls. The repository no longer has recoverable CI payload evidence for the exact body shape, so the runtime does **not** implement a special classifier for this incident. If the behavior reappears and CI captures the payload, targeted handling can be reconsidered. Observed: one 3.5-hour incident.

### A Write Can Be Refused With A Bare 400

Twice in four days on Personal, OneDrive answered an ordinary write with HTTP
400 and the message `Invalid request`:

- Nightly run 43070648626, 2026-11-11 (LI-20261111-01): a folder create,
  `POST /drives/{d}/items/{parent}/children` with the name in a JSON body,
  `"folder": {}` and `conflictBehavior=fail`. The parent had been created
  three seconds earlier and was taking three file creates by the same route,
  each answered 201 within the same second.
- Full-tier run 43687851252, 2026-11-15 (LI-20261115-01): a folder move by
  `mv`, the `PATCH /drives/{d}/items/{item}` that gives the folder a new
  parent and name, sent right after the destination path answered 404 and the
  new parent 200. The same test passed alone about an hour later.

Neither answer named anything about the request: neither the 400 messages
that report a real length limit (`name is too long`, `400 characters or
less`) nor a code. Neither log could show more than that. The error text and
the debug record of a failed answer carried no code, and the client uses the
raw body as the message when the answer has no `error.message`, so a
plain-text body and a parsed `error.message` printed the same: whether
either answer had a code, or a Graph error object at all, is not known.

Both are classed as transient answers of the service, and the client has no
rule for them. Sync keeps a bare 400 as per-item retry work with backoff (its
catch-all server answer, which implies no wider scope), so a later pass sends
the write again. The CLI's retrying transport resends no 400, and no `PATCH`
at all, so a one-shot command that fails this way is rerun by its user. Two
occurrences without a code are not the payload evidence a runtime quirk rule
needs ([graph-client.md](../design/graph-client.md), Design Constraints).

Since 2026-11-15 a failed answer records that evidence. The error text names
the most specific code after the status when the answer has one
(`graph: HTTP 400 <code> (request-id: <id>): <message>`), and the client's
`request failed` debug record names the outer `code`, the `inner_codes` in
order, the answer's `content_type`, `body_bytes`, and `body_kind`:
`graph_error`, `other` or `empty`, which tells a Graph error object without a
code from a body that is not one. A retry rule is decided from the first
occurrence whose code is on record; until then a full-tier e2e failure of
this shape is rerun and recorded as a recurrence
([live-recurring-families.md](live-recurring-families.md#bare-400-invalid-request-on-an-ordinary-write)).

### HTTP 507 Wraps ErrServerError

HTTP 507 (Insufficient Storage) wraps `ErrServerError` at the sentinel level. If error classification checks sentinels before status codes, 507 is incorrectly classified as retryable (like other 5xx errors). Status code classification must take priority.

### Quota And Refusal Answers Arrive Under Several Statuses

A full drive is not always 507: OneDrive also answers 403 with
`quotaLimitReached` and (Business, MS-216) 500 with "Insufficient Space
Available". A refusal of an unsupported operation is 501 (for example a folder
create inside some Personal shared folders), 505, or a `notSupported` code.
Classification therefore checks the code chain and message before the status;
a 501 counted as a 5xx outage once let a handful of refusals block every drive.

### Tempauth Download URLs Retire On 2027-04-01

Microsoft has announced that tempauth-signed `@microsoft.graph.downloadUrl`
values stop working on 2027-04-01 (RCL-050). Live probe L-20 (Personal,
2026-10-25): `GET /items/{id}/content` with the bearer returns 302 to
`my.microsoftpersonalcontent.com`, and that host serves the file without an
`Authorization` header. The client already falls back to `/content` when an
item has no `downloadUrl` or a refetched one is refused again, and never
sends the bearer to the redirect host. Revisit on 2027-04-01: if every
`downloadUrl` disappears the fallback becomes the only route, and the extra
metadata GET before each download could be dropped.

### Pre-1900 Timestamps Return 404

Live probe L-26 (Personal, 2026-10-25): the earliest accepted
`fileSystemInfo.lastModifiedDateTime` is 1900-01-01T00:00:00Z.
1899-12-31T23:59:59Z and earlier return `404 itemNotFound` for a live item;
`0001-01-01` is silently replaced by the current time; `9999-12-31` is
accepted. The client relabels that 404 as `ErrTimestampOutOfRange`.

## Throttling Scopes

Official Microsoft docs describe throttling as multi-bucket: a request may be
checked against user, app-per-tenant, tenant, and other service-specific
limits, and the first limit reached returns HTTP 429. Ordinary OneDrive file
traffic does not give this repository a stable, files-specific signal that says
which broad server-side bucket fired for a given request.

Runtime policy therefore stays intentionally narrow:

- `Retry-After` on 429/503 is authoritative and must be honored exactly
- client-side blocking uses the narrowest remote boundary provable from the
  failed request
- own-drive file traffic blocks only that drive
- shared-folder or direct shared-item traffic block only that exact shared
  root/item boundary
- broader account-wide or tenant-wide blocking is **not** inferred from an
  ordinary file 429 without explicit evidence

This is a deliberate client-policy choice, not a claim that Microsoft's server
limits are drive-local. The service may still enforce broader quotas. The
client simply avoids proactively suppressing unrelated work when the response
does not identify a broader bucket with enough confidence.

Throttled requests are not free. Microsoft's guidance for sync engines says
that while waiting out a 429 or 503 a client must "pause all further requests
… especially important in multi-threaded scenarios", that requests made
while throttled still "accrue against your usage limits" and "will extend the
time it takes for your app to become unthrottled", and that persistent
offenders "will be blocked due to abusive calling patterns". `Retry-After`
is always present on OneDrive/SharePoint 429 and 503 answers, in integer
seconds (values from a few seconds to about an hour have been observed on
personal drives); only OneNote resources omit it. The one published files
figure is the per-user limit for business drives, 3,000 requests per 5
minutes (about 10 a second); personal limits are unpublished. The sync engine
therefore takes admitted work back when a throttle activates, sends nothing
to the drive before the deadline, probes once, and goes on at a pace that answers raise
(`docs/design/sync-engine.md`, "The pace of a drive", R-6.8.24; checked
2026-11-01).

Do not rely on `RateLimit-*` headers. Microsoft's current SharePoint Online
throttling guidance states that SharePoint "does not return or support IETF
RateLimit headers" and that clients should honor `Retry-After` instead
([how to avoid getting throttled](https://learn.microsoft.com/en-us/sharepoint/dev/general-development/how-to-avoid-getting-throttled-or-blocked-in-sharepoint-online),
checked 2026-10-25). The client
reads no `RateLimit-*` header: `Retry-After` is the only throttling header it
honours, through the one reader `retry.ResponseRetryAfter`
(`internal/retry/retry_after.go`), which also accepts the HTTP-date form RFC
9110 allows although OneDrive has only been seen sending seconds.

## Shared Folder Issues

### External Shared Discovery Is Best-Effort, Not Guaranteed

Microsoft Graph shared discovery remains incomplete for some external and
cross-organization shares even on the supported search surface. A successful
live search is not proof that every share is currently visible.

Runtime policy:
- shared discovery uses `GET /me/drive/root/search(q='*')` only
- actionable results must expose both `remoteDriveID` and `remoteItemID`
- if live search succeeds but still omits a shared folder, the CLI explains
  that Graph omitted the item and points the user at `shared` / `drive list`
  to confirm what the API exposed
- if live search itself fails for an authenticated account, callers surface a
  degraded discovery notice instead of silently omitting the account
- live tests that validate name-based shared-folder `drive add` may only skip
  a documented no-match result when an independent `shared --json --account`
  read also omits the known fixture or Graph returns a retryable gateway error;
  a no-match while the fixture is independently visible is a product/test
  failure, not a provider omission
- repo-owned live-test skip messages include a stable `provider_skip` reason
  for this family (`shared_folder_name_omitted` or
  `shared_discovery_gateway`) so CI summaries distinguish provider omissions
  from product assertions and ordinary test skips

This is a documented platform-limit explanation, not evidence that all
cross-org shares are categorically invisible.

### Permissions Endpoint Mixes Caller Grants With Owner Rows

`GET /drives/{driveID}/items/{itemID}/permissions` on shared folders does not
behave like a pure "current caller effective permissions" endpoint. Live
Personal-account testing on a read-only shared folder returned:

- an anonymous/view link grant for the recipient's actual access path
- a separate owner membership row for the sharer with `roles: ["owner"]`
- a bare `link.webUrl` on that owner row even though it was not itself the
  caller's effective share grant

If the client treats every returned permission row as caller-applicable, the
owner row falsely proves the folder is writable and read-only shared folders
are misclassified as transient 403s.

Runtime policy:
- evaluate permission applicability per row, not just `roles`
- treat link grants as caller-applicable only when the link facet actually
  carries grant semantics (`type` and/or `scope`), not merely a `webUrl`
- ignore owner or direct-grant rows that explicitly target some other user
- fail open when the remaining evidence is ambiguous rather than suppressing
  writes on stale or misattributed permission data

### Share Links Resolve To Underlying Item Identity, Not Original Discovery Links

`/shares/{shareIdOrEncodedSharingUrl}/driveItem` resolves a sharing grant to the
underlying owner-side item identity (`driveId` + `itemId`). Shared-item search
does not reliably return the original email/text share URL that was sent to the
recipient, and `driveItem.webUrl` is not a substitute for that original inbound
sharing link.

Runtime policy:
- raw share URLs are accepted as input aliases and normalized immediately to
  the underlying shared item identity
- when shared-folder discovery omits a folder, `drive add <raw-share-url>` is
  the preferred bypass because it resolves the share directly instead of
  depending on search or `sharedWithMe`
- CLI discovery prints generated `shared:<accountID>:<remoteDriveID>:<remoteItemID>`
  selectors, not original inbound links
- sharing-link identity is treated as grant/provenance; item identity is the
  canonical operation target

### Simple Upload Misreports Read-Only Shared Folder Creates

On OneDrive Personal shared folders, creating a new child file with simple
upload (`PUT /drives/{driveID}/items/{folderID}:/{name}:/content`) can return
HTTP 404 `itemNotFound` on a real read-only shared folder even though the
folder itself is readable and listable. The equivalent upload-session creation
request (`POST ...:/createUploadSession`) against the same folder returns the
correct HTTP 403 `accessDenied`.

Runtime policy: no create uses the simple-upload route. Every new file is
created by body (`POST /items/{parent}/children`) and its content sent by item
ID; a read-only shared folder answers that create with `403` directly, which
is not retried and enters the normal `perm:remote` flow.

<a id="fresh-parent-child-create-lag"></a>
### Recently Created Parent Folders Can Lag Child Routes

Live `e2e_full` coverage on April 5, 2026 captured a second create-path
consistency gap after folder creation. The parent folder
`/e2e-watch-websocket-1775447250013596000` was already readable by path lookup
(`request-id: c19f75f0-9a85-43e0-8144-0b4be7387226`), but the immediate follow-on
upload-session creation for `first.txt`
(`POST ...:/createUploadSession`, `request-id: d02b9317-d3d5-44ad-a30c-327df8c859d3`)
still returned HTTP 404 `itemNotFound`.

The same family can also hit mount-root children routes after a freshly created
folder is configured as a standalone shared-folder mount. On April 22, 2026 the
isolated shared-folder watch helper could resolve `/e2e-sync-root-...` by path
and derive its item ID, but the immediate `ls /` against that new mount root
still returned `404 itemNotFound` on the root item's `/children` route until
Graph caught up.

The create by body can also be refused with HTTP 409 `resourceModified`: on December 27,
2026 `POST /items/{folder}/children` answered so half a second after the folder had been
made, with nothing else at work in it (`request-id:
ef669f80-9ce9-4370-910d-06d3decac672`, LI-20261227-01). It is a refusal like the 404:
nothing was created, and no name is taken.

Whether a new folder can be read by its ID while its children route refuses is unknown.
The refused route names the folder by its ID too, and reads, changes and deletes by ID
have answered 404 for files just made (above). `TestE2E_Create_AnswersAboutANewFolder`
(`e2e/new_folder_answers_full_e2e_test.go`, in the nightly) makes folders and asks about
each at once, in turn with a create in it, by ID and by path, and logs when each was
refused. It asks through `/me/drive/items/{id}`, where the client uses
`/drives/{driveID}/items/{id}`. It has not run yet; its log settles this.

Runtime policy:
- new files and folders are created by body (`CreateFile`, `CreateFolder`,
  `POST /items/{parent}/children`),
  and that create retries exactly `404 itemNotFound` and `409 resourceModified` as
  quirk `create-in-new-folder` with `retry.FreshParentPolicy()` (`9` total
  attempts, `250ms` base, `8s` max, no jitter, about 32 s scheduled). It covers
  the window the old two-stage budget did (a shorter session budget, then a
  simple-upload replay of `7` attempts at up to `8s`) now that every create
  uses this route
- sync marks a create into a folder it did not change just now
  (`graph.WithParentNotNew`), and its first 404 is the answer: the folder is gone.
  A CLI command cannot tell, since an earlier command may have made the folder, so
  its create waits
- the retry stays at the graph quirk boundary instead of teaching callers or
  generic transport retry about parent-creation ordering
- flows that already know the authoritative remote `itemID` avoid this parent
  create route entirely and overwrite by item ID instead of re-creating by
  parent path
- live-test fixture setup that only needs a remote file for some later
  assertion should treat this as a known provider timing family and retry the
  whole fixture `put` operation when Graph either exhausts the documented
  child-create retries or still reports `remote path not yet visible` while
  resolving the freshly created parent for that later command
- isolated shared-folder fixture setup must also wait for the configured
  mount-root `ls /` boundary before returning, because owner-drive path
  visibility alone does not prove the mount-root children route is ready for
  later upload/watch coverage
- mount-root remote-read helpers that verify later exact-path visibility or file
  contents through `stat`, `get`, or equivalent CLI read pollers must
  re-establish the same `ls /` boundary before reading and after known
  `resolve item path ... list children for segment ... HTTP 404` failures,
  because the route can regress again after earlier sync or mutation success
- that fixture policy remains narrow: it does not absorb unrelated failures,
  and it does not replace tests that are explicitly asserting exact-route
  behavior after the create succeeds
- if the request still fails after the quirk budget, the upload returns the
  final error without pretending the parent exists

### Shared-Item Identity Response Shape

Graph shared-item identity is most reliably present under `remoteItem.shared`
and `remoteItem.createdBy`, not top-level `shared`. Four-level fallback chain:
`remoteItem.shared.sharedBy` → `.owner` → `remoteItem.createdBy` →
top-level `shared.owner`. The `email` field in identity responses is
undocumented but works on both personal and business accounts.

### AddToOneDrive Shortcut Visibility Header

OneDrive folder shortcuts are represented as `remoteItem` placeholders, but
Graph can omit Add-to-OneDrive shortcuts from children/delta responses unless
the request sends `Prefer: Include-Feature=AddToOneDrive`. This matches the
field behavior reported by the abraunegg client and observed provider traces.
Runtime policy: children listings send `Include-Feature=AddToOneDrive`; delta
requests combine it with `deltashowremoteitemsaliasid` so shortcut placeholders
remain discoverable without giving the sync engine shortcut ownership.
Even with that header, one listing can miss a shortcut for minutes while shared
discovery and the shared folder itself answer, and shared search can miss the
folder while the shortcut is listed. A shortcut that stays missing is gone, not
omitted (LI-20260425-01).

### Making A Shortcut

No request makes a shortcut to a shared folder on a personal account: a person
adds it on OneDrive's web page ("Add shortcut to My files"). Microsoft documents
none: `driveItem.remoteItem` is read-only, and the create of a folder is only
for ordinary folders. Community reports, mostly of Business drives, describe
`POST /me/drive/root/children` with a `name` and a `remoteItem` of `id` and
`parentReference.driveId`.

Measured on December 24, 2026 on a personal test account (runs `51556763133` and
`51563330566`):
- that request answers `503 SERVICE UNAVAILABLE` in about a second, on v1.0 and
  beta, by `/me/drive` and by drive ID, with and without a conflict behavior and
  with the IDs in either letter case
- with a `folder` facet added it answers `400 invalidRequest: Only file shortcut
  allows file and remoteitem facet combination`
- a folder shared minutes before, which the recipient could read, gets the same
  503
- no shortcut appeared in the root or in a delta of the whole drive within
  minutes, nor an hour after earlier tries

So this 503 is a refusal, not a passing fault. On April 25, 2026 a shortcut had
stood in the root minutes after such a 503, with a new item ID; the measurements
did not reproduce that, and what brought it back is not known.

Observed on April 25, 2026: deleting a personal account's shortcut by its own
item ID removed only the shortcut, not the shared folder.

Runtime policy:
- the product never makes a shortcut; it deletes one, by its item ID, when the
  user deletes the shared folder's local folder
- the live tests use shortcuts a person added once; they only move and rename
  them, put them back, and fail with what a person has to do when one is missing
  (`e2e/shortcut_keeper_helpers_test.go`)

#### What The Sync Takes For Granted About A Shortcut

The shared-folder sync is tested against a fake OneDrive. The live tests with a
shortcut (`e2e/sync_shortcut_full_e2e_test.go`) need the second test account and skip
without it. This is what the fake answers, what shows that OneDrive does too, and what follows if it does not. The delete aside, which was observed, no case
loses a file or gives a friend's file to anybody new: a seeded model ran with each.

| The fake's answer | Evidence | If OneDrive answers otherwise |
|---|---|---|
| A shortcut can be renamed and moved to another folder, by a `PATCH` of its own item. | [Microsoft](https://support.microsoft.com/en-us/office/add-shortcuts-to-shared-folders-in-onedrive-d66b1347-99b7-4470-9360-ffc048d35a33) describes "Move to" and renaming on the web page. Observed on December 25, 2026: a `PATCH` does the same (`TestE2E_Shortcut_FolderMovedHereTakesTheShortcutAlong`, `TestE2E_Shortcut_RenameReusesChildMountState`). | Refused: the shared folder goes on syncing where its folder is, and `status` says that OneDrive did not move the shortcut (`TestRunOnce_ASharedFolderWaitsWhileOneDriveRefusesToMoveItsShortcut`). |
| It keeps its item ID when it moves. | True of ordinary items ([`delta`](https://learn.microsoft.com/en-us/graph/api/driveitem-delta) tells clients to track by ID). Observed for a shortcut on December 25, 2026, by the same test. | It is a removed shortcut and a new one to the same folder (`TestRunOnce_AShortcutThatIsAnotherItemOnceItMovedLosesNothing`). |
| A taken name is refused with a 409. | L-16, for ordinary items. | OneDrive's next report corrects the recorded name. |
| A `PATCH` that answers 200 was carried out. | Probe 5, for ordinary items. | The item in the answer is compared with what was asked: its ID, its name and the folder it is in, for the top the root folder's ID. When it is another item, or not where it was asked to go, `status` says that OneDrive did not move the shortcut (`TestRunOnce_AMoveOfAShortcutThatIsNotMadeIsSaid`, `TestRunOnce_AMoveAnsweredWithAnotherItemIsNotMade`). |
| A delete by item ID removes the shortcut, not the shared folder. | Observed on April 25, 2026, above. | Deletes go to the recycle bin of the drive they are made in. No answer other than this one would be safe, so none is asked for when the shortcut's ID is that of the folder it leads to (`TestEngine_ASharedFolderItselfIsNeverDeletedForItsShortcut`). |
| A `GET` by item ID finds a shortcut. | Observed on December 25, 2026: 200 (`TestE2E_Shortcut_FolderMovedHereTakesTheShortcutAlong`), though a listing needs `Prefer: Include-Feature=AddToOneDrive`, which this request does not send. | An answer without `remoteItem` is still a shortcut that is there (`TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive`). So a 404 counts only for a shortcut that is not in the listing of the folder it was last in either, and that listing sends the header (`TestRunOnce_AShortcutNoRequestByIDFindsStaysWhileItIsListed`). A listing that drops one twice takes its folder away here, after a last sync, until a later one has it. |
| A shortcut has an eTag, and a delete with another one in `If-Match` is refused with a 412. | True of ordinary items. Not observed for a shortcut: the live tests delete none. | Without an eTag the delete is unconditional, right after the shortcut was read. One that is always refused leaves the shortcut, and `status` says that it could not be removed (`TestRunOnce_AShortcutOneDriveCannotRemoveIsRemovedNextTime`). |
| The change list tells of a deleted folder without what was in it. | A [Microsoft answer](https://learn.microsoft.com/en-us/answers/questions/1149944/what-will-be-the-graph-api-delta-response-for-the) says so of ordinary folders. | Both are taken: every shortcut is asked for when a folder is deleted (`TestRunOnce_AFolderDeletedOnOneDriveTakesTheSharedFolderInItAlong`). |
| A share that was withdrawn answers 403 or 404, and what is here stays (`TestRunOnce_ASharedFolderThatIsSharedNoMoreKeepsWhatIsHere`). | Not confirmed. | An empty listing reads as the friend deleting everything: the delete-safety hold judges it, and unsynced files stay. |
| An item ID differs between answers in nothing but the letter case of the drive ID at its front. | See DriveId Casing Inconsistency. The client reads that part in uppercase in every answer. | A shared folder's own item is taken for a folder in it, so its files are downloaded one folder deeper. |

Shortcut target contents are a separate authority from the parent placeholder.
The parent drive delta/list response exposes the shortcut item and its
[`remoteItem`](https://learn.microsoft.com/en-us/onedrive/developer/rest-api/resources/remoteitem?view=odsp-graph-online)
target identity; child contents require traversing or syncing the target
drive/root itself. Microsoft Graph
[`delta`](https://learn.microsoft.com/en-us/graph/api/driveitem-delta?view=graph-rest-beta)
token expiry still requires a fresh target enumeration, and a deleted parent
placeholder is not a delete of the shared target. The
[abraunegg client](https://github.com/abraunegg/onedrive/blob/master/docs/business-shared-items.md)
follows the same split in practice: process the account/root delta first, then
enumerate shared/remote items through their own target identities and preserve
data when target access is lost. This repo therefore gates managed child starts
on fresh parent shortcut-root state and treats inaccessible child targets during
final drain as retryable lifecycle, not as permission to delete either side's
tree.

### SharedWithMe API Deprecation

`/me/drive/sharedWithMe` and `/me/drive/recent` are deprecated (November 2026
EOL). The client does not use `sharedWithMe`. Supported discovery uses
`GET /me/drive/root/search(q='*')`, which can return shared items with a
`remoteItem` facet but less identity data. Enrich actionable results via
`GET /drives/{driveId}/items/{itemId}`. `/me/drives` is NOT deprecated.

Observed runtime quirk on Personal accounts: `search(q='*')` can return
success with ordinary drive items but no usable shared-item identities. Runtime
policy: keep search as a best-effort surface, never fabricate selectors for
hits without `remoteDriveID` + `remoteItemID`, and degrade the account only
when the live search request itself fails.

Observed nightly recurrence on April 22, 2026: the same recipient account's
`drive list --json` call returned zero actionable shared identities on one
invocation and then exposed the known shared-folder fixtures a few seconds
later with no auth or config change in between. Runtime policy stays the same:
exact selector workflows still bootstrap from raw selector/link identity, not
from discovery, and repo-owned live E2E that validates known shared fixtures
waits through one ordinary read-only propagation window before treating the
omission as a provider limitation for that run. Drive-list selector skips use
`provider_skip=drive_list_shared_selector_omitted`.

### Search + GetItem Can Still Miss Shared Owner Identity

Even when `search(q='*')` returns actionable shared identity
(`remoteDriveID` + `remoteItemID`), the follow-on
`GET /drives/{driveId}/items/{itemId}` enrichment pass can still omit enough
owner identity that the caller cannot recover the sharer's email/display name.
This is not a reason to drop the item: the selector is still valid even when
owner identity is incomplete.

Runtime policy:
- search remains the primary shared-discovery surface
- actionable results are still enriched with `GetItem`
- if owner identity is still missing after enrichment, `drive list` keeps the
  item visible with a deterministic display name, and both `drive list` and
  `shared` surface an explicit retryable owner-identity gap ("owner
  unavailable from Microsoft Graph; try again later") instead of dropping the
  target or silently relying on omitted owner fields
- deprecated `sharedWithMe` evidence may still be useful for forensics, but it
  is not a runtime discovery fallback

### Cross-Organization Shared Discovery Can Still Be Omitted (Business)

The stale blanket claim that business cross-organization shares are
categorically invisible is too strong. Current evidence is narrower: Graph can
still omit some external or cross-organization shared folders that are visible
in the web UI, even though the supported runtime discovery surfaces do recover
others.

Runtime policy:
- treat external shared discovery as best-effort, not guaranteed
- use `GET /me/drive/root/search(q='*')` as the only runtime discovery surface
- if search still omits the share, explain the platform limitation rather than
  claiming the folder is absent or misconfiguring the account

### Folder-Scoped Delta Limitation

On OneDrive for Business and SharePoint, the delta action is only available on the `root` item of a drive. Folder-scoped delta (`/drives/{driveID}/items/{folderID}/delta`) only works on OneDrive Personal. This is a documented API limitation, not a bug.

### Personal Shared Folders — Inconsistent Parent References

Shared folder items in delta responses reference parent IDs on a different drive (the sharer's drive). The driveId in these references is subject to the truncation and casing bugs. An old report says URL-encoded spaces appear in `parentReference.path` here ([onedrive-api-docs#1765](https://github.com/OneDrive/onedrive-api-docs/issues/1765)); L-32 found no encoding on Personal (see "parentReference.path Is Not URL-Encoded").

## SharePoint Sites

### Finding A SharePoint Site By Its URL Name

Documented (Microsoft Graph v1.0 reference, read on 2026-12-26 from the pages' source in the
`microsoftgraph/microsoft-graph-docs-contrib` repository: `site-search`, `site-get`,
`site-getbypath` and `sharepoint`):

- `GET /sites?search={query}` is "a free text search that uses multiple properties". Which
  properties is not said, so nothing promises that a site is found by its URL name, or that
  every site of a name is.
- `GET /sites/{hostname}:/{server-relative-path}` gives the site at a path, such as
  `/sites/contoso.sharepoint.com:/teams/hr`. It needs the host and the whole path, and a site can be
  below another one (`/teams/hr/benefits`).
- `GET /sites/root` gives the organization's root site, and `webUrl` is its address in a browser.
  A site's `name` in the examples is the last part of its path (`1drvteam` for `/teams/1drvteam`).

Not documented there: that every site an account can open is on the root site's host. `site-get`
speaks of sites in another geographic location and does not say how to learn their host.

`drive add` has only a site's URL name. It reads the root site for the host, the site at
`/sites/{name}` and at `/teams/{name}` by path, and takes from the search what those two
paths cannot give: a site below another one, or on another host. When more than one library
answers to the name it adds none; it learns of the second one below another site only when the
search gives it.

No live test covers any of this.

## Upload Session Quirks

### Upload Resume Returns 416

When a fragment is partially received but the client doesn't get confirmation (network timeout), retrying the same fragment returns HTTP 416 ("Range Not Satisfiable"). The client must query the session status endpoint to discover `nextExpectedRanges` before retrying.

Runtime policy: the graph boundary owns this recovery. It queries session
status immediately, adopts the returned upload URL if Graph rotated it, parses
the authoritative resume offset from `nextExpectedRanges`, and treats empty,
malformed, or non-forward replies as hard errors instead of guessing.

### eTag Changes During Upload Session

An older report says creating an upload session with `If-Match: {eTag}` can change the eTag during session creation and answer 412. Live probe L-02 (Personal, 2026-10-25) did not reproduce it: `If-Match` was honoured on `PUT /items/{id}/content`, `createUploadSession`, `PATCH` and `DELETE`, answering 412 only for a stale eTag, and a session opened under a fresh `If-Match` whose item another writer then changed answered its next fragment with 404 "The upload session was not found". The client therefore sends `If-Match` on overwrites (R-5.6.2) and treats every 412 as a real change. Business behaviour is unprobed; if the reported quirk exists there, such an overwrite replans instead of retrying unconditionally.

### Name Routing In Path-Addressed URLs

Path routes (`items/{parent}:/{name}:/...`) hand the name to Graph's router. Live probe 4: uploading `v1.0` through `items/{parent}:/v1.0:/content` created a folder `_api` holding a file `v2.0`; `root`, `children`, `content`, `delta` and others were harmless. Path routes also fail with `maxUrlLength` for names of about 292 characters or more, although a JSON body carries longer names (L-05): OneDrive limits no single name, only the path below the drive root, which it accepted at 364 UTF-16 units and refused at 365 on one Personal account, so a name is bounded only by what the path leaves (L-36). New files are therefore created with `POST /items/{parent}/children` carrying the name in the body and `conflictBehavior=fail`, and their content is sent by item ID (L-01: one version in total; 409 `nameAlreadyExists` for an existing name or any spelling OneDrive treats as the same).

One-name reads (`GET items/{parent}:/{name}:`) of children that exist, measured 2026-11-15, Personal drive: a child named exactly `$value` answers 400, code `invalidRequest`, message "Invalid request", although the parent's listing holds it; a child whose name starts with lowercase `v1.0` (`v1.0`, `v1.0x`, `v1.0.zip`, `v1.0.3`) answers 404. These answer 200: `V1.0`, `v2.0`, `beta`, `$plain`, `$count`, `$ref`, `$batch`, `$value.txt`, `it's`, `50% off`, `a#b`, `children`, `content`, `delta`, `root`, `items`, `me`, `drive`. Why Graph answers so is unknown, as is whether a Business drive does the same and whether other names share the fault.

Reads by path (`GET root:/{path}:`) and listings by path, measured the same day with the installed client on the same drive, answer the same way for such a name anywhere in the path:

| Name (as a path segment) | Read or listing by path | Read by ID, parent's listing |
| --- | --- | --- |
| `v1.0`, `v1.0x`, `v1.0.zip`, `v1.0.3` (at the leaf or as a folder above it) | 404 `itemNotFound` | 200, listed |
| `$value` | 400 `invalidRequest` "Invalid request" | 200, listed |
| `V1.0`, `v2.0`, `v2.0.zip`, `beta`, `$plain`, `$count`, `$ref`, `$batch`, `$value.txt`, `$value.d`, `it's`, `50% off`, `a#b`, `children`, `content`, `delta`, `root`, `items`, `me`, `drive` | 200 | 200 |

So `stat`, `get` and `ls` of such a path failed (404 as "not found", 400 as a raw Graph error) while `put`, `rm` and `mkdir` fell back to the parent's listing, each by its own rule, and `mkdir '$value'` created the folder and failed its visibility wait. Every read by path or by name now refuses such a name before any request (`graph.NameIsPathAddressable`, beside the colon below), and `driveops.MountSession` resolves a path holding one by reading the folder above it by path, finding the name in that folder's listing and walking the rest by name under IDs; a path read answered 400 for a name no rule knows is walked by name from the drive root. `graph.SeekChild` lists the parent for such a name without reading it, and after a 404 or a 400 of a read, so both names are still found after a 409.

A colon ends the path in a path route, and `url.PathEscape` leaves it as it is. Measured 2026-11-16, Personal drive: a read and an upload of a path whose last name holds `:` each answer 400 `BadRequest` "Resource not found for the segment", with the path cut at the colon; nothing is created. A folder create with such a name in the body answers 400 `invalidRequest` "The provided name contains invalid character ':'", so a Personal drive holds no such name. Business and SharePoint are unprobed. Every read by path or by name refuses a name holding `:` before any request (`graph.ErrNameNotPathAddressable`).

### Upload Session Leak

`CreateUploadSession` succeeds but subsequent operations fail. The session persists server-side until expiry (~15 minutes) and counts against quotas. The client cancels the session of a failed upload on a context detached from the upload's (`context.WithoutCancel`, since the upload's may be canceled), bounded by `graph.SessionCancelTimeout` (10 s), the one bound for that request in the Graph client and the transfer manager. The cancel is best effort, and the bound is not sized for a provider that refuses slowly: on 2026-11-12 Personal answered it 401 after about 12 s (see "An Upload Session Moves An Empty Item's eTag"), so such a cancel runs out its time, the session expires on its own, and the removal of a failed create's empty item does not depend on it.

## Timestamp and Metadata

### OneDrive Has Whole-Second Precision

OneDrive does not store fractional seconds. Timestamps must be truncated to zero fractional seconds before comparison.

### Invalid Timestamps

The API can return `0001-01-01T00:00:00Z` or far-future dates. `lastModifiedDateTime` may be absent or explicitly `null` for API-initiated deletions.

The client treats these as unknown metadata, not as clock values to repair locally. The graph boundary leaves invalid or absent timestamps as zero `time.Time`, sync observation/store persist that as unknown/NULL state, and CLI JSON/text output renders the unknown state explicitly instead of inventing a replacement timestamp.

### Accepted Timestamp Range

Live probe, OneDrive Personal, 2026-10-25: the earliest
`fileSystemInfo.lastModifiedDateTime` accepted is `1900-01-01T00:00:00Z`.
`1899-12-31T23:59:59Z` and earlier are refused with a misleading
**404 itemNotFound**, even though the item exists. `9999-12-31` is accepted.
`0001-01-01T00:00:00Z` is **silently replaced by the current time**.

Consequences: a local file with a pre-1900 mtime cannot keep that mtime on
OneDrive, and a 404 on an mtime PATCH carrying such a date is a range error,
not evidence that the item is gone. The client sends no date before
1900-01-01 (`sendableMtime`, which warns) and reads that 404 as
`ErrTimestampOutOfRange`.

### A Folder's eTag Changes With What Is In It

Observed on a live Personal account on 2026-10-25: a folder this client made
and then uploaded files into answers `GetItem` with another eTag than the one
its creation returned, while the store still held the creation's eTag. A
folder's eTag is therefore no evidence that the folder itself was renamed,
moved or replaced: sync checks a folder on its ID, drive, type and path
([sync-execution.md](../design/sync-execution.md)). Comparing it once made
every local folder move give up and plan again without end.

### A Rename Resets The Remote Modification Time

Live probe, OneDrive Personal, 2026-10-25: renaming an item resets both the
top-level `lastModifiedDateTime` and `fileSystemInfo.lastModifiedDateTime` to
the time of the rename; `createdDateTime` is unchanged, and a later move does
not change the mtime again. A PATCH that carries `fileSystemInfo` together
with `name` (or with `parentReference`) keeps the mtime it sends. Renaming a
parent folder leaves its children's mtimes alone (their eTag changes, their
cTag does not). Renames made on the web therefore look like metadata-only
changes with an equal hash.

The client's renames and moves therefore send the modification time to keep
in the same PATCH (`MoveOptions.KeepModified`).

### parentReference.path Is Not URL-Encoded (L-32)

`parentReference.path` is not URL-encoded. Live probe L-32 (Personal, 2026-10-26): folders named `a b`, `a%b`, `a%20b`, `a#b`, `ä`, `a+b`, `a&b` and `a'b` all appear verbatim in the path of their children, in the create answer, `GET` and delta alike. Decoding would turn a folder literally named `a%20b` into `a b`. The client strips the `/drives/{id}/root:` prefix and keeps the rest verbatim as `graph.Item.ParentPath`; a valid root parent path is the empty string, so `graph.Item.ParentPathKnown` records whether Graph supplied a valid path, and a path without the `/root:` marker is ignored. Sync places items and checks locations by parent ID first, and uses this path only as a fallback. The report of encoded spaces in shared-folder delta (onedrive-api-docs#1765) predates the probe and is unconfirmed on Personal; Business is unprobed.

## Case Sensitivity

### Name Equivalence Is A Collation, Not Unicode Folding (L-33, M-1)

OneDrive refuses a second sibling whose name it considers equal (409 `nameAlreadyExists` with `conflictBehavior=fail`). Its equivalence matches no Unicode standard form. Probed on Personal (2026-10-25/26; the systematic probe M-1 tested every BMP code point whose full case folding differs from simple lowercasing, every composition exclusion, the canonical singletons and the default-ignorable format characters, about 500 pairs):

- Same name: case (simple folding, including σ/ς/Σ and Cherokee), NFC/NFD Latin spellings, Indic and Tibetan composition exclusions (U+0958 = U+0915 U+093C), the Angstrom sign = Å, ß = ss, İ = i̇, ﬀ ﬁ ﬂ ﬃ ﬄ ﬆ = their letters. Ignored entirely: every code point above U+FFFF (any two emoji are one name), ZWJ, U+180B-U+180D, U+2060-U+2064, U+FE00-U+FE0F (`x` = `x` + VS16).
- Different names: other canonical singletons (Kelvin sign vs K, U+1F71 vs U+03AC, CJK compatibility ideographs), Hebrew presentation forms vs their decompositions (U+FB2A vs U+05E9 U+05C1), some precomposed Greek letters vs their decompositions, compatibility case variants (µ, ſ, ϐ, ϑ, ϕ, ϖ, ϰ, ϱ, ϵ, ẞ, U+1C80-U+1C87), and expanding foldings other than those listed above (ŉ, ﬅ, Armenian ligatures, Greek with iota subscript). ZWNJ, ZWSP and the soft hyphen are compared normally.

`internal/namekey` encodes this as explicit tables, and its tests replay every probed pair (`internal/namekey/testdata/probe-m1-personal.tsv`). Because the sync store keys paths in NFC, siblings that are different on OneDrive but NFC-equal (U+FB2A next to U+05E9 U+05C1) are "remote twins" for this client (R-2.12.6). Business is unprobed.

### An Upload Session Moves An Empty Item's eTag

Observed live on Personal on 2026-10-30 (e2e `TestE2E_SyncWatch_FileModification`): after a create by body made an empty item, opening an upload session on it by ID (with `If-Match` on the creation eTag, accepted) and then canceling that session before any fragment committed left the item empty but with a new eTag. A `DELETE` with `If-Match` on the creation eTag answered 412. So the creation eTag only identifies a placeholder until a session touches it; sync identifies its placeholder by item ID and emptiness, and every conditional write or delete that finishes it uses the eTag just read (R-5.6.14, R-5.6.15).

The eTag just read can be stale too. On 2026-11-10 (e2e `TestE2E_SyncWatch_PauseResume`, LI-20261110-01) the client canceled its `createUploadSession` request while it was in flight, read the still-empty item back, and its `DELETE` with `If-Match` on the eTag from that read answered 412. The cause is that the canceled request still reaches the server and opens a session after the read, moving the eTag once more. A live probe on Personal on 2026-11-11 confirmed it: it created an empty item, canceled `createUploadSession` at a set delay after the request was written, and read the item every 0.1 s. Canceled at once (two rounds), the eTag never moved. Canceled 40, 80 and 160 ms after the write (four rounds), the request failed with `context canceled` each time and the eTag still moved from `,1` to `,2`, 0.24 s to 0.65 s after the client had given up, with the item still 0 bytes. The client cannot cancel such a session, because it never received its upload URL. Runtime policy: the cleanup reads the item again after a 412 and repeats the conditional delete, at most three attempts, and never deletes an item that reads back with content (R-5.6.14). The integration test `TestIntegration_RemoveEmptyItem_AfterAbandonedUploadSession` repeats the sequence live with the cleanup in place of the probe's reads: in nine rounds on 2026-11-11 Graph refused the first delete with 412 four times, and the second attempt removed the item every time.

The eTag moves once, then holds. A live probe on Personal on 2026-11-12 (test account, drive endpoints only) created an empty item, opened a session on it by ID with `If-Match` on the creation eTag, and read the item right after, then at 0, 0.25, 0.5, 1, 2, 3, 5, 10, 15, 20, 30, 40, 50 and 60 s after the session step, and finally deleted it with `If-Match`. In two rounds the session opened: the read right after it showed `,2`, and every read for the minute after showed `,2`, 0 bytes, the creation's modification time and the empty-content QuickXor. In two more rounds the `createUploadSession` request was abandoned 80 and 160 ms after it was written: once the read right after still showed `,1` and the next one `,2`, once it already showed `,2`; again every later read showed `,2`, with the same modification time and hash. In all four rounds the delete conditional on the eTag read last answered 204, and the item then read 404. So an orphaned session does not keep moving the eTag, and the cleanup's attempts follow one another without a pause; a 412 is an eTag that moved once between the read and the delete. That day the client could not cancel any session: every request to the session's upload URL on `my.microsoftpersonalcontent.com` (a fragment `PUT`, the status `GET`, the cancelling `DELETE`) was answered 401 after about 12 s, while Graph also refused `GET /me` for the account and the drive's item endpoints answered normally; the cause is unknown (provider incident LI-20261112-01 in [live-incidents.md](live-incidents.md)). The client reads such a 401 as `ErrPreAuthURLRejected` (only that transfer fails), and the cleanup does not depend on the cancel. OneDrive for Business was not probed, because no Business test drive exists: whether a session moves an empty item's eTag, modification time or hash there is unknown.

### Path-Routed Upload Sessions Create A Visible Placeholder (L-34, L-35)

A path-routed `createUploadSession` on Personal makes a visible 0-byte item at once, with the empty-content QuickXor (`AAAA…`) and eTag `",1"`; the commit keeps the same item ID and moves the eTag to `",2"`. Another writer's create of a case variant during the session gets 409, and a session for an existing name with `conflictBehavior=fail` answers 409 `nameAlreadyExists` at creation. So any interrupted session upload, not only the create-by-body path, can leave an empty item behind: sync records a pending create before the content step and treats such a placeholder as its own (R-5.6.15). Path-routed sessions also fail with 400 for names of 300 characters or more (250 works), which is one more reason new files are created by body.

### OneDrive Is Case-Insensitive

Two files differing only in case cannot coexist in the same OneDrive folder. The API's path-based queries perform case-insensitive matching but can return items from incorrect paths (observed with git repository files where `v1.0.0` and `v2.0.0` produce false matches). `GetItemByPath` mitigates this by post-validating the returned item against the requested path: exact reconstructed path when `parentReference.path` is present, otherwise the leaf name plus the parent's ID, the parent read by its own path once (the drive root by its alias) and held to its own parent path or, lacking one, its name. An answer the answers put elsewhere is not found: its own parent path or name is another place's, or the folder it sits in is answered at another place, or another folder is answered at the parent's path by its own parent path. Answers that do not agree on the folder at the path (the item sits in one folder, and the read of the parent's path finds nothing, or answers another folder held there by its name alone or itself at another place) are `graph.ErrPathAnswersDisagree`, an error that is not "not found", so no caller acts on either answer; a visibility wait reads the path again on it, as such answers can settle after a change. A read costs at most two requests for each chunk of the path at any depth (one chunk unless the escaped path is longer than 240 characters). When neither the answer nor its parent carries a parent path and the path route resolves the path into another folder's subtree whose names match two or more levels up, every answer agrees and the item of that subtree is returned, as the leaf-name check before did; Personal answers carried their parent path when measured, Business and SharePoint are unprobed. A listing by path is held the same way: `ListChildrenByPathPages` hands on only children whose parent path is the asked one, or, for a child without one, whose parent is the folder read at that path, and the same case applies to children and a folder read that carry no parent path.

### Names Are Compared Without Supplementary-Plane Characters

Live probe, OneDrive Personal, 2026-10-25: when OneDrive compares names in a
folder it **ignores every code point outside the Basic Multilingual Plane**
(above U+FFFF): `😀.txt`, `😀😀.txt` and `😁.txt` are the same name, `a😀.txt`
equals `a.txt`, CJK Extension B `𠀀.txt` equals `𠀁.txt`, and `👨‍👩.txt` equals
`👨.txt`. BMP symbols (`☃`/`☄`), zero-width space and soft hyphen are compared
normally, and stored names keep the astral characters.

So two local files that differ only in emoji (or Extension B ideographs) map
to one OneDrive item, and uploading the second replaces the first. A
namespace key must drop code points above U+FFFF before case folding and NFC
normalization. `internal/namekey` does this (L-30, R-2.12.3), so such a pair
is held as a local name collision that names both files.

Other fold results from the same probes: `ǅ`/`ǆ` and `ﬁle`/`FILE` collide,
while Kelvin `K` (U+212A) vs `K`, U+732A vs U+FA16, and `µ` (U+00B5) vs `Μ`
(U+039C) do not, so plain Unicode full case folding over-collides on those
compatibility characters.

### Name And Path Length

OneDrive's rule is "The URL path for all files and folders must be 400
characters or less (and no more than 400 characters for any single file or
folder)". Live probe, Personal, 2026-10-25: created by JSON body, a
300-character name succeeds and a 400-character name fails; emoji names up to
260 UTF-16 units succeed. Path-routed requests such as
`PUT items/{parent}:/{name}:/content` fail earlier, with `maxUrlLength`, once
the name reaches roughly 292 characters: that limit belongs to the URL, not to
OneDrive's namespace. See also R-2.11.7 for the observed full-path limit.

## Recycle Bin API — Personal vs Business

The `/drives/{id}/special/recyclebin/children` endpoint only works on Business/SharePoint drives. Personal OneDrive accounts return **HTTP 400** (`"The special folder identifier isn't valid"`) because the `special` folder collection does not include `recyclebin` on Personal accounts.

`permanentDelete` (used by `rm --permanent` and `recycle-bin empty`) works
on Personal accounts: a live probe on a OneDrive Personal account on 2026-10-25
got **204 and the item was permanently deleted**. `recycle-bin empty` still
falls back to a regular `DELETE` if a drive answers 405
(`internal/cli/recycle_bin_flow.go`), which is harmless where it is never
taken.

**Impact**: `recycle-bin list`, `recycle-bin restore` and `recycle-bin empty` are Business-only, because all three start from the recycle-bin listing. `rm --permanent` works on every account type. E2E tests skip on Personal accounts.

### Backend Read-Only Windows Masquerade As accessDenied

`GET /me/drives` can return `403` with outer code `accessDenied` and message
`Database Is Read Only`, while the inner code is `serviceReadOnly`. The outer
code is indistinguishable from an ordinary permission failure, and from the
token-propagation lag that the same endpoint legitimately exhibits after a
fresh login.

The inner code is the only reliable signal, so classification must use the
most specific code rather than the outer one:

- `GraphError.MostSpecificCode()` returns the innermost code, falling back to
  the outer code.
- `errors.Is(err, graph.ErrProviderReadOnly)` identifies the condition on a
  returned error.

Two behaviors depend on the distinction. The `drives-token-propagation` retry
family excludes `serviceReadOnly`, because projection lag clears in seconds
while a read-only window has been observed lasting hours, so retrying only
delays a decided failure. And live suites treat it as an untestable
environment rather than a failure, because the service refusing a read says
nothing about the change under test.

Observed 2026-08-23 across both test accounts for roughly two and a half
hours, with `GET /me` and `GET /drives/{id}/items/root` both returning `200`
throughout. See `LI-20260823-01`. Whether a write gets this answer is not
known. Sync takes it as any other 403 and not as an outage, which would hold
back downloads too
(`TestRunOnce_DownloadsGoOnWhileOneDriveRefusesEveryUploadAsReadOnly`).
