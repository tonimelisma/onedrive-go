package sync

import (
	"context"
	"os"
	slashpath "path"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.10, R-2.17.13
//
// Every past planner bug on the decision by item, with the real scan, store
// and executor. Its end is the promised one or the listed one of a rule of
// that decision; where a crash lost a record, the sync really dies after each
// change it makes here.
func TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice(t *testing.T) {
	TestSyncHistories_EndAsTheirFixesPromised(t)
}

// Validates: R-2.8.7
//
// A watch whose last look lacks what OneDrive did not answer looks again by
// itself: with nothing more changing on either side, no event would ask for it.
func TestByItem_AWatchLooksAgainAtWhatOneDriveDidNotAnswer(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, _ := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)

	install := func(unread bool) {
		plan := &runtimePlan{builtCurrentPlan: builtCurrentPlan{Plan: &syncdomain.ActionPlan{}, Unread: unread}}
		_, _, err := rt.startRuntimeStage(t.Context(), plan, bl)
		require.NoError(t, err)
	}
	install(true)
	require.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "not at once")
	clock.Advance(time.Minute)
	assert.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "a new plan is asked for")

	install(true)
	install(false)
	clock.Advance(time.Hour)
	assert.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "a look that has everything asks for none")
}

// Validates: R-2.17.10
//
// The folder q was replaced with a file here while OneDrive edited a file in
// it, so q lives and the other file in it goes. That one was named by its
// place in a folder this side no longer has, which came out as the path of an
// other file beside q: the delete was refused on every pass (chaos seed 5069).
func TestByItem_ADeleteInAFolderThisSideLostNamesItsOwnPath(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-q", "root", "q")
	remote.addFile(t, "item-gone", "item-q", "a.txt", "gone\n")
	remote.addFile(t, "item-c", "item-q", "c.txt", "c\n")
	remote.addFile(t, "item-a", "root", "a.txt", "beside\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "q")))
	syncfixture.WriteLocalFile(t, syncRoot, "q", "a file now\n")
	remote.setContent(t, "item-c", "edited online\n")

	report := runScenarioPass(t, eng)

	assert.Zero(t, report.Superseded)
	assert.Equal(t, []string{"item-gone"}, remote.deletes)
	assert.Subset(t, modelContents(remote.tree()), []string{"a file now\n", "edited online\n", "beside\n"})
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
}

// pendingCreateAt is what sync remembers of a create on OneDrive at path that
// it did not see end.
func pendingCreateAt(
	ctx context.Context, store *syncstore.SyncStore, path string,
) (pending syncdomain.PendingCreate, found bool, err error) {
	if !store.ByItem() {
		return store.PendingCreateAt(ctx, path)
	}
	pending.ItemID, found, err = store.CreateNotedForTest(ctx, slashpath.Base(path))

	return pending, found, err
}

// recordCreate leaves the record of a create on OneDrive that a run did not
// see end, with the item's ID when its answer came. The file was here then.
func recordCreate(ctx context.Context, store *syncstore.SyncStore, pending *syncdomain.PendingCreate) error {
	switch {
	case store.ByItem():
		return store.SeedCreateForTest(ctx, pending)
	case pending.ItemID == "":
		return store.RecordPendingCreateIntent(ctx, pending)
	default:
		return store.RecordPendingCreate(ctx, pending)
	}
}
