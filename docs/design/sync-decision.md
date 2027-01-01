# Sync Decision

GOVERNS: internal/sync/internal/syncdecide/doc.go, internal/sync/internal/syncdecide/item.go, internal/sync/internal/syncdecide/step.go, internal/sync/internal/syncdecide/recognize.go, internal/sync/internal/syncdecide/recognize_here.go, internal/sync/internal/syncdecide/believe.go, internal/sync/internal/syncdecide/decide.go, internal/sync/internal/syncdecide/clash.go, internal/sync/internal/syncdecide/hold.go, internal/sync/internal/syncdecide/check.go, internal/sync/internal/syncdecide/work.go, internal/sync/internal/syncdecide/leaving.go, internal/sync/internal/syncdecide/out_of_sight.go, internal/sync/internal/syncdecide/links.go, internal/sync/internal/syncdecide/standing.go

Implements: R-2.1.3, R-2.1.4, R-2.1.7, R-2.2, R-2.3.1, R-2.12.9, R-2.14.2, R-2.17.1, R-2.17.2, R-2.17.3, R-2.17.8, R-2.17.11, R-2.17.12, R-2.17.13, R-6.2.1, R-6.2.5, R-6.2.11, R-6.2.15, R-6.2.16, R-6.4.2

## Overview

`syncdecide` decides where every synced item belongs and which step may run
next. The store gives it what it needs to know
([sync-store.md](sync-store.md), A look), and the engine carries out what it
says ([sync-engine.md](sync-engine.md), Carrying Out A Decision). Its own tests
need neither a store nor an engine. Why it decides about items and not paths is
in [ADR 0028](../adr/0028-one-decision-per-item.md).

An item has a number of its own (`Key`), never a path. Three functions run in
turn:

1. `Recognize` matches one reading of both sides (`Look`) with the items that
   are remembered (`Known`).
2. `Decide` works out where each item belongs, with which content, and whether
   it lives.
3. `OpenWork` hands out the steps that are safe now, and takes their results.

The package does no I/O, reads no clock and logs nothing. Of the sync tree it
imports the vocabulary alone ([sync-domain.md](sync-domain.md)). An error it returns ends the pass before any step
runs.

### Files

| File | Owns |
|---|---|
| `item.go`, `step.go` | the types, the agreement, what a step leaves |
| `recognize.go`, `recognize_here.go` | which item an entry is; proof of identity on the local disk |
| `believe.go` | when OneDrive's listing is no evidence and needs a direct read |
| `decide.go`, `clash.go` | place, content, deletes, folders; two items at one name |
| `hold.go` | deletes that wait for the user |
| `links.go` | what follows from a symbolic link here |
| `check.go` | the last check, and the check that enough was passed |
| `work.go` | steps, what each waits for, rings, temporary names |
| `leaving.go` | the decision carried out in thought, to say whether a name becomes free |
| `standing.go` | which folder on OneDrive the one at a path here is |

## What Is Remembered

Per item: its type; `Agreed`, the place and content version both sides last had in common; and per
side whether it has the item, never had it (`None`) or had it and lost it
(`Gone`), with place, version, recognizing facts, a temporary name and a step
that was begun.

A side that counts as never having had an item has no place for it, with two
exceptions. A file has the place the side was told to have it at, when its own
file there became another item's. A folder the side once had keeps the place it
had there: what was in it is still named by where it was, and a delete on OneDrive
looks at that path whether its item is back. `Item.empty` alone empties a side, and so
decides that: after a delete, for what OneDrive lost with its change list, and for what
was let go here (`Item.NeverHad`, `TestSources_NothingElseEmptiesASide`). The place goes
with the folder's record, once nothing names the folder any more (`prune`). It is
no place where the folder stands: `StandsHere`, the names that are taken and the
recognition of what the look shows go by what the side has. So whatever has or had a
place on this side has it in a folder with one, which the random model checks after
every decision, and `PathOf` has a name for every folder above. When it has none it
answers `ErrNoPath`, never a shorter path
(`TestRunOnce_AFolderGoneOnBothSidesStillNamesWhatWasInIt`,
`TestRunOnce_AFolderOneDriveLostStillNamesWhatWasInIt`,
`TestRunOnce_AFolderLetGoStillNamesWhatWasInIt`, `TestPathOf`). A folder
that is kept and that neither side has belongs where it was agreed to be, or else
where it was (`TestDecide_AFolderNeverUploadedIsKeptWhereItWas`,
`TestDecide_AFolderOneDriveLostIsMadeAgainWhereItWas`).

A version is a number. An edit gives the side a new one and copying content
copies the number, so a file OneDrive alters on upload is not an edit
([ADR 0005](../adr/0005-per-side-hash-baselines.md)). Version 0 is a file
OneDrive has made and not filled yet.

A step that was begun is written to the store alone (`NoteStep`), and `OpenWork`
does not learn of it: the next look reads it. The random model keeps its notes
in the same way, and in the store's form.

The decision itself is never remembered. It is worked out from these facts on
every look, and the model checks that it stays the same while it is carried
out.

## Rules

### Recognize

1. **Begun steps first.** If the side shows what the step was making, sync made
   it. Anything else there is the user's.
