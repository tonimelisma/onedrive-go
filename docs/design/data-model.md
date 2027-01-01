# Data Model

Implements: R-2.5.1, R-2.5.2, R-2.5.4, R-2.10.33, R-2.15.1, R-6.5.1

## Verified By

| Behavior | Evidence |
| --- | --- |
| The per-mount SQLite store remains intentionally narrow, transactional, and explicit-reset based instead of migration-driven. | `internal/sync/syncstore/schema_test.go`, `internal/sync/syncstore/synced_state_test.go`, `internal/sync/engine_run_once_test.go` |
| Remote-truth recovery from durable `remote_state` plus replanning remains part of the crash-recovery foundation. | `TestNewSyncStore_CreatesCanonicalSchema`, `TestNewEngine_RequiresResetForUnsupportedStoreGeneration`, `TestBootstrapSync_WithChanges` |

## One Database Per Mount

Each runtime mount owns one SQLite state DB. Top-level configured drives are
compiled into standalone mounts before reaching the sync engine, and managed
child mounts get their own stores too. The DB is the durable authority for
restart-safe sync state; watch-mode runtime state is a rebuildable in-memory
projection.

The target schema is intentionally narrow. It stores only:

- the synced items: what both sides last agreed on, and what each side holds
- the latest local and remote observation
- observation resume metadata
- durable current-truth problems
- exact delayed work
- shared blocker timing

It does not store a durable executable plan or a mixed failure ledger. Nor does it store
where the user has put their shared folders, which nothing could rebuild: that is a file
of its own beside it ([sync-shortcut.md](sync-shortcut.md), Where that is kept).

## Intentional Omissions

The sync store intentionally does not persist several tempting history or
rebuildable runtime facts:

- a last-sync history. Status and watch summaries read
  current durable authorities directly instead of treating old success/error
  snapshots as sync truth.
- local watch refresh modes or timestamps. Local degraded/healthy scan cadence
  is runtime-owned.
- remote refresh mode or a redundant "last full refresh" timestamp. The only
  durable remote cadence fact is `observation_state.next_full_remote_refresh_at`.
- duplicate local content-identity tables. A move here is recognized by the
  filesystem identity in `items` and `local_state` (device, inode and birth
  time), and by content only on a disk that has none.
- which disks were mounted. A synced folder that was the top of a mount has that with its
  identity (`l_mount_top`), and each decision compares it with the folder that is there. Of an
  item that is out of sight because of a disk, only that is kept (`l_out_of_sight`; R-6.2.15).
- what the user does with a name that cannot go up. Of an item that a scan saw there, only
  where is kept, as a path and the numbers of the folders in it (`l_away`, one JSON value; R-6.2.14). The
  item's own number is that of what is there by then, and the next scan asks which item that is.
- why a side counts as empty. Of an item that sync made in the synced folder itself, only that nothing
  proves that anything else was there then is kept (`l_unproven`, `r_unproven`; R-6.2.5).
