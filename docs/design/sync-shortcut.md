# Sync Shortcut

GOVERNS: internal/sync/syncshortcut/protected_roots.go, internal/sync/syncshortcut/shortcut_protected_root_types.go, internal/sync/syncshortcut/shortcut_folder_sighting.go, internal/sync/syncshortcut/shortcut_root_place.go, internal/sync/syncshortcut/shortcut_root_waiting.go, internal/sync/syncshortcut/shortcut_root_planner_ack.go, internal/sync/syncshortcut/shortcut_root_planner_cleanup.go, internal/sync/syncshortcut/shortcut_root_planner_topology.go, internal/sync/syncshortcut/shortcut_root_state.go, internal/sync/syncshortcut/shortcut_root_status.go, internal/sync/syncstore/store_shortcut_root_status_read.go, internal/sync/syncstore/store_shortcut_roots.go, internal/sync/syncshortcut/shortcut_topology.go, internal/sync/syncshortcut/shortcut_test_seams.go, internal/sync/syncshortcut/doc.go

Implements: R-2.10, R-2.14

## Overview

This family owns the parent-side shortcut subsystem: where each shared folder
is and is to be, its lifecycle, the record of both, what the parent
drive's own sync leaves alone for it, and the status view. It decides from
values and writes the record. The effects (Graph calls, folders made and moved, child
work published) are the engine's: `placement` in `engine_shortcut_place.go`
([sync-engine.md](sync-engine.md)).

## Where a shared folder is: two facts, one rule

A `Place` is the item ID of the containing folder (empty for the top) and a
name, never a path, so a folder above that is renamed or moved changes no
place. Each record holds:

| Fact | Fields | Written by |
| --- | --- | --- |
| The shortcut's place on OneDrive | `Online` | the change list, and this client's own move of the shortcut once OneDrive answered |
| The shared folder's folder here | `LocalPath`, `LocalRootIdentity` | the local scan, wherever it finds that folder; this client's own create or move of it; a move of a folder above it, as for every synced item (`moveSharedFolders`). `LocalPath` is where it was last seen, and stays until it is seen elsewhere. Both are cleared only once a scan found that the folder is gone, or nowhere (`ShortcutRootRecord.Gone`, `Nowhere`). No identity means that there is none yet |
| Whether that folder is asked for | `Doubt`, as `FolderUnfound` | set by the first scan of another sync folder or with another store that did not meet it; cleared once it is met or another is put there |
| Whether a disk may hide that folder | `OutOfSight` | set by a scan that did not meet the folder and met a disk that had come, or found the one the folder was on gone; cleared once the folder is met or another is put there |
| The place both last had | `Agreed` | set when the two are the same place |

A record is of one shortcut and one shared folder (`ShortcutRootRecord.ID`), and the
sync data of the shared folder is named by both. A shortcut that leads to another
shared folder has a record for each.

A folder is known by its inode and creation time, on any filesystem
(`synctree.SameFolder`): a restart can give the disk another device number, and
xfs makes its filesystem ID from that number. Without creation times it is known
as the sync folder itself is (R-6.2.12), and a folder with the recorded inode on
what seems another filesystem may be it (`synctree.MayBeFolder`): it is then
neither gone nor the user's own. A scan writes a changed device number into the
record, and what it could not read this time stays as recorded
(`RootIdentity.Knowing`).

The identity says too which mount the folder is in below the sync folder: the top of the innermost
one, itself or a folder above it (`RootIdentity.Mount`, `synctree.InMount`). It is read with every
identity, so this client's own create records it as well: a scan does not go into a disk without
`cross_filesystems`, and never meets a shared folder there. A folder that is not found is judged by
it as the drive's own folders are (`FileIdentity.MayHide`, [sync-decision.md](sync-decision.md)):
while another mount is at its place, or none, a disk came or went and nobody deleted the folder
(`TestRealMounts_OneThatComesOrGoesLeavesASharedFolder`). The answer cannot wait for the drive's own
folders: without `cross_filesystems` the disk around the shared folder is no synced item, and
nothing is recorded of it. The scan adds what it saw of those (`fullScan.hides`), for a shared
folder that was moved into a folder just before a disk covered that.

`NextPlaceStep` takes the three facts and what the scan just made says of the
folder:

- The place both should have is decided by the rule an item of the drive's own goes by
  (`syncdomain.ChangeOfPlace`, `PlaceChange.WinsOverOneDrive`): OneDrive's, unless the user
  did more here than OneDrive did there. So when both sides moved OneDrive's wins, and a new
  spelling there yields to a move here.
- The folder is unknown: nothing. It is gone, and OneDrive has the shortcut at the
  agreed place, in whatever spelling: remove the shortcut. It is gone, and OneDrive moved or renamed the
  shortcut: that outlives the delete, as with an item of the drive's own, and the
  folder is made at the new place. There is none yet: make it at that place, which is
  the same case, with no place agreed. It is not at that place: move it. The
  shortcut is not at that place: move the shortcut. Else both are, and it is
  the agreed one.
- A temporary name (`.shared-folder-set-aside-…-N`) is no place. On either side it
  reads as the agreed one, in this function and nowhere else. It has a part made of the
  shortcut's item ID, so it is known when the sync stores are lost, and what a user calls a folder
  is never taken for it (`TestProtectedRootOfDirectory_ANameLikeATemporaryOneProvesNothing`,
  `TestRunOnce_ANameLikeATemporaryOneIsTheUsers`).

The sync mode says which side may change (`PlaceStep.AllowedIn`): download-only
moves and removes no shortcut, upload-only makes, moves and removes no folder
here, and the last sync of a removed shared folder, which does both, runs in a
two-way sync only. The place comes before the mode: what stands in the way and
does not leave by itself is said in every mode, and only when nothing does is it
the mode that holds the step back (`modeHolds`). No other fact is kept and nothing is guessed: a move, a
rename, a swap, a renamed or moved folder above and a freed name are all this
comparison.

### Three answers about the folder here

A `FolderSighting` is there, gone or unknown, and it is made in one place, the
local scan (`shared_folder_sighting.go` in `syncobserve`,
[sync-observation.md](sync-observation.md)). A folder the scan's walk does not
meet is looked for once more through every folder of the sync folder, those
sync leaves out too:

| The second look | Answer |
| --- | --- |
| finds it where sync looks, since it moved during the walk, or in another shared folder's folder | there |
| finds it in an ignored or excluded folder or behind a link | unknown, `FolderOutOfReach` |
| finds a folder with its number on a disk without creation times, where neither it nor a move of this client's was | unknown, `FolderMaybeAt` |
| finds something else where it was, also under another name that OneDrive takes for the same (`TestRunOnce_ACopyWithTheSharedFoldersNameInAnotherCaseIsNotUploaded`) | unknown, `FolderReplaced` |
| finds another disk where the folder was than the one it was on, or none, or meets a disk that was not there when its folder was synced (`folderLook.noteDisk`), or an earlier look did and none has found the folder since | unknown, `FolderOutOfSight` |
| cannot read a folder, meets a disk that sync does not go into, or a followed link leads nowhere | unknown, `FolderPathUnread` |
| finds the folders changing all the while, ten readings long | unknown, `FolderKeptMoving` |
| none of these | gone |

