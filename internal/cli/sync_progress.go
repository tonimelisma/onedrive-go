package cli

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
)

const (
	// syncProgressTick is how often the progress area is redrawn.
	syncProgressTick = 250 * time.Millisecond
	// syncProgressReport is how often a run with no terminal to redraw says
	// how far it is.
	syncProgressReport = time.Minute
	// syncProgressLinger keeps a watch's area up between the files of one
	// burst, which would otherwise make it flicker.
	syncProgressLinger = 2 * time.Second
	// speedWindow is the time the shown speed is measured over.
	speedWindow = 10 * time.Second

	// maxTransferLines is how many running transfers get a line of their own.
	maxTransferLines = 8
	// transferLineRest is the columns of a transfer line beside its path and
	// its bar's cells: the verb, the brackets, the percent and two sizes.
	// widePathColumns is the path that leaves room for a full bar, and
	// minPathColumns the narrowest path worth showing with any.
	transferLineRest = 44
	widePathColumns  = 35
	minPathColumns   = 16
)

// syncProgress is the live part of the sync console: what is being
// transferred now, how far it is and how fast it goes. The engines report to
// it (Report) from many goroutines and it only counts; one goroutine (run)
// draws, so a slow terminal never holds up a transfer. On a terminal it
// redraws an area below the console's lines; anywhere else it writes one
// plain line a minute while something runs.
type syncProgress struct {
	screen *terminalScreen // nil without a terminal to redraw
	watch  bool
	now    func() time.Time
	// printLine writes one of the console's stdout lines.
	printLine func(prefix, line string)
	// planLine says once per drive what its first plan transfers.
	planLine func(displayName, line string)

	// mu guards the fields below. It is never held across a write.
	mu     sync.Mutex
	mounts []*mountProgress // in the order they first reported
	seq    int
	// moved counts every byte moved in the run, and speed samples it.
	moved   int64
	samples []speedSample
	// burstFiles and burstBytes count what a watch transferred since it was
	// last idle; busyAt is when it last had a transfer running.
	burstFiles int
	burstBytes int64
	busyAt     time.Time
	reportedAt time.Time
}

// mountProgress is one drive's part of the progress.
type mountProgress struct {
	id   string
	name string
	// step is what the drive does before its first transfer, zero once it
	// has a plan or its run is over.
	step      syncengine.ProgressKind
	stepSince time.Time
	announced bool

	// The current plan's transfers, and how much of them is done.
	files, filesDone int
	bytes, bytesDone int64

	running map[transferKey]*runningTransfer
}

type transferKey struct {
	kind syncengine.ActivityKind
	path string
}

type runningTransfer struct {
	transferKey
	seq         int
	done, total int64
	// counted is set once the transfer said where it starts: bytes a resumed
	// one already had are not speed.
	counted bool
}

type speedSample struct {
	at    time.Time
	moved int64
}

// Report takes one engine event.
func (p *syncProgress) Report(mp *multisync.MountProgress) {
	if line := p.take(mp); line != "" {
		p.planLine(mp.DisplayName, line)
	}
}

// take counts one event and returns the line that announces a drive's first
// plan, empty for every other event.
func (p *syncProgress) take(mp *multisync.MountProgress) string {
	p.mu.Lock()
	defer p.mu.Unlock()

	m := p.mount(mp)
	event := &mp.Progress
	key := transferKey{kind: event.Activity, path: event.Path}

	switch event.Kind {
	case syncengine.ProgressCheckingRemote, syncengine.ProgressCheckingLocal, syncengine.ProgressPlanning:
		m.step, m.stepSince = event.Kind, p.now()
	case syncengine.ProgressPlanned:
		m.step = 0
		m.files, m.bytes = event.Uploads+event.Downloads, event.UploadBytes+event.DownloadBytes
		m.filesDone, m.bytesDone = 0, 0
		if m.files > 0 && !m.announced {
			m.announced = true
			return plannedTransfersLine(event)
		}
	case syncengine.ProgressEnded:
		m.step = 0
	case syncengine.ProgressTransferStarted:
		p.seq++
		m.running[key] = &runningTransfer{transferKey: key, seq: p.seq, total: event.Total}
	case syncengine.ProgressTransferMoved:
		if t := m.running[key]; t != nil {
			if t.counted {
				p.moved += max(0, event.Done-t.done)
			}
			t.counted, t.done = true, event.Done
			if event.Total > 0 {
				t.total = event.Total
			}
		}
	case syncengine.ProgressTransferEnded:
		t := m.running[key]
		if t == nil {
			break
		}
		delete(m.running, key)
		p.busyAt = p.now()
		if event.Succeeded {
			m.filesDone++
			m.bytesDone += t.total
			p.burstFiles++
			p.burstBytes += t.total
		}
	}

	return ""
}

