package sync

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// OneDrive holds a name in its decomposed form. An item is remembered under one
// name, whether a listing or a read of the item itself last told of it.
//
// Validates: R-2.13.1
func TestRunOnce_ADecomposedNameIsOneNameHoweverItIsRead(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-dir", "root", "b")
	remote.addFile(t, "item-e", "item-dir", "e\u0301", "E")
	client := remote.client(t)
	list, lacks := client.DeltaFn, false
	client.DeltaFn = func(ctx context.Context, d driveid.ID, token string) (*graph.DeltaPage, error) {
		page, err := list(ctx, d, token)
		if page != nil && lacks {
			page.Items = slices.DeleteFunc(slices.Clone(page.Items), func(i graph.Item) bool { return i.ID == "item-e" })
		}

		return page, err
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	lacks = true
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	assertStoreIntegrity(t, eng)
	assert.Equal(t, map[string]string{"b": syncfixture.ModelFolderSentinel, "b/\u00e9": "E"}, harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}
