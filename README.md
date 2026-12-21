# onedrive-go

[![Nightly CI](https://github.com/tonimelisma/onedrive-go/actions/workflows/ci.yml/badge.svg?branch=main&event=schedule)](https://github.com/tonimelisma/onedrive-go/actions/workflows/ci.yml?query=branch%3Amain+event%3Aschedule)
[![Go Report Card](https://goreportcard.com/badge/github.com/tonimelisma/onedrive-go)](https://goreportcard.com/report/github.com/tonimelisma/onedrive-go)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A OneDrive command-line client and two-way sync client for Linux and macOS.

## Status

> [!WARNING]
> **Pre-release.** Every merge to `main` is published as a
> [release](https://github.com/tonimelisma/onedrive-go/releases) automatically,
> so a release is the newest work in progress, not a stable version, and it
> has not been used outside its own testing. The data-safety model (delete
> hold, local trash, sync-folder identity, verified transfers) is implemented
> and tested, with the remaining limits listed in
> [docs/safety.md](docs/safety.md#known-gaps). Try it first with
> `sync --dry-run` or a test account, and keep a backup of anything you cannot
> lose. onedrive-go is not affiliated with Microsoft.

File commands, two-way sync, drive management, configuration and transfers
are implemented and covered by tests; some status and retry details are still
being finished, and performance has not been measured yet. The
[requirements](docs/requirements.md) are the source of truth for what
each capability does and how far it is proven.

## What it does

- **Two-way sync** between a local folder and OneDrive, once (`sync`) or
  continuously (`sync --watch`), plus `--download-only`, `--upload-only` and
  `--dry-run`.
- **Keeps both versions** when a file changed on both sides: OneDrive's copy
  stays at the original name and yours is saved next to it as
  `name.conflict-YYYYMMDD-HHMMSS.ext`.
- **Every OneDrive type**: personal, work or school, SharePoint document
  libraries, and folders other people shared with you.
- **Unix-style file commands** (`ls`, `get`, `put`, `rm`, `mkdir`, `stat`,
  `mv`, `cp`) that work directly against OneDrive, with or without sync.
- **Filters** per drive: sync only some folders, or skip folders, glob
  patterns, dotfiles and common editor or OS junk files.
- **Built for unattended use**: a systemd `Type=notify` unit, journal-aware
  output, exit codes a service manager can act on, and `--json` output for
  scripts.
- Resumable uploads and downloads, hash-checked transfers, and automatic
  backoff when OneDrive throttles or is unavailable.

## What it looks like

```console
$ onedrive-go sync --dry-run
Checking (dry run) ~/OneDrive with user@example.com...
Would download Accessory Structures.pdf
Would create folder Documents
…
Dry run, nothing was changed. Would download 19 files, create 2 folders.

$ onedrive-go sync
Syncing ~/OneDrive with user@example.com...
To do: download 19 files (339.2 MB).
Downloaded Accessory Structures.pdf (746.6 KB)
Created folder Documents
…
Done in 6.2 s: downloaded 19 files (339.2 MB), created 2 folders.

$ onedrive-go sync --watch
[00:19:03] Watching ~/OneDrive for user@example.com.
[00:19:03] Press Ctrl-C to stop.
[00:19:26] Uploaded notes.txt (11 B)
[00:19:49] Deleted on OneDrive notes.txt
```

## Install

There are no Homebrew, deb, rpm, AUR or container packages yet.

### Release binaries

Each [release](https://github.com/tonimelisma/onedrive-go/releases) has a
static Linux binary (`onedrive-go-vX.Y.Z-linux-amd64`), a macOS one
(`onedrive-go-vX.Y.Z-darwin-arm64`), a `SHA256SUMS` file and a build-provenance
attestation for each binary. Check both before installing:

```bash
sha256sum -c --ignore-missing SHA256SUMS
gh attestation verify onedrive-go-vX.Y.Z-linux-amd64 --repo tonimelisma/onedrive-go \
  --signer-workflow tonimelisma/onedrive-go/.github/workflows/release.yml \
  --source-ref refs/heads/main
install -m 0755 onedrive-go-vX.Y.Z-linux-amd64 ~/.local/bin/onedrive-go
```

Releases are made only by that workflow, from `main`, after every merge whose
CI passed ([CONTRIBUTING.md](CONTRIBUTING.md#releases)).

### Building from source

You need Go 1.26 or newer, on Linux or macOS. FreeBSD builds on every CI run
but is not otherwise tested.

```bash
git clone https://github.com/tonimelisma/onedrive-go.git
cd onedrive-go
go build -ldflags "-X github.com/tonimelisma/onedrive-go/internal/cli.version=$(git rev-parse --short HEAD)" -o onedrive-go .
install -m 0755 onedrive-go ~/.local/bin/
```

Keep the `-ldflags` part. A build without it (including `go install`) calls
itself a development build and, to protect your real files, refuses to run
unless `XDG_CONFIG_HOME` and `XDG_DATA_HOME` both point at a scratch location
(`source scripts/dev-env.sh` sets them).

## Quick start

1. **Sign in.** This shows a code to enter at Microsoft's sign-in page
   (`--browser` opens a browser instead) and adds your main OneDrive:

   ```console
   $ onedrive-go login
   …
   Signed in as user@example.com (personal account).
   Your files will sync to ~/OneDrive.
   Next: run 'onedrive-go sync' to sync now, or 'onedrive-go sync --watch' to keep syncing.
   ```

   Personal accounts sync to `~/OneDrive`, work or school accounts to
   `~/OneDrive - <organization>`.

2. **Preview** what the first sync would do. Nothing is changed:

   ```bash
   onedrive-go sync --dry-run
   ```

3. **Sync once**, or **keep syncing** until you press Ctrl-C:

   ```bash
   onedrive-go sync
   onedrive-go sync --watch
   ```

4. **Check on it** at any time, even while a sync is running:

   ```bash
   onedrive-go status
   ```

If the folder already has files, the first sync merges them with OneDrive:
files on only one side are copied to the other, identical files are left
alone, and files that differ are kept as conflict copies. Nothing is deleted
on either side on the first sync just because it is missing from the other.

## How your files are kept safe

- **Deletes are only propagated for files that were synced before.** A file
  missing on one side is deleted on the other only if onedrive-go recorded it
  as synced; otherwise it is copied over.
- **Deletes go to a recycle bin on both sides.** Deletes on OneDrive go to the
  OneDrive recycle bin; files sync deletes or replaces on your computer go to
  onedrive-go's own per-drive trash for 30 days (`trash list`,
  `trash restore`).
- **Local deletes are checked first.** Before deleting a local file because it
  was deleted on OneDrive, onedrive-go checks that it is still what it last
  synced. If you changed it, your version is kept and uploaded again.
- **Conflicts keep both copies.**
- **An interrupted OneDrive listing never causes deletes**, and neither does a
  folder inside the sync folder that onedrive-go is not allowed to read.
- **Downloads land atomically.** Files are written under a temporary name,
  checked against OneDrive's hash, and then renamed into place. Downloads stop
  when free space would fall below `min_free_space` (1 GB by default).
- **Personal Vault and OneNote notebooks are skipped.**
- **One sync at a time** per configuration; other commands can run alongside.
- **Mass deletes are held for confirmation.** If one side is suddenly empty,
  or more than 50 files and 30 % of what is synced would be deleted, nothing
  is deleted until you run `sync --confirm-deletes`.
- **A replaced or unmounted sync folder is refused, not synced.** The sync
  state is bound to the folder it was built from; if a different folder (or
  an empty mount point) is at the path, sync stops and names
  `drive rebind-root` as the way to accept it.

Read [docs/safety.md](docs/safety.md) for the full model and its remaining
limits.

## Commands

| Command | What it does |
| --- | --- |
| `login` / `logout` | Sign in (adds your main drive) / sign out (`--purge` also removes sync state) |
| `sync` | Sync once; `--watch`, `--download-only`, `--upload-only`, `--dry-run`, `--full`, `--confirm-deletes` (apply deletes held for confirmation), `--allow-root` |
| `status` | Accounts, drives, shared folders, and anything that needs you (`--perf` adds live performance data from a running sync) |
| `pause [duration]` / `resume` | Pause syncing a drive (for example `2h`, `1d`) / resume it |
| `ls`, `stat` | List a OneDrive folder / show an item's details |
| `get`, `put` | Download / upload a file or folder |
| `mkdir`, `mv`, `cp`, `rm` | Create, move, copy (server-side) and delete (`rm -r` for folders; `rm` uses the recycle bin, `--permanent` skips it) |
| `shared` | List files and folders shared with you |
| `drive list`, `add`, `remove`, `search` | Choose which drives are configured; find SharePoint libraries (`drive list --all` lifts the SharePoint site cap) |
| `drive reset-sync-state`, `drive rebind-root` | Start a drive's sync state over (your files are not touched) / accept a moved or restored sync folder, keeping the state |
| `drive forget-mount` | Forget that a folder was another disk's mount point once its content is back as a plain folder, so sync compares it instead of reporting the disk not mounted (nothing is deleted) |
| `trash list`, `restore`, `empty` | Files sync deleted or replaced on this computer, kept for 30 days per drive |
| `recycle-bin list`, `restore`, `empty` | Work or school and SharePoint drives only |
| `perf capture` | Save CPU, heap and goroutine profiles from a running sync |

Every command has `--help`. Global flags: `--drive`, `--account`, `--config`,
`--json`, `-v`/`--verbose`, `--debug`, `-q`/`--quiet`.

## Work drives, SharePoint and shared folders

```bash
onedrive-go drive list                   # configured drives, and drives you could add
onedrive-go drive search marketing       # find SharePoint sites and libraries
onedrive-go drive add sharepoint:user@contoso.com:marketing:Documents
onedrive-go drive add "Shared Folder"    # a folder shared with you, by name or share link
```

Run `login` once per account. With several drives configured, `sync` syncs
every drive that is not paused, and other commands need `--drive` (a
canonical ID such as `personal:user@example.com`, a display name, or part of
one). Shared folders you added to your own OneDrive as shortcuts are synced
automatically with the drive that holds the shortcut.

## Configuration

`login` creates the configuration file with every global setting present as a
commented-out default:

- Linux: `~/.config/onedrive-go/config.toml`
- macOS: `~/Library/Application Support/onedrive-go/config.toml`

Use `--config` or `ONEDRIVE_GO_CONFIG` to point elsewhere.

```toml
# min_free_space = "1GB"
# poll_interval = "5m"

["personal:user@example.com"]
sync_dir = "~/OneDrive"
ignore_junk_files = true
ignored_dirs = ["node_modules"]
ignored_paths = ["*.iso"]
```

Unknown or misspelled keys are an error. A running `sync --watch` picks up
edits within a few seconds, without a restart. Every setting is described in
[docs/configuration.md](docs/configuration.md).

## Running in the background

On Linux, use the systemd user unit in
[`contrib/systemd/onedrive-go.service`](contrib/systemd/onedrive-go.service).
Sign in first: the service cannot sign in for you.

```bash
mkdir -p ~/.config/systemd/user
cp contrib/systemd/onedrive-go.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now onedrive-go
loginctl enable-linger "$USER"     # keep syncing while logged out
```

`systemctl --user status onedrive-go` shows what is being watched, and
`systemctl --user reload onedrive-go` applies config edits at once. On macOS,
run `sync --watch` in a terminal for now; no launchd example is provided yet.
See [docs/running-as-a-service.md](docs/running-as-a-service.md).

Exit codes tell a service manager or script whether to retry:

| Code | Meaning |
| --- | --- |
| 0 | Success, or `sync --watch` stopped normally |
| 1 | Other failure (network, throttling, server); running again may work |
| 2 | Command-line mistake |
| 65 | A drive's saved sync state needs you (a newer version wrote it, or it is damaged): see `onedrive-go status` |
| 77 | Sign-in required: run `onedrive-go login` |
| 78 | Invalid configuration: fix `config.toml` or `--drive` |
| 130 | Stopped with Ctrl-C |

See [docs/scripting.md](docs/scripting.md) for `--json` output.

## Limitations

- Linux and macOS only. Windows is out of scope; Microsoft ships a native
  client.
- Files are downloaded in full. There is no Files On-Demand.
- Microsoft's global cloud only; national clouds (US Government, China) are
  not supported.
- No packages, no `service install` command, and no migration from other
  clients yet.
- Do not point two sync clients at the same folder.

More in [docs/limitations.md](docs/limitations.md) and the
[FAQ](docs/faq.md). For how it compares with
[abraunegg/onedrive](https://github.com/abraunegg/onedrive) and
[rclone](https://rclone.org/), see [docs/comparison.md](docs/comparison.md).

## Getting help

Start with [docs/troubleshooting.md](docs/troubleshooting.md). To report a
bug, open an [issue](https://github.com/tonimelisma/onedrive-go/issues) with
the output of `onedrive-go --version` and `onedrive-go status`, what you ran
and what happened. `--debug` adds detail, but check it for file names and
account details before posting it. Report security problems privately as
described in [SECURITY.md](SECURITY.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and the
[developer onboarding guide](docs/reference/developer-onboarding.md).
Behavior is specified in the [requirements](docs/requirements.md) and the
[design docs](docs/design/); [docs/index.md](docs/index.md) maps every doc.

## License

[MIT](LICENSE)
