package sync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	stdsync "sync"
	"testing"
	stdsynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// lossyDrive is a drive, or a folder shared from one, whose items can go
// without its change list telling of it.
type lossyDrive struct {
	*testing.T
	remote *moveScenarioRemote
	shared bool
	total  int
	eng    *testEngine
	root   string

	// mu guards what follows: a test sets it while a watch asks. Set with set.
	mu stdsync.Mutex
	// given names the positions OneDrive hands out now. Those named otherwise
	// are answered with refusal.
	given   string
	refusal error
	// leadsBack has the pages after a refused position lead back to it instead.
	leadsBack bool
	// noAnswer, when set, is what comes of asking about any position.
	noAnswer error
	// atListing runs once, when the next full listing begins.
	atListing func()
	asked     int // how often a position was asked about
}

const (
	lossyFolder = "mount"
	// givenAfter names the positions OneDrive hands out after a loss.
	givenAfter = "after/"
)

func newLossyDrive(t *testing.T, shared bool, total int) *lossyDrive {
	t.Helper()

	d := &lossyDrive{T: t, remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), shared: shared, total: total, given: "before/"}
	parent := scenarioRootID
	if shared {
		d.remote.addFolder(lossyFolder, scenarioRootID, "m")
		parent = lossyFolder
	}
	for i := range total {
		d.remote.addFile(t, d.id(i), parent, fmt.Sprintf("f%03d", i), fmt.Sprintf("content %d", i))
	}
	client := d.remote.client(t)
	serve := client.DeltaFn
	client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
		given, leadsBack, err := d.answer(token)
		if err != nil {
			if leadsBack {
				return &graph.DeltaPage{NextLink: token}, nil
			}

			return nil, err
		}
		page, err := serve(ctx, driveID, token[strings.Index(token, "/")+1:])
		if err != nil {
			return nil, err
		}
		page.DeltaLink = given + page.DeltaLink

		return page, nil
	}
	client.FolderDeltaFn = func(ctx context.Context, driveID driveid.ID, _, token string) ([]graph.Item, string, error) {
		page, err := client.Delta(ctx, driveID, token)
		if err == nil && page.NextLink != "" {
			err = graph.ErrPagingNeverEnds
		}
		if err != nil {
			return nil, "", fmt.Errorf("read the shared folder's changes: %w", err)
		}
		var items []graph.Item
		for i := range page.Items {
			if page.Items[i].ParentID == lossyFolder {
				items = append(items, page.Items[i])
			}
		}

		return items, page.DeltaLink, nil
	}
	d.eng, d.root = newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) {
		in.DriveVerifier = client
		if shared {
			in.RemoteRootItemID, in.RemoteRootDeltaCapable = lossyFolder, true
		}
	})
	d.eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) { return newSignalingWatcher(), nil }
	require.NoError(t, d.run(false))
	require.Equal(t, total, d.here())

	return d
}

func (d *lossyDrive) id(i int) string { return fmt.Sprintf("item-%03d", i) }

// set changes what OneDrive answers from now on.
func (d *lossyDrive) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