A disk is new to one look only: the decision after it takes the disk as synced. So that a
folder moved under it stays out of sight at the looks after, its record says so
(`ShortcutRootRecord.OutOfSight`), set and cleared by the rule that the folders of the drive's
own have (`synctree.IsOutOfSight`): from the look at which a disk came or went until one that
finds the folder (`TestRealMounts_ASharedFolderMovedUnderADiskIsNotGone`,
`TestPlanFolderSightings_AFolderOutOfSightIsGoneOnlyAfterItWasFound`). A folder that the user
deleted between the same two looks waits as well; removing the shortcut on OneDrive settles that.
Nothing is kept of a folder that sync leaves out, so a disk in one always counts as new: the shared
folder can have been moved there before the disk came. So with
`cross_filesystems` a folder that the user deleted while there is such a disk waits, also once the
disk is gone; without the setting one waits for as long as any disk is there. One that was
deleted on its own disk, which is still mounted, is gone
(`TestRealMounts_ASharedFolderDeletedOnItsDiskIsGone`).

Removing the shortcut cannot be taken back by the user, and waiting costs
nothing, so only that last line says gone. It is not recorded: it goes from the
scan to the placement after it and is worth nothing later. Unknown is recorded
as `waiting`, or `removed_release_pending` for a removed shared folder, with the
sentence `status` shows; nothing decides by it. Meanwhile the path where the
folder was is kept from the drive's own sync, so a copy standing there is not
uploaded as the user's own.

One look at folder after folder is no proof: a folder that moves meanwhile to where the look
has been is met nowhere. So before it says gone, the look proves what the scan proves of the
drive's own items, by the same method (`treeReadings.prove`,
[sync-observation.md](sync-observation.md)): the folders it read, those sync leaves out too, all
held at one moment what was read. An answer other than gone needs no such proof and costs one
look. The answers are made of what was read alone, once each time the look has gone through the
folders: what stood where the folder was, and which disks were on the way there
(`metAtPlace`). Asked of the disk again, what spoke against gone could have ended, with nothing
proved (`TestFullScan_WhatStoodInTheWayAndWentMakesNoSharedFolderGone`,
`TestRealMounts_ADiskThatComesBackDuringAScanMakesNoSharedFolderGone`,
`TestFullScan_ASharedFolderMovedBehindTheLookIsNotGone`,
`TestFullScan_ASharedFolderThatMovesDuringAScanIsNeverGone`,
`TestRunOnce_ASharedFolderMovedToAndFroDuringTheScanIsNotDeleted`).

A folder has one path of its own, and with `follow_symlinks` others behind a link that
leads to it. The sighting names its own path, whichever the scan meets first: nothing is
put behind a link (R-2.4.6), so a shortcut could never follow there. Only a folder that
is nowhere else, as when the link leads out of the sync folder, is at a path behind one.

`placement` goes over the records, removed ones first since they free names,
until none of them moves any more, before the plan and again after its steps:
what one leaves, another may wait for. When what is in the way at a place is
itself leaving it (another shared folder that is to move or be removed, an item
of the drive that its own sync is to move or delete), and somebody waits for the
place this one has now, this one steps aside under a temporary name. So a ring of
any length comes apart, one through the user's own folders too, and nothing else
gets a temporary name. A place is the same to OneDrive in whatever case its name is
(`Place.IsSameOnOneDrive`, `TestRunOnce_ANameInAnotherCaseIsWaitedFor`).
A folder steps aside only for the place its shortcut has,
and a shortcut only once both sides agreed on a place, so the name it is to have
is always known.

Whether an item of the drive's own leaves is the decision's to say
([sync-decision.md](sync-decision.md), Whether a name becomes free). The placement
comes before the plan, so it has the decision made ahead of it
(`decideAsLookedAt`), only when such an item is in the way or a folder is to be made, and once for all shared
folders. That one is asked and not carried out. It is made from the same look as the
plan, an item of the drive's own at a name kept for a shared folder included (What the
parent drive's sync leaves alone), so the two cannot disagree
(`TestRunOnce_ASharedFolderSwapsNamesWithAnItemOfTheUsers`,
`TestRunOnce_AnOwnItemAtTheShortcutsNewNameLeavesForItsOwn`). While the delete of the
item is held, nothing steps aside or goes back, and the reason for the user says that
the delete waits for a confirmation
(`TestRunOnce_ANameWaitsForTheConfirmationOfADelete`). The same holds while a transfer
runs that uses the name, or whose item leaves the name after it: that can take hours, and
no shortcut has a temporary name for so long. The decision is asked then also when nothing
stands at the place yet, since a folder put there would have a whole download thrown away
(`TestRunWatch_ASharedFolderWaitsForTheNameOfAFileThatIsBeingTransferred`). A placement without a scan just
before it (after a listing of OneDrive, after the plan's steps, after a removed
shared folder's last sync, in a watch's own scan) has no decision to ask. It leaves a
shared folder with an item in its way as it is, its reason too, and the next plan
decides, which a listing or a watch's scan then asks for. One after which nothing
changed and nothing is undecided asks for none
(`TestLoop_ASharedFolderAtTheNameOfTheUsersFolderWaitsForThePlan`,
`TestLoop_AListingWithAShortcutAsItWasAsksForNoPlan`).

The decision is asked as well before a folder is made for a shared folder: none is made
in a sync folder that shows nothing while the deletes on OneDrive wait for the user
(R-6.2.5; [sync-decision.md](sync-decision.md), Deletes That Wait for the User), nor in
one from which all that sync knew there went since the look (`isEmptied`). The shortcuts of
folders deleted here are passed to that hold whatever the sync's direction (`deletedHere`), as
the drive's own items are; a download-only sync removes none. A
placement that follows a plan reads what that plan held from the store; one after a
listing, or a watch's own scan, leaves the folder to the next plan
(`TestLoop_NoSharedFolderGetsAFolderInASyncFolderThatShowsNothing`).

The decision says too which folder on OneDrive a containing folder here is
(`syncedFolderAt`), when it is not where the store has it (`StandsAt`;
`TestPlacement_TheFolderThatTookAPathIsTheOneAtIt`): a followed link has the
identity of the folder it leads to, and by that alone the shortcut could go to the
link's folder. The placement asks and does not match by itself.

