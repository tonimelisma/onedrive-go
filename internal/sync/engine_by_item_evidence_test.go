package sync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func newEvidenceRemote() *moveScenarioRemote {
	return newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
}

// Validates: R-2.12.9, R-2.3.1
//
// A move here was cut between giving the file its new name and taking the old
// one away, and then both sides edited the file.
func TestByItem_AHalfDoneMoveOfAFileBothSidesEditedKeepsBoth(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-a", "root", "a", "a\n")
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	remote.moveAt(t, "a", "b")
	require.NoError(t, eng.baseline.NoteStep(t.Context(), &syncdecide.Step{
		Kind: syncdecide.Move, Item: 1, Side: syncdecide.Here, To: syncdecide.Place{Name: "b"},
	}, &syncdecide.Facts{}, 1))
	require.NoError(t, os.Link(filepath.Join(root, "a"), filepath.Join(root, "b")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a"), []byte("mine is longer\n"), 0o600), "in place")
	remote.setContent(t, "item-a", "theirs\n")

	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
	contents := modelContents(remote.tree())
	assert.Subset(t, contents, []string{"theirs\n", "mine is longer\n"})
}

// Validates: R-6.2.5
//
// Deletes the user confirmed do not count towards the hold of the next one.
func TestByItem_ConfirmedDeletesDoNotCountAgainstTheNext(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFolder("item-d", "root", "d")
	for i := range 120 {
		remote.addFile(t, fmt.Sprintf("item-%d", i), "item-d", fmt.Sprintf("f%d", i), fmt.Sprintf("content %d\n", i))
	}
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	for i := range 100 {
		require.NoError(t, os.Remove(filepath.Join(root, "d", fmt.Sprintf("f%d", i))))
	}
	held, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 100, held.HeldRemoteDeletes)
	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	require.NoError(t, err)
	require.Len(t, remote.deletes, 100)

	require.NoError(t, os.Remove(filepath.Join(root, "d", "f110")))
	report := runScenarioPass(t, eng)
	assert.Zero(t, report.HeldRemoteDeletes)
	assert.Len(t, remote.deletes, 101)
}

// Validates: R-2.1, R-2.5.8
//
// Both sides had the files before the first sync, so what is missing after it
// was deleted by the user.
func TestByItem_TheFirstDeleteAfterAFirstSyncOverAnExistingTreeRuns(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "item-d", "a", "a\n")
	remote.addFile(t, "item-b", "item-d", "b", "b\n")
	eng, root := newTestEngine(t, remote.client(t))
	syncfixture.WriteLocalFile(t, root, "d/a", "a\n")
	syncfixture.WriteLocalFile(t, root, "d/b", "b\n")
	runScenarioPass(t, eng)
	require.NoError(t, os.Remove(filepath.Join(root, "d", "a")))
	runScenarioPass(t, eng)
	assert.NoFileExists(t, filepath.Join(root, "d", "a"))
	assert.Equal(t, []string{"item-a"}, remote.deletes)
}

// Validates: R-2.12.9
//
// A file of the user's whose name is made as sync's temporary ones are.
func TestByItem_AUsersFileNamedLikeATemporaryOneKeepsItsName(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	eng, root := newTestEngine(t, remote.client(t))
	syncfixture.WriteLocalFile(t, root, ".swap-1-notes.txt", "mine\n")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	want := map[string]string{".swap-1-notes.txt": "mine\n"}
	assert.Equal(t, want, harnessLocalTree(t, root))
	assert.Equal(t, want, remote.tree())
}

// Validates: R-2.17.1, R-2.4.20
//
// Deleted here; on OneDrive deleted too and made anew with the same content.
// Nobody deleted the new item.
func TestByItem_AnItemMadeAnewOnOneDriveIsNotTheOneDeletedHere(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-a", "root", "a.txt", "same\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
	remote.deleteAt(t, "a.txt")
	remote.addFile(t, "item-anew", "root", "a.txt", "same\n")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Empty(t, remote.deletes)
	assert.FileExists(t, filepath.Join(root, "a.txt"))
}

// Validates: R-2.17.1
//
// A move the delete had not seen survives it (ADR 0002).
func TestByItem_AFileMovedHereAndDeletedOnOneDriveIsKept(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	eng, root := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.NoError(t, os.Rename(filepath.Join(root, "a.txt"), filepath.Join(root, "d", "a.txt")))
	remote.deleteAt(t, "a.txt")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Contains(t, harnessLocalTree(t, root), "d/a.txt")
	assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
}