// answer is what OneDrive says when it is asked for the changes since token,
// how it names the positions it hands out with that, and whether the pages
// after a refused one lead back to it.
func (d *lossyDrive) answer(token string) (given string, leadsBack bool, err error) {
	if token == "" {
		var begin func()
		d.set(func() { begin, d.atListing = d.atListing, nil })
		if begin != nil {
			begin()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if token != "" {
		d.asked++
		switch {
		case d.noAnswer != nil:
			err = d.noAnswer
		case !strings.HasPrefix(token, d.given):
			err = d.refusal
		}
	}

	return d.given, d.leadsBack, err
}

func (d *lossyDrive) run(full bool) error {
	_, err := d.eng.RunOnce(d.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})

	return err
}

// here is how many of the files are on this computer.
func (d *lossyDrive) here() int {
	entries, err := os.ReadDir(d.root)
	require.NoError(d, err)

	return len(entries)
}

// there is how many of them OneDrive has.
func (d *lossyDrive) there() int {
	n := len(d.remote.tree())
	if d.shared {
		n-- // the shared folder itself
	}

	return n
}

// vanish takes the first gone files from OneDrive. Its change list never tells.
func (d *lossyDrive) vanish(gone int) {
	d.remote.mu.Lock()
	defer d.remote.mu.Unlock()
	for i := range gone {
		d.remote.removeUnreported(d.id(i))
	}
}

// expire refuses the positions given so far, for the reason code.
func (d *lossyDrive) expire(code string) {
	d.set(func() { d.given, d.refusal = givenAfter, syncfixture.DeltaGone(code) })
}

// wait lets time go by. In a synctest bubble that takes none.
func (d *lossyDrive) wait(how time.Duration) { <-time.After(how) }

const (
	lossUploadWhatIsLost = "resyncChangesUploadDifferences"
	lossDeleted          = "resyncChangesApplyDifferences"
)

// fullChecks are the ways to come to a full check of OneDrive. Each has change
// happen between two passes and the full check be the first to meet it.
func fullChecks() map[string]func(d *lossyDrive, change func()) {
	// The watch runs only around the check: every minute of it costs
	// milliseconds.
	watch := func(d *lossyDrive, change func()) {
		stop, done := runWatchInBackground(d.T, d.eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: 30 * time.Minute, Debounce: 5 * time.Millisecond})
		change()
		d.wait(3 * time.Hour)
		stop()
		require.NoError(d, <-done)
	}

	return map[string]func(d *lossyDrive, change func()){
		"one-shot, a day later": func(d *lossyDrive, change func()) {
			d.wait(time.Hour)
			change()
			d.wait(24 * time.Hour)
			require.NoError(d, d.run(false))
			require.NoError(d, d.run(false))
		},
		"one-shot, asked for": func(d *lossyDrive, change func()) {
			d.wait(time.Hour)
			change()
			require.NoError(d, d.run(true))
			require.NoError(d, d.run(false))
		},
		"watch, started late": func(d *lossyDrive, change func()) {
			change()
			d.wait(25 * time.Hour)
			watch(d, func() {})
		},
		"watch, the daily check": func(d *lossyDrive, change func()) {
			state, err := d.eng.store.ReadObservationState(d.Context())
			require.NoError(d, err)
			// Ten minutes, for no poll to come between the change and the check.
			d.wait(time.Until(time.Unix(0, state.NextFullRemoteRefreshAt)) - 10*time.Minute)
			watch(d, func() {
				d.wait(9 * time.Minute)
				change()
			})
		},
	}
}

func lossyKind(shared bool) string {
	if shared {
		return "a shared folder"
	}

	return "a drive"
}

// A full check that is the first to meet a loss on OneDrive puts back there
// what was lost, whatever the large-delete hold would say of its size, and
// waits for nobody. What OneDrive says was deleted goes here too.
//
// Validates: R-2.15.6
func TestFullCheck_OnlyOneDriveTellsALossFromADelete(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		total, gone int
		change      func(d *lossyDrive, gone int)
		remaining   int
	}{
		{"lost, too few to hold", 10, 9, func(d *lossyDrive, gone int) { d.vanish(gone); d.expire(lossUploadWhatIsLost) }, 10},
		{"lost, enough to hold", 60, 51, func(d *lossyDrive, gone int) { d.vanish(gone); d.expire(lossUploadWhatIsLost) }, 60},
		{"lost, no reason given", 60, 51, func(d *lossyDrive, gone int) { d.vanish(gone); d.expire("") }, 60},
		{"lost while OneDrive is listed", 10, 9, func(d *lossyDrive, gone int) {
			d.set(func() { d.atListing = func() { d.vanish(gone); d.expire(lossUploadWhatIsLost) } })
		}, 10},
		{"deleted, the position expired", 10, 9, func(d *lossyDrive, gone int) { d.vanish(gone); d.expire(lossDeleted) }, 1},
		{"deleted, the position stands", 10, 9, func(d *lossyDrive, gone int) { d.vanish(gone) }, 1},
	} {
		for _, shared := range []bool{false, true} {
			for how, check := range fullChecks() {
				t.Run(tt.name+"/"+lossyKind(shared)+"/"+how, func(t *testing.T) {
					t.Parallel()
					stdsynctest.Test(t, func(t *testing.T) {
						d := newLossyDrive(t, shared, tt.total)
						check(d, func() { tt.change(d, tt.gone) })
						assert.Equal(t, tt.remaining, d.here(), "files here")
						assert.Equal(t, tt.remaining, d.there(), "files on OneDrive")
						assert.Empty(t, readHeldDeletes(t, d.eng))
					})
				})
			}
		}
	}
}