2. **OneDrive's items by ID.** Local ones by file identity, the most likely
   pair first: at the name it had, where sync was moving it, elsewhere. Elsewhere
   the identity must be proven (R-2.17.1): a birth time both know, or else equal
   size and hash, or size and time where a hash is missing, or the place itself,
   where it is the one OneDrive has the item at (R-2.17.7). Before that, a file
   where OneDrive has one, with that content, is that one, whoever wrote it,
   unless it is another item just as it was, which on a disk without file
   identities its name and content say
   (`TestModel_Seed15004279_EqualFilesInTheirPlacesStayTheItemsTheyWere`).
   Then by name, but what comes to the name of an item that is unseen is the item only as long
   as OneDrive has that there. Unseen (`Held.Unseen`) is what the last look looked for at its
   place, when it ended and nothing in it knew the item (`reading.lose`). An item that a scan
   found under a name that cannot go up, such as a backup, is known, and so is one that a scan
   met and that was saved anew before it was hashed. The entry at its name is the item then,
   wherever OneDrive has it (`TestRunOnce_AFileSavedBesideItsBackupIsTheFileWhereverOneDriveHasIt`,
   `TestRunOnce_AFileSavedAsItIsHashedIsTheFileWhereverOneDriveHasIt`). A file that is not the item by its
   number is it only when it has that very name, whatever the look says of the item, as it would be
   written over it. One whose name OneDrive only takes for it is another file, also when
   the item is deleted, or can be in a folder that went out of sight
   (`TestRunOnce_ANewFileWithANameLikeThatOfOneOutOfSightIsNotIt`,
   `TestRunOnce_ANewFileWithANameLikeThatOfADeletedOneIsNotIt`,
   `TestRunOnce_WhatWaitsUnderANameAlikeIsNotTheOneThatIsDeleted`). Nothing is written over a folder, and
   one made again in another case is the folder that it was
   (`TestRunOnce_FolderMadeAgainHereInAnotherCaseIsRenamedOnOneDrive`). Whether the item is there is asked
   once, by the scan, of the path that the item was synced at. What the scan found elsewhere
   (`Listing.Away`) is therefore nothing that has its name, a name alike, or its place in a folder that
   was renamed (`TestRunOnce_WhatIsOutOfReachIsNotWhatHasItsName`,
   `TestRunOnce_ANewFolderInARenamedOneIsNotTheOneOutOfReach`). Only what the user had moved here
   before OneDrive had the move has a place that the scan does not ask about: a new one
   there is that one, a folder when it has all that was in it (`reading.hasAllOf`,
   `TestRunOnce_WhatWasMovedBeforeItsNameCannotGoUpIsNotDeleted`).
   Once OneDrive has an unseen item elsewhere, nothing says that the two are one, whatever
   stood at the name meanwhile, also something that sync does not take in, and the entry is a
   new item (`reading.isAnother`,
   `TestRunOnce_WhatComesToTheNameOfAMissingItemIsNew`,
   `TestRunOnce_WhatComesToTheNameOfAnUnknownItemIsNew`,
   `TestRunOnce_ASharedFolderInThePlaceOfAMissingFolder`). Taken for the item, it would go over
   that one's content on OneDrive. A disk without file identities cannot tell the two apart: the
   entry counts as the item there, and goes over it. On such a disk, one missing file and one new
   file with its content are one item. An identity at two names stays with the name it had
   (R-2.17.8). An entry elsewhere that sync leaves alone, as one whose name another item has but
   for the case, gets an item only when the item's place is empty: a file or folder there is the
   item, saved anew, and the other its backup, unless it is another item that was moved there
   (`savedAnew`, `matchAtItsPlace`, `TestRunOnce_ABackupThatCollidesIsNotTheItem`,
   `TestRunOnce_AnItemThatCollidesOutlivesAnotherAtItsPlace`). A backup with a name that syncs
   is the item, renamed, and the file at the old name a new one
   (`TestRunOnce_ABackupWithANameThatSyncsIsTheItem`). Folders share one too: a link that sync follows has that of the folder it
   leads to, and so has everything in it, as with a folder mounted a second time on its
   own filesystem. Where a folder stands is known only once the one it is in is
   recognized, so folders are taken from the top down: first each that
   stands where its item did, then what left its place, after the folder it was in and the
   one it is in now.
   What left its place goes by one order, files and folders alike (`likeness`): to a place
   in the folder it was in, then to any other, and last comes what may not have gone. That is
   what sync had seen deleted here, and what has something in its place, or in that of a
   folder it was in, that sync cannot tell, such as a link that leads nowhere (`hasGone`).
   The folder that an entry is in is matched before an item gets that entry, but not before
   the turn of the entries elsewhere: a moved folder that holds a link to itself also shows
   in itself, and the link's item would take the folder. A folder whose own folder is still
   being matched waits for that one (`isInOneTried`), and an entry that an item is being
   tried for is given to no other before (`matchAbove`).
   Those items are noted before any folder is matched, as an item can stand in a
   folder that is matched after it (`noteUnsure`; `matchFolderIdentity`,
   `TestDecide_AFolderAndTheLinksToItStayTheItemsTheyAre`,
   `TestDecide_AFolderThatLinksShowIsRenamedInEachPlace`,
   `TestDecide_AFolderMadeWithTheNumberOfADeletedOneIsNotThatOne`,
   `TestDecide_ABrokenLinkKeepsItsItem`, `TestDecide_ABrokenLinkToAFileKeepsItsItem`).
   That one item alone has an identity decides nothing, as in a part of the drive that
   says less than in the whole.
   So a broken link keeps its item only while the folder or file has no place left over.
   Where that shows at a second new place, such as a new link to it, the broken link's item
   goes to one of the new places, whichever is the folder's or file's own. The same is so
   where another file with the same content stands at the renamed file's old place, and so
   is the file's item. OneDrive's copy of the link is renamed then. No item of another place
   gives way to it, the content is the same, and once the link is mended OneDrive has it
   there anew (`TestDecide_ABrokenLinksItemCanGoToANewLink`,
   `TestDecide_ABrokenLinksItemCanGoToAFileWhosePlaceHasItsEqual`). On a disk that tells no
   birth times a new folder with the file number of a deleted one, or a new file with that
   number and the same content, looks the same as that one renamed, so with a new link to it
   the broken link's item goes to one of the two as well
   (`TestModel_Seed7003135_ABrokenLinksItemGoesToALinkToAFolderWithTheOldNumber`,
   `TestModel_Seed32009234_ABrokenLinksItemGoesToALinkToAnEqualFileWithTheOldNumber`). An
   equal file leaves the content as it was. What was in a link to a folder is not in the new
   folder, and is kept on OneDrive in that item as what is not
   seen (3) while the link is broken. An item in the broken link can be taken
   for a new link to the folder in it that way, and that place waits for the broken link.
   That the folder has another item already cannot keep the link's in its place: a settled
   one is left out of a part of the drive.
   Another file or folder put at the name of an item after a look
   had seen that item deleted on OneDrive is new: it is newer than the delete.