// mount is the drive's entry. The caller holds mu.
func (p *syncProgress) mount(mp *multisync.MountProgress) *mountProgress {
	for _, m := range p.mounts {
		if m.id == mp.Identity.MountID {
			return m
		}
	}
	m := &mountProgress{
		id: mp.Identity.MountID, name: mp.DisplayName, running: make(map[transferKey]*runningTransfer),
	}
	p.mounts = append(p.mounts, m)

	return m
}

// plannedTransfersLine is "To do: upload 3 files (1.2 GB), download 1 file
// (4.0 KB)."
func plannedTransfersLine(plan *syncengine.Progress) string {
	var parts []string
	add := func(verb string, files int, bytes int64) {
		if files > 0 {
			parts = append(parts, fmt.Sprintf("%s %s (%s)", verb, humanunit.Count(files, "file"), humanunit.Size(bytes)))
		}
	}
	add("upload", plan.Uploads, plan.UploadBytes)
	add("download", plan.Downloads, plan.DownloadBytes)

	return "To do: " + strings.Join(parts, ", ") + "."
}

// start draws until the returned stop is called, which ends the drawing
// goroutine, waits for it and takes the area off the screen; it may be called
// twice. A panic in it
// ends the drawing and nothing else: a sync is worth more than its progress.
func (p *syncProgress) start(ctx context.Context, logger *slog.Logger) (stop func()) {
	ticker := time.NewTicker(syncProgressTick)
	// A canceled run keeps showing what is still unwinding until stop.
	drawCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				logger.Warn("The progress display stopped; the sync goes on",
					slog.Any("error", panicguard.Recovered(logger, "in the progress display", r)))
			}
		}()
		p.run(drawCtx, ticker.C)
	}()

	return sync.OnceFunc(func() {
		cancel()
		<-done
		ticker.Stop()
		if p.screen != nil {
			if err := p.screen.show(nil); err != nil {
				logger.Debug("could not clear the progress display", slog.Any("error", err))
			}
		}
	})
}

func (p *syncProgress) run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			p.draw()
		}
	}
}

// draw brings the terminal up to date, or, without one, says how far the run
// is when that is due. A terminal that refuses the area refuses the console's
// lines too, which are what records it.
func (p *syncProgress) draw() {
	if p.screen != nil {
		columns, rows := p.screen.size()
		_ = p.screen.show(p.lines(columns, rows)) //nolint:errcheck // see the comment above

		return
	}

	if line := p.dueReport(); line != "" {
		p.printLine("", line)
	}
}

// lines is the area as it should look now: a line for each drive still
// checking, one for each running transfer, and the run's total.
func (p *syncProgress) lines(columns, rows int) []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	running := p.running()
	p.settle(now, len(running))

	var lines []string
	for _, m := range p.mounts {
		if m.step != 0 {
			lines = append(lines, p.stepLine(m, now))
		}
	}
	// Two rows are the total and the last line printed above the area.
	shown := min(len(running), maxTransferLines, max(1, rows-len(lines)-2))
	for _, t := range running[:shown] {
		lines = append(lines, transferLine(t, columns))
	}
	if total := p.totalLine(now, running); total != "" {
		if more := len(running) - shown; more > 0 {
			total += fmt.Sprintf(" (and %d more running)", more)
		}
		lines = append(lines, total)
	}

	return lines
}

// running is every running transfer, the oldest first. The caller holds mu.
func (p *syncProgress) running() []*runningTransfer {
	var running []*runningTransfer
	for _, m := range p.mounts {
		for _, t := range m.running {
			running = append(running, t)
		}
	}
	slices.SortFunc(running, func(a, b *runningTransfer) int { return a.seq - b.seq })

	return running
}

// settle samples the speed, and starts a watch's counts over once it has been
// idle for syncProgressLinger. The caller holds mu.
func (p *syncProgress) settle(now time.Time, running int) {
	if running > 0 {
		p.busyAt = now
	} else if now.Sub(p.busyAt) >= syncProgressLinger {
		p.burstFiles, p.burstBytes, p.samples = 0, 0, nil
	}

	p.samples = append(p.samples, speedSample{at: now, moved: p.moved})
	for len(p.samples) > 2 && now.Sub(p.samples[1].at) >= speedWindow {
		p.samples = p.samples[1:]
	}
}

// speed is the bytes moved per second over the last speedWindow, 0 until
// there is a second to judge by. The caller holds mu.
func (p *syncProgress) speed() float64 {
	if len(p.samples) == 0 {
		return 0
	}
	first, last := p.samples[0], p.samples[len(p.samples)-1]
	elapsed := last.at.Sub(first.at)
	if elapsed < time.Second {
		return 0
	}

	return float64(last.moved-first.moved) / elapsed.Seconds()
}

