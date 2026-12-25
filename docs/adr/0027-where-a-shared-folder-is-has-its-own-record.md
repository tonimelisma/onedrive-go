# 0027. Where a shared folder is has a record of its own

- Status: accepted
- Date: 2026-12-24

## Context and problem

A shared folder may be anywhere in the sync folder and under any name, and its shortcut follows it (R-2.4.26). The state database may be lost, reset or rebuilt at any time, and is then made anew from OneDrive and the local tree ([ADR 0006](0006-state-db-is-a-cache.md)). Which folder here is which shared folder's follows from neither. Taken by its path, a friend's files can go to another friend; taken for new, they go into the user's own drive; taken for deleted, the shortcut goes.

## Decision drivers

- no friend's file goes to anybody new, and no file or shortcut is lost
- a lost database is recovered without the user
- few rules, and none that is a guess

## Considered options

### In the state database, found again by content

- Good: one file; one transaction with the scan
- Bad: every folder is compared with every shared folder's listing, folders that may be one are held back and explained, and a second look has to prove that none was missed
- Failure modes: a folder that changed since its last sync cannot be told from the user's own

### An extended attribute on the folder

- Good: moves with the folder, also to another disk with a copy that keeps attributes
- Bad: a copy has it too, so two folders claim to be one; many copies, backups and filesystems drop it; a read-only folder cannot get it; every folder of a scan needs one more read; the place both sides agreed on cannot stand there, since it is about two sides
- Failure modes: a copy the user made is synced to the friends; a dropped attribute reads as a new folder

### In the catalog

- Good: already there and written atomically
- Bad: every process and drive writes that one file, and a scan's sightings would too
- Failure modes: a sync that has to wait for, or merge with, another drive's change

### A file of its own beside the database

- Good: one owner, which already holds the drive's lock; outlives the database; a lost database leaves nothing to find
- Bad: no transaction covers both, so the order of the writes carries the safety
- Failure modes: a record as lost as the database, when the data directory is

## Decision

A JSON file beside the state database, written atomically by the drive's `SyncStore` alone, before whatever the database says after it. The file names its version and has a checksum over its records. It is missing, or read, or it cannot be read, and the last never reads as "no shared folders": a newer version stops the drive, and one that is lost or damaged during a run ends the pass. When it is missing or damaged at the start, the drive is observed from the start, and each shared folder looks at its shortcut's place alone: a folder there that is empty, or in which every file is the shared folder's by content, is taken, and for anything else it waits with one sentence. [sync-shortcut.md](../design/sync-shortcut.md) has the order of the writes and what a stop between them does.

## Consequences

A reset, a rebuild and a rebind keep every shared folder where it is. In a sync folder that was copied, one that is at its place with a file that differs waits alone when its own store knows it by what was synced there, and one that is not there or not known stops the drive's sync until the user says where it is. When the record is lost too, a shared folder that the user had put elsewhere than its shortcut is uploaded as their own copy and made anew at the shortcut's place; nothing is lost. A purge has to delete the file beside the database.

## Confirmation

- `TestRunOnce_AStoreMadeAnewLosesNoSharedFolder`, `TestRunOnce_ADamagedRecordIsMadeAnew`, `TestRunOnce_ARecordThatGoesDuringASyncEndsIt`, `TestRunOnce_ARecordOfANewerVersionStopsTheDrive`, `TestRunOnce_WithNoRecordTheFolderAtItsPlaceIsKnownByWhatIsInIt` (R-2.5.10, R-2.4.22)
- `TestRunOnce_NoFriendsFilesGoToAnother` (R-2.4.19)

## Retirement proof

OneDrive would have to keep, per computer, where a shortcut's folder is.

## Reversal plan

Move the fields back into a table of the state database behind a new store generation, and accept that a lost database asks the user about each shared folder.
