package sync

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// absence is a drive on which the time, and how far behind OneDrive's answers
// are, is the test's. Every pass must do what it plans.
type absence struct {
	t      *testing.T
	remote *moveScenarioRemote
	// listed is the OneDrive that listings show, nil for the one there is, and
	// notFound the item a direct read does not find.
	listed   *moveScenarioRemote
	notFound string
	// reads counts the direct reads, the workers' among them.
	reads  atomic.Int64
	client *syncfixture.EngineMockClient
	eng    *testEngine
	root   string
	clock  *syncfixture.ManualClock
}

// newAbsence starts the clock ahead of the time the files here get.
func newAbsence(t *testing.T, ahead time.Duration, setup func(remote *moveScenarioRemote)) *absence {
	t.Helper()

	a := &absence{t: t, remote: newEvidenceRemote(), clock: syncfixture.NewManualClock(time.Now().Add(ahead))}
	a.remote.addFile(t, "item-x", "root", "x", "x")
	setup(a.remote)
	client := a.remote.client(t)
	a.client = client
	client.DeltaFn = func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
		if a.listed == nil {
			return a.remote.delta(token), nil
		}
		if since, known := parseScenarioDeltaToken(token); known && since > a.listed.changeSeq {
			return syncfixture.DeltaPageWithItems(nil, token), nil
		}

		return a.listed.delta(token), nil
	}
	getItem := client.GetItemFn
	client.GetItemFn = func(ctx context.Context, drive driveid.ID, itemID string) (*graph.Item, error) {
		a.reads.Add(1)
		if itemID == a.notFound {
			return nil, graph.ErrNotFound
		}

		return getItem(ctx, drive, itemID)
	}
	a.eng, a.root = newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) { in.hooks.clock = a.clock })
	installManualClockForTestEngine(a.eng, a.clock)

	return a
}

// sync runs one pass, full or not, wait after the last.
func (a *absence) sync(wait time.Duration, full bool) *Report {
	a.t.Helper()
	a.clock.Advance(wait)
	report, err := a.eng.RunOnce(a.t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: full})
	require.NoError(a.t, err)

	return report
}

// waiting is how many items status says wait for OneDrive to show them.
func (a *absence) waiting() int {
	a.t.Helper()
	snapshot, err := a.eng.store.ReadDriveStatusSnapshot(a.t.Context())
	require.NoError(a.t, err)

	return snapshot.WaitingForOneDrive
}

func (a *absence) write(name, content string) {
	a.t.Helper()
	require.NoError(a.t, os.WriteFile(filepath.Join(a.root, name), []byte(content), 0o600))
}

// requireBoth checks the tree both sides have, x left out.
func (a *absence) requireBoth(want map[string]string) {
	a.t.Helper()
	want["x"] = "x"
	assert.Equal(a.t, want, a.remote.tree(), "on OneDrive")
	assert.Equal(a.t, want, harnessLocalTree(a.t, a.root), "here")
}

const aDay = 24 * time.Hour

// Validates: R-2.4.12, R-2.4.17
//
// What nobody can read may stay for years, as the lost+found of a disk does. The
// deletes made here meanwhile reach OneDrive at once.
func TestSteps_WhatCannotBeReadKeepsNoLaterDeleteBack(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	for _, unread := range []string{"secret/", "lost+found/", "secret.txt"} {
		t.Run(unread, func(t *testing.T) {
			t.Parallel()

			a := newAbsence(t, 0, func(remote *moveScenarioRemote) { remote.addFile(t, "item-a", "root", "a", "A") })
			a.sync(0, false)
			path := filepath.Join(a.root, filepath.Clean(unread))
			if filepath.Clean(unread) == unread {
				a.write(unread, "mine")
				require.NoError(t, os.Chmod(path, 0o000))
			} else {
				require.NoError(t, os.Mkdir(path, 0o000))
				t.Cleanup(func() { assert.NoError(t, os.Chmod(path, 0o700)) }) //nolint:gosec // a folder
			}
			a.sync(aDay, false)
			require.NoError(t, os.Remove(filepath.Join(a.root, "a")))
			a.sync(aDay, false)
			assert.Equal(t, map[string]string{"x": "x"}, a.remote.tree())
		})
	}
}

