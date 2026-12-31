# Configuration

onedrive-go reads one TOML file. `login` creates it, with every global setting
present as a commented-out default, and adds a section for your main drive;
`drive add` adds more sections. You only need to edit it to change a default or
add filters.

The engineering reference for the same schema is the
[Field Reference in docs/design/config.md](design/config.md#field-reference).

## Where the file is

| Platform | Config file |
| --- | --- |
| Linux | `~/.config/onedrive-go/config.toml` (or `$XDG_CONFIG_HOME/onedrive-go/config.toml`) |
| macOS | `~/Library/Application Support/onedrive-go/config.toml` (or `$XDG_CONFIG_HOME/onedrive-go/config.toml`) |

Other files onedrive-go keeps:

| What | Linux | macOS |
| --- | --- | --- |
| Sign-in tokens, sync state databases, control socket | `~/.local/share/onedrive-go/` | `~/Library/Application Support/onedrive-go/` |

`XDG_DATA_HOME` overrides the data location on both platforms. onedrive-go
keeps no cache directory. Without `HOME`, as in some containers, set both
`XDG_CONFIG_HOME` and `XDG_DATA_HOME`: onedrive-go refuses to start when it
cannot tell where to keep its files, also when `--config` names
the config file.

## Choosing a different file or drive

| Setting | How |
| --- | --- |
| Config file | `--config <path>`, or the `ONEDRIVE_GO_CONFIG` environment variable |
| Drive for a command | `--drive <selector>`, or the `ONEDRIVE_GO_DRIVE` environment variable |

Settings are resolved in this order, later ones winning: built-in defaults,
then the config file, then the environment, then command-line flags. A flag
replaces the config value; it is never merged with it.

A drive selector is a canonical ID (`personal:4x4liijxfons`), a display name
(any letter case), or part of either. A personal or work drive without a
`display_name` goes by its account's address, so `--drive user@example.com`
works too. If a selector matches more than one drive, as an address that two
accounts share does, the command fails and lists the canonical IDs to choose
from.

## File layout

Global settings come first, without a section header. Each drive then has a
section named by its canonical ID, in quotes:

```toml
# Global settings
transfer_workers = 8
min_free_space = "2GB"
log_file = "~/.local/state/onedrive-go.log"

["personal:4x4liijxfons"] # user@example.com
sync_dir = "~/OneDrive"
ignore_junk_files = true
ignored_dirs = ["node_modules", "Videos/Raw"]
ignored_paths = ["*.iso", "Photos/*.tmp"]

["business:7qk2m5vxj3wd"] # user@contoso.com
sync_dir = "~/OneDrive - Contoso"
included_dirs = ["Projects", "Shared/Templates"]
```

Canonical IDs look like this:

| Drive type | Canonical ID |
| --- | --- |
| Personal OneDrive | `personal:<account>` |
| Work or school OneDrive | `business:<account>` |
| SharePoint library | `sharepoint:<account>:<site>:<library>` |
| Folder shared with you | `shared:<account>:<drive-id>:<item-id>` |

`<account>` is the account's ID, twelve letters and digits that stay the same
for as long as the account exists, on every computer you sign in on. The email
address is not part of it, because an address can change: when yours does,
nothing in this file needs to. A section `login` or `drive add` writes has the
address in a comment, for you to read; onedrive-go ignores it.

You do not need to make these up: `login`, `drive add`, `drive list` and
`drive search` print them.

## Global settings

| Key | Type | Default | Allowed values | What it does |
| --- | --- | --- | --- | --- |
| `transfer_workers` | integer | `8` | 4 to 64 | How many uploads and downloads run at once, in `sync` and in `get`/`put`. |
| `check_workers` | integer | `4` | 1 to 16 | How many local files are hashed at once while scanning. |
| `min_free_space` | size | `"1GB"` | a size; `"0"` turns the check off | Free local disk space to keep. Downloads stop while free space is below it, and a file that would take free space below it is reported instead of downloaded. |
| `poll_interval` | duration | `"5m"` | at least `"30s"` | How often `sync --watch` asks OneDrive for remote changes. |
| `websocket` | boolean | `false` | | In `sync --watch`, also listen for OneDrive change notifications so remote changes are noticed sooner. Polling continues as a fallback. |
| `dry_run` | boolean | `false` | | Make one-shot `sync` preview-only by default. `sync --watch` refuses to start while this is on. |
| `log_level` | string | `"debug"` | `debug`, `info`, `warn`, `error` | How much goes into the log file. The console is controlled by `--verbose`, `--debug` and `--quiet`. |
| `log_file` | path | `logs/onedrive-go.log` in the data folder | a path; `""` turns it off | Where structured JSON logs are written. The file is readable by you only (`0600`). |
| `log_format` | string | `"auto"` | `auto`, `text`, `json` | Console log format. `auto` is plain text for people, with journal priorities under systemd; `text` forces key=value lines and `json` forces JSON. |
| `log_retention_days` | integer | `30` | 1 or more | Log files older than this are deleted. |
| `activity_log` | boolean | `true` | | Keep a record of what sync did to each file, in `logs/activity.jsonl` in the data folder. |

Each log is rotated at 20 MB and keeps four older files (`onedrive-go.log.1` is
the newest), so logging never takes more than about 200 MB. Both name your files
and accounts, and neither holds passwords or sign-in tokens.
[Getting more detail](troubleshooting.md#getting-more-detail) shows how to read
them.

**Sizes** are a number with an optional unit: `B`, `KB`, `MB`, `GB`, `TB`
(powers of 1000) or `KiB`, `MiB`, `GiB`, `TiB` (powers of 1024). A bare number
is bytes. **Durations** use Go syntax: `"90s"`, `"5m"`, `"1h30m"`.

## Drive settings

| Key | Type | Default | What it does |
| --- | --- | --- | --- |
| `sync_dir` | path | none; `login` and `drive add` write one (see below) | The local folder this drive syncs with. A drive without one does not sync: run `onedrive-go drive add <drive>`, or write the line yourself. Must be an absolute path or start with `~/`. If it exists it must be a directory. `sync` does not create a missing folder; it reports the drive as unavailable. The folder must be the one the drive's sync state was built from; after moving or restoring it, see `drive rebind-root` in [safety](safety.md#previewing-and-starting-over). |
| `included_dirs` | list of folders | empty (whole drive) | Sync only these folders (and what is inside them). |
| `ignored_dirs` | list of folders | empty | Never sync these folders or anything inside them. |
| `ignored_paths` | list of patterns | empty | Never sync files or folders matching these patterns. A matching folder excludes everything inside it. |
| `ignore_dotfiles` | boolean | `false` | Skip every file or folder whose name starts with `.`, and everything inside such a folder. |
| `ignore_junk_files` | boolean | `true` | Skip OS, editor and browser junk on both sides: `.DS_Store`, `Thumbs.db`, `__MACOSX`, `.Spotlight-V100`, `.Trashes`, `.fseventsd`, `.TemporaryItems`, `.Trash-*`, `$RECYCLE.BIN`, `Icon\r`, names starting with `._`, `.~`, `~` (including Office `~$` owner files), `#...#` or `.#`, names ending in `~`, `.tmp`, `.swp`, `.swo`, `.swx`, `.partial`, `.crdownload`, `___jb_tmp___` or `___jb_old___`, the Vim probe file `4913`, and the `-wal`, `-shm` and `-journal` sidecars of a SQLite database whose name has an extension. The `~...`, `...~` and `4913` rules apply to files only, so a folder named `~Projects` syncs. A `.partial` file another program writes in the sync folder is skipped, never deleted: the cleanup after each sync removes only onedrive-go's own `.onedrive-go.*.partial` files. Set to `false` to sync everything. |
| `follow_symlinks` | boolean | `false` | By default symbolic links in the sync folder are skipped. When true, the content a link points to is synced at the link's path, with protection against loops. |
| `cross_filesystems` | boolean | `false` | By default a folder inside the sync folder that is the mount point of another disk or filesystem is not entered; `status` reports it as a local read boundary and nothing under it is synced or deleted on either side. When true, such folders are synced. With `follow_symlinks`, a link to any folder on another disk counts as a mount point too. Either way a disk that is mounted or unmounted on a synced folder deletes nothing, nor does a link that comes to lead to another folder on another disk: sync leaves the folder alone until the synced one is back, or until you start the drive over with `onedrive-go drive reset-sync-state`, which has a price ([safety](safety.md)). A filesystem that gives a disk another identity at each mount, as some network drives may, has sync wait after every mount: keep the sync folder off such a disk. |
| `display_name` | string | derived from the drive | The name `status` and `drive list` show, and that `--drive` can match. |
| `paused` | boolean | not paused | Written by `pause` and `resume`. |
| `paused_until` | timestamp | empty | Written by `pause <duration>`; the drive resumes on its own after this time. |

The folder `login` and `drive add` write:

| Drive type | `sync_dir` |
| --- | --- |
| Personal | `~/OneDrive` |
| Work or school | `~/OneDrive - <organization>` |
| SharePoint library | `~/SharePoint - <site> - <library>` |
| Shared folder | `~/OneDrive-Shared/<folder name>` |

If that folder is already used by another configured drive, a more specific
name is chosen (with the display name, then the account ID added).
`status`, `drive list` and the other commands show a drive's folder as the
config file writes it. Two drives can never share or nest sync folders:
overlapping `sync_dir` values are a configuration error. A drive's sync folder
and a folder onedrive-go keeps for itself can also never be the same folder or
contain one another. Those are its data folder, which holds your
sign-ins and the sync state (`$XDG_DATA_HOME/onedrive-go`, else
`~/.local/share/onedrive-go`), and its configuration folder
(`$XDG_CONFIG_HOME/onedrive-go`, else `~/.config/onedrive-go`); on macOS,
without the XDG variables, both are one folder, `~/Library/Application
Support/onedrive-go`. A sync folder that is `/`, or your home folder while
either of these folders lies in it (as the default ones do), or that lies
inside one of these folders, is therefore refused, with a message that
names both folders and says which holds which: choose a folder that neither
holds them nor lies inside them, such as `~/OneDrive`.

## Filters

`included_dirs`, `ignored_dirs` and `ignored_paths` are relative to the drive's
root: use `/` between folders, with no leading or trailing `/`, and no `.` or
`..` components.

- `included_dirs` and `ignored_dirs` name exact folders, without wildcards:
  `"Documents"` or `"Projects/2026"`.
- An `ignored_paths` pattern **without** `/` is matched against every name in
  a path: `"*.iso"` skips ISO files in every folder, and `"build"` skips every
  file or folder called `build`.
- A pattern **with** `/` is matched against the path from the drive root:
  `"Photos/*.tmp"` skips `.tmp` files directly inside `Photos`, not in its
  subfolders.
- Patterns support `*` (any run of characters except `/`), `?` (one
  character) and `[...]` character classes, as in Go's `path.Match`. `**` is
  not supported. A backslash matches the next character literally; write such
  patterns as TOML literal strings, in single quotes, so the backslash reaches
  onedrive-go: `'report\[1\].pdf'`. An invalid pattern is a configuration
  error.
- Ignoring wins over including: a folder listed in `included_dirs` is still
  skipped if an ignore rule matches it.

The same holds in a shared folder: its path from the drive root starts with where the
folder is in your sync folder, so `"Team/*.iso"` skips the ISO files directly inside the
shared folder `Team`. If you move the folder, patterns with `/` apply to its new path.

Filters apply to both sides. A filtered file is neither uploaded nor
downloaded, and filtering it later does not delete it on either side. When a
filter is removed, the files it hid are synced on the next run.

## Changing the configuration

- **Unknown keys are errors.** A misspelled key stops the command with an
  error naming the key, with a "did you mean" suggestion when a valid key is
  close. Commands that only
  display information (`status`, `drive list`, `shared`) report the problem as
  a warning and carry on.
- **A running `sync --watch` reloads by itself.** It checks the file every few
  seconds, and also reloads on `SIGHUP` (`systemctl --user reload onedrive-go`).
  Drives added, removed, paused or resumed take effect immediately.
- **Comments are kept.** onedrive-go edits the file line by line when `login`,
  `drive add`, `pause` and similar commands change it, so your comments and
  layout survive.
- An invalid configuration makes commands exit with status 78; see
  [troubleshooting](troubleshooting.md#invalid-configuration-exit-78).
