# Limitations and known issues

What onedrive-go does not do, and OneDrive behavior you may notice. The limits
of its data-safety protections are listed separately in
[safety.md](safety.md#known-gaps).

## Not supported

- **Windows.** Out of scope: Microsoft ships a native client.
- **Files On-Demand.** Every synced file is downloaded in full. Use
  `included_dirs` or the filters to sync less.
- **National clouds** (Microsoft Cloud for US Government, operated by 21Vianet
  in China). onedrive-go only talks to Microsoft's global endpoints.
- **Client-side encryption.** Out of scope; use rclone crypt, Cryptomator, or
  disk encryption.
- **A GUI.** onedrive-go is a command-line tool.

## Not yet available

- Packages (Homebrew, deb, rpm, AUR, containers). Use a
  [release binary](../README.md#release-binaries) (Linux amd64, macOS arm64)
  or build from source. Releases are builds of every merge to `main`, not
  stable versions.
- A launchd example for macOS, and a `service install` command for either
  platform. A systemd unit is provided; see
  [running as a service](running-as-a-service.md).
- Migrating configuration from other clients. Their sign-in tokens cannot be
  reused in any case, so you sign in again with `onedrive-go login`.
- Bandwidth limits.
- Performance measurements. Performance has not been benchmarked end to end,
  so no speed or memory claims are made. What is measured is parts of a sync:
  reading what a plan needs for 100,000 synced files with nothing to do took
  about 5 s on a 2-core machine in November 2026
  ([performance benchmarking](design/performance-benchmarking.md#comparison-sql-micro-benchmarks)).

## Command limits

- **Recycle bin commands** (`recycle-bin list`, `restore`, `empty`) work on
  work or school and SharePoint drives only. Microsoft's API does not offer
  the recycle bin for personal accounts; use the OneDrive website there.
- **`cp` is a server-side copy** within OneDrive.
- **Local deletes use onedrive-go's own trash, not the desktop trash.** Files
  sync deletes or replaces on your computer are kept for 30 days under
  onedrive-go's data directory, not in the FreeDesktop or Finder trash; use
  `onedrive-go trash list` and `trash restore <id>`. The trash has no size
  cap or location setting, so trashing a large file writes a full copy into
  the data directory, often on another filesystem; when that copy fails, the
  delete is not made.
- **Hard links, ACLs and extended attributes** are not preserved; OneDrive
  has no equivalent. Each hard-linked name is synced as a separate file.

## OneDrive's own rules

- **File size:** at most 250 GB per file.
- **Name and path length:** OneDrive allows at most 400 characters for the
  full path, and for any single name; in practice a few dozen fewer. Longer
  paths are reported in `status`. Separately, your computer's filesystem
  usually allows at most 255 bytes per name, so a long OneDrive name may not
  fit locally (also reported in `status`).
- **Names:** OneDrive rejects `" * : < > ? / \ |`, names ending in a period,
  names starting or ending with a space, names containing `_vti_`, and
  reserved names such as `CON`, `PRN`, `AUX`, `NUL`, `COM0`–`COM9` and
  `LPT0`–`LPT9` (with any extension). Work, school and SharePoint drives also
  reject `.lock`, `desktop.ini` and names starting with `~$`, and SharePoint
  rejects a root-level `forms` folder. Such files are listed in `status` and
  not uploaded.
- **Letter case:** OneDrive does not distinguish `Report.txt` from
  `report.txt`. Two local names that differ only in case are both held back
  until one is renamed.
- **Timestamps:** OneDrive stores modification times to the whole second, and
  only from 1900-01-01 onward. A file dated earlier is uploaded with
  1900-01-01 as its OneDrive date (with a warning); its local date is kept.
- **Emoji in names:** when OneDrive compares names it ignores emoji and other
  characters outside Unicode's Basic Multilingual Plane, so `notes😀.txt` and
  `notes.txt` are the same name there. onedrive-go treats such pairs as a
  name collision: neither is uploaded until one is renamed (see
  [safety](safety.md#what-is-skipped)).
- **Personal Vault** is never synced.

## OneDrive behavior you may notice

- **Delayed remote changes.** OneDrive's change feed can lag a direct look at
  a file by seconds to minutes, so a change made on the web may need a second
  sync to arrive. `sync --full` lists everything instead.
- **A rename on the OneDrive website resets the modification time there.**
  OneDrive sets a renamed file's modification time to the time of the rename
  unless the rename carries the old time, which onedrive-go's `mv` and sync
  moves do. After a rename made on the web, onedrive-go records the new time
  without transferring the file again.
- **Watch mode notices remote changes every 5 minutes by default**
  (`poll_interval`). `websocket = true` makes it react sooner.
- **Extra versions.** Uploading a file and then setting its modification time
  would create two versions on OneDrive, so onedrive-go sets the time as part
  of the upload. Empty files are the exception: they are uploaded and then
  updated, which adds a second version. Re-uploading a changed file on work or
  school drives can also add an extra version
  ([onedrive-api-docs#877](https://github.com/OneDrive/onedrive-api-docs/issues/877)).
- **An empty file can keep OneDrive's time.** If OneDrive keeps refusing the
  modification time of an uploaded empty file, the upload still counts (with
  a warning) and the file shows the time OneDrive received it. onedrive-go
  does not retry setting the time later.
- **Files changed by SharePoint.** SharePoint can add metadata to uploaded
  Office and media files, which changes their size and hash. onedrive-go
  records each side's hash separately, so this does not cause repeated
  uploads or downloads.
- **Shared folders from other organizations** may not appear in
  `drive list` or `shared`. Add them with the share link instead:
  `onedrive-go drive add <share-url>`.