// Validates: R-2.4.12, R-2.4.17
//
// One file that cannot be read holds nothing else, so that it hides nothing,
// also when a delete comes together with it.
func TestSteps_AnUnreadableFileKeepsNoDeleteBack(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
		remote.addFile(t, "item-a", "root", "a", "A")
		remote.addFile(t, "item-b", "root", "b", "B")
	})
	a.sync(0, false)
	require.NoError(t, os.Remove(filepath.Join(a.root, "a")))
	a.write("b", "edited")
	require.NoError(t, os.Chmod(filepath.Join(a.root, "b"), 0o000))
	a.sync(aDay, false)
	assert.Equal(t, map[string]string{"x": "x", "b": "B"}, a.remote.tree())
}

// Validates: R-2.5.9, R-2.4.12
//
// Both sides had the files at the first run, of a new store or a rebuilt one. What
// OneDrive loses after it was deleted there, however long after that run the
// next one is.
func TestSteps_AnOnlineDeleteAfterTheFirstRunComesHere(t *testing.T) {
	t.Parallel()

	for name, waits := range map[string][]time.Duration{
		"a day later": {0, aDay}, "after a quiet run a day later": {0, aDay, aDay}, "after a quiet run a minute later": {0, time.Minute, time.Minute},
		"of files that were here for long": {aDay, aDay},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
				remote.addFile(t, "item-a", "root", "a", "A")
				remote.addFolder("item-d", "root", "d")
				for i := range 12 {
					remote.addFile(t, "item-d"+strconv.Itoa(i), "item-d", strconv.Itoa(i), "in d")
				}
			})
			a.write("x", "x")
			a.write("a", "A")
			require.NoError(t, os.Mkdir(filepath.Join(a.root, "d"), 0o700))
			for i := range 12 {
				a.write("d/"+strconv.Itoa(i), "in d")
			}
			last := len(waits) - 1
			for _, wait := range waits[:last] {
				quiet := a.sync(wait, false)
				require.Zero(t, quiet.Uploads+quiet.Downloads)
			}
			a.remote.deleteRemotely("item-a")
			a.remote.deleteRemotely("item-d")
			a.sync(waits[last], false)
			a.requireBoth(map[string]string{})
		})
	}
}

// Validates: R-2.5.9
//
// OneDrive's first listing for a new store still shows a file that was deleted
// before. The file here is the user's and goes up again. What it shows and is
// there, and is deleted later, goes here too.
func TestSteps_ANewStoreTakesNoDeleteFromBeforeIt(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
		remote.addFile(t, "item-a", "root", "a", "A")
		remote.addFile(t, "item-b", "root", "b", "B")
	})
	a.write("a", "A")
	a.write("b", "B")
	a.listed = a.remote.clone()
	a.remote.deleteRemotely("item-a")
	a.sync(0, false)
	a.listed = nil
	a.sync(time.Minute, false)
	a.requireBoth(map[string]string{"a": "A", "b": "B"})

	a.remote.deleteRemotely("item-b")
	a.sync(time.Minute, false)
	a.requireBoth(map[string]string{"a": "A"})
}

// Validates: R-2.4.12
//
// OneDrive lost a file, and the user made an equal one here. A listing from
// before shows both. The file here is newer than it, so OneDrive is asked.
func TestSteps_AnOldListingMakesNoNewFileOneThatIsGone(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a", "d/a"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAbsence(t, -aDay, func(*moveScenarioRemote) {}) // so that a file written now is new
			for range 3 {
				a.sync(time.Hour, false)
			}
			parent, want := scenarioRootID, map[string]string{name: "A"}
			if name == "d/a" {
				a.remote.addFolder("item-d", "root", "d")
				parent, want["d"] = "item-d", "/"
			}
			a.remote.addFile(t, "item-a", parent, "a", "A")
			a.listed = a.remote.clone()
			a.remote.deleteRemotely("item-a")
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(a.root, name)), 0o700))
			a.write(name, "A")
			a.sync(0, false)
			a.listed = nil
			for range 3 {
				a.sync(time.Hour, false)
			}
			a.requireBoth(want)
		})
	}
}

