# 0025. OneDrive's recycle bin is the trash: no local copy of what sync removes

- Status: accepted
- Date: 2026-12-24

## Context and problem

When a file is deleted or replaced on OneDrive, sync deletes or replaces the copy here. OneDrive already keeps the deleted item in its recycle bin and the replaced one in its version history. Sync also kept a second copy in a trash of its own on this computer for 30 days, with no size limit. That copy had to survive crashes, other filesystems and hostile folders, belong to the right drive, move with a changed account and be handed over by a removed shared folder. Is it worth having?

## Decision drivers

- no user data lost ([ADR 0002](0002-never-lose-user-data.md))
- one obvious place to get a file back
- the smallest correct design
- disk use a user can predict

## Considered options

### No local trash; OneDrive's recycle bin and version history are the way back

- Good: one place to look, on every device, with nothing to configure; a delete frees space; about 1,100 lines, three commands and their tests go
- Bad: no way back once OneDrive's own retention ends or its bin is emptied; an item deleted from somebody else's shared folder can be restored only by its owner; a program still writing through an open file loses that write
- Failure modes: a bug of ours that deletes the wrong file here has one net fewer; the content check before every delete is that net

### Keep it, with a size limit

- Good: bounds the disk use
- Bad: all the code stays, plus a rule for what to drop first; the large files a user would most want back are the first to go

### Keep it, off by default

- Good: nobody pays for it unasked
- Bad: all the code stays, for a path hardly anyone runs

### Put files in the desktop's trash

- Good: a familiar place
- Bad: a different mechanism on macOS, on Linux desktops and on servers, which have none; Microsoft's own client did this and stopped

### Keep it only for shared folders

- Good: covers the case where the user cannot restore the item
- Bad: two rules for one action, and the hardest part of the code (whose trash is a removed shared folder's?) is the part that stays

## What other clients do

Checked on 2026-12-24. Microsoft's OneDrive client stopped putting files deleted in the cloud into the computer's trash in a rollout announced for May 2026 (message centre item MC1269861, read through reports of it). [abraunegg/onedrive](https://github.com/abraunegg/onedrive/blob/master/docs/application-config-options.md) deletes them unless `use_recycle_bin` is set. Nextcloud's `moveToTrash` is off by default, and so is Syncthing's file versioning, although Syncthing has no server to restore from. Dropbox keeps a hidden cache for about three days.

## Decision

Sync keeps no local copy of what it deletes or replaces. In exchange, it deletes or replaces a local file only when the file's content is proven to be the synced version: a matching size and modification time is no longer enough, and a file whose synced content is unknown is kept.

## Consequences

`trash list`, `trash restore` and `trash empty` are gone, with `internal/localtrash`. An existing `trash` folder in the data directory is left alone; the user may delete it. The user documentation says how to restore a file and that only the owner can restore one in a shared folder. A few microseconds remain between the last check and a download's rename in which another program's save is replaced.

## Confirmation

Tests tagged `Validates: R-6.4.9`; every engine test's no-loss invariant counts only the two sides, OneDrive's recycle bin and its version history.

## Retirement proof

Evidence of a file lost here that OneDrive's recycle bin or version history did not hold.

## Reversal plan

Restore the package from the commit that removed it; the verified delete is the one place a file leaves the sync folder.
