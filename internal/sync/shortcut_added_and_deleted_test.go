package sync

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Validates: R-2.4.3, R-6.7.1, R-6.7.10
//
// A change list names a shortcut twice when it was changed while the list was read, on
// one page or on two. A deletion names nothing but the ID, so only the earlier report
// tells that it is a shortcut's.
func TestRunOnce_AShortcutThatAChangeListNamesTwice(t *testing.T) {
	t.Parallel()

	there := graph.Item{
		ID: "binding-1", Name: "Team", ParentID: "root", RemoteDriveID: "drive-binding-1", RemoteItemID: "target-binding-1", RemoteIsFolder: true,
	}
	deleted := graph.Item{ID: "binding-1", IsDeleted: true}
	root := graph.Item{ID: "root", IsRoot: true, IsFolder: true}
	for name, tc := range map[string]struct {
		pages [][]graph.Item
		known bool
		isNow bool // on OneDrive, and so here
	}{
		"added and deleted, on two pages":              {pages: [][]graph.Item{{root, there}, {root, deleted}}},
		"added and deleted, on one page":               {pages: [][]graph.Item{{root, there, deleted}}},
		"known, deleted and added again, on two pages": {pages: [][]graph.Item{{root, deleted}, {root, there}}, known: true, isNow: true},
		"known, deleted and added again, on one page":  {pages: [][]graph.Item{{root, deleted, there}}, known: true, isNow: true},
		"known, changed and deleted, on one page":      {pages: [][]graph.Item{{root, there, deleted}}, known: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			isThere := tc.known
			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{
				DeltaFn: func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
					switch {
					case token == "":
						return &graph.DeltaPage{Items: []graph.Item{root}, DeltaLink: "saved"}, nil
					case token == "saved" && len(tc.pages) > 1:
						return &graph.DeltaPage{Items: tc.pages[0], NextLink: "next"}, nil
					default:
						return &graph.DeltaPage{Items: tc.pages[len(tc.pages)-1], DeltaLink: "done"}, nil
					}
				},
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					if itemID == there.ID && isThere {
						return &there, nil
					}

					return nil, graph.ErrNotFound
				},
				ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) {
					if isThere {
						return []graph.Item{there}, nil
					}

					return nil, nil
				},
			})
			if tc.known {
				haveSharedFolder(t, eng, syncRoot, "Team", syncshortcut.ShortcutRootStateActive)
			}
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			isThere = tc.isNow
			_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			switch {
			case tc.isNow:
				assert.Equal(t, syncshortcut.ShortcutRootStateActive, onlyShortcutRoot(t, eng).State)
				assert.DirExists(t, filepath.Join(syncRoot, "Team"))
			case tc.known:
				assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, onlyShortcutRoot(t, eng).State)
			default:
				roots, err := eng.store.ListShortcutRoots(t.Context())
				require.NoError(t, err)
				assert.Empty(t, roots, "nobody syncs a folder whose shortcut is gone")
				assert.NoDirExists(t, filepath.Join(syncRoot, "Team"))
			}
		})
	}
}
