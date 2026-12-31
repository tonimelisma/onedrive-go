package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Everything in the sync folder is gone when a watch hears of a new shortcut. No folder is
// made for it before a plan has judged the deletes, whatever comes first, and none while that
// plan holds them.
//
// Validates: R-6.2.5
func TestLoop_NoSharedFolderGetsAFolderInASyncFolderThatShowsNothing(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	bindTwoSharedFolders(t, eng, syncRoot)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)
	away := t.TempDir()
	for _, name := range []string{"Alpha", "Beta"} {
		require.NoError(t, os.Rename(filepath.Join(syncRoot, name), filepath.Join(away, name)))
	}

	batch := buildPrimaryWatchBatch(nil, "cursor")
	batch.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{
		NamespaceID: eng.shortcutNamespaceID, Kind: syncshortcut.ShortcutTopologyObservationIncremental,
		Facts: saidThere(sharedFolderNamed("new", "New")),
	}
	require.NoError(t, rt.applyPoll(t.Context(), &batch))

	assert.Empty(t, syncfixture.LocalNames(t, syncRoot))
	assert.True(t, planAskedForTest(rt), "a plan is asked for")

	require.NoError(t, rt.finishSettledPlan(t.Context()))

	assert.Empty(t, syncfixture.LocalNames(t, syncRoot), "the plan that has settled was made before everything went")

	require.NoError(t, eng.store.ReplaceHeldDeletes(t.Context(), []syncdomain.HeldDelete{{
		Path: "Alpha", ItemID: "a", ItemType: syncdomain.ItemTypeFolder,
		Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonSideVanished,
	}}))
	require.NoError(t, rt.finishSettledPlan(t.Context()))

	assert.Empty(t, syncfixture.LocalNames(t, syncRoot))
	assert.Equal(t, syncshortcut.WaitsForSyncFolder, sharedFolderRecord(t, eng, "new").StateDetail)

	require.NoError(t, eng.store.ReplaceHeldDeletes(t.Context(), nil))
	for _, name := range []string{"Alpha", "Beta"} {
		require.NoError(t, os.Rename(filepath.Join(away, name), filepath.Join(syncRoot, name)))
	}
	require.NoError(t, rt.finishSettledPlan(t.Context()))

	assert.Equal(t, []string{"Alpha", "Beta", "New"}, syncfixture.LocalNames(t, syncRoot), "once no delete waits")
}