A containing folder that is not at its place here yet, or not on OneDrive
yet, is the drive's own sync to make, and nothing is done until then. When
OneDrive has given the shortcut's new place to an item that stays, that side wins
and the folder here goes back (R-2.4.21). One whose agreed place was lost with
the record while its shortcut had a temporary name waits until the user renames
the shortcut.

A shared folder whose folder is known syncs wherever that is. While its folder
and its shortcut cannot come to one place it is `active` with the reason for the
user (`HeldBack`): a name OneDrive refuses, a place of its shortcut that the
filters exclude, a parent folder that is not on OneDrive yet, a name something else
has. One whose folder is not known, not made or perhaps gone waits (`Waiting`), and
so does one whose folder the user moved to where the filters exclude it, wherever
that is: it does not sync there (`TestRunOnce_ASharedFolderTheSettingsLeaveOutWaits`).

### Deleting a shared folder's folder is a delete

A shared folder's folder that a scan found gone is one more item the user deleted
here. Its shortcut goes only after the delete-safety hold has judged it with the
plan's own deletes ([sync-decision.md](sync-decision.md)): `deletedHere` gives
the hold the shortcuts, `placementScan.judge` takes its verdict, and the
placement after the plan removes what may go. A held one waits, and
`sync --confirm-deletes` lets it go with the rest. A removal is no step of the plan: the
placement tells it, as a folder deleted on OneDrive, and a sync that leaves OneDrive as it
is counts it as held back by its direction (`stepPlan.deferShortcuts`)
(`TestRunOnce_TheRemovalOfADeletedSharedFoldersShortcutIsToldAndCounted`).

Everything is safe to repeat. A stop between an effect and its record leaves
places that the next scan and the next change list tell again.

### What the user is told

A folder that a placement makes or moves here is told and counted as any other
(`placed.did`,
`TestRunOnce_ASharedFoldersFolderMadeOrMovedHereIsToldAndCounted`). A temporary name is
not told: the move that ends it names the folder as both sides last knew it
(`ShortcutRootRecord.NamedPath`), and is none when it gets that name back. Where no name
is known, since the shortcut was removed and came back, the folder is told as made
(`TestEngine_ATemporaryNameOfASharedFoldersFolderIsNotTold`).

The local copy of a removed shared folder is deleted here, which is told and counted as
every delete: each file and folder in it by the shared folder's own last sync, as it
leaves, and the emptied folder by the drive (`removeEmptiedFolder`). What stays is told
as kept, not as deleted
(`TestRunOnce_TheLocalCopyOfARemovedSharedFolderIsToldAndCounted`).

### In a dry run

A dry run makes the same placements on the copy of the store, and only the effects are left
out (`placementPreview`). A shortcut that is moved or removed is so in the copy. A folder
that would be made or moved here is told as planned and the disk stays, and so does the
record of one that has a folder: nothing recorded says of the disk what is not so. The
shared folders are then handed over as in a sync, and each has a dry run of its own:

- one with a folder here in that folder, also when it would move
  (`TestRunOnce_APreviewSaysOfTheSharedFoldersWhatTheSyncDoes`);
- one that has yet to get a folder in an empty temporary one, with its state and its locks
  beside it (`previewInScratch`), since that is what the sync would start with. Its run
  command has no folder identity;
- a removed one in its folder, where the survey of the release says whether everything
  would go (`previewRelease`). The drive's part, the emptied folder, is told after it
  (`tellPlannedFolderDeletes`). Nothing is acknowledged or cleaned up.

Whether a folder can be made or moved is read from the sync folder after each earlier
effect, those of the plan's own steps included: a shared folder can go into a folder that
the plan makes, or to a name that it frees. To say that without doing it would take a
second model of the sync folder. So a shared folder that is still held up in the copy at
the end is named with the reason that `status` would give (`shortcutRoots.notPreviewed`),
and so is each change of the drive's own items that waits, such as for a name that a shared
folder leaves (`previewUnsynced`, `TestRunOnce_APreviewSaysWhatItLeavesOut`,
`TestRunOnce_APreviewNamesBothOfTwoThatSwapNames`).

### Where that is kept

Where the user has put a shared folder here is their decision, as a drive's `sync_dir`
is, and can be worked out from neither OneDrive nor the local tree. So it is not in the
state database, which may be made anew at any time, but in a file beside it,
`<state database>.shared-folders.json` (`config.SharedFoldersPath`,
[ADR 0027](../adr/0027-where-a-shared-folder-is-has-its-own-record.md)). A rebuilt,
reset or damaged database and `drive rebind-root` leave it alone; a purge deletes it.

The file has a version, its records, and the SHA-256 of their bytes. Reading it has three
answers and no fourth (`readSharedFolders`):

- there is none: this drive has no record yet;
- it is read;
- it cannot be read. When the version is a newer one, a newer version of the program wrote it:
  the drive is skipped, as for a newer database (R-2.5.8), and the file stays. When the sum or
  the form is wrong it is damaged. When the disk gives an error, that error is the answer.

At the start of a sync a missing or damaged file is made anew (`KeepSharedFolders`, below). From
then on the drive has a record, and one that is missing or cannot be read ends the pass before
it plans: taken for "no shared folders", every friend's folder would be the user's own.
What would not read back as it was is not written: an invalid UTF-8 byte, which JSON has no
letter for (`encodeSharedFolders`). A folder here with such a name keeps the place it had in the
record and waits, `status` asking for another name, since OneDrive takes none that is not
UTF-8 either (`FolderNameUnusable`).

The drive's `SyncStore` is its one owner. Every change reads the file, plans, checks the
change of state and replaces the file atomically, under one lock
(`changeShortcutRoots`), and logs of each record that differs what it was, what it is and
the sentence that says why, whoever changed it: a placement, a listing or a scan. A second process is kept out by the store's own lock
([sync-store.md](sync-store.md)); `status`
reads whichever whole file is there. No transaction covers the file and the database, so
the order is fixed, and a stop between the two has the same told again:

| Written first | Then | After a stop in between |
| --- | --- | --- |
| the shortcuts a change list tells of | the cursor of that list | the list comes again |
| what a scan saw of the folders | the scan's rows and the sync folder's identity | the next scan sees it again |
| the row of a folder this client moved, on disk already | the shared folders below it | the next scan finds them by identity |
| no cursor | an empty record, where there was none | there is still none, and the same is done again |

The last line is for a record that is missing or damaged at the start (`KeepSharedFolders`):
the database would otherwise go on from a cursor behind which the shortcuts are never
told of again.

### Which folder, when none is known

