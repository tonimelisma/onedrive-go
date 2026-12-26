package sync

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// A complete enumeration returned the item, but the converter dropped it (it
// now carries a package facet the client does not sync). Seen in the answer is
// not gone: a seen set built from the converted events would read it as "gone
// online" and make a local delete of it.
//
// Validates: R-6.2.2
func TestFullRefresh_ItemTheConverterSkipsIsNotSynthesizedAsDelete(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	modified := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	keepHash := syncfixture.HashContentQuickXor(t, "keep")
	notesHash := syncfixture.HashContentQuickXor(t, "my notes")
	reportAsPackage := false
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, IsFolder: true, DriveID: driveID},
				{
					ID: "item-keep", Name: "keep.txt", ParentID: "root", DriveID: driveID, Size: 4,
					QuickXorHash: keepHash, ETag: "etag-keep", ModifiedAt: modified,
				},
				{
					ID: "item-pkg", Name: "notes.txt", ParentID: "root", DriveID: driveID, Size: 8,
					QuickXorHash: notesHash, IsPackage: reportAsPackage, ETag: "etag-pkg", ModifiedAt: modified,
				},
			}, "token-1"), nil
		},
	}

	eng, syncRoot := newTestEngine(t, mock)
	ctx := t.Context()
	syncfixture.WriteLocalFile(t, syncRoot, "keep.txt", "keep")
	syncfixture.WriteLocalFile(t, syncRoot, "notes.txt", "my notes")
	seedSyncedState(t, eng.store, ctx, []seededItem{
		{
			ItemType: syncdomain.ItemTypeFile, LocalHash: keepHash, RemoteHash: keepHash,
			LocalSize: 4, LocalSizeKnown: true, RemoteSize: 4, RemoteSizeKnown: true, ETag: "etag-keep",
		},
		{
			ItemType: syncdomain.ItemTypeFile, LocalHash: notesHash, RemoteHash: notesHash,
			LocalSize: 8, LocalSizeKnown: true, RemoteSize: 8, RemoteSizeKnown: true, ETag: "etag-pkg",
		},
	}, "")
	_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	reportAsPackage = true
	report, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	assert.Zero(t, report.LocalDeletes, "an enumerated item is not absent")
	data, readErr := os.ReadFile(filepath.Join(syncRoot, "notes.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, readErr)
	assert.Equal(t, "my notes", string(data))
}

// Validates: R-2.4.3, R-2.4.27
//
// A shortcut read directly is not stored among the drive's items:
// the record of its shared folder says where it is. Its deletion then hides no
// other, as that of a folder does.
func TestDirectReader_AShortcutItMeetsIsNotStored(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	client := &syncfixture.EngineMockClient{
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return &graph.Item{
				ID: "link", Name: "Team", ParentID: "root", ParentPathKnown: true, DriveID: driveID,
				RemoteDriveID: "theirs", RemoteItemID: "team", RemoteIsFolder: true, IsFolder: true,
			}, nil
		},
	}
	eng, _ := newTestEngine(t, client)
	flow := testEngineFlow(t, eng)
	reader := directReader{source: eng.remoteSource(&eng.hooks), rootID: "root"}
	read := syncdecide.Read{Ref: "link"}
	entry, err := reader.answer(t.Context(), read)
	require.NoError(t, err)
	require.True(t, entry.Shared)

	_, err = flow.saveLearned(t.Context(), eng.store, map[syncdecide.Read]*syncdecide.Entry{read: entry}, nil)
	require.NoError(t, err)
	did, err := eng.store.CommitObservationWindow(t.Context(), &syncstore.ObservationWindow{
		Items: []syncdomain.ObservedItem{{ItemID: "link", IsDeleted: true}}, DriveID: driveID,
	})
	require.NoError(t, err)
	assert.Equal(t, syncstore.ObservedWindow{}, did)
}