3. **Not seen is not gone.** Where a side could not be read, or has something
   sync leaves alone, it keeps its old facts, and the name the look shows it
   under is taken (`TestSteps_AnUnreadableFolderHoldsTheNameItWasGiven`). No
   step touches the item or what is in it, and it still has its name. The other
   side is recorded as seen. An item left alone on both sides is forgotten and
   nothing is deleted.
   How clearly a side showed an item is one fact for each side (`row.sight`): the item may be in
   what the side could not show, its entry is one that sync leaves alone, it is known not to be at
   its place, or this look cannot say where it is. That no step touches the item follows from the two
   (`row.frozen`), so what is settled for one side, as that an item never was here, says nothing of
   the other (`TestRecognize_WhatIsTakenOutHereIsStillLeftAloneOnOneDrive`).
   A followed link that leads back to a folder it is in cannot be gone into
   (`Entry.LeadsBack`). The link itself is an entry like any other, but what an item had in
   it, at any depth, is then not known and never gone, and OneDrive keeps it. That is so
   also of what was gone at an earlier look and is on OneDrive still, as when the link was
   deleted and is back
   (`TestRunOnce_ALinkThatIsBackWhereItLeadsBackDeletesNothing`). It
   is known not to be at its place here, so once it is deleted on OneDrive it is forgotten,
   and what turns up somewhere else here can leave that place on OneDrive
   (`TestRunOnce_FollowSymlinks_ALinkMovedIntoItsOwnFolderKeepsWhatWasInIt`,
   `TestRunOnce_FollowSymlinks_WhatALinkInItsOwnFolderHeldCanBeDeletedOnOneDrive`). A link
   that leads to another folder than before has nothing of that in it any more
   (`TestRunOnce_ALinkThatLeadsElsewhere`).
   A place here that no look goes into is no place: nothing is seen, awaited or missed there, and
   that an item is not at its place says nothing against what OneDrive says of it. Its
   delete there ends it, and an edit or a rename there is recorded and changes nothing here, as long
   as OneDrive has it where this side cannot. Once OneDrive has it, or a folder it is in, in a folder
   that the look shows and sees into, and not where this side had it last, it is an item that this
   side does not have, whichever side moved it, and comes there (`reading.isTakenOut`,
   `TestRunOnce_WhatIsNotAtItsPlaceHereComesToWhereOneDrivePutsIt`). A folder that only cannot be
   read is neither: the look cannot see into it, and where OneDrive moved that folder says nothing of
   the item (`TestRunOnce_WhatOneDriveMovedIntoAnUnreadableFolderIsStillKnownHere`). Nor does the delete of
   another file wait for content to be sent to such a place
   (`TestRunOnce_ADeleteWaitsForNoUploadInALinkThatLeadsBack`).
   A place is one in a folder that this side has. What is remembered in a folder that this side
   counts as never having had goes with the folder (`reading.isInNoFolder`), or it would be missing
   and deleted on OneDrive once the folder is made anew
   (`TestRunOnce_WhatAFolderHadHereGoesWithItWhenItComesAnew`). What was seen gone in it stays
   gone, as a delete of the user's. So does what was out of reach and is not where the scan found it any
   more, with all that was in it: where its old folder is does not matter then
   (`TestRunOnce_WhatIsDeletedOutOfReachDoesNotComeBackWithItsFolder`). What only the present
   look lacks is not: the folder is not
   there to miss it in. A look that cannot say
   where the item is (`row.later`), such as a file that an app saved by a rename as it was to be hashed, leaves
   that to the next one, and a folder that such an item is remembered in is not made here before
   (`Work.nextPlace`, `TestRunOnce_AFileSavedAsItIsHashedComesBackWithTheFolderItWasIn`). One that an
   earlier look missed in the folder still waits there
   (`TestRunOnce_AFileMissedInAFolderDoesNotComeBackWithIt`,
   `TestRecognize_WhatOneDriveTakesOutOfALinkIsNotHereYet`). An item that is not at its place
   here and that OneDrive has none of is forgotten, unless both had it and the scan found it, or the folder it is in, where it can't go up, so that no delete waits for it
   (`TestRecognize_WhatNoSideHasBehindALinkIsForgotten`).
   Of an item whose name or place the user changed to one sync leaves alone, the
   scan knows where it is (`Listing.Away`, by the item and whatever OneDrive has of it), and of one that something took the place of, that it
   is not there (`Entry.Elsewhere`). While OneDrive has it, its delete there waits for the user.
   Where an item is is a fact about the item, and no entry stands for it (`reading.isAway`): it holds
   whatever place the item had here last, which is not the one it was synced at when the user had
   moved it and OneDrive did not get the move, and also when the folder of that place is gone
   (`TestRunOnce_WhatWasMovedBeforeItsNameCannotGoUpIsNotDeleted`,
   `TestRunOnce_WhatLeftAFolderBeforeItsNameCannotGoUpOutlivesTheFolder`). What was in such a folder
   went with it. The place it was synced at is free, and another item there is judged for itself
   (`TestRunOnce_WhatTookThePlaceOfOneWhoseNameCannotGoUpIsDeleted`). The item stays known until
   OneDrive moves it; then it comes here where OneDrive has it, as said above
   (`TestRunOnce_WhatOneDriveMovedOnceItsNameCannotGoUpComesWhereItIsThere`). Known not to
   be here and not on OneDrive, nothing of it is left to remember: it is forgotten with
   all that was in it (`TestRunOnce_AnItemMovedOutOfReachEndsOnceItIsDeletedOnOneDrive`).
   What OneDrive still has stays known, as a file deleted here whose delete there is
   still to be done (`TestRunOnce_ADeleteStillToBeDoneOutlivesItsFolderBeingOutOfReach`).
   An item that a look lacks is gone, unless it may be there all the same
   (`reading.hides`). Everything needed to tell has a date:
   - Here, a folder can be out of sight: one without permission or with an
     I/O error, a disk that is not mounted, a mount sync does not go into, one whose
     name OneDrive refuses. The scan says which folders these are (`ScanResult.NotRead`,
     `syncdomain.UnreadFolder`), whatever else it finds at their paths, and the store since when each is
     unread. It knows a folder by its file number, so another one that comes to its path
     counts from that look on (`TestRunOnce_AFolderThatCannotBeReadIsNotTheOneThatWasThereBefore`,
     `TestRunOnce_AnotherFindingAtItsPathLeavesAFolderUnread`). `Listing.Unread` is the look at which the newest part that
     still is went out of sight, and `Held.Missed` the first look that lacked
     the item. That an item is unseen is a fact of its own (`Held.Unseen`), and
     only this date says which parts it may be in. It is kept while some part is unread, since the
     numbers of looks begin anew when none is
     (`TestReadLook_SinceWhenAnItemIsMissingBeginsAnewOnceAllCanBeRead`). Both dates count
     from the scan that first shows them so: an item known
     in a folder that cannot be read is not missing while that folder is there,
     and is missing from the scan on that finds the folder gone, or readable and
     without it, whenever it was moved
     (`TestSteps_WhatMovedIsMissingFromTheScanThatFirstShowsIt`).
     What went missing no later than the part did may have gone with
     it: it is neither there nor gone. Later, the part says nothing about it, so
     one unreadable folder keeps no later delete back, however long it stays so
     (`TestRecognize_APartHidesOnlyWhatWentWithIt`,
     `TestSteps_WhatCannotBeReadKeepsNoLaterDeleteBack`,
     `TestSteps_ANameOneDriveRefusesKeepsNoLaterDeleteBack`). An item is missing too while
     something that it cannot be is at its place, such as a link that is not followed, or a disk
     in a file's place (`TestRunOnce_AMissingFileIsNotGoneWithTheLinkAtItsName`), and so is what is
     in a folder that is replaced so (`TestRunOnce_WhatWasInAReplacedFolderIsMissingToo`). A file that cannot go
     up hides nothing, whatever its name or size: the scan sees which item it is, and
     the item remembers where that is (`Held.Away`, from `Listing.Away`; an item still there has not changed,
     `TestDecide_AnItemThatIsAwayWhereItWasHasNotChanged`), by which later scans
     know it when an app has saved something new there
     ([sync-observation.md](sync-observation.md), Unavailable Is Not Absent). What is missing
     from a scan of a tree that never held still is neither there nor gone either
     (`Listing.IsUnsettled`), nor is a file that went before it was hashed (`Listing.Lost`, by the identity it had here, which
     also an item has that OneDrive lost, and `Listing.Unsure`, what is synced at its path). Both
     say it only of what was there before
     (`TestRecognize_AnUnsettledLookLacksOnlyWhatWasThere`). That is for this look alone and has no
     date: the next one is the first that can say since when the item is missing
     (`TestReadLook_WhatAScanCannotSayIsNotGone`). Until then the item takes no part in names
     and keeps no folder (`row.later`). So what has the name it was synced at waits, and gets no
     conflict name (`TestRunOnce_WhatIsWhereAnUnknownFileWasGetsNoConflictName`). A file at that
     name is the item saved anew while OneDrive has the item there, as an app saves by a rename
     (`TestRunOnce_AFileSavedByARenameBetweenTwoReadingsIsTheSameFile`). The folder it was in is neither
     deleted nor made again (`TestRunOnce_TheDeletedFolderOfAnUnknownFileIsNotMadeAgain`), while
     the rest of that goes on, and what belongs in an unknown folder waits with it
     (`TestRunOnce_WhatIsInAnUnknownFolderWaitsWithIt`,
     `TestWatch_VirtualTime_WhatIsInAnUnknownFolderWaitsWithIt`). An item in a part that is
     out of sight, which can last for weeks, has no such claim to its old name. A delete that sync
     noted and that a look did not prove is not taken as done then, since the scan met the item
     (`TestRecognize_ABegunDeleteThatWasDone`). A file that
     cannot be read is there under its name and hides nothing
     (`TestSteps_AnUnreadableFileKeepsNoDeleteBack`). A file moved into a
     folder that had been unreadable for long is deleted on OneDrive and loses
     nothing: it is still here, goes up again once the folder can be read, and
     OneDrive's copy is in its recycle bin
     (`TestModel_Seed5000331_AFileMovedIntoAnUnreadableFolderGoesUpAgain`).
   - On OneDrive, what sync wrote or began to write within `Listing.Lag` before
     the listing began need not be shown yet, not even to a direct read
     (`TestRecognize_NotFoundWithinTheLagIsNotSeenYet`,
     `TestSteps_WhatSyncJustWroteIsNotSeenYet`). That excuses the item while the
     folder it was written into is there, or may itself be late: only the topmost
     folder that is missing with it is asked for its time. Once that folder is
     proven gone, an item that is not found either, when read by itself, went with
     it. A date more than `Listing.Lag` after the look itself comes from a clock that
     was set back since, and excuses nothing
     (`TestSteps_AClockThatIsSetBackHoldsNothingUp`; the random histories set the
     clock back too, and fail when a wait outlasts its reason).
     The run looks again once the time is over, and `status` counts what waits
     (`DriveStatusSnapshot.WaitingForOneDrive`). What the user did there waits for
     nothing. What OneDrive reports as deleted waits for nothing either: the
     store ends the time of the item (`sqlOutdateWrites`,
     `TestStoreItems_AReportedDeleteEndsTheTimeOfAWrite`,
     `TestSteps_ADeleteOneDriveReportsIsBelievedAtOnce`).

   - Here, another folder can stand in front of the synced one, because a disk was
     mounted or unmounted there, or around the folder that a followed link leads to: the folder at the item's place is another one
     (`synctree.FileIdentity.MayHide`: the inode, and the birth time where both have
     one; a disk may have a new device number each time), and one of the two is the top
     of a mount (or a link into one, sync-observation.md). Whether the item's was, its identity says (`MountTop`). `outOfSight` is the
     one place that knows it, by those rules:
     - An item found elsewhere has moved. For the top of a mount that takes a birth time
       on both sides, since the tops of many filesystems have one inode number and a device
       number is given to the next disk (`mayBeOne`); without that proof it is known by its
       place alone.
     - A disk that came where nothing was synced, and no shared folder is, hides nothing, and is taken. An item that is
       gone here counts as synced until its delete on OneDrive is done: such deletes are held
       when the mount point itself was removed, and it can be made again meanwhile. When a disk
       went, nobody knows what was put on it last.
       What is in the folder is not compared: a folder with all the files that were
       synced can still lack one that was moved into the other before a sync ran.
     - Any other is out of sight: `Seen.OutOfSight` names it, and `Decide` refuses the look
       (`TestDecide_RefusesALookWithAFolderInFrontOfASyncedOne`). The caller reads it again
       with the folder left alone and without its facts, since the folder of the disk that
       stands there may itself be synced elsewhere, and has not moved here.

     An item that was so found out of sight keeps that (`Held.OutOfSight`), and so does each item
     seen in the folder in front or in a mount that sync does not go into (`Entry.InFront`,
     `takeIn`). It is no part of its identity: the item was no top of a mount. Until the synced
     folder is found, any other folder at its place only stands in front of it, also after the
     disk has gone. That is one rule, `synctree.IsOutOfSight`, and the record of a shared folder
     goes by it too (sync-shortcut.md). Only the topmost folder is judged and named so
     (`isInOneOutOfSight`): what is in it is what it is once that one is back, and `status` has
     one line for a disk with many folders. Should an item be missing at a later look, its delete
     waits (The folder of a mount is missing, below). The look that finds the item clears it
     (`TestRecognize_TheFolderOfADiskThatCameOrWent`,
     `TestModel_DisksThatComeAndGoLoseNothing`). It ends when the synced folder is back, or when
     the user resets the drive's sync state, which plans no delete whatever disks are where
     (R-6.2.18, `TestReset_WithDisksAtEachOthersPlacesDeletesNothing`).

   What holds for a folder holds for what is in it. `status` names the part that
   cannot be read and says how many items wait
   (`DriveStatusSnapshot.WaitingDeletes`,
   `TestSteps_AnUnreadableFolderSaysHowManyDeletesWait`,
   `TestRecognize_WhatWentOutOfSightIsNotGone`).

   The two cannot be one comparison. A part that has long been out of sight must
   count as seen, or one folder stops every delete for good; a listing from
   before sync's own write must not, or it deletes what was just uploaded.

   A file moved into an ignored folder is not out of sight: it has left
   what is synced, so OneDrive's copy goes to the recycle bin and the file stays
   here
   (`TestSteps_WhatMovedIntoAnIgnoredFolderStaysHere`). The way there does not matter, such as by a
   folder that sync could not look into and that got an ignored name after. But if the
   folder in which sync last found the file got the ignored name, or a synced folder that the
   file was moved into just before, the file went with that folder, is out of sight and is kept
   (R-6.2.14, `TestSteps_TheWayIntoAnIgnoredFolderDoesNotMatter`,
   `TestRunOnce_WhatIsOutOfReachGoesWithAFolderThatNeverWentUp`).

   In the tree of a removed shared folder that is being let go of
   (`Known.Releasing`), what is missing here counts as never having been here,
   whoever removed it and also where it only cannot be seen: no delete on
   OneDrive follows. An entry elsewhere is not taken for such an item but is a new
   one, whether it is a copy, has a used inode number or is the file itself,
   moved by the user: a move on OneDrive would follow
   (`TestDecide_WhatIsMissingInATreeBeingLetGoOfWasLetGo`). Only a name spelled
   otherwise in its place (`a.txt` as `A.txt`) is still the item's, and is spelled
   so on OneDrive.