A shared folder that has none looks at its own place alone, after a scan
(`engine_shortcut_recognize.go`). What stands there becomes its folder when it is empty,
or when every file in it is the shared folder's by path, size and hash: nothing in it
can then reach anybody new. What is the shared folder's is its change list from the start,
taken by the last word on each item, less what is in a folder the list deletes, of which it
names the folder alone. Anything else stays, and the shared folder waits, `status`
naming the folder and the first thing in it that is not in the shared folder on OneDrive.
What the shared folder's own sync would leave out counts for nothing. Folders elsewhere
are the user's own, whatever is in them. That one rule is for a new shortcut, for a lost
record, and for the user's own copy or a restored one in the place of a known folder;
there an empty folder says nothing, since it may be where a disk that is not mounted
was.

The first scan of a sync folder with a store that knew none (a database made anew,
`drive rebind-root`) sees no deletes. A shared folder's folder that is there, moved while no sync ran, takes
its shortcut along as ever. One that is not there may be a copy under any name, which
only the user can tell: the drive's sync stops with `ErrMountRootUnavailable` before it
plans anything (`shortcutRoots.unfound`), so no copy of a friend's files goes into the
user's own drive, and `status` asks for the folder at the place it had, or first to make readable what
the scan could not read (`TestRunOnce_ASharedFolderIsNotAskedForWhileAFolderCannotBeRead`). The rule above
then takes what the user puts there, an empty folder included. That it is asked for is on
its record (`Doubt`, `FolderUnfound`), so the next scan does not take its absence for a delete.

A folder that stands at a shared folder's place and is not taken may still be the shared
folder's, or a copy of it, and must not go into the user's own drive. So the record has the folder's
identity as one that may be its folder (`ShortcutRootRecord.MayBe`, `FolderDiffers`). From
then on it is known by which folder it is, as the taken ones are: the drive's own sync leaves it
alone wherever it goes, also when the shortcut is renamed meanwhile, `status` names it and the
first file that differs, and no sync of the shared folder runs in it. The rule above takes it
once nothing differs, and the wait ends when it is gone, which deletes nothing. What
was the drive's own stays its own for as long as it is here, also when OneDrive deleted it and
gave its name to the shared folder (`SyncStore.HasOwnAt`, `SyncStore.HasOwnFolder`): it is in the
way, and the user is asked to move or rename it, never to copy what is in it. Its old path is
not its own once it has gone to another name here, or was deleted here and has another name on OneDrive. The items alone know this, so three folders are
not known as the drive's own: one kept here when the store was rebuilt, one that the user's filters
left out while OneDrive deleted it, and a copy of one at the place of another shared folder. They
wait like a folder that was never synced. A folder of the user's own, never synced, at the place of
a new shared folder waits the same way, since nothing tells it from a copy whose record was lost:
out of the sync folder and back under another name, it is theirs
(`TestRunOnce_TheUsersOwnFolderAtANewShortcutsPlaceComesBackAsTheirs`).

So wherever sync cannot tell whose a folder is, `status` says that it may be the shared folder's or
the user's own, and what to do with their own: move it out of the sync folder, and put it back after
the next sync, under another name where the shared folder has this one. Another name alone changes
nothing, since the folder is known by its identity. `status` never says to copy anything into the shared folder, and says that others see what
is put there (`TestRunOnce_TheAdviceForAFolderOfTheUsersOwnKeepsItTheirs`,
`TestRunOnce_AnOwnFolderWithTheNumberOfASharedOneComesBackAsTheirs`).

In a sync folder that the store does not know, the drive goes on beside such a folder only when that
folder is known to be the one asked for: otherwise that one may be anywhere here under
another name. What was synced there decides (`placement.wasSyncedAt`), as the shared folder's own store has it:
every file and folder it synced is there, and at least one file that is not empty has the
content it was synced with. Names alone say nothing, since any two folders can have a
`README` in them, nor does an empty file, which is the same in any folder, and OneDrive's listing says nothing for certain, since others change it and it
may be refused. Without that evidence, with that store lost or every file edited, the
drive stops and `status` asks. What it asks depends on what is known (`waitsForFolderBack`):
the folder that was at the place is not in this sync folder; something is there that cannot
be told to be it, so the user undoes the edits and puts back what is missing, or moves it
out; or that folder was itself only one that may be its folder, so the user moves it out, whatever its
name is now, and puts an empty one at the place. When OneDrive does not open a shared folder that is asked
for, `status` does not offer an empty folder, which would stay empty.

A shared folder's own store is bound to its folder as a drive's is, and is rebuilt
when it is given another ([sync-engine.md](sync-engine.md)). So a folder taken by the
rule above gets what is missing in it and deletes nothing.

Limit. A folder that nothing says is a shared one is the user's own and is uploaded to
their own drive, as any copy they make. That happens in two cases. When the record itself is
lost, and the user had put a shared folder elsewhere here than its shortcut was; it is then
made anew at its shortcut's place. And when a shortcut is removed on OneDrive, the sync
folder is copied and the shared folder's folder renamed in the copy, all before a sync:
nobody is asked for the folder of a removed shared folder. No file is lost, and none reaches
another friend. Two more follow from what a folder can show. When a shortcut is removed on
OneDrive while a folder that may be its shared folder's waits, that folder stays, with the
user's edits in it, and becomes their own (`TestRunOnce_AFolderThatWaitsStaysOnceItsShortcutIsRemoved`):
nobody is left who could take the edits. And a second whole copy that the user made of the
folder, put at its place in a copied sync folder, is taken for it, while the first is uploaded
as their own. An extended attribute on the folder would not settle it: a copy has it
too, many copies, backups and filesystems drop it, and it cannot hold the place both
sides agreed on.

### A folder deleted on OneDrive with a shortcut in it

A change list may name the folder alone, or the shortcut too.
A shortcut can have gone into that folder just before, and the list tells
nothing of that either, so no record says which shortcuts the folder could have held.
So when a list names any deleted folder,
`confirmUnreportedShortcuts` asks OneDrive for each shortcut the list does not
name, as for one that a full listing leaves out. It lists the folder the shortcut was
last in, each folder once, and only one that is not there is asked for by its item ID.
A list that names a shortcut both as there and as deleted, in any order, says neither, so
OneDrive is asked for that one too. A deletion names nothing but the ID, so for a shortcut
without a record the list's earlier report of it tells that it was one
(`itemConverter.isShortcut`, `TestRunOnce_AShortcutThatAChangeListNamesTwice`). Found by neither means removed. Found by one means
kept, at the place and leading to the folder that the answer says.

A lookup that failed is no answer. The shortcut's record says so (`Unanswered`) until
OneDrive answers and is otherwise as it was: `status` shows it, the log warns when it starts, and a
one-shot sync that ends with it left work. Its shared folder goes on syncing, and OneDrive is asked again: the cursor of that change list is not
saved, so the next pass reads the same list, while the drive's own changes in it are applied
(`RemoteObservationBatch.AskAgain`). A full listing does not repeat what is missing in it, so there the next full
listing comes soon instead, as after an item it could not confirm. A listing that does not
name a shortcut never removes it by itself (`PlanShortcutRootTopology`). A batch has one
fact for each shortcut, `ShortcutFact`: what was said of it last, except that a
report of its delete keeps where it was said to be until OneDrive was asked
(`TestShortcutTopologyBatch_HasOneFactForAShortcut`). A record that says no
drive, item or folder behind the shortcut is `target_unavailable`
(`TestPlanShortcutRootTopology_AShortcutThatLeadsNowhereIsNotSynced`).