func (p *syncProgress) stepLine(m *mountProgress, now time.Time) string {
	// step holds one of the three steps before a pass's first transfer; the
	// last, planning, is the line for any other.
	what, named := map[syncengine.ProgressKind]string{
		syncengine.ProgressCheckingRemote: "Checking OneDrive for changes",
		syncengine.ProgressCheckingLocal:  "Checking the sync folder for changes",
	}[m.step]
	if !named {
		what = "Working out what to do"
	}
	prefix := ""
	if len(p.mounts) > 1 {
		prefix = m.name + ": "
	}
	line := prefix + what + "..."
	if waited := now.Sub(m.stepSince); waited >= time.Second {
		line += " (" + humanunit.Duration(waited, humanunit.Wait) + ")"
	}

	return line
}

// transferLine is "Uploading    Photos/a.jpg  [====>    ]  43%  12.0 MB of
// 28.0 MB", without the bar where the terminal is too narrow for it.
func transferLine(t *runningTransfer, columns int) string {
	verb := "Downloading"
	if t.kind == syncengine.ActivityUpload {
		verb = "Uploading"
	}
	path := printableName(t.path)
	cells := progressBarCells
	pathColumns := columns - 1 - transferLineRest - cells
	if pathColumns < widePathColumns {
		cells = shortBarCells
		pathColumns = columns - 1 - transferLineRest - cells
	}
	if pathColumns < minPathColumns {
		start := fmt.Sprintf("%3d%% %s ", percentDone(t.done, t.total), verb)
		return start + fitPath(path, max(0, columns-1-len(start)))
	}

	return fmt.Sprintf("%-11s %s %s %s", verb, fitPath(path, pathColumns), progressBar(t.done, t.total, cells), bytesOfTotal(t.done, t.total))
}

// totalLine is the whole run's progress: for a one-shot sync, of its plan
// ("12 of 340 files, 43%  1.2 GB of 2.8 GB, 12.0 MB/s, 2 min 10 s left"); for
// a watch, whose plans also hold work it cannot do yet, of what it
// transferred since it was last idle. Empty when nothing is transferred. The
// caller holds mu.
func (p *syncProgress) totalLine(now time.Time, running []*runningTransfer) string {
	speed := p.speed()
	line := ""
	var left int64

	if p.watch {
		if len(running) == 0 && (p.burstFiles == 0 || now.Sub(p.busyAt) >= syncProgressLinger) {
			return ""
		}
		done := p.burstBytes
		for _, t := range running {
			done += t.done
			left += max(0, t.total-t.done)
		}
		line = fmt.Sprintf("Transferring %s, %d done, %s", humanunit.Count(len(running), "file"), p.burstFiles, humanunit.Size(done))
	} else {
		var files, filesDone int
		var bytes, done int64
		for _, m := range p.mounts {
			files += m.files
			filesDone += m.filesDone
			bytes += m.bytes
			done += m.bytesDone
			for _, t := range m.running {
				done += t.done
			}
		}
		if files == 0 {
			return ""
		}
		// A file can grow between the plan and its upload, and one that was
		// not in the plan's count can run: the total is never less than
		// what is done.
		files, bytes = max(files, filesDone+len(running)), max(bytes, done)
		left = bytes - done
		line = fmt.Sprintf("%d of %s, %s", filesDone, humanunit.Count(files, "file"), strings.TrimLeft(bytesOfTotal(done, bytes), " "))
	}

	if speed >= 1 {
		line += ", " + humanunit.Size(int64(speed)) + "/s"
		if left > 0 {
			line += ", " + humanunit.Duration(time.Duration(float64(left)/speed*float64(time.Second)), humanunit.Wait) + " left"
		}
	}

	return line
}

// dueReport is the line a run without a terminal writes every
// syncProgressReport while it has something running, empty when none is due.
func (p *syncProgress) dueReport() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	running := p.running()
	p.settle(now, len(running))

	var parts []string
	for _, m := range p.mounts {
		if m.step != 0 {
			parts = append(parts, p.stepLine(m, now))
		}
	}
	if len(running) > 0 {
		parts = append(parts, p.totalLine(now, running))
	}
	if len(parts) == 0 {
		// The minute counts from the start of what is running.
		p.reportedAt = now
		return ""
	}
	if p.reportedAt.IsZero() {
		p.reportedAt = now
	}
	if now.Sub(p.reportedAt) < syncProgressReport {
		return ""
	}
	p.reportedAt = now

	return "Still running: " + strings.Join(parts, "; ")
}