4. **An old answer does not count.** A listing is asked about where it is no
   evidence: an item it lacks, one it shows otherwise than sync left it since the
   listing began, one with a begun step, and two items at one name, where OneDrive
   holds one. What the listing shows as sync wrote it is not asked about, so the
   reads grow with what changed
   (`TestSteps_AWatchDoesNotAskAboutEverythingItWrote`). A folder's answer comes
   before the questions about what is in it: of a deleted folder only the top is
   read (`TestRecognize_ADeletedFolderCostsOneRead`).
   How long a begun step ran is not known when its result was lost, so it is
   asked about whatever the listing's date, and what the answer shows counts as
   written when it was seen, which is after the listing began: one that began
   between the two is no evidence either
   (`TestRecognize_AListingFromTheMiddleOfAStepIsNoEvidence`). When the file a
   begun make names is gone, its name is asked about: a later try can have made
   another one and never have heard of it
   (`TestSteps_AFileMadeTwiceAndNeverHeardOfIsSyncsOwn`).
   A listing can also show what OneDrive has lost since. That matters where a
   file here meets another item on OneDrive under its name: taken for one file,
   it would be deleted here at the next look. So a file here that changed after
   the time the listing shows, or whose change time is not known, is only taken
   for that item when a direct read finds it (`reading.meet`,
   `TestRecognize_ANewFileMeetsWhatAnOldListingShows`,
   `TestSteps_AnOldListingMakesNoNewFileOneThatIsGone`). An item whose ID is not
   known, because the answer to its upload was lost and OneDrive did not say what is
   at its name, cannot be asked about (`TestRecognize_ANewFileMeetsWhatCouldNotBeRead`).
   One that was not found and stands all the same, because its folder is left alone,
   is not asked about again: the file here waits
   (`TestRecognize_ANewFileMeetsWhatIsNotFoundInAFolderLeftAlone`).
   This is all a new store
   needs as well (R-2.5.9): a file older than the listing was here when OneDrive
   had it, and a delete that a later listing shows is the user's
   (`TestSteps_AnOnlineDeleteAfterTheFirstRunComesHere`,
   `TestDecide_ARebuiltStoreThatReadAnOldListingDeletesNothing`).
   The change time is the inode's, which a move, a restore from a backup and an
   edit all set. The one case it does not tell: OneDrive lost a file within the
   lag before the new store's first listing. That listing still shows it, so the
   delete reaches this computer.
5. **A temporary name is one that sync wrote down** (`Held.Aside`, a begun
   `SetAside`), and never a place. The name itself proves nothing: a file of the
   user's named like one is an ordinary file. After a lost store, so is one that
   sync left (`TestSteps_AUsersFileNamedLikeATemporaryOneKeepsItsName`), and one that was
   written down leads home however it is made
   (`TestSteps_AFileGoesHomeFromAnyTemporaryNameThatWasWrittenDown`). The
   note of a step that gives another one replaces the one known before only when
   the item is called so: a run can end between the note and the rename
   (`TestModel_Seed310076292_ANoteNeverCarriedOutKeepsTheNameKnownBefore`).
   What stands under such a name is the item it was given to, and never a new one.
   A look that cannot say where such an item is does not forget it, nor take another entry for it,
   or its temporary name would be a new item once it is seen again: what stands where the item was
   or was going is left alone until the next look (`reading.pair`,
   `TestRecognize_ALookThatLacksATemporaryNameDoesNotForgetWhoseItIs`,
   `TestModel_SeedsOfTemporaryNamesThatAScanMisses`). What a settled look lacks is gone at once
   (`TestRecognize_WhatIsNotAwaitedUnderATemporaryName`,
   `TestRunOnce_WhatIsNoMoreUnderATemporaryNameIsGone`).
6. **A new ID is a new item.** What OneDrive has under another ID at an item's
   name is the item only while this side still has the old one just there: the
   same file put back. When this side deleted or moved it, that was the one that
   is gone (`TestSteps_AnItemMadeAnewOnOneDriveIsNotTheOneDeletedHere`). It
   keeps the ID it had, which a confirmation of its delete is bound to
   (`TestDecide_AHeldDeleteOfAReplacedFileHasTheIDItHad`). What sync leaves alone under
   another ID there, such as a notebook, is never the item, folder or file: the item is gone, and
   what waits for the name says so
   (`TestRunOnce_WhatIsLeftAloneAtTheNameOfADeletedItemIsAnother`). Only where an ID is not
   known, as when the answer to a create was lost or what is there could not be read, may that be the item
   (`TestRecognize_ACreateIsNotGivenUpWithoutAnAnswer`).

### Decide

1. **Place.** The side that moved the item. If both did, OneDrive's, unless
   OneDrive only changed the spelling.
2. **Content.** The side that edited it. Two equal edits are one. Otherwise
   OneDrive's version stays the item, and the local one becomes an item of its
   own at the same place, which rule 6 gives a conflict name.
3. **Delete.** An item one side deleted goes, unless the other side edited or
   moved it unseen by the delete
   ([ADR 0002](../adr/0002-never-lose-user-data.md)). With a folder that stays so
   stays what the delete took with it. A new spelling is not a move.
4. **Folders** live while something in them lives. A folder that is kept only
   for that does not bring the rest back. What a side did not show clearly, such as a file that may be
   in a folder that can't be read, keeps no folder, as nothing happens to it: a folder that the user
   deleted is not made here again for it. That folder waits with it, as one does for a held delete: it
   keeps its name, and its delete goes on once what is in it is found elsewhere or is gone too
   (`TestRunOnce_TheFolderOfWhatWaitsIsNotMadeAgain`). `row.unseen` says what it waits for, so status
   does not ask the user to confirm it.
5. **Folders inside each other.** One of them goes back to where OneDrive has
   it, and with it whatever was moved here to the name it had left.
   That answers the moves made here: where these items are here counts as agreed
   from then on, so they go where OneDrive has them though no ring is left at the
   next look (`TestModel_Seed15003428_AMoveTakenBackStaysSo`,
   `TestModel_Seed5008034_WhatGoesBackWithAFolderGoesBackForGood`,
   `TestModel_Seed11000017_WhatIsStillToBeMadeGoesBackForGood`).
