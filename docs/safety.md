# How onedrive-go keeps your files safe

This page explains how onedrive-go decides what to copy, what to delete and
what to keep when both sides have changed, and where its protection currently
ends. The engineering rules behind it are the safety invariants in
[non-functional requirements R-6.2 and R-6.4](requirements-non-functional.md)
and the rules in [sync-decision.md](design/sync-decision.md).

## The synced state: what was last synced

For every file and folder it has synced, onedrive-go records what both sides
looked like at that moment: the content hash, size, modification time and
OneDrive item ID. This record is the **synced state**, and it lives in a per-drive
state database in the data directory, not in the sync folder.

Each sync compares three things: the synced state, your local folder now, and
OneDrive now. That is what lets it tell "you deleted this file" apart from
"this file is new on OneDrive", and "you edited it" apart from "someone edited
it online".

## The first sync

With no synced state yet, nothing has been synced, so nothing can have been
deleted:

| Situation | What happens |
| --- | --- |
| File only on your computer | Uploaded |
| File only on OneDrive | Downloaded |
| Same file on both, same content | Recorded as synced; nothing is transferred |
| Same name on both, different content | Both kept: OneDrive's copy at the original name, yours renamed to a conflict copy |

Two files are only treated as the same when their content hashes match. Equal
size or equal timestamps are never taken as proof.

Run `onedrive-go sync --dry-run` first to see exactly what the first sync will
do.

## Later syncs

| Your computer | OneDrive | What happens |
| --- | --- | --- |
| Changed | Unchanged | Uploaded |
| Unchanged | Changed | Downloaded |
| Changed | Changed, same content | Recorded as synced |
| Changed | Changed, different content | Conflict: both kept (see below) |
| Deleted | Unchanged | Deleted on OneDrive (to the recycle bin) |
| Deleted | Changed | OneDrive's newer version is downloaded again |
| Unchanged | Deleted | Deleted on your computer, after checking it is unchanged |
| Changed | Deleted | Your version is kept and uploaded again |
| Deleted | Deleted | Forgotten |

Deletes in the last three rows are subject to the delete hold (see Deletes
below).