// Validates: R-2.4.12, R-5.6.13
//
// OneDrive's listing may lack what sync has just written, and for the same time a
// direct read may not find it (docs/reference/graph-api-quirks.md). It is not
// gone: OneDrive is asked again, and once it had the time to show the item the
// answer is believed.
func TestSteps_WhatSyncJustWroteIsNotSeenYet(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"new", "old"} {
		for _, full := range []bool{false, true} {
			t.Run(name+" full "+strconv.FormatBool(full), func(t *testing.T) {
				t.Parallel()

				a := newAbsence(t, 0, func(remote *moveScenarioRemote) { remote.addFile(t, "item-old", "root", "old", "OLD") })
				a.sync(0, false)
				before := a.remote.clone()
				a.write(name, "NEW")
				a.sync(aDay, false)
				want := map[string]string{"old": "OLD"}
				want[name] = "NEW"
				a.requireBoth(want)

				a.listed, a.notFound = before, idAt(t, a.remote, name)
				for range 2 {
					left := a.sync(time.Second, full).LeftForNextSync
					a.requireBoth(want)
					assert.Equal(t, full, a.waiting() == 1, "only a full listing lacks it, and status says so")
					assert.Equal(t, full, left == 1, "the run says that it is for a later look")
				}
				a.listed, a.notFound = nil, ""
				assert.Zero(t, a.sync(time.Second, full).LeftForNextSync)
				a.requireBoth(want)
				assert.Zero(t, a.waiting())

				a.remote.removeUnreported(idAt(t, a.remote, name)) // the listing never says so
				a.sync(aDay, true)
				a.sync(aDay, true)
				delete(want, name)
				a.requireBoth(want)
			})
		}
	}
}

// Validates: R-2.4.12, R-2.8.4
//
// The clock was a month ahead when sync wrote a file, and has been set right. What
// is dated in the future is not recent, and neither the delete nor the next full
// check waits until that date comes.
func TestSteps_AClockThatIsSetBackHoldsNothingUp(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 30*aDay, func(*moveScenarioRemote) {})
	a.sync(0, false)
	a.write("n", "N")
	a.sync(aDay, false)
	a.requireBoth(map[string]string{"n": "N"})
	a.remote.removeUnreported(idAt(t, a.remote, "n"))
	a.sync(-30*aDay, false)
	a.requireBoth(map[string]string{})
}

// Validates: R-2.10.5, R-6.8.10
//
// Work failed while the clock was a month ahead, and the clock has been set right.
// It waits as long as after any failure, not until that date comes: for its own
// retry, and for the next trial of a block scope.
func TestRunOnce_AFailureWhileTheClockWasAheadWaitsNoLonger(t *testing.T) {
	t.Parallel()

	for name, failure := range map[string]error{
		"retry": &graph.GraphError{StatusCode: http.StatusBadGateway, Err: graph.ErrServerError},
		"scope": &graph.GraphError{StatusCode: http.StatusServiceUnavailable, RetryAfter: time.Minute, Err: graph.ErrServerError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAbsence(t, 30*aDay, func(*moveScenarioRemote) {})
			a.sync(0, false)
			client := a.client
			create := client.CreateFolderFn
			client.CreateFolderFn = func(context.Context, driveid.ID, string, string) (*graph.Item, error) { return nil, failure }
			require.NoError(t, os.Mkdir(filepath.Join(a.root, "d"), 0o700))
			require.Equal(t, 1, a.sync(0, false).Failed)
			client.CreateFolderFn = create

			require.Equal(t, 1, a.sync(-30*aDay, false).LeftWork().WillRetry, "it waits, from now on")
			assert.Zero(t, a.sync(2*time.Minute, false).LeftWork().WillRetry)
			_, there := a.remote.itemAt("d")
			assert.True(t, there)
		})
	}
}

// Validates: R-2.4.12
//
// What sync writes after the clock was set back is newer than a listing from
// before, but not than the next one.
func TestNoteListing_TheLastListingCountsNotTheLatestDate(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	now := time.Unix(3_000, 0)
	rt.noteListing(now.Add(aDay))
	rt.noteListing(now)
	rt.noteListing(time.Time{})
	assert.Equal(t, now.UnixNano(), rt.remoteBegan)
}

// Validates: R-2.4.12
//
// A folder sync has just moved is not found for a moment. What is known of what is
// in it stands, so that nothing in it has to be read by itself afterwards.
func TestSteps_AFolderNotFoundYetCostsNoReadOfWhatIsInIt(t *testing.T) {
	t.Parallel()

	const folder = "item-late"
	a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
		remote.addFolder(folder, "root", "d")
		for i := range 5 {
			remote.addFile(t, folder+strconv.Itoa(i), folder, strconv.Itoa(i), "in d")
		}
	})
	a.sync(0, false)
	before := a.remote.clone()
	moveHere(t, a.root, "d", "e")
	a.sync(aDay, false)
	a.listed, a.notFound = before, folder
	a.sync(time.Second, true)
	a.listed, a.notFound = nil, ""
	a.reads.Store(0)
	a.sync(time.Second, false)
	assert.LessOrEqual(t, a.reads.Load(), int64(1))
	want := map[string]string{"e": "/"}
	for i := range 5 {
		want["e/"+strconv.Itoa(i)] = "in d"
	}
	a.requireBoth(want)
}

