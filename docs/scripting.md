# Scripting with onedrive-go

## Output streams

- **stdout** carries results: listings, file details, `status`, and with
  `--json` only JSON.
- **stderr** carries everything else: progress, warnings, prompts, errors and
  confirmations such as "Paused … until …". `sync` is the one command whose
  progress is its result: its "Syncing ~/OneDrive with …" line, the line per
  file and the summary go to stdout, and only failures and warnings to stderr.

When stdout refuses a line of `sync`'s report (stdout redirected to a full
disk, an I/O error), the sync still finishes its work, stderr says once
"Warning: sync output is incomplete: ...", and the run exits 1 when nothing
else failed, in text and with `--json`, one-shot or `--watch`. A closed pipe
ends the process with SIGPIPE instead, as for any Unix tool.

`-q`/`--quiet` drops informational output; warnings and errors still print.
Transfer progress bars appear only when stderr is a terminal, stdout is not a
pipe and neither `--quiet` nor `--json` is set. `sync` in a pipe, a file or the
systemd journal writes a plain "Still running: ..." line once a minute instead,
while it is checking or transferring. In `sync`'s text output a control
character in a file name is printed as its escape (`\n`); `--json` keeps the
name as it is.

## `--json`

`--json` is a global flag. Every command either honors it or refuses it as a
command-line mistake (exit 2); none ignores it.

- A command that honors it prints **exactly one JSON document** on stdout and
  no prose confirmation. The exit status is the same as without `--json`.
- A command whose run partly failed (for example a folder `get` where some
  files failed) still prints its document, and exits non-zero.
- Mutating commands print their result too: `login`, `logout`, `pause`,
  `resume`, `drive add`, `drive remove`, `drive reset-sync-state`,
  `drive rebind-root` and `recycle-bin empty`.
- `sync` is the exception to "one document": it **streams JSON lines**, one
  object per event (below).
- Every document and every `sync --json` line prints `&`, `<` and `>` as
  themselves: a file named `Q&A <draft>.txt` prints as `"Q&A <draft>.txt"`,
  never as `\u0026`, `\u003c` or `\u003e`.
- A list with nothing in it prints `[]`, never `null`. A few lists are left
  out when empty instead (`accounts_degraded`, and the per-drive lists of
  `status` such as `shared_folders` and `sync_state.issues`); none prints
  `null`.
- `accounts_requiring_auth` is always present, as a list, in `shared`,
  `drive list` and `drive search`.
- `drive list` and `drive search` name in `sites_unlisted` each SharePoint
  site whose libraries could not be listed (`account`, `site_name`, `error`;
  `[]` when every site answered), and put a failed site search in
  `site_search_error` as `<account>: <reason>` (left out when every search
  answered; in `drive search` only beside another account's results, as a
  search with no result to show fails). Such a listing is incomplete, stderr
  says so, under `--quiet` too, and the command still exits 0.

