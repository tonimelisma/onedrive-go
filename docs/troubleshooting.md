# Troubleshooting

Start with `onedrive-go status`. It lists every account and drive, says
whether each is syncing, paused or needs attention, and groups problems with a
reason and an action, for example:

```text
    Issues:
      Invalid filename: 1 item
        OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.
        Action: Rename the files so OneDrive accepts their names.

        /invalid:name.txt
```

`status` shows a few example paths per problem; `status --verbose` shows all
of them. `status --json` gives the same information for scripts (see
[scripting](scripting.md)).

## Problems `status` reports

Most of these clear by themselves once the cause is fixed: onedrive-go retries
them on later passes, and `sync --watch` keeps trying in the background.

| Shown as | What it means | What to do |
| --- | --- | --- |
| Sign-in required | The saved login is missing, unreadable, expired or was revoked, or OneDrive rejected the last sync. | Run `onedrive-go login` (with `--account` if you have several). Two accounts at the same address are told apart by their IDs, which `onedrive-go drive list` shows, for example `onedrive-go logout --account business:7qk2m5vxj3wd`. |
| Storage full | The OneDrive storage quota for this drive (or the owner's, for a shared folder) is full. | Free up space on OneDrive, or ask the shared folder's owner to. |
| Service outage | OneDrive is temporarily unavailable. | Nothing; onedrive-go retries automatically. |
| Rate limited | OneDrive asked onedrive-go to slow down. | Nothing; it waits for the time OneDrive asked for, then retries. |
| Shared folder writes blocked | A folder shared with you is read-only for you. Downloads continue. | Undo or ignore your local changes there, or ask the owner for edit access. |
| Remote read blocked | You can no longer download this shared content. | Restore access, or remove it from the sync scope with a filter. |
| Shared folder gone | OneDrive answered "not found" for a shared folder your OneDrive holds a shortcut to: its owner deleted it, or it is no longer shared with this account. Nothing in it syncs, and every one-shot `sync` exits 1. | Remove the shortcut from your OneDrive; that ends the report. |
| Shared folder cannot be read | OneDrive refused to list a shared folder your OneDrive holds a shortcut to: this account no longer has permission to read it. Nothing in it syncs, and every one-shot `sync` exits 1. | Ask the owner for access, or remove the shortcut from your OneDrive. |
| Synced folder not found | OneDrive answered "not found" for the folder a configured drive syncs. Nothing in it syncs. | Check on the OneDrive website that the folder still exists; if it is gone, remove the drive with `onedrive-go drive remove --drive <drive>`. |
| Local read blocked | A local file or folder cannot be read. What you delete elsewhere meanwhile stays on OneDrive, because it may have been moved there; `status` says how many items wait. | Fix its permissions (for example with `chmod`) so it can be uploaded. |
| Local write blocked | onedrive-go cannot create, rename or update a local path. | Fix the permissions of the folder. |
| Invalid filename | The name contains a character OneDrive forbids (`" * : < > ? / \ \|`), is reserved (such as `CON`, `NUL`, `desktop.ini` on work drives), contains `_vti_`, or starts or ends with a space or ends with a period. | Rename the file. |
| Path too long | The full path is longer than OneDrive allows: 400 characters, in practice a few dozen fewer. | Shorten folder or file names. |
| File too large | The file is larger than OneDrive accepts (250 GB). | Move it out of the sync folder, or filter it out. |
| Case collision | Two local names that OneDrive treats as the same (letter case, accent composition or emoji). Neither is uploaded. | Rename one of them. |
| Two OneDrive items, one name here | OneDrive has two items this computer would store under one name. Neither syncs. | Rename one of them on OneDrive. |
| Disk full | Free local space is below `min_free_space` (1 GB by default). Downloads are paused. | Free up space, or lower `min_free_space`. |
| File too large for available space | This file would not fit in the free space. | Free up space. |
| Name too long for this computer | A OneDrive name is longer than your filesystem allows (on Linux 255 bytes per name, which is fewer characters for accented or non-Latin names; on a Mac 255 characters). | Rename the item on OneDrive. |
| Hash error | Hashing a local file failed unexpectedly. | Check the file and the disk; it is retried. |
| Deletes held for confirmation | More was deleted on one side than looks intended (an empty side, over 50 items and 30 % of the drive counting the last 24 hours of deletes, or the files of a disk that was synced and whose folder is gone). Nothing is deleted; everything else keeps syncing. | Check the folder. If the deletes are right, `onedrive-go sync --confirm-deletes`; if not, restore the files and the hold clears. |
| Another filesystem inside the sync folder | A folder inside the sync folder is a mount point for another filesystem. Sync does not enter it unless `cross_filesystems = true`, so a disk that is not mounted never looks like deleted files. | Move the mount outside the sync folder, or set `cross_filesystems`. |
| Another folder in place of a synced one | Another folder is here, or behind the link here, than the one that was synced: a disk is not mounted, or one is mounted on top, or the link leads to another folder on another disk, or the folder was moved or replaced. The files on both sides are kept as they are, and nothing in this folder is synced. | Mount the disk again, unmount the one on top, or have the link lead to the synced folder again; that clears it and loses nothing. To sync the folder that is there now instead (a restored copy, a folder you moved to another disk, or an empty folder to download everything into), mount the drive's other disks and run `onedrive-go drive reset-sync-state --drive <drive>`: the next sync compares everything with OneDrive as if both were new, and nothing is deleted. Its price is in [safety](safety.md#what-never-counts-as-a-delete). If it comes back at every mount, the disk's filesystem gives it another identity each time ([safety](safety.md)). To delete a disk's files on OneDrive too, remove its empty folder here: sync holds the deletes, however few, until you run `onedrive-go sync --confirm-deletes`. `onedrive-go drive rebind-root` does not clear it. |
| Changes that wait | Sync has seen a change and can't make it now. Beside each path is what sync is to do and what that waits for: a name something else has, a folder that can't be read, or a symbolic link it would go through. Nothing is lost, and the change is not tried meanwhile. | Clear what is named, or make the change yourself in the folder the link leads to. Sync then does the rest by itself. |
| Synced item can no longer sync | A synced path now holds a symbolic link, FIFO or device, or a name OneDrive rejects or a filter excludes, or its item was given the place of another one that was renamed so: `status` then says which one it waits for, and changes to it do not go up until then. Its OneDrive copy is kept. | Rename or move it back; if you meant to remove it, delete it on OneDrive. |
| Database open locally | A download would replace a SQLite database whose `-wal` or `-journal` file is in use. | Close the application; the download is retried. |
| Blocked as malware | OneDrive's scan flagged the file and will not let it be downloaded. | Check it on the OneDrive website; delete it there if it is unwanted. |
| Interrupted removal | A `.onedrive-go.<id>.detach` file was left in the sync folder by a delete or replace that was interrupted. It is your content; sync never deletes it on its own. | Check the file. Rename it back to keep it, or delete it yourself. |
| Kept in a removed shared folder | A shared folder was removed from your OneDrive, and its local folder holds items that are not on OneDrive (a symbolic link, a special file, something your filters exclude, or a change that could not be uploaded because the folder can no longer be reached), a folder that cannot be written to, or a synced item that could not be deleted. Sync removes only files that match OneDrive, and nothing it cannot write to, so it keeps them and the folder. A change that could not be uploaded also makes each `sync` run exit 1 until it is dealt with; the rest does not. | Move them somewhere else or delete them, or fix what keeps them (make the folder writable, unlock the file); the next sync removes the folder. |
| Download doesn't match OneDrive / Upload not stored as sent | A transfer did not match OneDrive's hash or size after retries; your file is untouched. | Nothing at first; it is retried. If it keeps failing, check the file on the OneDrive website or upload it again with `put`. |
| Sync issue | Something unexpected. | Check the logs (below), and run `status` again after the next sync. |

## Sign-in required (exit 77)

Commands exit with status 77 when no saved login exists or Microsoft no longer
accepts it (it expired after a long time unused, or was revoked):

```bash
onedrive-go login                         # one account
onedrive-go login --account user@example.com
```

If the device-code sign-in is blocked by your organization, try
`onedrive-go login --browser`. A systemd unit stops restarting on exit 77; run
`systemctl --user restart onedrive-go` after signing in.

## Couldn't save the refreshed sign-in

Microsoft replaces the saved sign-in from time to time, and onedrive-go writes
the new one to its file. When that write fails (a full disk, a read-only or
wrongly owned folder), the command still finishes its work, then prints
"couldn't save the refreshed sign-in to <file>; the next run may ask you to
sign in again" with the cause, and exits 1. A running `sync --watch` keeps
syncing and keeps trying the write: it logs the failure once, `systemctl
--user status onedrive-go` names the file while it lasts, and it exits 1 if
it is stopped before a write succeeds. Fix the cause shown (free space, or
make the folder writable by you); if a later run asks you to sign in, run
`onedrive-go login`.

## Invalid configuration (exit 78)

Status 78 means the configuration cannot be used as it is: the file cannot be
parsed, you have no permission to read it, a folder is in its place, a value is out of range, a key is
unknown or misspelled, two drives' sync folders overlap, `--drive` matches no
configured drive, or no drives are configured. The error names the file, the line where possible, and
the key. Fix it and run the command again; see
[configuration](configuration.md) for every key.

A config file that could not be read for another reason, such as a disk error,
exits 1 and names the reason: the next try may read it, so a service keeps
trying.

`status`, `drive list` and `shared` still run with a broken configuration and
show the problem as a warning.

## "refusing to run a development build"

Your binary was built without a version, which makes it a development build
that refuses to touch real data. Install a
[release binary](../README.md#release-binaries), or rebuild it with the
`-ldflags` shown under [Building from source](../README.md#building-from-source).

## The sync folder is missing

`sync` never creates a missing `sync_dir`: a folder that is gone might be an
unmounted disk, and syncing an empty stand-in would be dangerous. The drive is
reported as unavailable and the other drives continue. Create the folder (or
mount the disk), or point `sync_dir` at the right place. `login` and
`drive add` create the folder when they set a drive up.

## The sync folder is not the one that was synced

Sync records which folder its state belongs to (a marker in the folder's
extended attributes, with its inode, filesystem and creation time as fallback)
and refuses to run when a different folder is at `sync_dir`: an unmounted
disk's empty mount point, a wiped or restored folder, a re-pointed symbolic
link. The error says whether the folder lacks the `user.onedrive-go.root`
marker or carries a different one. If you moved or restored the folder on
purpose, run `onedrive-go drive rebind-root --drive <drive>`: it shows how
many files the state remembers and how many the folder holds now, and asks
you to type `REBIND` (or pass `--yes`). The sync state is kept, and the next
sync takes files missing from the folder as deleted: it deletes them on
OneDrive too, and holds the deletes for confirmation only when the folder is
empty or they are many (see "Deletes held for confirmation" above). Copy
what you need from OneDrive before you rebind a folder that is missing
files. A disk inside the folder that is not mounted now stays "Another folder in
place of a synced one" (see above) while its empty folder is there, and
none of its files is deleted. If that folder is missing from the folder you
rebind, every delete of the disk's files on OneDrive is held, however few,
until you run `onedrive-go sync --confirm-deletes`.

## "another onedrive-go sync is already running"

Only one `sync` or `sync --watch` runs per configuration. Stop the other one
(for example `systemctl --user stop onedrive-go`) or wait for it to finish.
Commands such as `status`, `ls` and `pause` work alongside a running sync.
Each sync folder is also locked per data directory, so a second onedrive-go
sharing the data directory cannot sync the same folder even under a different
path or symbolic link.

## "... is locked by another onedrive-go process"

Commands that change `config.toml` or the drive inventory (`catalog.json`)
take a short lock on its folder so two of them cannot overwrite each other.
A command waits up to 10 seconds for another one to finish; if the lock is
still held, it gives up without changing anything and names the folder. Let
the other command finish and run yours again; Ctrl-C ends the wait at once.
If nothing else is running,
look for a stopped onedrive-go process (one suspended with Ctrl-Z, or paused
in a debugger) and end it. A running `sync --watch` that meets the lock
reports it and keeps running.

## "... is locked by process N on HOST ..." with a `.onedrive-go.lock` file

Some network and FUSE filesystems (certain NFS and sshfs mounts) refuse the
ordinary lock that guards `config.toml` and `catalog.json`. There onedrive-go
uses a lock file, `.onedrive-go.lock`, beside the files it changes, and removes
it when the change is done. If another onedrive-go command holds it, the change
waits up to 10 seconds and then names the holder. A lock file is never taken
over automatically: if the named process is not running any more (the message
says so when it was on this computer), remove the file it names and run the
command again.

## The sync state database cannot be used

If a drive's state database is from an incompatible version or cannot be
opened, sync stops for that drive and prints the command to reset it:

```bash
onedrive-go drive reset-sync-state --drive user@example.com
```

This deletes only onedrive-go's record of what was synced, not of where your shared
folders are. Your files on both
sides are kept, and the next sync merges them like a first sync (identical
files are recognized; differing ones become conflict copies).

## Changes on OneDrive are slow to arrive

- `sync --watch` asks OneDrive for changes every `poll_interval` (5 minutes by
  default). Set `websocket = true` to be notified sooner, or lower
  `poll_interval` (minimum 30 seconds).
- OneDrive's change feed can lag a direct look at a file by seconds to
  minutes. `onedrive-go sync --full` lists everything instead of relying on
  the change feed.

## "Too many folders to watch" (Linux)

Watch mode uses inotify, which has a per-user limit on watched folders. When a
tree comes close to it, onedrive-go warns. If the limit is already reached
when watching starts, or watching is not possible for another reason, watch
mode keeps syncing by scanning the whole folder every 5 minutes instead, warns
once with the setting to raise, and tries to watch again after 10 minutes,
doubling up to an hour. If the limit is reached for a new folder later, that
folder is picked up by the periodic rescan. Raise the limit:

```bash
sudo sysctl -w fs.inotify.max_user_watches=524288
# make it permanent:
echo fs.inotify.max_user_watches=524288 | sudo tee /etc/sysctl.d/90-onedrive-go.conf
```

On macOS, watching uses kqueue, which keeps one open file per watched file
and folder; when a tree would need more than half of the open-files limit
(`ulimit -n`), watch mode falls back to the periodic rescan in the same way.

## Network problems and proxies

When OneDrive cannot be reached, onedrive-go retries with backoff and says so
("can't reach OneDrive, retrying"). It uses the standard `HTTPS_PROXY`,
`HTTP_PROXY` and `NO_PROXY` environment variables.

## Getting more detail

- `-v`/`--verbose` shows more on the console; `--debug` adds every HTTP
  request.
- `logs/activity.jsonl` in the data folder says what sync did to each file and
  when, one JSON line per event, also for runs whose output is gone. To follow
  one file:

  ```bash
  grep 'report.pdf' ~/.local/share/onedrive-go/logs/activity.jsonl
  ```

  On macOS the data folder is `~/Library/Application Support/onedrive-go`.
- `logs/onedrive-go.log` beside it says how: every request, decision and error,
  as JSON. Lines of one sync share a `run` id between the two files. Both are on
  by default and rotate by themselves; `log_file`, `log_level` and
  `activity_log` in the [configuration](configuration.md) change them.
- Under systemd: `journalctl --user -u onedrive-go -p warning` shows warnings
  and errors only.

Both logs contain file names, paths and account details. Check them
before sharing, and replace personal details (for example with
`user@example.com`). Then open an
[issue](https://github.com/tonimelisma/onedrive-go/issues).