// answered is a Graph error with the status code.
func answered(status int, sentinel error) error {
	return &graph.GraphError{StatusCode: status, Err: sentinel}
}

// inABubble runs test in one synctest bubble for a drive and one for a shared folder.
func inABubble(t *testing.T, name string, test func(t *testing.T, shared bool)) {
	t.Helper()

	for _, shared := range []bool{false, true} {
		t.Run(name+"/"+lossyKind(shared), func(t *testing.T) {
			t.Parallel()
			stdsynctest.Test(t, func(t *testing.T) { test(t, shared) })
		})
	}
}

// Every answer about the saved position that is neither "go on" nor "what is
// missing was deleted" leaves open what is missing, and it comes back.
//
// Validates: R-2.15.2, R-2.15.3, R-2.15.6
func TestFullCheck_WhatAnUnusablePositionLeavesOpenComesBack(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]error{
		"bad request":     answered(400, graph.ErrBadRequest),
		"not found":       answered(404, graph.ErrNotFound),
		"not allowed":     answered(405, graph.ErrMethodNotAllowed),
		"server error":    answered(503, graph.ErrServerError),
		"no link":         graph.ErrDeltaTokenNotALink,
		"pages in a ring": graph.ErrPagingNeverEnds,
	} {
		inABubble(t, name, func(t *testing.T, shared bool) {
			t.Helper()
			d := newLossyDrive(t, shared, 10)
			d.vanish(9)
			ring := name == "pages in a ring"
			d.set(func() { d.given, d.refusal, d.leadsBack = givenAfter, refusal, ring })
			// Only the poll follows the pages, which the ring takes.
			require.NoError(t, d.run(!ring))
			require.NoError(t, d.run(false))
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 10, d.there())
		})
	}
}

// What was deleted while the position could not be used comes back once. Deleted
// again, with a position that OneDrive takes, it is deleted. While OneDrive takes none,
// every pass lists everything, and what came back is not sent again.
//
// Validates: R-2.15.2
func TestFullCheck_WhatCameBackStaysDeletedTheSecondTime(t *testing.T) {
	t.Parallel()

	refuse := func(d *lossyDrive, round int) {
		d.set(func() { d.given, d.refusal = fmt.Sprintf("round %d/", round), answered(400, graph.ErrBadRequest) })
	}
	inABubble(t, "deleted again", func(t *testing.T, shared bool) {
		t.Helper()
		d := newLossyDrive(t, shared, 10)
		d.vanish(5)
		for round := range 4 {
			refuse(d, round)
			report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: shared})
			require.NoError(t, err)
			assert.Equal(t, map[bool]int{true: 5}[round == 0], report.Uploads, "round %d", round)
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 10, d.there())
		}

		d.wait(time.Hour) // what was uploaded a moment ago is not taken for gone
		for path := range d.remote.tree() {
			if strings.HasSuffix(path, "f000") {
				d.remote.deleteAt(t, path)
			}
		}
		require.NoError(t, d.run(true))
		require.NoError(t, d.run(false))
		assert.Equal(t, 9, d.here())
		assert.Equal(t, 9, d.there())
	})
}