// Validates: R-2.8.7, R-2.4.20
//
// What sync wrote is known, so a watch does not ask OneDrive about it again
// at every later change.
func TestByItem_AWatchDoesNotAskAboutEverythingItWrote(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	client := remote.client(t)
	var reads atomic.Int64
	get := client.GetItemFn
	client.GetItemFn = func(ctx context.Context, d driveid.ID, id string) (*graph.Item, error) {
		reads.Add(1)

		return get(ctx, d, id)
	}
	eng, root := newTestEngine(t, client)
	stop, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, WatchOptions{
		PollInterval: 100 * time.Millisecond, Debounce: 5 * time.Millisecond,
	})
	upTo := func(n int) {
		t.Helper()
		require.Eventually(t, func() bool { return len(remote.tree()) >= n }, synctest.EventWait, 10*time.Millisecond)
	}
	const files = 40
	for i := range files {
		syncfixture.WriteLocalFile(t, root, fmt.Sprintf("f%d", i), fmt.Sprintf("c%d\n", i))
	}
	upTo(files)
	reads.Store(0)
	const rounds = 5
	for round := range rounds {
		syncfixture.WriteLocalFile(t, root, fmt.Sprintf("later%d", round), fmt.Sprintf("later %d\n", round))
		upTo(files + 1 + round)
	}
	stop()
	<-done
	assert.Less(t, reads.Load(), int64(files/2))
}

// Validates: R-3.4.2
//
// The process dies while a removed shared folder is released, with an item in
// one of its folders that only OneDrive has.
func TestByItem_AReleaseCutByACrashEndsInTheNextRun(t *testing.T) {
	t.Parallel()

	remote := newReleaseRemote(t)
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-xa", "item-x", "a.txt", "xa\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	remote.addFile(t, "item-new", "item-x", "new.txt", "new online\n")
	capture := &crashCapture{
		point: syncdomain.CrashPointLocalDeleteDone, srcDir: filepath.Dir(h.syncRoot), dstDir: t.TempDir(), remote: remote,
	}
	h.eng.armCrash(capture.hook)
	runReleaseDrain(t, h.eng)
	require.True(t, capture.captured)
	recovered := capture.reopen(t)
	for range 3 {
		_, err := recovered.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true, ReleaseLocalTree: true})
		require.NoError(t, err)
	}
	assert.Empty(t, releaseRootEntries(t, recovered.syncRoot))
	assert.Empty(t, recovered.remote.deletes)
}

// Validates: R-2.5.9
//
// OneDrive's listing is behind its items. Its first answer to a new store still
// shows a file that was deleted before the store began, and the next shows it
// gone. The file here is the user's and goes up again. Once a listing has shown
// OneDrive as it was after the store began, a missing file was deleted.
func TestByItem_ANewStoreTakesNoDeleteFromBeforeIt(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-a", "root", "a", "a\n")
	remote.addFile(t, "item-b", "root", "b", "b\n")
	remote.addFile(t, "item-c", "root", "c", "c\n")
	eng, root := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	syncfixture.WriteLocalFile(t, root, "a", "a\n")
	syncfixture.WriteLocalFile(t, root, "b", "b\n")
	runScenarioPass(t, eng)
	remote.deleteRemotely("item-a")
	remote.deleteRemotely("item-c") // sync fetched it, so it was there

	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.FileExists(t, filepath.Join(root, "a"))
	assert.Equal(t, "a\n", remote.tree()["a"], "it went up again")
	assert.NoFileExists(t, filepath.Join(root, "c"))

	clock.Advance(time.Hour)
	runScenarioPass(t, eng)
	remote.deleteRemotely("item-b")
	runScenarioPass(t, eng)
	assert.NoFileExists(t, filepath.Join(root, "b"), "now it is known to have been there")
}

// Validates: R-2.5.9
//
// In a watch the polls that bring nothing are what shows that OneDrive still
// has everything.
func TestByItem_APollThatBringsNothingEndsANewStore(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngineWith(t, carryOutByItem)
	rt := testWatchRuntime(t, eng)
	for _, after := range []time.Duration{0, time.Hour} {
		require.NoError(t, rt.handleRemoteObservationBatch(t.Context(), &syncobserve.RemoteObservationBatch{
			PollOnly: true, PollStartedAt: time.Now().Add(after),
		}))
		known, _, err := eng.baseline.ReadLook(t.Context(), &syncstore.LookOptions{})
		require.NoError(t, err)
		assert.Equal(t, after == 0, known.New)
	}
}