6. **Two items at one name.** One on OneDrive and one known only here, both
   folders or equal files, are one item, unless this side has the first
   elsewhere with something in it (R-2.17.13). The places of what is in two
   folders that are one are decided as in one folder, so the next look finds them
   as decided (`TestModel_Seed730013167_WhatIsInFoldersThatAreOneIsDecidedAsInOne`).
   What is left alone here in the one, such as a disk that sync does not go into, is
   left alone in the other from then on (`carryTaken`,
   `TestDecide_NothingGoesIntoWhatIsLeftAloneInAFolderThatIsJoined`).
   When this side does have the first elsewhere, what is in the synced folder
   comes to the new one all the same when a shared folder is in that, since the
   shared folder cannot follow a new name, unless something left alone could not
   come along (`goesInto`). A folder with nothing in it gives
   way to another folder. What sync leaves alone there is something, also when it is an item whose own
   place is in another folder (`reading.takeIn`, `TestRunOnce_AFolderInWhichAnItemWaitsIsNotEmpty`). A
   link never gives way: with it would go where it leads
   (`TestRunOnce_NothingIsPlannedThatALinkForbids`). Otherwise the one that has the name on OneDrive keeps
   it and the other gets a conflict name (R-2.3.1). The folder of a disk that is mounted here
   keeps it before that one and never gives way, since the system neither renames nor removes the folder of a
   mounted disk (`hasDisk`): one that was synced elsewhere can be mounted on a folder that was
   synced empty and has something new on OneDrive
   (`TestRealMounts_ThatComeAndGoLoseNothing`). An item that is known not to be at the name here, and
   that OneDrive has elsewhere, competes for nothing and comes after all others (`claim`): what comes
   to that name keeps it
   (`TestRunOnce_WhatComesToThePlaceOfOneThatIsKnownToBeElsewhereKeepsItsName`). An item left alone on
   OneDrive, as in the vault, has its old name there no more and needs none of its own
   (`row.needsName`): it keeps the name here and gets no conflict name. What is new at that
   name on OneDrive keeps it, gives way to nothing, and comes here once the name is free here
   (`TestRunOnce_TheNameALeftAloneItemHadIsFreeOnOneDrive`). What the user puts at that name here
   goes there (`row.elsewhere`), and a folder there that held only that item can be deleted
   (`TestRunOnce_WhatIsPutHereAtTheNameALeftAloneItemHadGoesToOneDrive`).
7. **Hold.** Deletes wait for the user when a side shows nothing at all, when
   there are too many (R-6.2.5), or when the folder of a mount is missing. Meanwhile no
   folder gives way, and nothing is made on the side that shows nothing.
   What takes the name of an item whose delete is held waits until that is free, and
   gets no other name.
   So does the folder that an item whose delete is held is in: it is neither
   deleted nor made again, though something may belong further down
   (`TestRunOnce_AFileMovedOnlineIntoADiskWhoseFoldersAreGoneStopsNoSync`).
8. **Check.** Every folder something belongs in lives and is known, none is in
   itself, no two items share a name unless they wait for a held delete or the next look, and
   some side holds each wanted content.
   Otherwise `ErrBroken`: nothing is saved and no step runs.
9. **One place, one item.** What the look here did not find stays remembered, and may
   be anywhere, such as in a folder that cannot be read, but not where the look shows another
   item or anything else, such as a shared folder. It gives up its name there, and so does
   what is known not to be at its place once another item belongs there (`givePlaces`).
   One that belongs there itself, and may be there, keeps it: then the other one
   gets another name, and what the user puts there next is an edit of the first. That is done in the same sync,
   but for an item that the scan is unsure of, as in a folder that never rests (`row.later`): until a scan is
   sure, both stay at the place. A name in another case is the same place, as it is when items are
   recognized. With two at one
   place, the next look could take a file that was saved anew by a rename for the wrong one, and write it
   over the other's content on OneDrive. This is saved before any step. All else that is known of the
   item stays, so OneDrive keeps it and it is known again wherever it is; one that OneDrive has nothing of
   keeps its place, since nothing of it there can be overwritten
   (`TestDecide_WhatIsNotFoundHasNoPlaceWhereAnotherStands`,
   `TestRunOnce_AFileInThePlaceOfAMissingOneIsItself`, `TestRunOnce_ASharedFolderInThePlaceOfAMissingFolder`). The store cannot hold this by itself: what is one
   place depends on how names fold, and two entries that the user swaps are saved one after the other.

### Carry out

Every item and side that is not as decided has one step: make, move, set aside,
write or delete. It waits for one other item and side:

1. a move or a make for its folder, and a folder that moves into its own child
   for that child to leave. A folder being moved counts as being both where it
   was and where it goes, since of two moves that run at once either can end
   first, and each alone can be right while both put two folders into each other;
2. for whoever has its name;
3. a make for the other side to have the item at its final place;
4. a file's delete for every file with the same content that is still to be made
   or written there (R-2.17.11), but for one that is not at its place on the other side (Recognize 3).
   One whose delete is held is not to be written there: that side lost it, and the other keeps its
   copy until the user confirms that delete too. If the delete waited for it, a confirmation of
   deletes on one side would wait for one of the other side, and each `--confirm-deletes`, which
   confirms what was held before it, would free one and hold the other
   (`TestRunOnce_AConfirmedDeleteDoesNotWaitForACopyWhoseDeleteIsHeld`);
5. a folder's delete for everything in it;
6. the delete on OneDrive of what both sides have, a folder that gave way, for
   the one here. What the first of the two leaves says where the other side has the
   folder, so that a rename which the decision knew does not bring it back
   (`TestModel_Seed41130368_ARenamedFolderThatGaveWayStaysDeleted`).

A name on this computer is used by one running step at a time (`Step.nameHere`):
a delete on OneDrive looks whether its item is back here, so nothing else may
come to that name beside it. The step has the name it started with until it ends,
and that name is then free, wherever a move here has put the item meanwhile
(`TestWork_AStepFreesTheNameItStartedWith`): a name kept for good would leave
the item that waits for it undone, and a running watch looks again only when
something changes (`TestRunOnce_ANameLeftHereIsTakenInTheSameSync`).

A decision made while transfers run is told of each before the first `Ready`
(`Resume`). Its item and its name are in use as if this decision had begun it, and
the answer says whether its content still belongs on that side
(`TestWork_ResumesTheStepThatIsStillWanted`), and still into the file it is written
to, which may be gone (`TestWork_EndsAWriteIntoAFileThatIsGone`).

`Ready` hands out a bounded number of steps at a time, folders before what goes
into them, so that a first sync does not hold a step for every file.

When nothing runs and a ring of items wait for each other, one that has a name
another wants is set aside under a temporary name, made of the item's number and the
moment of the decision (`Work.asidePlace`). So no two decisions give the same one, also
after a crash or a lost store, and nobody has to ask which names are free, which the work
does not know of all files (`TestHistories_EndAsTheyState`). Should something have that very
name all the same, it keeps it: the step is refused, and a later decision has another
(`TestWork_ATemporaryNameThatSomethingHasIsGivenUp`). A long name is cut at its front: cut
at its end it could end in a space or a dot, and the next look takes no such name for an
item's (`TestRunOnce_AKilledSwapOfLongNamesIsFinished`). Whatever cannot run says why
(`Work.Left`); an empty `Left` is a finished sync. A finished step makes the
work look again only at what waited for it.

Every step of an item is written down before it changes its side (`Held.Begun`), because
the next look could not tell its result from the user's work. A rename whose
answer was lost is sync's own that way, and the name the user gives the item next
wins over it (`TestRunOnce_ARenameAfterALostMoveAnswerWins`). A local move done as
a link and an unlink has two names for a time, which the note tells; when the old name
stays, the result says so (`Result.NameLeft`), and that item waits for the next
look. Until the second name is gone, that note alone tells it from a file of the
user's, so a later step takes the name away before it writes its own note
(`TestWorkerPool_TakesASecondNameAwayBeforeItsOwnNote`). When the two are no
longer names of one file, the step ends without a note, and the next look finds
what is left
(`TestWorkerPool_AStepKeepsTheNoteOfASecondNameItCannotTakeAway`).