func idAt(t *testing.T, remote *moveScenarioRemote, name string) string {
	t.Helper()
	item, there := remote.itemAt(name)
	require.True(t, there)

	return item.ID
}

// Validates: R-2.4.12
//
// The delete OneDrive reports is no silence of a listing: it is believed, also
// right after sync wrote the file.
func TestSteps_ADeleteOneDriveReportsIsBelievedAtOnce(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(remote *moveScenarioRemote) { remote.addFolder("item-d", "root", "d") })
	a.sync(0, false)
	a.write("d/a", "A")
	a.write("b", "B")
	a.sync(time.Second, false)
	a.requireBoth(map[string]string{"d": "/", "d/a": "A", "b": "B"})
	a.remote.deleteRemotely("item-d")
	a.remote.deleteRemotely(idAt(t, a.remote, "b"))
	a.sync(time.Second, false)
	a.requireBoth(map[string]string{})
}

// Validates: R-2.17.2, R-2.17.13
//
// A folder sync knows was moved on OneDrive to where a new one was made here, and
// the listing is behind. The answer to the create is the folder that is there. It
// stays the item it is, and the next look brings the two together.
func TestSteps_ACreateThatIsAnsweredWithAnotherItemMakesNone(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
		remote.addFolder("item-e", "root", "e")
		remote.addFolder("item-f", "root", "f")
	})
	a.sync(0, false)
	a.listed = a.remote.clone()
	moveHere(t, a.root, "e", "D")
	require.NoError(t, os.Mkdir(filepath.Join(a.root, "D", "d"), 0o700))
	a.remote.moveAt(t, "f", "e/d")
	assert.Zero(t, a.sync(aDay, false).Failed)
	var holders int
	require.NoError(t, syncstoretest.RawDB(t, a.eng.store).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM items WHERE r_id = 'item-f'`).Scan(&holders))
	assert.Equal(t, 1, holders)
	a.listed = nil
	for range 3 {
		a.sync(aDay, false)
	}
	a.requireBoth(map[string]string{"D": "/", "D/d": "/"})
	assert.Equal(t, "item-f", idAt(t, a.remote, "D/d"))
}

// Validates: R-2.17.2
//
// Delta tells of a deleted folder and never of what had been moved into it. The
// folder was never synced here, so only a full listing shows what went with it.
func TestSteps_WhatMovedIntoAFolderThatWasDeletedGoesSoon(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(remote *moveScenarioRemote) { remote.addFile(t, "item-a", "root", "a", "A") })
	a.sync(0, false)
	a.remote.addFolder("item-d", "root", "D")
	a.remote.moveAt(t, "a", "D/b")
	a.remote.deleteRemotely("item-d")
	a.sync(time.Hour, false)
	a.sync(syncdomain.FullRefreshAfterFolderDeleteDelay, false)
	a.requireBoth(map[string]string{})
}

// Validates: R-6.2.5
//
// An answer that OneDrive is empty deletes nothing here.
func TestSteps_AnEmptyListingDeletesNothing(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(remote *moveScenarioRemote) { remote.addFile(t, "item-a", "root", "a", "A") })
	a.sync(0, false)
	a.listed = newEvidenceRemote()
	a.listed.changeSeq = 1000
	for range 2 {
		a.sync(aDay, true)
		a.requireBoth(map[string]string{"a": "A"})
	}
}

// Validates: R-5.6.15, R-2.12.9
//
// Two tries to make one file: the first made it and lost it to somebody else's
// delete, the second made it anew and never heard of it. The empty file is
// sync's own, though the note names the first one, whether the listing shows it
// already or not.
func TestSteps_AFileMadeTwiceAndNeverHeardOfIsSyncsOwn(t *testing.T) {
	t.Parallel()

	for name, late := range map[string]bool{"listed": false, "not listed yet": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAbsence(t, 0, func(*moveScenarioRemote) {})
			a.sync(0, false)
			tries := func(interrupt, lose bool) {
				a.remote.mu.Lock()
				defer a.remote.mu.Unlock()
				a.remote.interruptCreates, a.remote.loseCreateAnswers = interrupt, lose
			}
			a.write("doc", "my words")
			tries(true, false)
			a.sync(time.Hour, false)
			require.Equal(t, map[string]string{"x": "x", "doc": ""}, a.remote.tree(), "made without its content")

			a.remote.deleteAt(t, "doc")
			if late {
				a.listed = a.remote.clone()
			}
			tries(false, true)
			a.sync(time.Hour, false)
			require.Equal(t, map[string]string{"x": "x", "doc": ""}, a.remote.tree(), "made anew")

			tries(false, false)
			a.sync(time.Hour, false)
			a.listed = nil
			a.sync(time.Hour, false)
			a.requireBoth(map[string]string{"doc": "my words"})
		})
	}
}

// Validates: R-5.6.15, R-2.8.4
//
// A look that found an item by its name has read it: it does not ask for it by
// its ID too. With both, a second answer that failed was laid over the first in
// one run and under it in the next, so what sync did was chance (chaos seed 30).
func TestSteps_WhatWasFoundByNameIsNotAskedForByID(t *testing.T) {
	t.Parallel()

	a := newAbsence(t, 0, func(*moveScenarioRemote) {})
	a.sync(0, false)
	a.write("doc", "my words")
	loseCreateAnswers(a.remote, true)
	a.sync(0, false)
	loseCreateAnswers(a.remote, false)
	made, ok := a.remote.itemAt("doc")
	require.True(t, ok, "made, and never heard of")
	a.remote.mu.Lock()
	a.remote.setContent(t, made.ID, "their words")
	a.remote.mu.Unlock()

	getItem, byID := a.client.GetItemFn, 0
	a.client.GetItemFn = func(ctx context.Context, drive driveid.ID, itemID string) (*graph.Item, error) {
		if itemID == made.ID {
			byID++
		}

		return getItem(ctx, drive, itemID)
	}
	a.sync(0, false)

	assert.Equal(t, 1, byID, "by the download before it begins, not by the look")
	assert.Equal(t, "their words", a.remote.tree()["doc"])
	assert.ElementsMatch(t, []string{"x", "their words", "my words"}, slices.Collect(maps.Values(harnessLocalTree(t, a.root))),
		"both files are kept, in this pass")
}

// Validates: R-2.4.12, R-2.8.4
//
// A poll of a running watch is dated by the clock that dates what sync does, or
// what sync did by a clock ahead of the poll's stays newer than every listing.
//
//stress:repeat
func TestWatch_APollIsDatedByTheRunsClock(t *testing.T) {
	t.Parallel()

	for name, client := range map[string]*syncfixture.EngineMockClient{
		"a poll": {},
		"a rescan in a poll's place": {DeltaFn: func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
			if token != "" {
				return nil, graph.ErrGone
			}

			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveid.New(syncfixture.EngineTestDriveID)},
			}, "fresh"), nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			clock := syncfixture.NewManualClock(time.Now().Add(30 * aDay))
			eng, _ := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) { in.hooks.clock = clock })
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, nil, "saved", eng.driveID))

			ctx, cancel := context.WithCancel(t.Context())
			batches, errs := make(chan syncobserve.RemoteObservationBatch), make(chan error, 1)
			rt.startPrimaryRootWatch(ctx, batches, errs, time.Hour)
			batch := synctest.ReceiveWithin(t, batches, "the first poll")
			assert.Equal(t, clock.Now(), batch.PollStartedAt)
			cancel()
			require.NoError(t, synctest.ReceiveWithin(t, errs, "the observer to end"))
		})
	}
}

// Validates: R-2.4.12
//
// OneDrive is asked once about each item its full listing lacks, and once about a
// missing folder, whatever was in it.
func TestSteps_AMissingItemCostsOneRead(t *testing.T) {
	t.Parallel()

	const files = 5
	a := newAbsence(t, 0, func(remote *moveScenarioRemote) {
		remote.addFolder("item-d", "root", "d")
		for i := range files {
			n := strconv.Itoa(i)
			remote.addFile(t, "item-top"+n, "root", n, "top")
			remote.addFile(t, "item-in"+n, "item-d", n, "in d")
		}
	})
	a.sync(0, false)
	a.remote.deleteRemotely("item-d")
	for i := range files {
		a.remote.deleteRemotely("item-top" + strconv.Itoa(i))
	}
	a.reads.Store(0)
	a.sync(aDay, true)
	assert.Equal(t, int64(files+1), a.reads.Load())
	a.requireBoth(map[string]string{})
}