- what is behind a symbolic link. Each item that is a followed link has the text of it (`l_link`), and
  the folders above it say the rest ([sync-decision.md](sync-decision.md#symbolic-links)).
- what was decided. The decision is worked out from the tables below on every
  look ([sync-decision.md](sync-decision.md)).

## Core Tables

| Table | Purpose | Key |
| --- | --- | --- |
| `items` | Every synced file and folder: the agreement, and what each side holds | `key`, a number of its own |
| `local_state` | Latest admissible local snapshot truth | `path` |
| `remote_tree` | What OneDrive was last seen to hold | `item_id` |
| `observation_issues` | Durable current-truth/content problems | `(path, issue_type)` |
| `retry_work` | Exact work that failed, and when it is tried again | `(item, side, kind)` |
| `waiting_work` | Which work waits for which block scope, for `status` and the next run | `(item, side, kind)` |
| `block_scopes` | Shared blocker timing and lifecycle | `scope_key` |
| `observation_state` | Content drive owner, primary cursor, and remote refresh cadence | zero-or-one row |
| `held_deletes` | Deletes that wait for the user's confirmation | `(item_id, side)` |
| `delete_ledger` | Deletes sync ran without confirmation, by side and commit time, for the proportional hold's 24-hour window | zero or more rows |
| `local_hash_cache` | Hashes a full scan computed for files no item has, with the metadata that must still match (R-2.2.8) | zero or more rows |
| `kept_local_folders` | Folders deleted on OneDrive and kept locally only for content sync ignores | `item`, `mtime` |
| `lost_items` | Remembered items a full listing lacked after OneDrive lost changes, until OneDrive answers about them (R-2.15.3) | `item_id` |
| `unread_folders` | Folders here that the last scan could not or did not look into, and since which look | zero or more rows |

What is remembered about an item (`retry_work`, `waiting_work`,
`kept_local_folders`) is keyed by the item, so it goes where the item goes: a folder that gets another name
changes no key. Nor does it change one of `held_deletes`, whose key is
OneDrive's ID of the item.

## `items`

One row per synced file or folder:

- `key`, a number that is never used again, and `item_type`
- the agreement: `agreed` (whether both sides ever had it), `agreed_parent`
  (the `key` of the folder), `agreed_name` and `agreed_version`
- per side, `l_` here and `r_` on OneDrive, the same columns: presence (never
  had it, has it, had it and lost it), since which look it is missing, place
  (`parent`, `name`; a folder's stays when presence goes back to "never had it",
  see [What Is Remembered](sync-decision.md#what-is-remembered); what a look here did not
  find has no name in it once another item has its place), content version, a temporary name, the facts that
  recognize it (OneDrive's ID and eTag, hash, size, times, filesystem
  identity), the step that was begun (`begun`, one JSON value) and when sync
  last wrote it

A place is a folder's number and a name, never a path, so moving a folder
changes one row. A version is a number: both sides hold the same content when
their versions are equal, whatever their hashes are
([ADR 0005](../adr/0005-per-side-hash-baselines.md)). The filesystem identity
has the birth time where the filesystem records one, so that a reused inode
number does not pair a deleted item with a new entry (R-2.17.1). The size and
change time decide whether the hash fast path may trust the hash (R-2.2.4).

`synced` is a view over it: what both sides last agreed on, by path, for what
reads the synced state by path (the scanner, `status`, verification).

## `remote_tree`

What remote observation last saw of each manageable item: `item_id`,
`parent_id`, `name`, `item_type`, `hash`, `size`, `mtime`, `etag` and
`left_alone`.

`parent_id` is as OneDrive reported it, `''` for the synced folder. Its folder
may have no row, and `?` stands for one that was never told. The next look asks
about such an item ([sync-decision.md](sync-decision.md)). `left_alone` marks
what sync touches neither itself nor inside: the Personal Vault, a package, a
bundle, a shortcut inside a shared folder or an unusable name. A shortcut in the
drive itself has no row: the record of its shared folder says where it is.

An item OneDrive deleted has no row. The next look compares `items` with this
table, so a delete is found again after a restart.

Filters do not delete rows here. They are applied when a look is read, so a
filter that is taken away shows what OneDrive had without a new listing
(R-2.4.2).

`remote_state` is a view over it, by path. It leaves out what sync leaves alone
and what has no known place. Two items OneDrive has at one name
both appear, at the same path (R-2.12.6).

## `local_state`

`local_state` is the durable mirror of the latest admissible local snapshot:

- identity/materialization: `path`, `item_type`
- local facts: `hash`, `size`, `mtime`, `ctime` (regular files only; `0` for
  folders and when unknown)
- current filesystem identity: `local_device`, `local_inode`,
  `local_birth_time`, `local_has_identity`

Ignored content does not enter `local_state`. Full local observation replaces
the table with the latest visible/admissible local truth. A look applies the
current `contentFilter` again, so rows from before a reload do not count.

## `observation_issues`

`observation_issues` is the durable ledger for current-truth/content problems
that are not automatic retry scheduling. Representative rows include:

- invalid filename
- path too long
- file too large
- case collision
- local file read denied
- hash/inspection failure
- policy-disallowed content
- a change that waits (`change_waits`, with what for in `waits_for`), which each decision writes anew; the scan fills in
  `waits_for` of an item that waits for another one that is out of reach

Observation is the sole durable owner of the other rows of `observation_issues`. Worker-result
handling may discover a condition that should later appear there, but execution
does not upsert observation rows directly. The next observation pass is
responsible for proving and persisting that current-truth problem.

Observation-owned issue rows are reconciled through one observation-batch
mutation shape: a full observation pass replaces the stored issues of the
issue types it manages (see [sync-store.md](sync-store.md)).

Read-denied subtree boundaries are carried by `ScopeKey` on the corresponding
issue row instead of a second durable scope table. Derived truth reads use that
tagged boundary fact to block descendants.

## `retry_work`

`retry_work` is the durable ledger for exact work that was tried in vain, aligned
with the work of the latest plan:

- what the work is: `item`, and the step on it: `side` and `kind`
- where it was at its last attempt or plan, for `status`: `path`, `old_path`
- when it is tried again: `last_try_at`, when the last try was, and `wait`, how
  long after it the next one is due
- `attempt_count`, the tries in vain since the last success, failed or refused as
  stale, which sets the next wait and says when `status` lists it. A count belongs to
  what holds the work up: another `condition_type`, or none, starts another count
- `condition_type`, the condition only the user can clear that refused it

An item has one row for a kind of step on a side, so a file whose folder is renamed
keeps its attempts and its backoff. The store
refuses work that names no item. Each plan prunes the rows it no longer has a
step for.

## `waiting_work`

`waiting_work` is which work waits for which block scope to end, as the run
last worked it out: `item`, `side` and `kind`, its `path` and `old_path` for
`status`, `scope_key`, and `last_try_at`, when it last went to a worker (0 for
never). `last_try_at` of `retry_work` is another time: when a failure was
recorded, which its `wait` counts from. `waiting_work` does not decide whether
work is blocked: a run asks the open scopes. The last try orders the trials of
a scope ([retry.md](retry.md)). It says what `status` shows a scope to hold up,
and it keeps a scope whose time has passed until the next run's plan takes that
work up again. Work that only waits has no `retry_work` row, since it did not
fail, and work that failed before keeps its row while it waits.

## `block_scopes`

`block_scopes` stores active timed shared blocking conditions that outlive a
process:

- identity: `scope_key`
- timing: `trial_interval`, and the next trial as `last_try_at` and `wait`

`block_scopes` is timing and lifecycle authority only. What waits for a
scope is in `waiting_work`.

- a scope stays until its next trial is due, whether or not anything is blocked
  under it; past that time it stays only while `waiting_work` names it

The target persisted scope families are:

- `service`
- `throttle:target:drive:<driveID>`
- `quota:own`
- `disk:local`
- `perm:dir:write:<path>`
- `perm:remote:write:<boundary>`

`scope_key` remains the durable identity referenced by `waiting_work`. Runtime
and read-side code recover scope semantics from that key via
`DescribeScopeKey`; SQLite does not persist a second copy of parsed scope
metadata.

Read-denied subtree boundaries continue to use `perm:*:read:*` keys, but only
as boundary tags on `observation_issues`. They are not persisted as
`block_scopes`.

## `observation_state`

`observation_state` is the single durable owner of per-mount observation
identity and cadence:

- `content_drive_id`
- `cursor`
- `next_full_remote_refresh_at`
- `sync_root_bound`, `sync_root_device`, `sync_root_inode`, `sync_root_fsid`,
  `sync_root_birth_time`, `sync_root_token`: the fingerprint of the local sync
  folder this state was built from (the birth time is zero where the
  filesystem records none)
- `sync_root_rebind`: an explicit `drive rebind-root` is pending
- `releasing`: the local tree of a removed shared folder is being let go of, so
  what is missing here was let go (sync-engine.md)

The cursor and the next-refresh deadline are committed atomically with the
remote observation writes they belong to. The stored next-refresh deadline makes periodic remote full-refresh
cadence restart-safe in one-shot and watch mode without persisting a fake
durable observation mode. Runtime decides the interval from the current remote
observation capability:

- delta-based watch path -> next full refresh in 24 hours
- enumerate-only watch path -> next full refresh in 1 hour

Whole-drive observation remains delta-based. Mount-root observation is
capability-driven:

- business/sharepoint mount roots skip folder delta and stay enumerate-only
- personal mount roots prefer folder delta, but may fall back to recursive
  enumeration until a later delta pass succeeds again

Local watch safety-scan cadence is runtime-owned rather than persisted in
SQLite.

`content_drive_id` identifies the remote drive for the mounted content root that
owns the DB and cursor. Every item in the DB is asked for in that drive.

The sync-folder fingerprint is recorded in the same transaction as the first
committed local snapshot (never by a dry run) and is never overwritten by a
scan. Binding first writes a random token as the extended attribute
`user.onedrive-go.root` on the folder and records it. Engine startup and every
full scan compare the folder at the sync path against the record:

- when the record has a token, the token alone decides: the same token is the
  same folder whatever its inode is now (FUSE, SMB and FAT inode churn, macOS
  fsid renumbering), and a missing or different token is a different folder
  (rm -rf and mkdir may get the inode back, never the token);
- without a token (a filesystem with no user extended attributes) the inode
  must match, and the filesystem by `statfs` fsid when both sides have one,
  otherwise by device number; a btrfs subvolume root (inode 256) also needs the
  device to match, because sibling subvolumes share fsid and root inode.

A token that does not read back after it is written counts as no token. A folder
or marker that cannot be read (no free file handle, a denied right, an I/O
error) says nothing about which folder it is: `RootIdentity` fails, the refusal
names that reason and not `drive rebind-root`, and a shared folder's state is
kept (`TestResolveExpectedSyncRoot_AMarkerThatCannotBeReadSaysNothing`,
`TestNewEngine_ASyncFolderThatCannotBeReadIsNotCalledAnother`). A
marker found on the folder at startup while the state has no binding (after
`drive reset-sync-state`) is ignored, because the bind replaces it. The
expected identity has one owner per engine (`SyncRootIdentity`): the executor
and every local observer read it there, so the token a bind adds is enforced
everywhere at once, and mark-and-bind is serialized; if the store already
holds a binding, the folder is re-marked with the recorded token.

A mismatch is `ErrMountRootUnavailable`, so an unmounted disk, a wiped folder
or a re-pointed symlink is refused instead of scanned as a deletion of
everything. A state that has synced items but no recorded
folder is refused the same way. Every refusal of another folder for a primary root (startup,
full scan, remote delete) says whether the folder lacks the
`user.onedrive-go.root` marker (replaced, or copied or restored without
extended attributes) or carries a different one, and names `drive
rebind-root`. `drive rebind-root` (which shows the
remembered and present file counts and asks for confirmation) clears the
fingerprint and sets `sync_root_rebind`, so the next start binds the folder now
there (R-6.2.12).

Remaining gap: on a filesystem without extended attributes and without
recorded birth times, a folder recreated at the same path that happens to get
the same inode on the same filesystem is accepted; the delete-safety hold
(R-6.2.5) is then the guard.

## `kept_local_folders`

`kept_local_folders` lists the items (`item`) that are folders OneDrive no
longer has and that stayed here because they hold only content sync ignores.
The step that deletes such a folder writes the row. While it is there, the
folder is neither new here nor deleted, so sync does not make it on OneDrive
again, empty (R-2.17.2). It holds while the folder is as the step that would
delete it found it, at `mtime`. The store passes the rows on (`Known.Kept`) and `Recognize`, which knows
the folder's entry from that of a link to it, compares the time: once anything has come or gone in the folder, the delete is
tried again, and the folder goes when nothing is left in it
(`TestSteps_AFolderKeptHereGoesOnceNothingIsLeftInIt`). A row goes when the
folder is gone, or holds something sync sees.

## `lost_items`

`lost_items` lists the items, by their ID on OneDrive, that a full listing lacked
after OneDrive asked for differences to be uploaded (R-2.15.3). One of them that
a direct read finds gone goes up again; one that is not listed here was deleted.
An item stays in the table until OneDrive answers about it: its own read finds it
or finds it gone, or a later window has it. A later listing that lacks it too says
nothing about why, so it takes nothing out
(`TestRunOnce_WhatOneDriveLostStaysLostUntilItAnswers`).

## `held_deletes`

`held_deletes` lists the deletes the last live plan held: `item_id`, OneDrive's
ID of the item, `side` (`local` or `remote`, where the delete would remove
content), and what the user is shown of each, `path`, `reason`
(`side_vanished`, `too_many` or `mount_point_gone`) and `item_type`. An item
without an ID was never on both sides, so no delete of it can wait: the store
refuses such a row. `sync --confirm-deletes` releases exactly these rows,
matched by ID and side. Every live plan replaces
the table; the decision reads it only as the set a confirmation approves.

## `delete_ledger`

`delete_ledger` records every local or remote delete sync ran without the
user's confirmation: `side`, `path` and `committed_at` (Unix nanoseconds, the
store's clock at commit). The step that deletes writes its row in its own
transaction (`CommitStep`) and prunes rows older than the 24-hour window in the
same write. The engine counts the rows inside the window per side for each plan
(a read, so a dry run holds the same deletes without writing), and the
proportional rule adds them. A delete the user confirmed is never recorded, nor
are the local deletes of a removed shared folder's release, which are not the
user's and delete nothing on OneDrive. `sync --confirm-deletes` clears the
sides it approved.

## `local_hash_cache`

`local_hash_cache` keeps a full scan's hashing durable before the pass that
would commit it: `path`, `hash`, and the facts the fast path requires to
still match, `size`, `mtime`, `ctime`, `local_device`, `local_inode` and
`local_birth_time`. The scan's hash phase writes it in batches of 256 as it
goes and the next scan reads it once at start. A committed local snapshot
prunes rows of files an item now has and of files the snapshot no longer
has, so the table empties once the first pass has committed. A dry run
reads and writes the copy in its scratch store only.

## `unread_folders`

`unread_folders` has the folders here that the last scan could not or did not look into,
and in `since` the look at which each went out of sight. What went missing no
later than that may be in there; what goes missing afterwards is gone
([sync-decision.md](sync-decision.md), Recognize 3). A folder leaves the table when
a scan looks into it again.

The rows come from the scan alone (`ScanResult.NotRead`), and not from the findings that `status` shows,
so nothing that is found of a path changes what is known of a folder there. A row says
which folder it is: its path, why nobody looked into it, and its file number, zeros where nothing tells
(a mount, a link that leads nowhere). Another folder that comes to the path is another row with a look
of its own, and so are two folders at one path, and a folder that moved (`unreadFoldersTx`,
`TestRunOnce_AFolderThatCannotBeReadIsNotTheOneThatWasThereBefore`).

## Schema Discipline

`internal/sync/syncstore/schema.go` owns the canonical schema directly. Fresh DBs
bootstrap that schema in one transaction, seed the zero-or-one-row
`observation_state` table when absent, and reopen against the same shape.

Existing DBs are trusted only when every table, index, trigger and view is exactly as
this version makes it. The store never migrates: a store whose generation
marker names an older generation is rebuilt from scratch at engine startup
(R-2.5.9, `sync-store.md`), one that names a newer generation is refused
unmodified, and any other stale or incompatible shape is rejected loudly so
startup can require an explicit mount-state reset instead of guessing
forward.