A one-way run runs no step on the side it does not change. An upload-only run
therefore leaves a conflict as it found it: the copy cannot be renamed here, and
a make waits for that. When OneDrive has the name in another spelling, which no
later run in that direction changes, `Work.Left` says `NameTaken` and which item
has it (`TestWork_LeftSaysWhoHasTheName`), and `status` lists the create with both
names (R-2.10.73). A synced item renamed here
onto such a name gets the conflict name on OneDrive, because two items there
cannot have the one name and the other has it. The rename to the conflict name
here waits for a run that may change this side.

What is done leaves memory. A first sync has an item for every file of the
drive, so `OpenWork` lets go of the look, and when no item goes away the work
forgets each file once both sides are as decided. Folders stay, because paths go
through them. Where an item does go away the files stay as well: a delete looks
at who has its name and its content.

The engine carries a decision out twice: first as a forecast in which every step
goes well, for the report and the dry run, and only then for real. The forecast
refuses a step no operation stands for, such as one of an unknown kind or a
folder with content to write, and stops the pass before anything runs
(`syncexec.CheckStep`, R-6.2.16). Nobody asks of what is left (`Work.Left`) whom it waits for.
A change that waits is an open step that nothing which runs or is still to run will free.
`stepWork.waits` makes one row of each for `status` (R-2.10.73), from the plan itself and not from
the forecast: what is to be done, the reason at the end of its wait (`Work.Causes`), and the path
where the item is now. What is in a folder that stands where it can't go up from is named by
where that stands (`Held.Away`, `TestRunOnce_ADeleteWaitsForAFileANameClashHoldsInTheFolder`). What
OneDrive has none of there is said with that folder and has no row (`stepWork.isSaidByTheLook`,
`TestRunOnce_WhatOnlyTheUserHasInAFolderThatCannotGoUpHasNoRow`). The
rows are written with the decision (`saveWaits`) and once more when its steps are done and something
else waits (`sayWhatStillWaits`), and each time they replace the ones before. `Left.Fate` alone sorts
what is left, for the rows, for what the run counts as undone (`stepWork.undone`) and for what it
says its direction leaves (`stepWork.deferred`):

- Settled: a folder that goes on one side and stays on the other only for what sync leaves alone in
  it, such as an ignored file, a link that is not followed, or a notebook. Nothing is left to do
  (`TestRunOnce_AFolderThatStaysForWhatSyncLeavesAloneIsDone`). What waits for its name still waits.
- Later: the wait ends in a step that runs or was refused, or in an item that this look can't place
  yet, such as a file saved as it was hashed. The next look or a retry does it
  (`TestRunOnce_WhatALookCannotPlaceYetIsLeftForTheNextAndNotSaidToWait`).
- Unconfirmed: a delete that waits for the user, which the run says in its own way.
- OtherSide: the direction of the run leaves that side as it is, and the run says how much of that
  there is.
- Blocked: every other one. It has a row. So has a change that waits for one of the last two, such as a
  new file at the name of a folder whose delete waits for the user, the delete of a folder that holds a
  shared folder's shortcut whose delete waits (`Seen.holding`: the shortcut is no item, and nothing that
  sync leaves alone, `TestDecide_TheFolderOfAHeldShortcutWaits`), or one that has to get a conflict
  name here first in an upload-only run, and one that a run in both directions could not make either.

An item that a side did not show clearly waits for no other: nothing is done with it whatever else is
in its way, so the reason is always what the look said of it, `NotSeen`, `Missing` or `Unplaced`
(`Work.next`, `TestWork_WhatCouldNotBeSeenWaitsForNothingElse`,
`TestWork_WhatTheLookSaidOfAnItemIsWhyNothingIsDone`).

What waits for the name of an item with which nothing is to be done says why that item keeps it.
Of one that the look here did not find it says what the look said of it, and that it stays only of
one that is there (`Work.left`, `TestRunOnce_WhatWaitsForTheNameOfAMissingItemIsNotToldThatItIsHere`).

What a finding of the look names already is not said again. Of an item that stands where it can't
go up from the finding is at the path where it was synced last (`TestRunOnce_WhatWaitsIsSaid`,
`TestRunOnce_WhatWaitsIsSaidWhereItIsNow`, `TestRunOnce_WhatWaitsForWhatIsHeldBackIsSaid`, `TestRunOnce_WhatWaitsForAHeldDeleteIsSaid`). What the
forecast leaves is logged at Debug, each with its path, the side,
the reason and what it waits for, up to 100 a run and then their number
(R-6.6.42). A move made here that does not stand as the user made it is said at
Info with the three paths (`stepWork.logMoveNotice`): OneDrive moved the item
elsewhere, the folders would be in each other, or something else has the name
and the moved item gets a conflict name.

### Whether a name becomes free

A shared folder is no item, and an item can have the name it is to get. Whether that
item leaves its name is this decision's to say, and nobody else works it out. `Foresee`
carries the decision out in thought, as if every step went well (`Work.playOut`), with
two differences from the forecast of a plan: a name that a shared folder has counts as
free, since that one makes room, and the transfers of an earlier decision, which it is
told of, do not end. So a step that cannot run beside one of them
(`Work.Collide`, the rule by which the engine dispatches too) does not end either.
`Foresight.KeepsHere` and `Foresight.KeepsOneDrive` then say what keeps a name in use,
in the words of `Work.Left`:

| Answer | When |
|---|---|
| none | the item is gone from the name at the end, and needed nobody for that |
| `Running` | a transfer that runs is what it waits for, or uses the name: it can be bringing a new file, where nothing stands yet. So also for items that swap names beside any transfer: a ring comes apart only once nothing runs |
| `HeldBack`, `Vanished` | a delete, or everything on a side, waits for the user |
| `NotSeen`, `Missing`, `Unplaced` | it, a folder around it or what it waits for could not be read, was not found, or is not known in this look |
| `Stays`, or any other | the item is where it belongs, or cannot leave; nothing has the name, or OneDrive has no such folder |

What an item waits for can wait itself: `Work.Causes` follows each wait to its end, whose
reason is the answer. A new kind of wait needs no case here. The same ends say which
items a pass left undone (`stepWork.undone`). The mode of the run has no say: it keeps
steps from being carried out, not from being wanted
(`TestWork_WhetherAnItemLeavesItsName`, `TestWork_ARunningTransferKeepsItsNames`,
`TestWork_ATemporaryNameIsGivenUp`, `TestWork_AFolderThatIsGoneIsNotTheDrivesOwn`,
`TestWork_WhatLeavesIsGoneFromItsNameOnceSynced`, which holds the answers to what the
sync then does in every history of `TestDecide_Rules`). For 10,000 items the thought
takes about 40 ms when a folder is renamed and 80 ms when all are new
(`BenchmarkForesee`).

## Deletes That Wait for the User

The checks of a single delete cannot tell a mass delete the user meant from a
tree that is not there: an encrypted folder that is locked, a sync folder
restored without its contents, a wrong but complete answer of OneDrive
(R-6.2.5). `holdDeletes` judges each side's deletes together:

- **A side shows nothing.** Every delete on the other side waits, however few.
  `lost+found`, which stays at the root of a disk, does not count as something,
  nor does what is in it, nor what stands under a temporary name of sync's, nor
  what sync leaves alone on OneDrive, such as the vault, but for a shared folder's
  shortcut. OneDrive empty of files that were all changed here has nothing to
  delete, so nothing waits. Nothing is made on a side that shows nothing while they wait, a
  shared folder's folder neither (`waitsForSyncFolder`): on the bare folder below a disk that
  is away it would be missing once the disk is back, as if the user had deleted it
  (`TestRunOnce_NoSharedFolderGetsAFolderWhileAnEmptySyncFolderHoldsTheDeletes`). The disk is
  asked too, right before such a folder is made (`protectedRootSet.isEmptied`), since
  everything can have gone after the look.