Earlier builds differed in three ways a script may have relied on: `&`, `<`
and `>` printed as `\u0026`, `\u003c` and `\u003e` everywhere; `shared`
(`accounts_requiring_auth`), the folder forms of `get` and `put` (`files`,
`errors`) and `status` (`accounts`, each account's `drives`) printed `null`
for an empty list; and `drive list` and `drive search` left
`accounts_requiring_auth` out when it was empty.

Examples:

```bash
onedrive-go ls --json /Documents | jq -r '.[] | select(.is_folder | not) | .name'
onedrive-go stat --json /Documents/report.pdf | jq .size
onedrive-go status --json | jq '.summary'
```

### `status --json`

The document has `accounts` (each with its `drives`, and each drive with its
`shared_folders`) and a `summary` with totals such as `total_drives`,
`paused`, `not_synced`, `with_issues`, `accounts_requiring_sign_in` and `total_issues`. Each
drive's `sync_state.issues` lists problem groups:

```json
{
  "type": "invalid_filename",
  "title": "Invalid filename",
  "reason": "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
  "action": "Rename the files so OneDrive accepts their names.",
  "count": 1,
  "paths": ["/invalid:name.txt"]
}
```

Match on `type`; `title`, `reason` and `action` are for people and may be
reworded. A folder OneDrive refused to read at the top of what a drive or a
shared folder syncs is `remote_root_not_found` when OneDrive answered "not
found" and `remote_read_denied` when it answered "forbidden". `paths` is
sampled like the text output (`examples_limit` gives the sample size); add
`--verbose` for every path. An issue that hides what is here, such as a folder
sync cannot read, has `waiting_deletes` when items are missing elsewhere: how
many of them sync keeps on OneDrive because they may have been moved there. The issue `change_waits`
has `waits_for`: for each of its `paths`, what sync is to do there and what that waits for. The shape is the same with or without `--drive`.

### `sync --json` event lines

Each line is one JSON object with an `event` field:

| `event` | When | Main fields |
| --- | --- | --- |
| `start` | One-shot sync begins, one line per drive; `sync_dir` is the full path | `drive`, `sync_dir`, `account`, `mode`, `dry_run`, `paused` |
| `watching` | `sync --watch` is running, one line per drive; `sync_dir` is the full path | `drive`, `sync_dir`, `account`, `mode`, `paused` |
| `activity` | A file action finished (or, in a dry run, is planned) | `drive`, `action`, `path`, `old_path` (moves), `size`, `folder`, `status`, `condition`, `error` |
| `summary` | A drive's one-shot sync finished; `failed`, `will_retry` and `still_open` are what its last pass left | `drive`, `status`, `duration_ms`, `counts`, `folder_counts`, `failed`, `will_retry`, `still_open`, `dry_run`, `not_previewed`, `error` |
| `stopped` | `sync --watch` stopped | |

- `mode` is `bidirectional`, `download_only` or `upload_only`.
- `action` is `download`, `upload`, `delete_local`, `delete_remote`,
  `move_local`, `move_remote`, `create_folder` or `conflict_copy`. The folder
  that a folder shared with you gets here, and its move after its shortcut, are a
  `create_folder` and a `move_local` of the drive that has the shortcut. Of a
  shared folder that was removed from OneDrive, what was in its folder here is a
  `delete_local` each of the shared folder, and the folder itself is one of the drive.
- `status` on an `activity` is `done`, `planned` (dry run), `will_retry`,
  `still_open` or `failed`. `still_open` is an action refused by a condition
  only you can clear, such as a path OneDrive refuses as too long: `condition`
  names it as `status --json` does in an issue's `type` (`path_too_long`).
  Such an action is reported when the condition starts, and by each run the
  first time it sees the path refused, not again on each retry. It is
  reported again when the condition starts again (the path left the plan, for
  example because the folder was deleted, and is refused anew), when another
  condition refuses the path, or after an action on the path ended another
  way, which under `sync --watch` can happen within one session. The summary
  counts the file in `still_open`
  when the run's last pass refused it, and in `will_retry` when that pass only
  held it until its retry is due. On a `summary` the status is `done`,
  `incomplete` (the drive left files unsynced, and the run exits 1) or
  `failed` (the drive could not sync; `error` says why).
- `counts` maps the same `action` names to how many were done, every item.
  `folder_counts` says, for an action that touched folders, how many of
  those were folders (`{"delete_local": 1}`), and an `activity` whose item
  is a folder has `"folder": true`.
- On a `summary`, `failed`, `will_retry` and `still_open` describe what the
  run's last pass left, each file once: `still_open` counts the files an
  issue listed by `status` keeps unsynced until you clear it (a name OneDrive
  does not allow, a folder that cannot be read, a path OneDrive refused as too
  long), `will_retry` the work waiting to be retried or left for the next
  sync, and `failed` the other files whose action failed and is not retried
  by itself. A sync can make more than one pass, and a file an earlier pass
  failed and a later pass finished is in none of them. They are the numbers
  of the text summary.
- `not_previewed` is on the `summary` of a dry run that cannot say everything: a
  list of objects with the `path` of a shared folder, file or folder and the `reason`. Without a
  `path` it is about all that the summary's drive or shared folder syncs.
- Held deletes are not part of the `summary` object; read `status --json` and
  look for an issue with `type` `deletes_held`.

```bash
onedrive-go sync --json | jq -c 'select(.event == "activity" and (.status == "failed" or .status == "still_open"))'
```

## Exit codes

| Code | Meaning | Retry unchanged? |
| --- | --- | --- |
| 0 | Success, or `sync --watch` stopped normally, unless stderr refused a write | |
| 1 | Any other failure, including network, throttling and server errors, a config file the disk could not read, a one-shot `sync` that left a file unsynced, a `sync` whose output could not be written in full (stdout on a full disk, an I/O error), a command that worked but could not write to stderr, or one that could not save a refreshed sign-in to its file | May work |
| 2 | Command-line mistake: unknown command or flag, wrong arguments, conflicting flags | No |
| 65 | A drive's saved sync state needs you: a newer onedrive-go wrote it, it is damaged, or nothing says which version wrote it (sysexits `EX_DATAERR`). State an older version wrote is rebuilt automatically and never exits 65 | No: run the newer onedrive-go, or `onedrive-go drive reset-sync-state --drive <drive>` |
| 77 | Sign-in required: no saved login, or Microsoft rejected or revoked it (sysexits `EX_NOPERM`) | No: run `onedrive-go login` |
| 78 | Invalid configuration: a config file or catalog that is not valid, no permission to read one of them or a sync folder, something else in the place of one, a `--drive` that matches nothing, no drives configured (sysexits `EX_CONFIG`) | No: fix the config |
| 130 | A command other than `sync --watch` stopped with Ctrl-C or SIGTERM | |

The code is chosen from the kind of error, never from its message text, so it
is safe to branch on. `sync` run as root without `--allow-root` is a
command-line mistake (2). One-shot `sync` exits non-zero when a selected drive
could not sync at all, and exits 1 when a drive it ran left a file unsynced:
a file action failed, work is waiting to be retried, a condition `status`
lists keeps a file from syncing, or a change in the local copy of a shared
folder removed from your account could not be uploaded before the folder
went. A condition that needs you (a name OneDrive does not allow, a read-only
shared folder, a shared folder that is gone or can no longer be read, such a
kept change) makes every run exit 1 until it is dealt with.
A run over several drives, or over a drive and the shared folders below it,
ends with one line that counts them apart, such as `1 of 2 shared folders in
1 selected drive left files unsynced (see above)`. Work `--upload-only` or
`--download-only` holds back, deletes held for `--confirm-deletes`, conflict
copies, files a removed shared folder's local copy keeps because sync does
not manage them, a paused drive beside one that ran, and `--dry-run` do not
fail the run. A drive that needs a new
sign-in, has an invalid configuration or has saved sync state that needs you
still exits 77, 78 or 65. `sync --watch` exits 77, 78 or 65 only when every
drive that could not start failed for that same reason.

## Environment variables

| Variable | Effect |
| --- | --- |
| `ONEDRIVE_GO_CONFIG` | Config file path (same as `--config`) |
| `ONEDRIVE_GO_DRIVE` | Drive selector (same as `--drive`) |
| `XDG_CONFIG_HOME`, `XDG_DATA_HOME` | Base directories for config and data, on Linux and macOS |
| `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY` | Proxy settings |
