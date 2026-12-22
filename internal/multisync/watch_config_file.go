package multisync

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
)

// configFilePollInterval is how often a running watch checks config.toml for
// edits. Reload already diffs mounts, so an edit that changes nothing a mount
// cares about restarts nothing.
const configFilePollInterval = 5 * time.Second

// configFileStamp identifies one version of the config file on disk. Atomic
// writes replace the file, so the inode changes even when size and mtime
// happen to match.
type configFileStamp struct {
	exists bool
	size   int64
	mtime  time.Time
	inode  uint64
}

func readConfigFileStamp(path string) configFileStamp {
	info, err := localpath.Stat(path)
	if err != nil {
		return configFileStamp{}
	}

	stamp := configFileStamp{exists: true, size: info.Size(), mtime: info.ModTime()}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		stamp.inode = sys.Ino
	}

	return stamp
}

// configReloadWatch is what watchConfigReloadTriggers watches, and where it
// reports its own end.
type configReloadWatch struct {
	path     string
	interval time.Duration
	logger   *slog.Logger
	// fatal receives the watcher's panic: a watch that can no longer notice a
	// config edit or a SIGHUP must not keep running as if it could. A full
	// channel means the watch is already ending; the panic is logged anyway.
	fatal chan<- error
	// readStamp reads the file's version; nil means readConfigFileStamp.
	readStamp func(path string) configFileStamp
	// ticks start the polls; nil means a ticker of interval. A test sends
	// them on an unbuffered channel, which the watcher reads only between
	// polls, so a sent tick shows that the poll before it has ended.
	ticks <-chan time.Time
}

// watchConfigReloadTriggers delivers one value whenever config.toml changes
// on disk and the change has settled (configFilePoll), or the process
// receives SIGHUP (systemd's ExecReload). Without it, only control-socket
// requests (pause, resume, drive add) would reload the config, and a hand edit
// such as new ignored_dirs or websocket = true would be silently ignored until
// the watch restarted.
func watchConfigReloadTriggers(ctx context.Context, watch configReloadWatch) (<-chan string, func()) {
	readStamp := watch.readStamp
	if readStamp == nil {
		readStamp = readConfigFileStamp
	}
	triggers := make(chan string, 1)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				select {
				case watch.fatal <- panicguard.Recovered(watch.logger, "in the config file watcher", r):
				default:
				}
			}
		}()
		ticks := watch.ticks
		if ticks == nil {
			ticker := time.NewTicker(watch.interval)
			defer ticker.Stop()
			ticks = ticker.C
		}

		poll := configFilePoll{last: readStamp(watch.path)}
		present := poll.last.exists
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				poll.reset(readStamp(watch.path))
				sendLatest(triggers, "SIGHUP")
			case <-ticks:
				if watch.path == "" {
					continue
				}
				current := readStamp(watch.path)
				if current.exists != present {
					present = current.exists
					watch.logConfigFilePresence(present)
				}
				if poll.observe(current) {
					sendLatest(triggers, "config file changed")
				}
			}
		}
	}()

	return triggers, func() {
		signal.Stop(hup)
		cancel()
		<-done
	}
}

// logConfigFilePresence records that the config file went away, which reloads
// nothing, or came back.
func (w configReloadWatch) logConfigFilePresence(present bool) {
	if w.logger == nil {
		return
	}
	message := "the config file is gone; keeping the running settings until it is back"
	if present {
		message = "the config file is back"
	}
	w.logger.Debug(message, slog.String("path", w.path))
}

// configFilePoll decides, one poll at a time, when an edit is complete. An
// editor or os.WriteFile truncates and then writes in place, so a poll can
// land between the two; reloading there would parse an empty or half-written
// file, warn, and reload again on the next poll. A new version must therefore
// read the same on two consecutive polls before it counts.
type configFilePoll struct {
	last    configFileStamp
	pending configFileStamp
}

// observe records one poll and reports whether to reload.
func (p *configFilePoll) observe(current configFileStamp) bool {
	// A missing file is a write in progress or a mistake; reload once it is
	// back rather than on the disappearance.
	if !current.exists || current == p.last {
		p.pending = configFileStamp{}
		return false
	}
	if current != p.pending {
		p.pending = current
		return false
	}

	p.reset(current)

	return true
}

// reset makes current the loaded version, as after a reload.
func (p *configFilePoll) reset(current configFileStamp) {
	p.last = current
	p.pending = configFileStamp{}
}

// sendLatest coalesces triggers: one pending reload covers every change
// before it runs.
func sendLatest(ch chan string, reason string) {
	select {
	case ch <- reason:
	default:
	}
}