- **What sync made on such a side.** A download or an upload that was under way can still end just
  after everything went. What it made does not count as something while it is unproven
  (`Held.Unproven`), once something else that was there is gone (`reading.isEmpty`), so it
  releases no delete. Here, what is made in the synced folder is unproven when nothing stood
  there any more of what sync knew there (`isEmptied`, asked once it is made). OneDrive is not
  asked: there all that sync made is unproven. It counts again from the first look that finds
  the side not empty, on OneDrive one at a listing that began `ListingLag` after it was made
  and so is not behind it (`judgeUnproven`), and stays unproven while the side is empty, so no
  later look releases what one holds
  (`TestDeleteSafety_WhatSyncMadeOnAnEmptiedSideReleasesNoDelete`,
  `TestDeleteSafety_WhatSyncMadeBesideSomethingShowsThatTheSyncFolderIsThere`). One that is
  gone from here while it is unproven was maybe made below a disk that was away. It counts as
  never having been here and comes again (`takeOut`,
  `TestDeleteSafety_WhatSyncMadeBelowADiskThatWasAwayComesAgain`). There are two prices: such an
  item that the user does delete before the next look comes back once, and a question that is
  not needed is asked when all that OneDrive had of its own is deleted there on purpose before such
  a listing has shown it beside what sync uploaded into the synced folder. Sync then says that
  everything on OneDrive is gone although the uploaded files are there, and uploads nothing new
  until the user confirms: an OneDrive that was emptied just before those uploads looks the same
  (`TestDeleteSafety_WhatSyncMadeOnOneDriveCountsOnceAListingShowsIt`). Something new of the
  user's counts: it shows that the side is there.
- **A side that is away.**
  The side may only be away, so what is known of an item gone from it stays
  known until something is there again, also of an item no other side has
  (`isAway`, `TestModel_Seed730016364_ATemporaryNameOnADiskThatWasAwayIsStillKnown`).
- **Too many.** More than `max(50, 30%)` of the synced items, folders counted
  like files (`DeleteLimit`), would go on one side: all of them wait. The
  deletes sync ran on that side in the last 24 hours without a confirmation
  (`Policy.RecentDeletes`, from the delete ledger) count too. A process that
  removes a few files at a time, such as a failing disk, would otherwise empty
  the drive and never be held.
- **The folder of a mount is missing.** The delete on OneDrive of an item that is gone and was
  the top of a mount here (R-6.2.15), or was out of sight behind one or seen only in front of the
  synced folder, and of
  everything in it, waits (`belowMissingMountPoint`). An ordinary folder behind a link that a disk
  covers goes out of sight without having been a top itself, and the link can be renamed then
  (`TestRunOnce_DisksThatComeAndGoLoseNothing`). That an item was out of sight does not
  cover the top itself: its folder can vanish with the disk between two looks, as an automounter
  removes it, and no look sees anything in front of it. A disk that is not mounted leaves an empty folder,
  which stands in front of the synced one and deletes nothing. A missing folder is either a
  disk the user let go of or a sync folder restored without it, and only the
  user can say which
  (`TestRunOnce_ARebindOntoAFolderWithoutAMountPointHoldsItsDeletes`).

The delete here of what sync leaves alone on OneDrive, as in the vault or a
notebook, is no delete to hold: no step would carry it out, confirmed or not
(`TestRunOnce_ADeleteOfWhatIsLeftAloneIsNotHeld`). Once the item is out of there it
is judged like any other.

The shortcuts whose shared folder's folder the user deleted are deletes on
OneDrive too, one item each (`Policy.Shortcuts`), and the shared folders with a
folder here count as items. One that is held takes the folder it is in with it
(`TestDecide_ShortcutsAreHeldWithTheOtherDeletes`,
`TestDecide_TheFolderOfAHeldShortcutWaits`), and a folder that is made again for
a shared folder in it is no delete
(`TestDecide_FoldersKeptForSharedFoldersAreNotCountedAsDeletes`). The decision only judges them: the
engine's placement of shared folders removes the shortcuts
([sync-shortcut.md](sync-shortcut.md)).

Moves never count, nor does a folder here that gave way to another without
ever having been on OneDrive: nobody deleted it
(`TestDecide_AFolderThatGaveWayHereIsNoDeleteToHold`). So each delete that waits
is of an item with an ID on OneDrive. The rest of the sync runs. The hold is worked out on every
look, so it ends by itself when the files are back.

The engine writes what waits to `held_deletes`, for `status` (condition
`deletes_held`) and the report of the pass. `sync --confirm-deletes` approves
exactly those rows, as does a running watch's user by count and token
(R-6.2.17, [sync-engine.md](sync-engine.md), Confirming Held Deletes in a
Running Watch). They are matched by OneDrive's ID of the item and side (`Policy.Approved`), and what
was not among them is judged again. The decision says which of them are still to be
done (`Decision.Approved`); the next one goes by those. A confirmed delete never enters the ledger,
and the confirmation clears the ledger of the sides it approved. The limits are
policy, not configuration (R-6.4.3).

## What Sync Cannot Read

A folder of OneDrive that is no ordinary one (`graph.Item.SpecialKind`: the
Personal Vault, a notebook, an album) is left alone with all that is in it, whether
the change list or a direct read shows it. The store keeps the mark
(`remote_tree.left_alone`) and the look passes it down to what is in the folder.
Nothing is to be done here for a synced item that is in such a place (`Work.weigh`): nothing
comes here from there. What was changed here is still to be done on OneDrive, and waits
(`TestWork_NothingIsToBeDoneHereForWhatOneDriveHasWhereSyncLeavesItAlone`).

What a side has at a path with an observation issue that blocks its truth there
([sync-store.md](sync-store.md)), or below a read boundary, is left alone: it is
neither gone nor changed, and no step touches it. So are paths the filter hides
and the folders other engines sync. The store marks them in the look, and
Recognize 3 does the rest.

The only owner of the question whether a path can be judged is the index
`syncdomain.NewTruthAvailabilityIndex` makes. `status` asks it too.

Of the shared folders in a drive the look has only which folder each is in
(`Entry.Shared`): its folder here, its shortcut on OneDrive. It is left alone as
well, and the folder it is in stays, or is made again where it was deleted
(`Entry.Stays`, R-2.4.26,
`TestDecide_AFolderWithASharedFolderInItComesBack`), so it is neither empty nor
renamed aside
(`TestRunOnce_AFolderHoldingOnlyASharedFolderIsNotDeletedForAFolderMovedThere`,
`TestDecide_AFolderWithASharedFolderInItIsNotRenamed`,
`TestDecide_WhatIsLeftAloneIsNotMovedToAFolderWithASharedFolder`). A name that is
only kept free for one (`Entry.Reserved`) shows nothing of its side. A shortcut in
a folder that the look lacks shows that OneDrive is there, and stands at the top
(`TestStoreItems_ALookHasTheSharedFolders`). Where each shared folder goes is
decided in `syncshortcut` ([sync-shortcut.md](sync-shortcut.md)).

A shared folder that is read-only at OneDrive is not the decision's business:
its writes are decided, and the engine keeps them back
([sync-engine.md](sync-engine.md), Permission recovery, R-2.14.2).

## Symbolic Links

With `follow_symlinks` the scan shows what a link leads to under the link's name too. The link
is the drive's own, and what is behind it is not: sync reads through a link and changes nothing
through it (R-2.4.6). The scan says once that a link stands somewhere, and what its text is
(`synctree.FileIdentity.Link`). The store keeps that with the item, and `links.go`
has everything that follows from it:

- **No step goes through a link.** `Work.linkIn` finds the link that a step here would change something
  behind, or write through. A relative link leads elsewhere from another folder, so it is not
  moved to one either: to write it anew takes two steps, and between them there are two links or a
  broken one. Such a step is left as `BehindLink`, wherever in the link its target is: in a folder
  that is not here yet, or that is known and not at its place since the link leads back, as well as in
  the link itself. That holds up no content: the item is here where it was, and what a step here
  writes goes where the file, or the folder it is in, is here now, wherever that belongs
  (`Work.nextPlace`, `Work.frozenOn`). So a file that OneDrive put there, and what is in a folder it
  put there, sync both ways (`TestRunOnce_WhatOneDrivePutsIntoALinkThatLeadsBackIsStillSynced`,
  `TestRunOnce_WhatIsInAFolderThatOneDrivePutsIntoALinkIsStillSynced`). It waits for no name, so two files that
  swap theirs behind a link are reported and not taken for a ring. `status` lists it with what else
  waits, and it counts as left in every sync
  (`TestRunOnce_AChangeOnOneDriveIsNotMadeBehindALink`,
  `TestRunOnce_WhatALinkForbidsWaitsAndIsNotTried`).
- **A link goes alone.** Deleted on OneDrive, the link is deleted here, and everything behind it is
  gone with that one step (`Work.goWithLinks`). What sync ignores behind it keeps it as little.
  What lives on elsewhere on OneDrive, or was edited here, keeps the link until the
  user has seen to it.
- **What moved is where it stands itself.** A folder that the user moves into the one a link leads to
  shows at two new places with one identity. Its item is the one that is not behind the link
  (`linkedLast`), so that what OneDrive did to it meanwhile can be done here. The other is new.
