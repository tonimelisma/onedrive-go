package sync

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.20, R-2.15.4, R-2.4.7, R-2.4.16, R-2.1.2
//
// OneDrive reports a file in a folder it never reported. The folder is read
// itself, and says whether the file is synced; the position in the change list
// moves on whatever comes of it, and nothing already synced is deleted.
func TestRunOnce_AFileInAFolderNobodyReported(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// folder is what OneDrive answers about the folder, with err.
		folder graph.Item
		err    error
		want   map[string]string
		// later says that the folder can be read in the second sync.
		later bool
	}{
		{name: "in a plain folder", folder: graph.Item{IsFolder: true}, want: map[string]string{"new/a.txt": "a\n"}},
		{name: "in the Personal Vault", folder: graph.Item{IsFolder: true, SpecialFolderName: "vault"}},
		{name: "in a package", folder: graph.Item{IsPackage: true}},
		{name: "the folder is gone", err: graph.ErrNotFound},
		{name: "the folder cannot be read", err: graph.ErrServerError},
		{name: "the folder cannot be read at first", err: graph.ErrServerError, later: true, folder: graph.Item{IsFolder: true}, want: map[string]string{"new/a.txt": "a\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			remote := newEvidenceRemote()
			remote.addFile(t, "item-kept", "root", "kept.txt", "kept\n")
			client := remote.client(t)
			eng, root := newTestEngine(t, client)
			runScenarioPass(t, eng)

			remote.addFile(t, "item-a", "item-new", "a.txt", "a\n")
			getItem, failure := client.GetItemFn, tc.err
			client.GetItemFn = func(ctx context.Context, d driveid.ID, id string) (*graph.Item, error) {
				if id != "item-new" {
					return getItem(ctx, d, id)
				}
				if failure != nil {
					return nil, failure
				}
				folder := tc.folder
				folder.ID, folder.Name, folder.ParentID, folder.DriveID = id, "new", "root", d

				return &folder, nil
			}
			before := syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), eng.driveID.String())
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.NotEqual(t, before, syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), eng.driveID.String()))
			if tc.later {
				failure = nil
				runScenarioPass(t, eng)
			}

			want := map[string]string{"kept.txt": "kept\n"}
			for path, content := range tc.want {
				want[path], want[filepath.Dir(path)] = content, ""
			}
			got := harnessLocalTree(t, root)
			assert.Len(t, got, len(want), "%v", got)
			for path := range want {
				assert.Contains(t, got, path)
			}
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.4.20
//
// A window that names neither the drive's root nor a path does not say which
// folder "the root" is: an item in it is read itself.
func TestRunOnce_AWindowWithoutTheDrivesRoot(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	client := remote.client(t)
	delta := client.DeltaFn
	client.DeltaFn = func(ctx context.Context, d driveid.ID, token string) (*graph.DeltaPage, error) {
		page, err := delta(ctx, d, token)
		if err == nil && len(page.Items) > 0 && page.Items[0].IsRoot {
			page.Items = page.Items[1:]
		}

		return page, err
	}
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
	eng, root := newTestEngine(t, client)
	runScenarioPass(t, eng)
	assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
}
