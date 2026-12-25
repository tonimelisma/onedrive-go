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
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// A complete enumeration returned the item, but the converter dropped it (it
// now carries a package facet the client does not sync). Building the full
// refresh's seen set from converted events read that as "gone online" and
// synthesized a local delete.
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
	seedBaseline(t, eng.baseline, ctx, []syncdomain.ActionOutcome{
		{
			Action: syncdomain.ActionDownload, Success: true, Path: "keep.txt", DriveID: driveID, ItemID: "item-keep",
			ItemType: syncdomain.ItemTypeFile, LocalHash: keepHash, RemoteHash: keepHash,
			LocalSize: 4, LocalSizeKnown: true, RemoteSize: 4, RemoteSizeKnown: true, ETag: "etag-keep",
		},
		{
			Action: syncdomain.ActionDownload, Success: true, Path: "notes.txt", DriveID: driveID, ItemID: "item-pkg",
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

// Validates: R-6.2.2
func TestConfirmMountRootOrphans_ListingThatSkippedALiveItemDeletesNothing(t *testing.T) {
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
	listed := []graph.Item{{ID: "sub", Name: "sub", ParentID: "mount-root", IsFolder: true}}
	orphans := []syncdomain.RemoteItem{
		{ObservedItem: syncdomain.ObservedItem{ItemID: "skipped", Path: "sub/a.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "moved-out", Path: "b.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "trashed", Path: "c.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "gone", Path: "d.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "unknown", Path: "e.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "no-parent", Path: "f.txt", IsDeleted: true}},
		{ObservedItem: syncdomain.ObservedItem{ItemID: "unresolvable", Path: "g.txt", IsDeleted: true}},
	}

	confirmed, _ := eng.remoteSource(&eng.hooks).confirmMountRootOrphans(t.Context(), listed, orphans)

	var ids []string
	for i := range confirmed {
		ids = append(ids, confirmed[i].ItemID)
	}
	assert.ElementsMatch(t, []string{"moved-out", "trashed", "gone"}, ids,
		"only a 404, a deleted facet, or a provable move out of the mount is proof of absence")
}

// Validates: R-6.2.2
func TestValidateMountRootListingParents_ChildUnderUnlistedFolderAbortsListing(t *testing.T) {
	t.Parallel()

	ok := []graph.Item{
		{ID: "sub", Name: "sub", ParentID: "mount-root", IsFolder: true},
		{ID: "a", Name: "a.txt", ParentID: "sub"},
	}
	require.NoError(t, validateMountRootListingParents(ok, "mount-root"))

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
			_, err = eng.baseline.ApplyShortcutTopology(t.Context(), &topology)
			require.NoError(t, err)

			roots, err := eng.baseline.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			first := slices.IndexFunc(roots, func(root syncshortcut.ShortcutRootRecord) bool { return root.RemoteItemID == omittedTarget })
			require.GreaterOrEqual(t, first, 0)
			assert.Equal(t, tc.state, roots[first].State)
			assert.Equal(t, cmp.Or(tc.online, syncshortcut.Place{Name: "Docs"}), roots[first].Online)
		})
	}
}

// Validates: R-6.2.2
func TestFullRefresh_OrphanStillLiveOnOneDriveIsNotDeleted(t *testing.T) {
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
// A full rescan whose lookup of a missing item failed keeps the item, as it
// must: absence is not proof. But the rescan also saves a fresh delta
// position, which never reports that item again, so only the next full rescan
// can judge it, and that was a day away: until then a file OneDrive replaced
// by a folder stayed in the remote mirror, the folder was shown as a name
// twin, and its contents were not synced (chaos Graph layer, seed 4).
// An undecided orphan makes the next full rescan due a minute later: the
// lookup usually failed for a moment only.
func TestFullRefresh_UndecidedOrphanPullsTheNextRescanForward(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	const fileID = "item-a"
	remote.addFile(t, fileID, "root", "a.txt", "file\n")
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
	clock := newModelClock(1)
	h.eng.hooks.clock = clock
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.deleteAt(t, "a.txt")
	remote.mkdirAt(t, "a.txt")
	remote.putFileAt(t, "a.txt/inside.txt", "inside\n")
	failLookup = true
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)
	failLookup = false

	clock.advance(syncdomain.UndecidedOrphanRefreshDelay)
	for range 2 {
		runScenarioPass(t, h.eng)
	}

	requireScenarioLocalFile(t, h.syncRoot, "a.txt/inside.txt", "inside\n")
	assertSyncInvariants(t, h)
}

// Validates: R-2.15.3, R-6.2.2
//
// An orphan whose lookup never succeeds must not cost a whole-drive
// enumeration every minute forever: the pulled-forward refresh backs off
// while the orphan stays undecided (doubling from a minute towards the daily
// cadence), and once a refresh decides it the normal cadence returns.
func TestFullRefresh_PermanentlyUndecidedOrphanBacksOff(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	const fileID = "item-a"
	remote.addFile(t, fileID, "root", "a.txt", "file\n")
	// Other content, so the one delete is not an emptied side the
	// delete-safety hold would keep for confirmation.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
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
	clock := newModelClock(1)
	h.eng.hooks.clock = clock
	runScenarioPass(t, h.eng)

	remote.deleteAt(t, "a.txt")
	failLookup = true
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
	require.NoError(t, err)

	// Passes every 16 minutes: refreshes are due 1, 2, 4, 8, 16, 32, 64, 128
	// and 256 minutes apart, so six and a half hours (24 passes) run eight and
	// an hour and a half (6, the -race run, where a pass costs seconds) five;
	// without the backoff, one every pass.
	before := remote.fullDeltaCount()
	passes, minRefreshes, maxRefreshes := 24, 6, 9
	if syncfixture.RaceDetectorEnabled {
		passes, minRefreshes, maxRefreshes = 6, 3, 5
	}
	for range passes {
		clock.advance(syncdomain.FullRefreshAfterFolderDeleteDelay + time.Minute)
		_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	backedOff := remote.fullDeltaCount() - before
	assert.GreaterOrEqual(t, backedOff, minRefreshes, "the undecided orphan is still re-checked")
	assert.LessOrEqual(t, backedOff, maxRefreshes, "the re-checks back off")

	// The lookup recovers: the next due refresh (at most twice the last
	// delay on) decides the orphan, and the daily cadence returns.
	failLookup = false
	for range 2 * passes {
		clock.advance(syncdomain.FullRefreshAfterFolderDeleteDelay + time.Minute)
		_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	assert.NoFileExists(t, filepath.Join(h.syncRoot, "a.txt"), "the decided orphan is applied")
	settled := remote.fullDeltaCount()
	for range passes {
		clock.advance(syncdomain.FullRefreshAfterFolderDeleteDelay + time.Minute)
		_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	assert.Equal(t, settled, remote.fullDeltaCount(), "no early refresh once nothing is undecided")
}