// Validates: R-6.2.2
func TestDirectReader_OnlyProofOfAbsenceSaysThatASharedItemIsGone(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	eng := &Engine{
		driveID:          driveID,
		remoteRootItemID: "mount-root",
		logger:           syncfixture.TestLogger(t),
		itemsClient: &syncfixture.EngineMockClient{
			GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
				switch itemID {
				case "skipped":
					return &graph.Item{ID: itemID, Name: "a.txt", ParentID: "sub", DriveID: driveID}, nil
				case "moved-out":
					return &graph.Item{ID: itemID, Name: "b.txt", ParentID: "elsewhere", DriveID: driveID}, nil
				case "elsewhere":
					return &graph.Item{ID: itemID, Name: "elsewhere", ParentID: "drive-root", IsFolder: true, DriveID: driveID}, nil
				case "drive-root":
					return &graph.Item{ID: itemID, IsRoot: true, IsFolder: true, DriveID: driveID}, nil
				case "no-parent":
					return &graph.Item{ID: itemID, Name: "f.txt", DriveID: driveID}, nil
				case "unresolvable":
					return &graph.Item{ID: itemID, Name: "g.txt", ParentID: "parent-lookup-fails", DriveID: driveID}, nil
				case "parent-lookup-fails":
					return nil, assert.AnError
				case "trashed":
					return &graph.Item{ID: itemID, Name: "c.txt", IsDeleted: true, DriveID: driveID}, nil
				case "unknown":
					return nil, assert.AnError
				default:
					return nil, graph.ErrNotFound
				}
			},
		},
	}
	reader := directReader{source: eng.remoteSource(&eng.hooks), rootID: "mount-root"}
	gone, unknown := []string{}, []string{}
	for _, id := range []string{"skipped", "moved-out", "trashed", "gone", "unknown", "no-parent", "unresolvable"} {
		entry, err := reader.answer(t.Context(), syncdecide.Read{Ref: id})
		switch {
		case err != nil:
			unknown = append(unknown, id)
		case entry == nil:
			gone = append(gone, id)
		}
	}
	assert.Equal(t, []string{"moved-out", "trashed", "gone"}, gone,
		"only a 404, a deleted facet, or a provable move out of the mount is proof of absence")
	assert.Equal(t, []string{"unknown", "no-parent"}, unknown)
}

// Validates: R-6.2.2, R-2.4.16
func TestValidateMountRootListingParents_ChildUnderUnlistedFolderAbortsListing(t *testing.T) {
	t.Parallel()

	ok := []graph.Item{
		{ID: "sub", Name: "sub", ParentID: "mount-root", IsFolder: true},
		{ID: "a", Name: "a.txt", ParentID: "sub"},
		{ID: "nb", Name: "Notes", ParentID: "mount-root", IsPackage: true},
		{ID: "one", Name: "a.one", ParentID: "nb"},
	}
	require.NoError(t, validateMountRootListingParents(ok, "mount-root"), "a notebook holds items and has no folder facet")

	bad := append(append([]graph.Item(nil), ok...), graph.Item{ID: "x", Name: "x.txt", ParentID: "some-other-folder"})
	err := validateMountRootListingParents(bad, "mount-root")
	require.ErrorIs(t, err, syncdomain.ErrRemoteObservationIncomplete)
}

// omittedTarget is the shared folder that the omitted shortcut led to.
const omittedTarget = "target-1"

// omittedShortcut is what OneDrive answers for a shortcut that a listing omitted, and what
// follows.
type omittedShortcut struct {
	name       string
	live       func(itemID string) (*graph.Item, error)
	listed     []graph.Item
	listingErr error
	state      syncshortcut.ShortcutRootState
	online     syncshortcut.Place // where the record has it then, Docs at the top by default
	undecided  bool
}