A shortcut that now leads to another folder is, for the old one, a removed
shortcut: its folder here syncs its last changes and goes. For the new one it is a new
shortcut, with a record and a folder of its own, which waits as any other does while the
old folder is at its place.

### Two shortcuts to one shared folder

One of them syncs it: the one with a folder here, or else the first by path. The other waits
and says where the shared folder syncs. `SyncedBy` works that out from the records whenever it
is asked, so nothing has to be undone when the first one goes
(`TestRunOnce_ASecondShortcutToASharedFolderWaitsForTheFirst`).

## States

| State | Meaning |
| --- | --- |
| `active` | its engine runs; a reason says why it is not at its shortcut's place |
| `waiting` | it cannot be at its place yet, or another shortcut of the drive already syncs the same shared folder; the reason is for the user, and no decision reads it |
| `target_unavailable` | the shared folder cannot be read |
| `removed_final_drain` | the shortcut is gone; the last changes sync |
| `removed_release_pending` | they have synced; the emptied folder here is removed, and every pass tries. A reason says for the user why it is still here: it cannot be removed, it is where sync does not look, or it is not known where it is |
| `removed_child_cleanup_pending` | the folder is gone; its sync data is deleted. When that fails, the acknowledgement brings the cause, which stays in the record's detail until the next try (`TestRunOnce_StatusHasWhyARemovedSharedFolderIsNotCleanedUp`) |

A reason is one the user asked for (`Asked`: a one-way sync, the drive's
settings, a delete to confirm, a second shortcut to one shared folder) or not.
A one-shot sync that ends with one of the second kind left work and exits 1
(`LeavesWork`, `Report.SharedFoldersHeldUp`): the shared folder does not sync, or
its move is not on OneDrive, and what the user has at its place is not uploaded.

Each state's allowed changes, words for the user and run mode are one table row
(`shortcut_root_state.go`, `shortcut_root_status.go`). A change the table does
not have is refused by the store with an error that names both states
(`ValidateShortcutRootChange`).

## Ownership Contract

- Owns: the places, the rule, the lifecycle states, the record of them, the
  protected roots and the status view the CLI renders.
- Does Not Own: Graph calls, folders on disk, the child runner's lifecycle, or
  orchestration of several mounts.
- Source of Truth: the file beside the parent mount's state database.
- Allowed Side Effects: reading and replacing that file, and clearing the observation
  cursor when there is none.
- Mutable Runtime Owner: none. The engine owns the runtime; this family owns
  values and the record.
- Error Boundary: a state change outside the table is an error, never
  normalized.

It is its own family because both the store and local observation need these
types: in the engine, they would make both depend on it.

## What the parent drive's sync leaves alone

`ProtectedRoot` is one shared folder as the drive's own sync must treat it,
worked out from the records before each use and never stored: the folder with
that identity, wherever it is; the path where it was last seen; and the path of
the shortcut's place, unless an item of the drive's own is there, on its way out
or kept here.

The two paths are kept by name only from what is not known. An item of the drive's own
that stands there is seen by the scan and the watch like any other, with all that is in
it, and nothing seems to be missing because it could be in there
(`TestRunOnce_AnOwnItemAtTheSharedFoldersNameHidesNoDelete`,
`TestRunWatch_AnOwnItemAtTheSharedFoldersNameHidesNoDelete`,
`TestRunWatch_AnOwnFolderThatStaysAtAKeptNameSyncs`,
`TestRunOnce_AKeptOwnFolderAtTheShortcutsNewNameStaysTheUsersOwn`,
`TestRunOnce_AKeptOwnFolderThatComesBackToItsNameStaysTheUsersOwn`). It has to be proven
to be one, by its identity (`SyncStore.IsProvenOwn`); a file on its way up for the first time is one. That it is another folder than the
shared one proves nothing: so is a copy of that, or one restored from a backup or in a
copied sync folder, and to see one would upload a friend's files to the user's own drive
(`TestFullScan_OnlyWhatIsTheDrivesOwnIsSeenAtAKeptName`), and an own folder says nothing of
another kept path in it (`TestFullScan_AFolderKeptForOneIsNotSeenBecauseTheOneAboveItIsOwn`). On a disk that keeps no
creation times no folder is proven, since the number of a deleted one is used again: an
own folder at such a name stays out of sight there, and what is missing meanwhile waits,
until it has another name.

The engine of a shared folder leaves out the
drive's other shared folders in the same way (`OtherSharedFolders`), by identity:
one that the user moved into it is not uploaded to the wrong friend. No record of that
engine says where such a folder is. Its scan does: the paths at which it left out a folder by
identity and no record has them (`ScanResult.SharedFoldersAt`) are kept in the look that the plan is made from
(`protectedRootSet.asLookedAt`), and the executor asks about the same identities before each
write. So the plan makes nothing at a name that such a folder has here. What OneDrive has
under that name is left for a later look (`lookGaps.blocked`): the engine cannot move the
folder, so it looks again after a while and not at once.

The one that was moved is in a known place. It syncs there, and a removed one syncs its last
changes there and leaves. Its shortcut stays where it is, since no shortcut goes into a
friend's folder, and `status` asks the user to move the folder back (`WaitsInAnother`). When
the outer shared folder is removed, its folder stays around the other one until that is moved
out or leaves, which `status` says (`Draining`), and the end of its last sync takes away
nothing that is in the other one, not even a running download.

The look that the drive's sync decides from has the shared folders and the shortcuts as entries
that are left alone (`LookOptions.Protected`, `LookOptions.Shortcuts`), so a folder
deleted on one side is made again there when the other side has a shared folder in
it (R-2.4.26, [sync-decision.md](sync-decision.md)).

## What is taken for granted about OneDrive

