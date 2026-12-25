# R-4 Configuration

TOML configuration, service integration, and interactive setup.

## R-4.1 Config Format [verified]

- R-4.1.1: The system shall use TOML format with drive sections keyed by canonical ID. [verified]
- R-4.1.2: The system shall support XDG paths (Linux: `~/.config/onedrive-go/`, macOS: `~/Library/Application Support/onedrive-go/`). A relative `XDG_DATA_HOME` or `XDG_CONFIG_HOME` shall be ignored, as the XDG Base Directory specification asks. Without an absolute `HOME`, and without both XDG roots, every command but the help shall refuse to start and say what to set. [verified]
- R-4.1.3: The system shall support `--config` flag and `ONEDRIVE_GO_CONFIG` env var overrides. [verified]
- R-4.1.4: `config.toml` shall contain drive sections only. Durable account and drive inventory shall live in a managed `catalog.json`, saved-login state shall live in token files, retained sync state shall live in per-drive or per-mount state DBs, and automatic shortcut lifecycle state shall live in the owning parent engine's sync store. [verified]
- R-4.1.5: Config problems shall name the file and say what to do. A type error in a drive section reports the line in `config.toml` that holds it. Warnings from lenient loading state the problem in the message itself, prefixed by the config path, and print once per command. A drive configured in the config file but missing from the drive inventory names the drive, the config file the command was given (`--config` included) and the command that registers it. A development build without full XDG isolation refuses to run with a plain error that explains how to build a versioned binary, instead of panicking. [verified]

## R-4.2 Config Auto-Creation [verified]

- R-4.2.1: When `login` creates the first drive, the system shall auto-create `config.toml` with all global settings as commented-out defaults. [verified]
- R-4.2.2: Config modifications by CLI commands shall use line-based text edits to preserve comments. [verified]
- R-4.2.3: Removing the final configured drive or logging out the final configured account shall leave `config.toml` in place with zero drive sections. [verified]

## R-4.3 Config Override Chain [verified]

The system shall resolve settings with a four-layer override chain: defaults → config file → environment → CLI flags.

## R-4.4 Hot Reload [verified]

- R-4.4.1: When running `sync --watch`, the system shall reload config on control-socket reload request. [verified]
- R-4.4.2: Drives added, removed, or paused while running shall take effect immediately. [verified]
- R-4.4.3: A running `sync --watch` shall also reload when the config file changes on disk (checked every few seconds) and on SIGHUP, so hand edits such as new filters or `websocket = true` apply without a restart. A file that disappears briefly, as during an editor's save, triggers a reload only once it is back, and a new version reloads only once two consecutive checks read it the same, so an in-place save is never reloaded half-written. [verified]
- R-4.4.4: A change to `config.toml` or `catalog.json` shall wait a bounded time (10 seconds) for another onedrive-go process's change to the same file to finish, never indefinitely. When the wait runs out the change is not made and fails with an error that names the locked directory; a CLI command exits as an ordinary failure, and a running `sync --watch` logs it and keeps running. Every catalog read-modify-write, from the CLI and from a running sync, shall run under that lock, so two processes updating the catalog at once never lose either update. The wait also ends, without making the change, as soon as the command or the sync that asked for it is canceled (Ctrl-C, shutdown). An expired timed pause is cleared from the file in one locked change per drive. When the filesystem holding the file cannot take the lock (some NFS and FUSE mounts), the change shall be made under a lock file in the same directory, created exclusively, recording its holder and removed when the change is done, never written unlocked; a lock file another process holds is waited for the same bounded time and never taken over, and the error at the end of the wait names its holder and, when that holder is a process of this host that no longer runs, the file to remove. [verified]

## R-4.5 Interactive Setup [future]

- R-4.5.1: When the user runs `setup`, the system shall provide menu-driven configuration. [future]

## R-4.6 Service Integration [future]

- R-4.6.1: When the user runs `service install`, the system shall generate a systemd unit (Linux) or launchd plist (macOS). [future]
- R-4.6.2: `service install` shall NOT auto-enable the service. [future]
- R-4.6.3: `service install` shall be idempotent, regenerating the definition if already present. [future]
- R-4.6.4: When the user runs `service enable`, the system shall enable auto-start at boot. [future]
- R-4.6.5: When the user runs `service disable`, the system shall disable auto-start at boot. [future]
- R-4.6.6: When the user runs `service uninstall`, the system shall stop, disable, and remove the service definition. [future]
- R-4.6.7: When the user runs `service status`, the system shall report whether the service is installed, enabled, and running. [future]