func omittedShortcuts() []omittedShortcut {
	return []omittedShortcut{
		{
			name: "still a live shortcut to the same folder",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Docs", RemoteDriveID: "drive-1", RemoteItemID: omittedTarget, RemoteIsFolder: true}, nil
			},
			state: syncshortcut.ShortcutRootStateActive,
		},
		{
			name: "there, with no word of the folder it leads to",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Docs"}, nil
			},
			state: syncshortcut.ShortcutRootStateActive,
		},
		{
			name:  "gone",
			live:  func(string) (*graph.Item, error) { return nil, graph.ErrNotFound },
			state: syncshortcut.ShortcutRootStateRemovedFinalDrain,
		},
		{
			name: "now points at another folder",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Docs", RemoteDriveID: "drive-1", RemoteItemID: "target-2", RemoteIsFolder: true}, nil
			},
			state: syncshortcut.ShortcutRootStateRemovedFinalDrain,
		},
		{
			name:      "lookup failed",
			live:      func(string) (*graph.Item, error) { return nil, assert.AnError },
			state:     syncshortcut.ShortcutRootStateActive,
			undecided: true,
		},
		{
			name: "found by its ID in another folder and under another name",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Papers", ParentID: "folder-2"}, nil
			},
			state:  syncshortcut.ShortcutRootStateActive,
			online: syncshortcut.Place{ParentItemID: "folder-2", Name: "Papers"},
		},
		{
			name: "found by its ID at the top",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Docs", ParentID: "root-item"}, nil
			},
			state: syncshortcut.ShortcutRootStateActive,
		},
		{
			name: "found by its ID, and the root folder cannot be looked up",
			live: func(itemID string) (*graph.Item, error) {
				return &graph.Item{ID: itemID, Name: "Docs", ParentID: "no-root"}, nil
			},
			state:     syncshortcut.ShortcutRootStateActive,
			undecided: true,
		},
		{
			name:   "in its folder under another name",
			live:   func(string) (*graph.Item, error) { return nil, assert.AnError },
			listed: []graph.Item{{ID: "binding-1", Name: "Papers"}},
			state:  syncshortcut.ShortcutRootStateActive,
			online: syncshortcut.Place{Name: "Papers"},
		},
		{
			name:   "not found by its ID, but in its folder",
			live:   func(string) (*graph.Item, error) { return nil, graph.ErrNotFound },
			listed: []graph.Item{{ID: "binding-1", Name: "Docs", RemoteDriveID: "drive-1", RemoteItemID: omittedTarget}},
			state:  syncshortcut.ShortcutRootStateActive,
		},
		{
			name:       "not found by its ID, and its folder cannot be listed",
			live:       func(string) (*graph.Item, error) { return nil, graph.ErrNotFound },
			listingErr: assert.AnError,
			state:      syncshortcut.ShortcutRootStateActive,
			undecided:  true,
		},
		{
			name:       "not found by its ID, and its folder is gone",
			live:       func(string) (*graph.Item, error) { return nil, graph.ErrNotFound },
			listingErr: graph.ErrNotFound,
			state:      syncshortcut.ShortcutRootStateRemovedFinalDrain,
		},
	}
}

// Validates: R-2.4.3, R-6.2.2
func TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive(t *testing.T) {
	t.Parallel()

	for _, tc := range omittedShortcuts() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					if itemID == syncexec.GraphRootID {
						if live, err := tc.live("binding-1"); err == nil && live.ParentID == "no-root" {
							return nil, assert.AnError
						}

						return &graph.Item{ID: "root-item", IsRoot: true}, nil
					}

					return tc.live(itemID)
				},
				ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return tc.listed, tc.listingErr },
			})
			record := sharedFolderAt("binding-1", "Docs", &synctree.RootIdentity{Device: 7, Inode: 9})
			record.RemoteDriveID, record.RemoteItemID = driveid.New("drive-1"), omittedTarget
			recordSharedFolders(t, eng, record)

			// A complete enumeration that omitted the placeholder.
			topology := syncshortcut.ShortcutTopologyBatch{NamespaceID: syncfixture.ShortcutNamespaceTestID, Kind: syncshortcut.ShortcutTopologyObservationComplete}
			undecided, err := eng.shortcutRoots().confirmUnreportedShortcuts(t.Context(), &topology, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.undecided, undecided)
			_, err = eng.store.ApplyShortcutTopology(t.Context(), &topology)
			require.NoError(t, err)

			roots, err := eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			first := slices.IndexFunc(roots, func(root syncshortcut.ShortcutRootRecord) bool { return root.RemoteItemID == omittedTarget })
			require.GreaterOrEqual(t, first, 0)
			assert.Equal(t, tc.state, roots[first].State)
			assert.Equal(t, cmp.Or(tc.online, syncshortcut.Place{Name: "Docs"}), roots[first].Online)
		})
	}
}

