package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func activeShortcutRootForTest(binding, name string, identity *synctree.FileIdentity) syncshortcut.ShortcutRootRecord {
	return syncshortcut.ShortcutRootRecord{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     binding,
		RelativeLocalPath: name,
		LocalAlias:        name,
		RemoteDriveID:     driveid.New("drive-" + binding),
		RemoteItemID:      "target-" + binding,
		RemoteIsFolder:    true,
		State:             syncshortcut.ShortcutRootStateActive,
		ProtectedPaths:    []string{name},
		LocalRootIdentity: identity,
	}
}

// commitNewShortcutForTest records a shortcut as an observation of the
// watch's loop does.
func commitNewShortcutForTest(ctx context.Context, eng *testEngine, binding, name string) error {
	_, err := eng.baseline.ApplyShortcutTopology(ctx, syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{{
			BindingItemID: binding, RelativeLocalPath: name, LocalAlias: name,
			RemoteDriveID: "drive-" + binding, RemoteItemID: "target-" + binding, RemoteIsFolder: true,
		}},
	})

	return err
}

// The orchestrator's acknowledgement reconciles the shortcut roots on its own
// goroutine, and one of them may need a request to OneDrive. A shortcut the
// watch's loop records meanwhile stays recorded, as does a change it makes to
// the very root being reconciled.
//
// Validates: R-2.4.8
func TestEngine_AShortcutRecordedDuringAReconciliationIsKept(t *testing.T) {
	t.Parallel()

	var eng *testEngine
	mock := &syncfixture.EngineMockClient{
		DeleteItemFn: func(ctx context.Context, _ driveid.ID, _ string) error {
			return commitNewShortcutForTest(ctx, eng, "new", "New")
		},
	}
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), withTestShortcutNamespace)
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Gone"), 0o700))
	identity, err := eng.syncTree.IdentityNoFollow("Gone")
	require.NoError(t, err)
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{
		activeShortcutRootForTest("gone", "Gone", &identity),
	}))
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "Gone")))

	changed, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())

	require.NoError(t, err)
	assert.True(t, changed)
	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 2)
	assert.Equal(t, "gone", roots[0].BindingItemID)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedChildCleanupPending, roots[0].State)
	assert.Equal(t, "new", roots[1].BindingItemID)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[1].State)
}

// A stop between the delete on OneDrive and its record leaves the record as it
// was; the next pass asks again, is told the shortcut is gone, and cleans up.
//
// Validates: R-2.4.8
func TestEngine_AnAliasDeleteThatWasNotRecordedIsFinishedNextTime(t *testing.T) {
	t.Parallel()

	mock := &syncfixture.EngineMockClient{
		DeleteItemFn: func(context.Context, driveid.ID, string) error { return graph.ErrNotFound },
	}
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), withTestShortcutNamespace)
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Gone"), 0o700))
	identity, err := eng.syncTree.IdentityNoFollow("Gone")
	require.NoError(t, err)
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{
		activeShortcutRootForTest("gone", "Gone", &identity),
	}))
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "Gone")))

	changed, err := eng.shortcutRoots().reconcileShortcutRootLocalState(t.Context())

	require.NoError(t, err)
	assert.True(t, changed)
	roots, err := eng.baseline.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	assertSharedFolderAwaitsCleanup(t, eng, roots)
}

// Two goroutines publish the child work. The one that read it first may hand
// it over last; the orchestrator still ends with what the store holds.
//
// Validates: R-2.4.8
func TestEngine_TheLastPublishedChildWorkIsTheStoredOne(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), withTestShortcutNamespace)
	var runs [][]string
	receive := func(snapshot syncshortcut.ShortcutChildWorkSnapshot) {
		var names []string
		for i := range snapshot.RunCommands {
			names = append(names, filepath.Base(snapshot.RunCommands[i].Engine.LocalRoot))
		}
		runs = append(runs, names)
	}
	raced := false
	eng.shortcutChildWorkSink = func(ctx context.Context, snapshot syncshortcut.ShortcutChildWorkSnapshot) error {
		if !raced {
			raced = true
			require.NoError(t, commitNewShortcutForTest(ctx, eng, "new", "New"))
			_, err := eng.shortcutRoots().reconcileShortcutRootLocalState(ctx)
			require.NoError(t, err)
			_, err = eng.shortcutRoots().publishChildWork(ctx)
			require.NoError(t, err)
		}
		receive(snapshot)

		return nil
	}
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Old"), 0o700))
	identity, err := eng.syncTree.IdentityNoFollow("Old")
	require.NoError(t, err)
	require.NoError(t, eng.baseline.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{
		activeShortcutRootForTest("old", "Old", &identity),
	}))

	_, err = eng.shortcutRoots().publishChildWork(t.Context())
	require.NoError(t, err)

	require.NotEmpty(t, runs)
	assert.ElementsMatch(t, []string{"Old", "New"}, runs[len(runs)-1], "every publication in order: %v", runs)
}