The tests run against a fake OneDrive. What it takes for granted about shortcuts, what
shows that OneDrive does the same, and what follows if it does not is a table in
[graph-api-quirks.md](../reference/graph-api-quirks.md#what-the-sync-takes-for-granted-about-a-shortcut).
The general rules behind it: a shortcut is removed here only when it is not in the
folder it was last in and OneDrive answers its item ID with a 404 or the deleted facet.
Any other answer keeps it. The item that answers a move is compared with what was asked:
its ID, its name and its folder, for the top by the root folder's ID (`checkMoved`). And no
delete is asked for when the shortcut has the ID of the folder it leads to.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The rule: named cases, and its properties over every combination of the facts, the scan's answers and the modes. | `TestNextPlaceStep`, `TestNextPlaceStep_EveryCombinationOfTheFacts` |
| A shared folder is gone only when nothing the scan left out could hold it; otherwise it waits, `status` says why, and nothing of the friends' is uploaded as the user's own (R-2.4.22). | `TestRunOnce_ASharedFolderMovedWhereItsShortcutCannotFollow`, `TestRunOnce_ASharedFolderInAFolderThatCannotBeReadIsNotDeleted`, `TestRunOnce_ACopyInASharedFoldersPlaceIsNotTheUsersOwn`, `TestRunOnce_AFileInASharedFoldersPlaceIsNotTheUsersOwn`, `TestRunOnce_ADryRunChangesNothingForASharedFolder`, `TestRunOnce_ASymbolicLinkAtOrAboveASharedFoldersPlaceIsNotFollowed`, `TestRunOnce_ASharedFolderMovedDuringTheScanIsNotDeleted`, `TestRunOnce_ASharedFolderIsKnownAfterADeviceNumberChanges`, `TestSameFolder`, `TestPlanFolderSightings_WhatTheScanCouldNotReadIsKept`, `TestRunOnce_AFolderFoundWithoutCreationTimes`, `TestFolderUnsure_Sentences` |
| A removed shared folder nobody can find is said, and syncs its last changes once it is found (R-2.4.8). | `TestRunOnce_ARemovedSharedFolderSyncsItsLastChangesOnceItIsFound`, `TestRunOnce_ARemovedSharedFolderThatOnlyAwaitsCleanupSaysNothing` |
| Where the shared folders are outlives a database that is lost, reset or damaged, and a rebind; without a record nothing goes to anybody new (R-2.4.19, R-2.4.22, R-2.5.10). | `TestRunOnce_AStoreMadeAnewLosesNoSharedFolder`, `TestRunOnce_WithNoRecordTheFolderAtItsPlaceIsKnownByWhatIsInIt`, `TestRunOnce_ADamagedRecordIsMadeAnew`, `TestRunOnce_CopiedFoldersUnderEachOthersNamesWait`, `TestRunOnce_NoFriendsFilesGoToAnother`, `TestRunOnce_AMovedSyncFolderTakesNoFolderByItsPath`, `TestRunOnce_ATemporaryNameIsNoPlaceOnceTheStoreIsLost`, `TestRunOnce_ARebindGivesNoSharedFolderAnothersFolder`, `TestRunOnce_ARebindTakesNoFolderByItsPath`, `TestPlanFolderSightings_NothingWasDeletedInASyncFolderBoundAnew` |
| A record is missing, read or unreadable: what is written is read as it was, any change to the file is told, one that goes during a sync ends the pass, and one of a newer version stops the drive (R-2.5.8, R-2.5.10). | `TestSharedFoldersFile_EveryRecordThatIsWrittenIsRead`, `TestSharedFoldersFile_AnyChangeIsTold`, `TestSyncStore_ARecordThatIsLostIsNoEmptyOne`, `TestRunOnce_ARecordThatGoesDuringASyncEndsIt`, `TestRunOnce_ARecordOfANewerVersionStopsTheDrive`, `TestReadDriveStatusSnapshot_SaysThatTheRecordIsOfANewerVersion` |
| A folder here with a name that is not UTF-8 waits, and no shared folder is forgotten for it (R-2.4.22). | `TestRunOnce_ANameThatIsNoUnicodeHasNoSharedFolderForgotten` |
| What the user is asked for in a copied sync folder is true, and doing it ends the wait (R-2.4.22). | `TestRunOnce_TheAdviceForACopiedFolderThatWaitsEndsTheWait`, `TestRunOnce_TheAdviceForACopiedFolderThatIsNotKnownEndsTheWait`, `TestRunOnce_AFolderThatWaitsIsNotForgottenByTheNextCopy` |
| In a copied sync folder a shared folder's folder that differs waits alone when what was synced there says that it is that one, and otherwise the drive stops (R-2.4.22). | `TestRunOnce_ACopiedFolderThatDiffersWaitsAlone`, `TestRunOnce_ACopyUnderAnotherNameIsNeverTheUsersOwn` |
| A folder that waits is known by which folder it is, until it is taken, gone or its shortcut is removed (R-2.4.22). | `TestRunOnce_AFolderThatWaitsIsRememberedByWhichItIs`, `TestRunOnce_AFolderThatWaitsEndsItsWait`, `TestRunOnce_AFolderThatWaitsStaysOnceItsShortcutIsRemoved` |
| A lookup that failed is no answer: nothing changes, `status` says so, and OneDrive is asked again (R-2.4.8). | `TestShortcutRootStatus_AShortcutOneDriveDidNotAnswerFor`, `TestRunOnce_ALookupThatFailedIsNoAnswer`, `TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive`, `TestWatch_ChangesThatAreToBeToldAgainKeepThePosition`, `TestRemoteObservationBatch_AFullRefreshThatLeftSomethingUndecidedIsDueAgainSoon`, `TestSyncStore_OnlyADeleteRemovesAShortcutFromTheRecord` |
| A shortcut that has the ID of the folder it leads to is never deleted. | `TestEngine_ASharedFolderItselfIsNeverDeletedForItsShortcut` |
| Of two shortcuts to one shared folder one syncs it (R-2.4.10). | `TestSyncedBy`, `TestRunOnce_ASecondShortcutToASharedFolderWaitsForTheFirst` |
| A shortcut that is merely new looks at its own place alone (R-2.4.23). | `TestRunOnce_ANewShortcutLeavesTheUsersFoldersAlone` |
| The advice for a folder that waits ends the wait, and a shared folder that OneDrive refuses holds nothing (R-2.4.22). | `TestRunOnce_TheAdviceForAWaitingFolderEndsTheWait`, `TestRunOnce_ASharedFolderThatIsClosedHoldsNothing` |
| The drive's own folder that OneDrive deleted and the sync kept here is never said to be the shared folder's, in any later sync, and goes to the user's own drive under another name (R-2.4.22, R-2.4.23). | `TestRunOnce_AnOwnFolderKeptWhenOneDriveDeletedItStaysTheUsersOwn`, `TestRunWatch_AnOwnFolderKeptWhenOneDriveDeletedItStaysTheUsersOwn`, `TestSyncStore_WhatIsTheDrivesOwn` |
| Once that folder has another name here, the shared folder at its old name syncs on, also after the sync folder was copied, the shared folder's folder was replaced by a copy or its record was lost (R-2.4.22, R-2.4.23). | `TestRunOnce_APlaceTheUsersOwnFolderLeftIsTheSharedFolders`, `TestRunOnce_AnOwnFolderDeletedHereAndRenamedOnOneDriveHasNoClaimToItsOldName` |
| A folder that the user's filters left out while OneDrive deleted it waits, and is the user's own after a sync without it (R-2.4.22, R-2.4.23). | `TestRunOnce_AFolderThatWasLeftOutMeanwhileWaits` |
| What is put at the place while it is compared is not taken (R-2.4.22). | `TestRunOnce_AFolderPutThereWhileItsPlaceIsComparedIsNotTaken` |
| A removed shared folder's folder that sync does not reach is never the user's own (R-2.4.18). | `TestRunOnce_AFolderLeftWhereSyncDoesNotLookIsNeverUploaded`, `TestRunOnce_AShortcutAddedAgainFindsTheFolderThatWasLeft` |
| A folder is forgotten only once it was seen gone, also when its shortcut went away and came back meanwhile. | `TestRunOnce_ASharedFolderNotFoundWhileItsShortcutWasAwayIsStillKnown`, `TestRunOnce_ASharedFolderBehindALinkThatLeadsNowhereIsNotGone`, `TestFullScan_ASharedFolderMovedBehindTheLookIsNotGone`, `TestFullScan_APlaceNobodyCanReadIsNotCalledTaken` |
| Deleting the folders here is held with the drive's own deletes (R-2.4.23, R-6.2.5), and a watch removes the shortcut in the same run. | `TestRunOnce_ShortcutsAreHeldWithTheDeletesOfAnEmptiedFolder`, `TestDecide_ShortcutsAreHeldWithTheOtherDeletes`, `TestRunOnce_AFolderIsHeldWithTheSharedFolderInIt`, `TestWatchRuntime_AShortcutGoesWithItsFolderDeletedHere`, `TestRunOnce_ASharedFolderGoesWhereADeletedOneWas` |
| A shared folder that is not at its shortcut's place syncs where it is, and `status` says why (R-2.4.18). | `TestRunOnce_ANameThatOneDriveRefusesIsSaid`, `TestRunOnce_AShortcutInAnExcludedFolderSaysWhyItHasNoFolder`, `TestRunOnce_ASharedFolderMovedWhereSyncDoesNotLookThenRemoved`, `TestRunOnce_ARemovedFolderWaitsForATwoWaySync` |
| One shared folder in another is not uploaded there and syncs where it is, or syncs its last changes there once it is removed; nothing is planned at the name it has there (R-2.4.10, R-2.4.8). | `TestRunOnce_ASharedFolderInAnotherIsNotUploadedThere`, `TestRunOnce_ARemovedSharedFolderInAnotherSyncsItsLastChanges`, `TestRunOnce_ASharedFolderAtANameOfAnother`, `TestRunOnce_ASharedFolderAddedAgainGetsItsOldFolder`, `TestRunOnce_ARemovedSharedFolderHoldsAnother`, `TestRunOnce_ASharedFolderInAnOwnFolderPutIntoAnother`, `TestRunOnce_TheEndOfTheOuterSharedFolderLeavesTheInnerOnesDownload`, `TestRunOnce_AFinalDrainKeepsASharedFolderNamedLikeJunk`, `TestEngine_NoPlanMakesAFolderWhereAnotherSharedFoldersIs`, `TestGapsOf`, `TestWhatNext` |
| A shortcut that leads to another folder gets a folder of its own (R-2.4.19). | `TestRunOnce_ShortcutsThatLeadElsewhereGetFoldersOfTheirOwn`, `TestPlanShortcutRootTopology_AShortcutHasOneRecordPerSharedFolderItLedTo` |
| A one-way sync changes only its side for a shared folder (R-2.4.26). | `TestRunOnce_AOneWaySyncChangesOnlyItsSideForASharedFolder`, `TestRunOnce_AnUploadOnlySyncMakesNoSharedFoldersFolder` |
| What stands in the way is said in every sync mode, and the sync that ends with it left work; a wait the user asked for is none (R-2.4.26, R-6.6.28). | `TestRunOnce_ATakenPlaceIsSaidInEveryMode`, `TestRunOnce_ANameTakenOnOneDriveIsSeenByADownloadOnlySync`, `TestRunOnce_ANameOneDriveRefusesIsSaidByADownloadOnlySync`, `TestRunOnce_AWaitTheUserAskedForLeavesNoWork` |
| A folder deleted on OneDrive takes the shared folder in it along, however it is reported. | `TestRunOnce_AFolderDeletedOnOneDriveTakesTheSharedFolderInItAlong`, `TestRunOnce_AShortcutDeletedWithTheFolderItWentInto`, `TestRunOnce_AShortcutNoRequestByIDFindsStaysWhileItIsListed`, `TestRunOnce_ADeleteToldLastDoesNotRemoveAShortcutThatIsThere` |
| A shared folder deleted here loses its shortcut only where OneDrive has that at the place both had. One renamed or moved there comes back with all that is in the shared folder, also into a folder deleted here or at a name that another shared folder leaves (R-2.4.8). | `TestNextPlaceStep`, `TestRunOnce_ASharedFolderDeletedHereAndChangedOnOneDrive` |
| A new spelling of its name on OneDrive undoes nothing that the user did with the shared folder here (R-2.4.8, R-2.17.6). | `TestNextPlaceStep`, `TestSync_AnotherSpellingOnOneDriveUndoesNothingHere` |
| A shortcut is read again before it is deleted and deleted with the eTag it then has, so one that has another place by then, or leads to another shared folder, stays, and the next look decides (R-2.4.8, R-2.4.19). | `TestRunOnce_AShortcutThatChangedByNowIsNotRemoved` |
| A step that fails is said, and taken by the next sync. | `TestRunOnce_AStepHereThatFailsIsSaidAndTakenNextTime`, `TestRunOnce_ASharedFolderThatCannotBeMovedHereIsMovedNextTime`, `TestRunOnce_AShortcutOneDriveCannotRemoveIsRemovedNextTime`, `TestRunOnce_AShortcutUnderATemporaryNameGetsItsNameBack` |
| Every state has its changes, its words and its run mode, and a change outside the table is refused. | `TestShortcutRootStates_EachHasItsChangesItsWordsAndItsRunMode`, `TestValidateShortcutRootChange_RefusesWhatTheTableDoesNotHave` |
| A record says where the folder was last seen, a scan's word is taken only when the folder was not moved meanwhile, and a rename on OneDrive says nothing of the folder here. | `TestSyncStore_ASharedFoldersFolderIsWhereItWasLastSeen`, `TestPlanFolderSightings`, `TestSyncStore_ARenameOnOneDriveSaysNothingOfTheFolderHere` |
| A scan finds the folder by identity wherever it went, also inside a folder at the shortcut's place, and calls it gone only when nothing it left out could hold it and nothing but another shared folder's folder stands where it was. | `TestFullScan_SeesWhereASharedFoldersFolderIs` |
| A shared folder follows a renamed folder above it, takes its shortcut along into another folder here, and keeps the folder it went into (R-2.4.26). | `TestRunOnce_ARecordThatDidNotFollowAMovedFolderIsPutRight`, `TestRunOnce_WhatChangesBetweenTheTwoScansOfASyncCounts`, `TestRunOnce_ASharedFolderGoesAlongWithItsFolderRenamedHere`, `TestRunOnce_ASharedFolderMovedIntoAnotherFolderTakesItsShortcutAlong`, `TestRunOnce_ASharedFolderGoesWithTheFolderItIsInAndNotWithALinkToIt`, `TestE2E_Shortcut_FolderMovedHereTakesTheShortcutAlong`, `TestRunOnce_AFolderDeletedHereThatGotASharedFolderComesBackWithIt`, `TestRunOnce_ASharedFolderMovedIntoAFolderDeletedOnOneDriveKeepsThatFolder`, `TestEngine_AShortcutMovedToAnotherFolderOnlineTakesItsLocalFolderAlong` |
| While OneDrive refuses to move the shortcut, or answers with an item that did not move, the shared folder syncs where it is and `status` says so. | `TestRunOnce_ASharedFolderWaitsWhileOneDriveRefusesToMoveItsShortcut`, `TestRunOnce_AMoveOfAShortcutThatIsNotMadeIsSaid`, `TestRunOnce_AMoveAnsweredWithAnotherItemIsNotMade` |
| A running watch's observers know a shared folder added or renamed while they run (R-2.4.27). | `TestWatchRuntime_TheObserversKnowASharedFolderAddedWhileTheyRun`, `TestWatchRuntime_ARenamedSharedFolderIsNotMadeAsTheDrivesOwn` |
| Each shared folder keeps its own folder when shortcuts swap or take each other's names, whenever the sync is interrupted (R-2.4.19). | `TestEngine_SharedFoldersRenamedOntoEachOthersNamesKeepTheirOwnFolders`, `TestEngine_ASwapOfSharedFoldersInterruptedAnywhereIsFinishedNextTime`, `TestEngine_ARenameReportedAgainAfterACrashIsNotUndoneOnOneDrive`, `TestEngine_ASharedFolderTakesTheNameOfOneRemovedInTheSameChange`, `TestEngine_ANewSharedFolderWaitsForTheRemovedOneOfItsName`, `TestEngine_AFolderRemovedWhileItWaitsForItsNameDrainsWhereItIs`, `TestSyncStore_AShortcutAtARemovedOnesPlaceTakesNothingFromIt`, `TestRunOnce_AShortcutPutInAFolderOfItsOwnOldName`, `TestRunOnce_ThreeSharedFoldersRenamedInARingHereAreFollowed`, `TestRunOnce_ASharedFolderAndTheDrivesOwnSwapNamesHere`, `TestRunOnce_ARingThroughTheUsersOwnFolderComesApart`, `TestRunOnce_AShortcutAddedWhereASharedFolderGoesKeepsItsName`, `TestRunOnce_ASharedFolderWaitsForOneThatGoesIntoANewFolder`, `TestRunOnce_ASharedFolderGivesWayToAFolderRenamedOnOneDrive` |
| A shared folder's engine works only in its own folder (R-2.4.19). The parent moves folders while the engines run, so another folder can come to an engine's path. The engine's tree is bound to the identity the parent issued (`synctree.Root.BoundTo`), and every operation checks it. | `TestEngine_ASharedFoldersEngineNeverTouchesAnotherFolderAtItsPath` |
| The parent drive never writes into a shared folder's folder (R-2.4.21): the executor asks about each directory on the way to a local write, by identity (`holdsDirectory`), and supersedes the step. | `TestRunOnce_ADrivesOwnFilesNeverLandInARenamedSharedFolder`, `TestRunOnce_ASharedFolderWaitsForItsFolderToComeBackToItsPlace`, `TestExecutor_NoLocalWriteGoesIntoASharedFoldersFolder` |
| A folder found where a shared folder's was is never taken for it (R-2.4.22): taken over, what it lacks would be deleted for everyone and what it holds uploaded to them.  | `TestEngine_AFolderMadeInASharedFoldersPlaceIsNotTakenForIt`, `TestRunOnce_ASharedFolderWaitsForTheFolderAroundItToGiveUpItsName`, `TestEngine_ARebindRecognizesTheSharedFoldersOfAMovedSyncFolder` |
| A shared folder without a folder yet takes only one that is empty at its place, or holds nothing but the shared folder's own files (R-2.4.23). The drive's own folder that OneDrive moved or deleted leaves with the next plan, or once its held delete is confirmed; any other stays until the user moves it. | `TestEngine_ANewSharedFolderNeverTakesAFolderInUse`, `TestEngine_ASharedFolderTakesTheNameOfTheUsersOwnFolder`, `TestLoop_ASharedFolderTakesTheNameOnceTheUsersFolderLeft`, `TestEngine_ARemovedShortcutNeverSyncsTheFolderInItsWay` |
| A shortcut the filters exclude is left untouched and leaves no work behind (R-2.4.18): no folder, no change of the shortcut, no run command; one that was removed has only its sync data deleted, since no engine runs for a last sync. | `TestSyncStore_ShortcutChildWorkSnapshotFollowsTheParentsFilter`, `TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork`, `TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone`, `TestEngine_ShortcutTheFiltersExcludeIsNotReadAsItsFolderDeleted`, `TestEngine_ARemovedShortcutTheFiltersExcludeDoesNotWaitForADrainForEver` |
| A shortcut that OneDrive answers for otherwise than expected, or a share that is withdrawn, loses nothing. | `TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive`, `TestRunOnce_AShortcutThatIsAnotherItemOnceItMovedLosesNothing`, `TestRunOnce_ASharedFolderThatIsSharedNoMoreKeepsWhatIsHere` |
| A folder that cannot be removed after its last sync stays `removed_release_pending` with the reason, reported once and tried again on every pass, never a pass error. One that still holds something goes back to its last sync, since only its own engine may judge that content. | `TestEngine_AFolderThatCannotBeRemovedIsSaidOnceAndTriedAgain`, `TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain`, `TestShortcutRootRecord_Released` |
| A shortcut OneDrive reports again while its folder is being removed gets a new folder: the old one's absence is the clean-up's doing and removes no shortcut. | `TestPlanShortcutRootTopology_ARestoredFolderIsMadeAgain` |
| Records survive a restart as protection for the parent's sync. | `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots` |
| Status gets sentences, with the raw detail apart. | `TestBuildChildStatusDrive_RendersLifecycleState`, `TestShortcutRootStatusViews_TellWhatAWaitIsForAndKeepRawDetailApart` |

A shortcut's own modification time is never compared or synced, so moving it
keeps none.
