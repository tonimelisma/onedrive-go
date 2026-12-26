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

	ignore := func(*syncexec.StepWork) {}
	require.NoError(t, openNewItem(t, syncdomain.ItemTypeFile).forecast(ignore))
	require.NoError(t, openNewItem(t, syncdomain.ItemTypeFolder).forecast(ignore))
	require.EqualError(t, openNewItem(t, syncdomain.ItemType(99)).forecast(ignore),
		`sync: "new.txt": no operation carries this step out: make here, of a ItemType(99)`)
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
