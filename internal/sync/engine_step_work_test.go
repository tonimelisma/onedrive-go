package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// openNewItem is the work of a decision to make one item here that OneDrive
// has.
func openNewItem(t *testing.T, itemType syncdomain.ItemType) *stepWork {
	t.Helper()

	look := &syncdecide.Look{}
	look[syncdecide.OneDrive].Entries = []syncdecide.Entry{{
		Ref: "item-new", Name: "new.txt", Type: itemType, Facts: syncdecide.Facts{ID: "item-new", Hash: "h", Size: 1},
	}}
	seen, _, err := syncdecide.Recognize(syncdecide.Known{NextKey: 1}, look)
	require.NoError(t, err)
	decision, err := syncdecide.Decide(seen, &syncdecide.Policy{})
	require.NoError(t, err)
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)

	return newStepWork(syncdecide.OpenWork(decision, syncdomain.SyncBidirectional), testEngineFlow(t, eng), nil)
}

// Validates: R-6.2.16
func TestForecast_RefusesAnItemOfAnUnknownType(t *testing.T) {
	t.Parallel()

	for itemType, wants := range map[syncdomain.ItemType]error{
		syncdomain.ItemTypeFile: nil, syncdomain.ItemTypeFolder: nil, syncdomain.ItemType(99): errUnknownStep,
	} {
		err := openNewItem(t, itemType).forecast(func(*syncexec.StepWork) {})
		require.ErrorIs(t, err, wants, "%s", itemType)
		if wants != nil {
			require.ErrorContains(t, err, "new.txt")
		}
	}
}

// Validates: R-6.2.16
func TestCheckStep_RefusesWhatNoOperationCarriesOut(t *testing.T) {
	t.Parallel()

	steps := openNewItem(t, syncdomain.ItemTypeFile)
	for name, step := range map[string]syncdecide.Step{
		"an unknown kind":            {Item: 1, Kind: "copy", Side: syncdecide.Here},
		"an unknown side":            {Item: 1, Kind: syncdecide.Make, Side: 7},
		"a folder with file content": {Item: 1, Kind: syncdecide.Write, Side: syncdecide.Here, Type: syncdomain.ItemTypeFolder},
	} {
		err := steps.checkStep(&step)
		require.ErrorIs(t, err, errUnknownStep, name)
		require.ErrorContains(t, err, "new.txt", name)
	}
	for _, kind := range []syncdecide.StepKind{syncdecide.Make, syncdecide.Move, syncdecide.SetAside, syncdecide.Write, syncdecide.Delete} {
		for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
			require.NoError(t, steps.checkStep(&syncdecide.Step{Item: 1, Kind: kind, Side: side}), "%s on %d", kind, side)
		}
	}
}

// A folder is named to OneDrive by its ID there, the synced folder itself by
// the drive root's alias or the shared folder's ID. One that OneDrive does not
// have gives nothing, and the executor sends nothing into it.
//
// Validates: R-2.8.10
func TestStepWork_AFolderIsNamedByOneDrivesID(t *testing.T) {
	t.Parallel()

	steps := openNewItem(t, syncdomain.ItemTypeFolder)
	assert.Equal(t, "item-new", steps.folderID(1))
	assert.Empty(t, steps.folderID(99))
	assert.Equal(t, syncexec.GraphRootID, steps.folderID(syncdecide.Root))
	steps.flow.cfg.remoteRootItemID = "shared"
	assert.Equal(t, "shared", steps.folderID(syncdecide.Root))
}
