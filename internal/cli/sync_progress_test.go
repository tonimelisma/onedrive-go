package cli

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/multisync"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
)

const testMB = 1 << 20

// progressFixture is a console's progress on a fake terminal and clock.
type progressFixture struct {
	*syncProgress
	term *fakeTerminal
	at   time.Time
	out  *bytes.Buffer
}

func newProgressFixture(watch, terminal bool) *progressFixture {
	console, out, _ := testSyncConsole()
	f := &progressFixture{at: time.Unix(1000, 0), out: out}
	f.syncProgress = &syncProgress{
		watch:     watch,
		now:       func() time.Time { return f.at },
		printLine: console.printOut,
		planLine:  func(name, line string) { console.printOut(console.mountPrefix(name), line) },
	}
	if terminal {
		f.term = newFakeTerminal(100, 24)
		f.screen = f.term.screen()
	}

	return f
}

func (f *progressFixture) report(events ...syncengine.Progress) {
	for _, event := range events {
		f.Report(&multisync.MountProgress{
			Identity: multisync.MountIdentity{MountID: "m1"}, DisplayName: "Personal", Progress: event,
		})
	}
}

func (f *progressFixture) drawAfter(d time.Duration) string {
	f.at = f.at.Add(d)
	f.draw()
	if f.term == nil {
		return ""
	}

	return f.term.text()
}

func transferEvent(kind syncengine.ProgressKind, path string, done, total int64) syncengine.Progress {
	return syncengine.Progress{Kind: kind, Activity: syncengine.ActivityUpload, Path: path, Done: done, Total: total}
}

// Validates: R-6.6.5, R-6.6.39
func TestSyncProgress_AOneShotRunOnATerminal(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(false, true)
	f.report(syncengine.Progress{Kind: syncengine.ProgressCheckingRemote})
	assert.Equal(t, "Checking OneDrive for changes... (3 s)", f.drawAfter(3*time.Second))
	f.report(syncengine.Progress{Kind: syncengine.ProgressCheckingLocal})
	assert.Equal(t, "Checking the sync folder for changes...", f.drawAfter(0))

	f.report(
		syncengine.Progress{Kind: syncengine.ProgressPlanned, Uploads: 2, UploadBytes: 40 * testMB},
		transferEvent(syncengine.ProgressTransferStarted, "Photos/a.jpg", 0, 30*testMB),
		transferEvent(syncengine.ProgressTransferMoved, "Photos/a.jpg", 5*testMB, 30*testMB),
	)
	assert.Equal(t, "To do: upload 2 files (40.0 MB).\n", f.out.String())
	f.drawAfter(0)

	f.report(transferEvent(syncengine.ProgressTransferMoved, "Photos/a.jpg", 15*testMB, 30*testMB))
	assert.Equal(t,
		"Uploading   Photos/a.jpg                        [==========>         ]  50%  15.0 MB of 30.0 MB\n"+
			"0 of 2 files, 37%  15.0 MB of 40.0 MB, 5.0 MB/s, 5 s left",
		f.drawAfter(2*time.Second), "the first 5 MB were there when it started, so they are not speed")

	ended := transferEvent(syncengine.ProgressTransferEnded, "Photos/a.jpg", 0, 30*testMB)
	ended.Succeeded = true
	f.report(ended)
	assert.Contains(t, f.drawAfter(0), "1 of 2 files, 75%  30.0 MB of 40.0 MB")
}

// A drive whose run ended, or whose plan has nothing to transfer, is at no
// step, so its line goes while the others' stay.
//
// Validates: R-6.6.39
func TestSyncProgress_AStepEndsWithThePlanOrTheRun(t *testing.T) {
	t.Parallel()

	for _, end := range []syncengine.ProgressKind{syncengine.ProgressPlanned, syncengine.ProgressEnded} {
		f := newProgressFixture(true, true)
		f.report(syncengine.Progress{Kind: syncengine.ProgressPlanning})
		assert.Equal(t, "Working out what to do... (3 s)", f.drawAfter(3*time.Second))
		f.report(syncengine.Progress{Kind: end})
		assert.Empty(t, f.drawAfter(0))
	}
}

// A failed attempt gives its bytes back, and its retry counts once.
//
// Validates: R-6.6.39
func TestSyncProgress_AFailedTransferIsNotDone(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(false, true)
	f.report(
		syncengine.Progress{Kind: syncengine.ProgressPlanned, Uploads: 1, UploadBytes: 10 * testMB},
		transferEvent(syncengine.ProgressTransferStarted, "a", 0, 10*testMB),
		transferEvent(syncengine.ProgressTransferMoved, "a", 9*testMB, 10*testMB),
		transferEvent(syncengine.ProgressTransferEnded, "a", 0, 10*testMB),
		transferEvent(syncengine.ProgressTransferMoved, "a", 10*testMB, 10*testMB),
	)
	assert.Equal(t, "0 of 1 file, 0%  0 B of 10.0 MB", f.drawAfter(0))
}