## R-4.7 Logging [verified]

- R-4.7.1: The system shall support dual-channel logging: console (stderr, controlled by `--verbose`/`--quiet`/`--debug`) and file (controlled by `log_level`/`log_file`). [verified]
- R-4.7.2: The log file shall use structured JSON format. [verified]
- R-4.7.3: The system shall support configurable log retention (`log_retention_days`). [verified]
- R-4.7.4: The log file and the activity log shall each be rotated by the client before a record would take them past 20 MB, keeping the four newest rotations (`<name>.1` the newest), so neither takes more than about 100 MB. A record is never split or lost: one that finds rotation failing is written to the log that is open, which says once why it keeps growing. A log that is not a regular file is not rotated. [verified]
- R-4.7.5: Several onedrive-go processes writing one log shall lose no record when one of them rotates it, and a process that keeps a log open shall go on in the new file within a second of any rotation, one made by another program included. [verified]
- R-4.7.6: `sync` and `sync --watch` shall keep an activity log, on unless `activity_log = false`: one JSON line for the start of a run, each drive it covers, each file action that finished, failed, will be retried or waits for the user, each watch transition (ready, reload, stopping), each drive's summary and the end of the run. Each line carries the time and an id shared by the run's lines and its log-file record; a failure carries its whole error chain. It is written whatever the console shows, and leaves out what a dry run only planned. [verified]
- R-4.7.7: A log that cannot be opened or written shall be warned about once and shall never stop or fail a command. [verified]
- R-4.7.8: With no `log_file` set, every command shall log at debug level to `logs/onedrive-go.log` in the data folder, also when the config file cannot be read; `log_file = ""` turns the log file off. [verified]
- R-4.7.9: No log record and no error text shall carry a sharing link, in its own form or as the shares API encodes it: a link made for anyone opens its item for whoever holds it. Records name such a request with the link replaced. [verified]

## R-4.8 Config Validation [verified]

- R-4.8.1: The system shall reject unknown config keys with "did you mean?"
  suggestions. [verified]
- R-4.8.2: The system shall validate value types, ranges, and formats at config
  load time: numeric ranges (e.g. transfer_workers 4–64), duration minimums
  (e.g. poll_interval >= 30s), enum fields (e.g. log_level, log_format),
  and size formats (e.g. min_free_space). [verified]
- R-4.8.3: The system shall prevent overlapping or duplicate sync directories
  across drives, and a drive's sync directory, configured or default, and a
  folder the client manages for itself (its data directory, which holds the
  sync state and the sign-ins, and its configuration directory)
  that are the same folder or contain one another, with a message that names
  both paths, says which holds which and says what to change. [verified]
- R-4.8.4: Informational commands (`drive list`, `status`, `shared`) shall
  tolerate config validation errors, parsing what they can and reporting
  warnings instead of failing. [verified]
- R-4.8.5: File operation commands (`ls`, `get`, `put`, `rm`, `mkdir`, `mv`,
  `cp`, `stat`) shall require only a selectable drive section and a valid
  token. They shall NOT require `sync_dir` or any sync-related settings.
  [verified]
- R-4.8.6: The `sync` command shall require `sync_dir` to be set and absolute.
  Sync shall not create a missing sync root at one-shot startup, watch startup,
  dry-run startup, or control-socket reload. A missing root is a per-mount
  engine startup failure (`ErrMountRootUnavailable`); other runnable mounts and
  reload changes shall still be applied. All other sync-related settings
  (filters, safety thresholds, timing) shall be fully validated before sync
  starts. [verified]

## R-4.9 Config Schema [verified]

- R-4.9.1: All global settings shall be optional with documented defaults. No
  global settings are required for any command to function. [verified]
- R-4.9.2: For file operation commands, a drive section header
  (`["type:accountID"]`) must exist in config. No fields inside the section are
  required. [verified]
- R-4.9.3: For the `sync` command, each resolved drive must have an effective
  `sync_dir` before sync starts. An explicit per-drive `sync_dir` is optional:
  when omitted, configuration resolution shall derive the deterministic default
  local path for that drive before sync-specific validation runs. All other
  per-drive fields (filters, paused state, display metadata) are optional with
  documented defaults. [verified]
- R-4.9.4: The config design doc shall contain a complete field reference:
  every global and per-drive field, its type, default value, valid range, and
  which command class uses it. [verified]
