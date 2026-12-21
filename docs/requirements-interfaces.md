# R-7 Live Interfaces

How a person watches and steers a running sync. Nothing here is built yet: what
a sync prints today is R-6.6, the control socket is R-2.9, and the decision
behind this file is [ADR 0023](adr/0023-service-owns-live-state-viewers-are-clients.md).

The *service* is the process that syncs (`sync` or `sync --watch`, in a
terminal or under a service manager). A *viewer* is anything that shows what
the service does: the console of a foreground sync, `status --watch`, the
full-screen terminal interface, a tray icon somebody else writes.

## R-7.1 Service and Viewers [planned]

- R-7.1.1: The service shall sync the same with no viewer, one or several. Opening, closing, stalling or crashing a viewer shall never start, stop, slow or change a sync. [planned]
- R-7.1.2: The service shall own the one live model of what it is doing, held in memory and rebuilt when it starts. A viewer shall keep no state of its own beyond what it needs to draw, and shall never read the state databases while a service is running. [planned]
- R-7.1.3: Every viewer in another process shall reach the service through the control socket (R-2.9), with nothing available to the built-in viewers that a third-party one cannot use. The product ships no web interface and opens no network port. [planned]
- R-7.1.4: The live model shall hold, per drive: its state (starting, checking for changes, syncing, up to date, paused, offline, waiting for sign-in, stopped) and since when; each running transfer with its path, direction, bytes done, total and start time; the queued uploads, downloads and other actions with their bytes; the current retry waits with their reason and next attempt; the held deletes; and the open conditions, in the words `status` uses. [planned]

## R-7.2 Live State over the Control Socket [planned]

- R-7.2.1: The control socket shall offer a snapshot of the live model and a feed of its changes. The snapshot carries the sequence number of the last change it holds and each change carries the next, so a viewer that reads a snapshot and then the feed misses nothing and sees nothing twice. [planned]
- R-7.2.2: The snapshot and the feed shall answer while the watch loop is busy, as `GET /v1/perf` does, and never with `busy`. [planned]
- R-7.2.3: The service shall buffer a bounded number of changes for a viewer. One that falls behind loses the oldest and is told to read a new snapshot; the service never waits for it. [planned]
- R-7.2.4: Byte progress shall be combined to at most four changes a second per transfer, and a transfer's start and end shall never be dropped in favor of its progress. [planned]
- R-7.2.5: The feed shall keep working through a config reload, and shall end with an event that says why when the service stops, so a viewer can tell a stop from a lost connection. [planned]

## R-7.3 `status --watch` [planned]

- R-7.3.1: `status --watch` shall show the live model of a running service and redraw it in place until Ctrl-C, which ends the viewer only. [planned]
- R-7.3.2: With stdout not a terminal it shall print one plain line per change, and with `--json` one JSON line per change, starting with the snapshot. [planned]
- R-7.3.3: With no service running it shall say so, show the stored status once, and wait for a service to start. It shall reconnect by itself when the service restarts. [planned]

## R-7.4 Full-Screen Terminal Interface [planned]

- R-7.4.1: A separate command shall open the full-screen interface. `sync` and `sync --watch` shall never take over the screen, so their output stays usable in a pipe, a journal and the terminal's scrollback. [planned]
- R-7.4.2: It shall show the drives with their state, the running transfers with progress, speed and time left, the queue, the recent activity, and what needs the user, each reachable from the keyboard alone. [planned]
- R-7.4.3: It shall offer the actions the command line has (pause, resume, sync now, confirm held deletes, stop) through the same control requests, and shall ask before one that deletes or stops. [planned]
- R-7.4.4: The recent activity shall come from the activity log (R-4.7.6), so it holds what happened before the viewer opened. [planned]
- R-7.4.5: With no service running it shall offer to start one that outlives the interface, and say which it is showing. [planned]
- R-7.4.6: It shall restore the terminal on every exit, a panic and a signal included; follow a resize; work at 80 by 24 characters, without color (`NO_COLOR`) and without Unicode line drawing; and print control characters in file names as visible stand-ins. [planned]
- R-7.4.7: On a terminal that cannot be redrawn, or a stdout that is not a terminal, it shall refuse and name `status --watch`. [planned]