// A watch shows the area while files move and takes it off when it is idle.
//
// Validates: R-6.6.39
func TestSyncProgress_AWatchOnATerminal(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(true, true)
	f.report(syncengine.Progress{Kind: syncengine.ProgressPlanned, Uploads: 900, UploadBytes: testMB})
	assert.Empty(t, f.drawAfter(0), "a plan can hold work the watch cannot do yet")

	f.report(transferEvent(syncengine.ProgressTransferStarted, "a", 0, 10*testMB))
	assert.Contains(t, f.drawAfter(0), "Transferring 1 file, 0 done, 0 B")

	ended := transferEvent(syncengine.ProgressTransferEnded, "a", 0, 10*testMB)
	ended.Succeeded = true
	f.report(ended)
	assert.Equal(t, "Transferring 0 files, 1 done, 10.0 MB", f.drawAfter(time.Second), "it lingers between two files")
	assert.Empty(t, f.drawAfter(syncProgressLinger))

	f.report(transferEvent(syncengine.ProgressTransferStarted, "b", 0, testMB))
	assert.Contains(t, f.drawAfter(0), "Transferring 1 file, 0 done, 0 B", "a new burst counts from zero")
}

// Without a terminal a long run says how far it is once a minute, in plain
// lines, and a short one says nothing extra.
//
// Validates: R-6.6.39
func TestSyncProgress_WithoutATerminalOneLineAMinute(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(true, false)
	f.drawAfter(10 * time.Minute)
	f.report(
		transferEvent(syncengine.ProgressTransferStarted, "a", 0, 10*testMB),
		transferEvent(syncengine.ProgressTransferMoved, "a", 0, 10*testMB),
	)
	for range int(syncProgressReport/time.Second) - 1 {
		f.drawAfter(time.Second)
	}
	assert.Empty(t, f.out.String())

	f.report(transferEvent(syncengine.ProgressTransferMoved, "a", 5*testMB, 10*testMB))
	f.drawAfter(time.Second)
	assert.Equal(t, "Still running: Transferring 1 file, 0 done, 5.0 MB, 512.0 KB/s, 10 s left\n", f.out.String())
	f.drawAfter(time.Second)
	assert.Equal(t, 1, strings.Count(f.out.String(), "\n"))
}

// Every line keeps to the terminal, however small and whatever the names.
//
// Validates: R-6.6.40
func TestSyncProgress_LinesFitAnyTerminal(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(false, true)
	f.report(syncengine.Progress{Kind: syncengine.ProgressPlanned, Uploads: 40, UploadBytes: 40 * testMB})
	for i := range 40 {
		f.report(transferEvent(syncengine.ProgressTransferStarted, strings.Repeat("東\n", i)+"x", 0, 1023*testMB))
	}
	for columns := 20; columns < 200; columns += 7 {
		for _, line := range f.lines(columns, 24)[:maxTransferLines] {
			assert.LessOrEqual(t, textWidth(line), columns-1, "%q", line)
			assert.NotContains(t, line, "\n")
		}
	}
	assert.Contains(t, f.lines(80, 24)[0], "[>         ]", "the usual terminal has room for a bar")
	lines := f.lines(100, 24)
	require.Len(t, lines, maxTransferLines+1)
	assert.Contains(t, lines[maxTransferLines], "(and 32 more running)")
	assert.LessOrEqual(t, len(f.lines(100, 5)), 4)
}

// The drawing goroutine ends with stop, leaves nothing on the screen, and a
// panic in it ends the display, not the sync.
//
// Validates: R-6.6.40, R-6.3.10
func TestSyncProgress_StopTakesTheAreaOff(t *testing.T) {
	t.Parallel()

	f := newProgressFixture(false, true)
	f.report(syncengine.Progress{Kind: syncengine.ProgressCheckingRemote})
	stop := f.start(t.Context(), slog.New(slog.DiscardHandler))
	f.screen.mu.Lock()
	f.screen.area = []string{"left"}
	f.screen.mu.Unlock()
	stop()
	stop()
	assert.Empty(t, f.term.text())

	ticks := make(chan time.Time, 1)
	ticks <- time.Time{}
	broken := newProgressFixture(false, true)
	broken.screen.size = func() (int, int) { panic("boom") }
	assert.Panics(t, func() { broken.run(context.Background(), ticks) }, "start's boundary is what recovers it")
}

// Validates: R-6.6.41
func TestSyncConsole_AFileNameCannotWriteTheTerminal(t *testing.T) {
	t.Parallel()

	console, out, _ := testSyncConsole()
	console.Activity(mountActivity(&syncengine.Activity{
		Kind: syncengine.ActivityDownload, Path: "a\nDeleted locally b\x1b[2J", Success: true,
	}))
	assert.Equal(t, `Downloaded a\nDeleted locally b\x1b[2J`+"\n", out.String())
}

// Validates: R-6.6.5, R-6.6.29
func TestFileProgress_ABarOnATerminal(t *testing.T) {
	t.Parallel()

	term := newFakeTerminal(80, 24)
	screen := term.screen()
	cc := &CLIContext{Logger: slog.New(slog.DiscardHandler), StatusWriter: &terminalStream{screen: screen, w: term}}
	cc.fileProgress("Downloading")(12*testMB, 28*testMB)
	assert.Equal(t, "Downloading: [========>           ]  42%  12.0 MB of 28.0 MB", term.text())
	cc.Statusf("Downloaded a\n")
	assert.Equal(t, "Downloaded a\n", term.text())

	assert.Equal(t, 99, percentDone(9999, 10000), "100% means done")
	assert.Equal(t, 100, percentDone(0, 0))
	assert.Equal(t, "["+strings.Repeat("=", progressBarCells)+"]", progressBar(5, 5, progressBarCells))
}