A rename or move on one side is applied as a move on the other side when
onedrive-go can prove it is the same item; otherwise it is handled as a delete
plus a new file. When an item changes from a file to a folder (or back) on one
side, it is replaced on the other side. If both sides changed, both are kept:
your version becomes a conflict copy (a folder's whole content included) and
OneDrive's item takes the name; nothing is deleted on either side.

## Conflicts

When a file changed differently on both sides, onedrive-go never picks a
winner by overwriting:

- OneDrive's version is downloaded to the original name.
- Your version is renamed next to it, for example
  `report.conflict-20261025-143000.docx` (a name such as `.bashrc` becomes
  `.bashrc.conflict-20261025-143000`).
- The conflict copy is then an ordinary new file, so it is uploaded too, and
  both versions exist on both sides.

Conflicts are handled as soon as they are found; there is no separate command
to resolve them. Delete the copy you do not want.

`--download-only` and `--upload-only` do not change this: a real conflict is
still kept as two files rather than resolved in the direction of the mode.

## Deletes

- **On OneDrive, deletes go to the recycle bin.** Sync, `rm` and folder deletes
  all use OneDrive's recycle bin, where you can restore them from the OneDrive
  website (or with `recycle-bin restore` on work, school and SharePoint
  drives). Only `rm --permanent` and `recycle-bin empty` bypass it.
- **On your computer, a delete that came from OneDrive removes the file.** No
  second copy is kept here; the file is in OneDrive's recycle bin, and the
  older versions of a file that was replaced are in its version history. Before
  it deletes or replaces a local file, onedrive-go checks the file's content
  against what it last synced and acts on exactly the file it checked. If the
  content differs, was never recorded, or the file changes while it is being
  checked, your file is kept and synced as your change instead.
- **To get a file back**, restore it on the OneDrive website (Recycle bin, or
  Version history on the file), and the next sync downloads it again. Microsoft
  keeps deleted items for 30 days on a personal account and 93 days by default
  on a work or school account. What was deleted from a folder somebody shared
  with you can be restored only by its owner. When you remove a shared folder
  from your OneDrive, its synced files leave this computer, and the owner still
  has them.
- **Many deletes at once are held for your confirmation.** If one side has no
  files at all while the last sync recorded some, or none but those that sync
  itself has only just put there, or if more than 50 files and
  folders, and more than 30 % of what is synced, would be deleted toward one
  side, those deletes (and anything that depends on them) are held. Deletes
  that already went through in the last 24 hours count too, so a slow trickle
  of deletions (a failing disk, a misbehaving app, a scheduled cleanup) is
  held once it adds up, not only a single large batch. Deletes on OneDrive of
  a disk that was synced and whose folder is gone are
  held however few they are. Everything
  else keeps syncing, but nothing new is put on a side that looks empty. `status` lists them as "Deletes held for confirmation",
  the sync summary says "Held N deletes on OneDrive for confirmation" (or "on
  this computer"), and
  `onedrive-go sync --confirm-deletes` applies exactly that set after you have
  looked. The hold is worked out again on every sync, so it lifts by itself if
  the files come back. Renames and moves never count.
- **Only synced files are ever deleted because they are missing.** If a file
  is missing on one side and there is no synced entry for it, it is copied
  over, not deleted.
- **A folder is deleted only after everything inside it.** A local folder that
  still contains anything onedrive-go did not delete itself is not removed
  (junk files such as `.DS_Store` do not count unless you set
  `ignore_junk_files = false`). A local folder that stays only because it
  holds content a filter excludes is not re-created on OneDrive.

### What never counts as a delete

- **An interrupted OneDrive listing.** Deletes are only worked out from a
  complete listing; a partial one is discarded and fetched again.
- **A folder onedrive-go may not read.** A local or OneDrive folder that
  returns "permission denied" is treated as unknown, so nothing under it is
  deleted on the other side. `status` reports it.
- **A shared folder that became read-only.** Your local changes there are held
  and reported; downloads continue.
- **Filtered paths.** Adding a filter hides files from sync; it does not delete
  them on either side. Removing the filter makes them sync again.
- **A synced file replaced by something sync cannot handle.** A synced path
  now holding a symbolic link, FIFO or device, a file renamed to a name
  OneDrive rejects or to an excluded name, or an entry that cannot be read or
  hashed, is reported in `status` and left alone on OneDrive. Once the path
  holds an ordinary file or folder again, the next sync clears the report and
  syncs it as usual. So a file whose editor keeps a backup such as `doc~` beside it
  syncs with every save. A new folder in the place of a renamed one waits until it has
  all that was synced in the old one.
- **Symbolic links that sync no longer follows.** After `follow_symlinks` is turned off, OneDrive
  keeps what was synced through a link, also when you rename, move or delete the link here. Delete
  it on OneDrive if you don't want it there. When you turn `follow_symlinks` on again, what you did
  to the link meanwhile counts: if you deleted it, what was synced through it is deleted on OneDrive
  too. It goes to the recycle bin, and many deletes at once wait for you as always. A link that only
  leads nowhere at that moment deletes nothing. If you put a folder in the link's place, a file in it
  counts as an edit of the one that OneDrive has under that name.
- **A disk mounted inside the sync folder.** A folder that a disk is mounted on
  is not entered (unless `cross_filesystems = true`). With `follow_symlinks`, a
  link to any folder on another disk counts as one too. When a disk is mounted or
  unmounted on a synced folder, or around the folder that a link leads to, another
  folder is there than the one that was synced. Sync then leaves it alone, here and on OneDrive, and `status` says
  "Another folder in place of a synced one". Nothing is downloaded or moved
  into the other folder either, also when the disk goes while sync runs: at most one new, empty
  folder is left there, when the disk goes in the instant that sync makes it. That ends when the
  synced folder is back.
  A link that you have lead to another folder on another disk looks the same, and so does
  a folder there that you replaced, a new disk with a copy of the old one, and a folder that
  you moved to a bigger disk, with a link in its place: sync waits, since nothing tells it that
  you meant the change.
  A disk that is mounted on another folder, new or with nothing in it, is not waited for: its
  folder is moved on OneDrive, and what someone has put online into the folder it covers meanwhile
  goes to a folder with a conflict name. That folder stays when the disk is gone, and each time
  this happens there is one more: merge them by hand.
  A shared folder that is on such a disk, or in a folder that a disk covers, waits in the same way,
  also when its mount point is gone: its shortcut stays, and `status` says that its disk is missing.
  A shared folder that you delete while a disk is mounted in a folder that sync leaves out waits too,
  since it could be under that disk, and goes on waiting when the disk is gone: remove its shortcut
  in OneDrive instead.
  To have the folder synced that is there now, start the drive over: mount
  the drive's other disks, then run `onedrive-go drive reset-sync-state --drive <drive>`. Sync
  then compares everything with OneDrive as if both were new, and deletes nothing. The price:
  what you deleted here or online since the last sync comes back, a file that you moved may be
  there twice, a folder whose disk is not mounted is filled from OneDrive (and sync waits there
  once the disk is mounted again), and every file is read again to compare it. The command does
  not reach into a shared folder: a folder in one waits until the synced one is back.
  A new version of onedrive-go can start the drive over by itself. A folder whose disk is not mounted
  at that moment is then filled from OneDrive too, on the disk that the sync folder is on.
  When the empty folder of
  such a disk is missing (you removed it because the disk is gone for good, or a
  restored sync folder lacks it), or a folder or link is that sync was waiting at, every delete of its files on OneDrive is held,
  however few, until you run
  `onedrive-go sync --confirm-deletes`.
  Some filesystems, such as those of some network drives, may give a disk another
  identity each time that it is mounted. Sync then takes it for another disk every time:
  after each mount `status` shows the folder and nothing in it is synced. If that
  happens to you, keep the
  sync folder off that disk, or leave the disk mounted.
- **An item missing from a full listing.** Before an item that a full listing
  did not return is deleted locally, OneDrive is asked for it by ID; only a
  definite "gone" answer deletes it.
- **A sync folder that is not the one that was synced.** See
  [Previewing and starting over](#previewing-and-starting-over).

## Transfers

- **Downloads are atomic.** A file is downloaded to a temporary name in the
  same folder (a namespaced `.partial` file that onedrive-go never uploads),
  checked against the hash OneDrive reports (or its size when OneDrive has no
  hash), written to disk (`fsync`), and only then renamed over the real name;
  but only while the file it replaces is still the version last synced;
  OneDrive's version history keeps that version. A download whose content
  cannot be verified fails after three attempts and leaves your file
  untouched. An interrupted download never leaves a half-written file at the
  real name, and large downloads resume where they stopped, but only while
  OneDrive still has the same version. A file that an application has open as
  a SQLite database is never replaced underneath it.
- **Uploads are verified and conditional.** Every upload goes through a
  resumable session that resumes after an interruption; afterwards the stored
  file is compared with what was sent (hash, or size), and a mismatch fails
  the upload instead of being recorded as synced. Overwrites are conditional
  on the version onedrive-go last saw, so an edit made on OneDrive while the
  upload was in flight makes the upload fail and be replanned rather than
  overwrite the edit. A rename made by onedrive-go keeps the file's
  modification time.
- **Disk space is reserved.** Before each download onedrive-go checks free
  space; below `min_free_space` (1 GB by default) downloads stop and `status`
  says so.
- **Everything is written inside the sync folder.** Local writes go through a
  boundary that refuses `..`, absolute paths and symbolic links that would lead
  out of the sync folder.

## What is skipped

- **Personal Vault.** It locks itself after 20 minutes, and its locked items
  look deleted to an API client; syncing it could delete your vault contents.
- **OneNote notebooks**, which are not ordinary files.

  If you move a synced file into the vault or a notebook on OneDrive, the file here stays as it
  is, under its name, and the two no longer sync. You can edit, rename or delete the one here;
  OneDrive's stays as it is. A new file on OneDrive with the old name comes here once you
  rename, move or delete the file that has the name here, and what you put at that
  name here instead goes to OneDrive. Move the file out of the vault or
  notebook, and it syncs again, with what you changed here meanwhile.
- **Symbolic links** (unless `follow_symlinks = true`), and FIFOs, sockets and
  device files, which are never opened.
- **Names OneDrive does not allow** (such as `CON`, names ending in a period or
  a space, or names with `:` and other reserved characters). They are listed
  in `status` instead of uploaded.
- **Name collisions.** Two local names that OneDrive treats as one (differing
  only in letter case, in how accents are composed, in emoji, or by characters
  OneDrive ignores) cannot both exist there, so neither is uploaded until one
  is renamed; `status` names them (a pair that differs only in how an accent
  is composed is listed once, under the composed spelling). A new file is
  never created over an
  existing OneDrive item of the same name. Two OneDrive items that this
  computer would store under one name are likewise left alone and reported.

## One sync at a time

Only one `sync` or `sync --watch` can run per configuration; a second one
refuses to start. A second onedrive-go using the same data directory cannot
sync the same folder either, whatever path names it. `status`, `ls`, `get`
and the other commands can run alongside it. File commands (`ls`, `get`,
`put`, `rm`, `mkdir`, `stat`, `mv`, `cp`) talk to OneDrive directly and never
touch the sync state. `sync` refuses to run as root unless `--allow-root` is
given, because files it created would be owned by root.

## Previewing and starting over

- `sync --dry-run` plans a full sync and prints it without changing any file
  on either side. It may still refresh your sign-in, write logs and update
  internal state files. Folders shared with you are previewed like the rest: the
  folder each would get here or that would move, and what would sync in it. What
  only the rest of the sync decides, such as where something goes whose
  place a shared folder still has, it names with the reason, as "Not in this preview". It says
  there too how many files or folders cannot sync as they are, such as for their name.
- `drive reset-sync-state` deletes a drive's synced state and state database and
  starts it fresh. Your files are not touched, and where your shared folders are
  is kept; the next sync behaves like a first sync and merges both sides.
- `drive rebind-root` accepts the folder now at a drive's sync path as its
  sync folder after you moved or restored it on purpose. The sync state is
  bound to the folder it was built from (a marker in the folder's extended
  attributes, with its inode, filesystem and creation time as fallback), and
  a different folder at the path, such as an unmounted disk's empty mount
  point, is refused rather than synced. `drive rebind-root` shows the
  remembered and present file counts and asks you to type `REBIND`. The sync
  state is kept, and the next sync takes files missing from the folder as
  deleted: it deletes them on OneDrive too, holding the deletes for
  confirmation only when the folder is empty or they are many (see
  [Deletes](#deletes)). Copy what you need from OneDrive before you rebind a
  folder that is missing files. A sync folder you moved keeps its shared
  folders wherever they are in it. In a copy or a restored one, a shared folder is
  taken up where its shortcut is when everything in it is on OneDrive too; otherwise
  it waits, and `status` names the first file that is not and says what to do. The
  folder that waits may also be your own: then do not copy it into the shared folder,
  where everyone it is shared with sees it. Move it out of the sync folder, sync, and
  put it back under another name. If
  one is not where it was, nothing of the drive syncs until you put it there, or an
  empty folder to have it downloaded again. A disk inside the folder that is
  not mounted now still reads as unavailable, not as deleted, while its empty
  folder is there. If that folder is missing from the folder you rebind, every
  delete of the disk's files on OneDrive is held, however few, until you run
  `onedrive-go sync --confirm-deletes`. To let go of a disk that is gone for
  good, remove its empty folder and confirm those deletes.

## Known gaps

onedrive-go is pre-release. The protections above are implemented and tested,
but they have been used only in the project's own testing. These are the
limits of the protection **today**.

| Today | What to do meanwhile |
| --- | --- |
| **A folder re-created at the sync path can pass the identity check on a few filesystems.** onedrive-go marks the sync folder with an extended attribute and, where the filesystem has none, falls back to its inode, filesystem ID and creation time. On a filesystem that records neither user extended attributes nor creation times, a folder deleted and re-created at the same path that happens to get the same inode is accepted; the delete hold is then the only guard. | Keep `sync_dir` on a local disk filesystem, or `pause` the drive (or stop the service) before unmounting or restoring it. |
| **An older copy of a disk looks like the disk.** A clone, a restored image or an older snapshot of a disk, mounted at the same place, has the same identity as the original, so files that it lacks read as deleted. So do those of a disk pool that was mounted with a member missing. The delete hold is then the only guard. | Stop sync before you mount a copy in place of a synced disk, and check `status` after. |
| **Two disks can look like one.** Only a number and a creation time tell which folder is at a mount point, and the top folders of two disks have the same number on many filesystems. The creation time does not tell them apart where there is none (FAT, exFAT on Linux, ext4 with 128-byte inodes, some network mounts) and on two ext4 disks that were formatted in the same second. If one is then mounted in the place of the other, the files it lacks read as deleted. | Give each such disk a folder of its own. |
| **On Linux before 5.8, a folder of the same disk that is mounted in a second place (a bind mount) cannot be told from an ordinary folder.** Once it is unmounted, the files in it read as deleted. | Use a newer kernel, or stop sync before you unmount it. |
| **A file you move into the folder that is there in place of the synced one can be deleted on OneDrive** (to the recycle bin). One moved onto a disk that covers a synced folder is, at the next sync. One moved into the folder below while the disk is away is, when the disk is back before sync has run; when sync did run in between, its delete is held. The file is safe where you put it, and out of sight there. | Put nothing you need into a folder that `status` names as "Another folder in place of a synced one". |
| **A file you move into an empty folder just before a disk is mounted on it is deleted on OneDrive** (to the recycle bin) when sync has not run in between. Nothing was synced in the folder, so sync takes the disk without asking, and the file is missing. It is safe in the covered folder, and is uploaded again once sync sees it. The same goes for a file moved onto a disk that is unmounted before sync ever saw it there. | Let sync finish before you mount or unmount. |
| **With `cross_filesystems = true`, a folder or link that you rename and that a disk covers before sync has run is deleted on OneDrive** (to the recycle bin). Sync finds nothing at the old name and takes the disk at the new one for a new folder. The files are safe in the covered folder, but sync does not see them there. | Let sync finish between the rename and the mount. Otherwise unmount the disk, and move the files to a folder of another name: they are uploaded again. |
| **With `follow_symlinks`, a link that comes to stand in the folder it leads to keeps its old copy on OneDrive.** When such a link, or a folder with it in it, is moved there, sync no longer looks into the link, and OneDrive keeps what it had under it until you delete that there or the link leads elsewhere. What you move out of it on OneDrive comes to your computer. What you move into it there stays where it was on your computer, and `status` says so. Such a file, and what is in such a folder, still syncs both ways. A file you delete in the folder itself still has that copy, also when you deleted it before you moved the link and the delete had not reached OneDrive yet, or was held and you confirmed it. `status` lists such a delete among the changes that wait. | Delete on OneDrive what you do not want under the link. |
| **Fewer than 50 deletes (or under 30 % of your files) within a day are not held.** The delete hold is for mass loss, not for individual mistakes. | Deletes on either side can be undone from OneDrive's recycle bin. |
| **What you delete on your computer can stay on OneDrive while a program is busy in the synced folder.** Sync deletes something only when it has seen the whole folder at one moment without it. A program that only writes into files that are there does not matter. While one makes, renames or deletes files or folders faster than about fifty times a second, in one folder or in many, deletes wait until it pauses. `sync` then says that something is left, a dry run that its preview is not whole, and a watch looks again by itself. On a network disk, what another computer moves during a scan can look deleted: it goes to OneDrive's recycle bin and is uploaded again. | Nothing: the delete follows once the folder is quiet. |
| **A file that you move into a folder that sync already could not look into is deleted on OneDrive** (to the recycle bin): one without permission, one with a name that OneDrive refuses, or the second of two folders whose names are one in Unicode. Sync cannot tell that from a delete, and one such folder must not keep every delete back. What you moved there before sync found that it could not look into the folder is kept as long as sync cannot look into it, unless it came from a folder in that one that you then move out again: sync finds that folder without the file. Once you give the folder a name that you excluded, the file counts as moved into an excluded folder (below). The file is safe on your computer. | Look at what `status` names, and put nothing into such a folder until it can be read or has another name. |
| **A file that you rename to a name that cannot sync, and save again before sync has run, is deleted on OneDrive** (to the recycle bin). Sync finds nothing at the old name, and a new file at the other. The file is safe on your computer. When sync has seen the rename, it keeps the OneDrive copy. | Rename the file to a name that OneDrive accepts, and it is uploaded again. |
| **The delete of a file can wait for a file that sync ignores or refuses.** It does for as long as such a file is there that is an older second name of the deleted one (a hard link), or that got its number, on a disk that does not record when a file was made. Sync cannot tell either from a file that was renamed so, and keeps the OneDrive copy. `status` names both. | Delete the file on OneDrive, or give the other one a name that OneDrive accepts. |
| **Moving a synced file into a folder you excluded with a filter deletes it on OneDrive** (to the recycle bin). The file is kept on your computer. | Move the file out of the excluded folder, or restore it from the recycle bin. |
| **An edit that keeps a file's size, modification time *and* change time is not seen.** Normal tools cannot do this (even `cp -p` and `touch -r` move the change time); it needs root or a changed clock. | Rare in practice. |
| **A second sync client on the same folder is only partly detected.** A second onedrive-go using the same data directory is refused, and the markers of Dropbox, Syncthing, Nextcloud and ownCloud (or a folder under `~/Library/CloudStorage`) trigger a warning; a second onedrive-go under another user or data directory, or a tool without a marker (rclone, abraunegg/onedrive), is not detected. | Do not point two sync clients at the same folder. |
| **Files OneDrive reports without a hash** (some work, school and SharePoint files) are checked by size only after transfer. | None needed; a size mismatch still fails the transfer. |
| **Concurrent-edit protection on work, school and SharePoint drives is unprobed.** Overwrites are conditional on the file's version (`If-Match`); OneDrive Personal honours this. On other drive types the worst case is that an upload is replanned, never that an edit is overwritten silently. | Check OneDrive's version history after a conflict. |