// Validates: R-2.4.8, R-2.8.4
//
// The saved position never tells again of a shortcut that a full check lacked and
// could not ask about, so the next full check comes soon, later each time that
// OneDrive does not answer, and at its usual time once it does.
func TestFullRefresh_AShortcutNobodyCouldAskAboutBringsTheNextOneForward(t *testing.T) {
	t.Parallel()

	answers := false
	eng, _ := newSharedFolderEngine(t, &syncfixture.EngineMockClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			if itemID == syncexec.GraphRootID {
				return &graph.Item{ID: "root", IsRoot: true}, nil
			}
			if !answers {
				return nil, graph.ErrServerError
			}

			return nil, graph.ErrNotFound
		},
		ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
	})
	clock := newModelClock(1)
	eng.hooks.clock = clock
	recordSharedFolders(t, eng, sharedFolderAt("binding-1", "Docs", nil))
	dueIn := func() time.Duration {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
		require.NoError(t, err)
		state, err := eng.store.ReadObservationState(t.Context())
		require.NoError(t, err)

		return time.Unix(0, state.NextFullRemoteRefreshAt).Sub(clock.Now()).Round(time.Minute)
	}

	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		require.Equal(t, want, dueIn())
	}
	answers = true
	require.Equal(t, syncdomain.FullRemoteRefreshInterval, dueIn())
}

// Validates: R-6.2.2
func TestFullRefresh_AnItemTheListingOmitsIsNotDeleted(t *testing.T) {
	t.Parallel()

	const fileID = "item-a"
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFile(t, fileID, "root", "a.txt", "alpha\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	// A complete enumeration that transiently omits a.txt, which GetItem
	// still returns.
	remote.mu.Lock()
	omitted := remote.items[fileID]
	delete(remote.items, fileID)
	remote.mu.Unlock()
	client := remote.client(t)
	baseGetItem := client.GetItemFn
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		if itemID == fileID {
			copied := *omitted
			return &copied, nil
		}
		return baseGetItem(ctx, driveID, itemID)
	}
	eng.fetcher = client
	eng.itemsClient = client

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(syncRoot, "a.txt"), "an item a live lookup still finds is not deleted")
}

// Validates: R-2.15.3, R-6.2.2
//
// A full rescan lacks an item, and the lookup that would say whether it is gone
// fails. The item stays, as absence is not proof, and the saved position never
// reports it again. The next pass asks about it once more, and needs no second
// rescan for that.
func TestFullRefresh_AnItemNobodyCouldAskAboutIsAskedAboutInTheNextPass(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	const fileID = "item-a"
	remote.addFile(t, fileID, "root", "a.txt", "file\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n") // an emptied side would be held
	client := remote.client(t)
	getItem := client.GetItemFn
	failLookup := false
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		if failLookup && itemID == fileID {
			return nil, &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError}
		}
		return getItem(ctx, driveID, itemID)
	}
	h := newSyncHarnessWithClient(t, remote, client)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.deleteAt(t, "a.txt")
	failLookup = true
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)
	requireScenarioLocalFile(t, h.syncRoot, "a.txt", "file\n")
	rescans := remote.fullDeltaCount()

	failLookup = false
	runScenarioPass(t, h.eng)
	assert.NoFileExists(t, filepath.Join(h.syncRoot, "a.txt"))
	assert.Equal(t, rescans, remote.fullDeltaCount(), "asking needs no rescan")
	assertSyncInvariants(t, h)
}