- **A link that is not followed any more says nothing.** With the setting off, the look tells
  nothing of what was behind a link (`Listing.LinksUnfollowed`), so neither that nor the link's own item
  is gone when it is not met, wherever the link or its folder went: it counts as an
  item that is not at its place here (Recognize 3), and OneDrive keeps it. Such an item has no name
  here either, so another one that OneDrive has under that name comes (`Work.stand`) and has the
  place from then on (Decide 9,
  `TestDecide_ALinkThatIsGoneGivesItsPlaceAway`). What OneDrive moves out from behind the link comes
  here, a link in a folder that it moves out as a folder, but a link's own item that OneDrive moves
  by itself waits for the link wherever OneDrive has it. A folder in
  the place of a folder's link never had what was behind the link, and gets it
  (`reading.unfollowed`). A file that is in that folder already is an edit of the one that was seen
  under its path, as wherever a file is replaced, whether sync ignored the place meanwhile or not:
  an edit on OneDrive too makes a conflict copy. A file in the place of a folder's link, or the
  reverse, gets a conflict name. Once links are followed again, a link that is gone was
  deleted by the user, and one that leads nowhere is not gone.

`TestRunOnce_NothingIsPlannedThatALinkForbids` has a scene for each, and
`TestFollowSymlinks_RandomHistories` plays histories.

## A Tree Being Released Gets Nothing New

The last sync of a removed shared folder (`RunOptions.ReleaseLocalTree`) leaves
out every item that is on OneDrive alone, except the folders that one from here
belongs in (`newToTree`,
`TestRunOnce_FinalDrainMovesASyncedFileIntoANewFolderAndReleasesBoth`). What an
earlier release took would otherwise be downloaded again
(`TestRunOnce_ARefusalThatPersistsNeverDownloadsWhatTheReleaseTook`). What is
left out is no work left and keeps no folder here
(`TestRunOnce_FinalDrainCreatesNothingNewLocally`). It is counted once at Debug.

## A Part of the Drive

`Known` and `Look` may be a part of the drive, so that a quiet drive need not be
in memory (R-6.1.1). An item is *settled* when both sides hold it as agreed, the
last look found it, and nothing about it is begun or still to be read.
Settled items may be left out if they are counted (`Settled`, `SettledIn`),
except:

- the folders above anything that is passed;
- everything in a folder that an unsettled item is in, leaves or enters;
- everything below a folder that is not settled.

That is enough only if a settled item is recognized as itself, in any part and in
the whole drive: what its entry shares with another item, such as a file identity, must
never outweigh that it stands where the item stood. Otherwise an item that is
passed seems to have moved to where a settled one is, and what is around that place was
left out. Nor may a settled item bear on which entry another item gets, not even through
the order in which items are matched: one that has its entry takes no further turn
(`folderMatch.matchElsewhere`,
`TestModel_Seeds770010813And790009545_WhatIsLeftOutDoesNotChooseForOthers`).

`Recognize` and `Decide` refuse a part that is too small with `ErrPart`, before
anything is saved. The whole drive is not read instead: a decision that asks for more
than the rule above gives is wrong about an item, and on the whole drive
it would be carried out. A folder that something was left out of is not empty and
does not give way (`TestDecide_AFolderIsInUseWhenItsInsideWasLeftOut`). What is
left out without being counted cannot be noticed and reads as gone, so the
counts are part of the contract. The model puts its items and its look into a
real store, reads them back with the store's own query (`ReadLook`) and decides
again from that part: the decision must be the same, and leaving out one kind of
surroundings is noticed (`TestDecide_APartOfTheDriveNeedsItsSurroundings`). It
does so for every decision of a kept seed and of a written case, and for one in
sixteen of a random history, because the store costs twenty times the rest. The
one difference allowed is a folder whose time or tag alone changed: the store
leaves it out.

The synced state is not held either: a scan asks the store for one folder at a time
([sync-store.md](sync-store.md), Reading The Synced State). R-6.1.1 (100 MB) is met
for a synced drive of ordinary folders, not for a first sync or one huge folder. Peak
resident memory at 100,000 files, in MB of 10^6 bytes, each phase of
`TestScale_EnginePhase` in a process of its own on a shared 4-core Linux host,
2026-12-27, three runs of the quiet sync and the watch and one of the others:

| Phase | 100 files a folder | all in one folder |
|-------|--------------------|-------------------|
| first sync | 307 | 303 |
| quiet sync | 85 to 88 | 181 to 185 |
| idle watch of 10 seconds | 88 to 91 | 193 to 200 |
| a sync after one local delete | 84 | 471 |

A folder is the unit of what is read, so one that holds the whole drive is in memory
whole. The price is that each scan reads the synced rows again: for 100,000 files
about 0.8 s of processor time in a watch whose scan finds nothing, and 0.01 s at
1,000. `devtool bench` measures the first three phases; no test fails
when they grow.

## Deleted Content That Comes Back

Sync brings back, or keeps twice, something the user removed on one side only
when:

- the other side had moved it, unseen by the delete (ADR 0002);
- sync had moved it on one side and had not got to the other;
- sync died before it recorded what it had done;
- the store was lost before the change was carried over;
- the store was new and the user deleted on OneDrive what both sides had before
  it (Recognize 4);
- it was moved on a disk that tells no file identities.

Equal content put back is the same content (ADR 0004): a file deleted and made
again here with what both sides last had is unchanged, and an edit on OneDrive is
written over it.

The random model fails on any that has none of these causes. After a lost store,
or a create on OneDrive whose answer never arrived, an empty file can stay
behind.

## Tests

- `TestDecide_WrittenCases` and `TestDecide_Rules`: exact trees and OneDrive
  items, a case or more per rule. `TestRecognize_BegunSteps`,
  `TestRecognize_LeftAlone`, `TestRecognize_DirectReads` and
  `TestCheck_RefusesABrokenDecision` cover what a tree alone does not show.
- `TestHistories_EndAsTheyState`: histories that once went wrong
  (`syncfixture.SyncHistories`), in several step orders, each with its exact
  end. The engine runs the same ones against a disk and a fake OneDrive
  (`TestSyncHistories_EndAsTheyState`).
- `TestModel_RandomHistories`: a fake disk and a fake OneDrive that know items
  by ID, with crashes, changes in mid-sync, unreadable folders, old listings,
  refusals, hard links, links to folders and files that sync follows and that break,
  reused file numbers, missing birth times and identities, Unicode names, steps in parallel and creates in two parts.
  Of a link that broke it demands that OneDrive's copy stays as it was, stands for
  another place of the same folder, file or link, or is the one of such a place, that nothing
  loses its item to it, that nothing waits but for such a link, and that the sides are
  alike once the links are mended. Then OneDrive moves things, also into links that lead back and out
  of them, one at a time: neither side loses anything, and nothing waits but for such a link.
  That a step here is taken where a folder is now, and not where it belongs, only the engine's
  histories show (`TestFollowSymlinks_RandomHistoriesThatOneDriveMovesThingsInto`).
  OneDrive also loses things of its own, and the tree here is let go and synced again; after
  every decision and step the path to each item's place on each side must be known.
  A look can lack what moves meanwhile, and one that lacks an item for no known cause must ask
  for another. In one mix sync often dies while something stands under a temporary name, and a
  look lacks just that.
  `ONEDRIVE_GO_DECIDE_SEED` plays one seed, `ONEDRIVE_GO_DECIDE_SEEDS` and
  `ONEDRIVE_GO_DECIDE_SEED_START` a range of them, and `ONEDRIVE_GO_DECIDE_MIX`
  one mix. A failing seed logs the command that replays it.
- `TestDecide_EveryStateOfOnePath`, `TestDecide_EveryMoveAndEditOfOneFile` and
  `TestDecide_StepsThatDependOnEachOther`: every state of one path and every
  change of one file against every other, and the trees whose steps need an
  order of their own.
- `TestDecide_EveryPairOfChanges` (exhaustive): on a drive whose items share
  names and folders, every change of one side with every change of the other: a
  delete, a replacement, an edit, a move to every name in every folder, a swap,
  a new item. It holds the end to the product's promises and not to the rules
  above: the sides end alike, nothing the user wants is lost or doubled, nothing
  they removed comes back without a cause, and what one side alone did the other
  has exactly.
- `BenchmarkRecognizeAndDecide`: a whole drive of 100,000 items
  ([figures](performance-benchmarking.md#the-decision)).