// A drive whose saved position is gone though it was synced has nothing to ask
// about, so nothing says that what is missing was deleted. A shared folder can be one that is only
// ever listed: what is missing there was deleted.
//
// Validates: R-2.15.6
func TestFullCheck_WithoutASavedPosition(t *testing.T) {
	t.Parallel()

	inABubble(t, "no position", func(t *testing.T, shared bool) {
		t.Helper()
		d := newLossyDrive(t, shared, 10)
		require.NoError(t, d.eng.store.UpdateObservationStateForTest(t.Context(), func(state *syncdomain.ObservationState) {
			state.Cursor = ""
		}))
		d.vanish(4)
		require.NoError(t, d.run(false))
		require.NoError(t, d.run(false))
		want := map[bool]int{false: 10, true: 6}[shared]
		assert.Equal(t, want, d.here())
		assert.Equal(t, want, d.there())
	})
}

// A full check that gets no answer about the saved position fails and leaves
// everything as it was. A later one that gets an answer does what it says.
//
// Validates: R-2.15.6
func TestFullCheck_WithoutAnAnswerAboutThePositionNothingIsGone(t *testing.T) {
	t.Parallel()

	for name, silence := range map[string]error{
		"no connection": &net.OpError{Op: "dial", Err: errors.New("connection refused")},
		"throttled":     answered(429, graph.ErrThrottled),
		"signed out":    answered(401, graph.ErrUnauthorized),
		"no access":     answered(403, graph.ErrForbidden),
	} {
		inABubble(t, name, func(t *testing.T, shared bool) {
			t.Helper()
			d := newLossyDrive(t, shared, 10)
			d.vanish(9)
			d.expire(lossUploadWhatIsLost)
			d.set(func() { d.noAnswer = silence })
			require.ErrorIs(t, d.run(true), silence)
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 1, d.there(), "nothing is done before OneDrive answers")

			d.set(func() { d.noAnswer = nil })
			require.NoError(t, d.run(true))
			require.NoError(t, d.run(false))
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 10, d.there())
		})
	}
	inABubble(t, "in a watch", func(t *testing.T, shared bool) {
		t.Helper()
		d := newLossyDrive(t, shared, 10)
		fullChecks()["watch, the daily check"](d, func() {
			d.vanish(9)
			d.expire(lossUploadWhatIsLost)
			d.set(func() { d.noAnswer = answered(429, graph.ErrThrottled) })
			d.wait(time.Hour)
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 1, d.there(), "nothing is done before OneDrive answers")
			d.set(func() { d.noAnswer = nil })
		})
		assert.Equal(t, 10, d.here())
		assert.Equal(t, 10, d.there())
	})
}

// What was deleted on OneDrive does not come back because OneDrive asked for time when it
// was asked about the position, however long.
//
// Validates: R-2.15.6, R-6.8.6
func TestFullCheck_AWaitOneDriveAsksForBringsBackNoDelete(t *testing.T) {
	t.Parallel()

	for _, asked := range []time.Duration{10 * time.Second, 10 * time.Minute} {
		answer := &graph.GraphError{StatusCode: 503, Err: graph.ErrServerError, RetryAfter: asked}
		inABubble(t, asked.String(), func(t *testing.T, shared bool) {
			t.Helper()
			d := newLossyDrive(t, shared, 10)
			d.vanish(9)
			d.set(func() { d.noAnswer = answer })
			require.ErrorIs(t, d.run(true), answer)
			assert.Equal(t, 10, d.here())
			assert.Equal(t, 1, d.there(), "nothing is done before OneDrive answers")

			d.set(func() { d.noAnswer = nil })
			require.NoError(t, d.run(true))
			require.NoError(t, d.run(false))
			assert.Equal(t, 1, d.here())
			assert.Equal(t, 1, d.there())
		})
	}
}

// Validates: R-2.15.6
func TestFullCheck_AsksAboutThePositionOnce(t *testing.T) {
	t.Parallel()

	for _, shared := range []bool{false, true} {
		t.Run(lossyKind(shared), func(t *testing.T) {
			t.Parallel()

			d := newLossyDrive(t, shared, 3)
			d.set(func() { d.asked = 0 })
			require.NoError(t, d.run(true))
			d.set(func() { assert.Equal(t, 1, d.asked) })
		})
	}
}
