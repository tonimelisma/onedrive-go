package syncobserve

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// ---------------------------------------------------------------------------
// Mock DeltaFetcher
// ---------------------------------------------------------------------------

type mockDeltaPage struct {
	page *graph.DeltaPage
	err  error
}

type mockDeltaFetcher struct {
	pages    []mockDeltaPage
	calls    int
	driveIDs []driveid.ID // records driveID passed to each Delta call
}

func twoPageDeltaPages(firstLinkType, firstLink, secondDeltaLink string) []mockDeltaPage {
	firstPage := &graph.DeltaPage{
		Items: []graph.Item{
			{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
			{
				ID:              "f1",
				Name:            "a.txt",
				ParentID:        "root",
				ParentPathKnown: true,
				DriveID:         driveid.New(synctest.TestDriveID),
			},
		},
	}
	if firstLinkType == "next" {
		firstPage.NextLink = firstLink
	} else {
		firstPage.DeltaLink = firstLink
	}

	return []mockDeltaPage{
		{page: firstPage},
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{
					ID:              "f2",
					Name:            "b.txt",
					ParentID:        "root",
					ParentPathKnown: true,
					DriveID:         driveid.New(synctest.TestDriveID),
				},
			},
			DeltaLink: secondDeltaLink,
		}},
	}
}

func (m *mockDeltaFetcher) Delta(_ context.Context, driveID driveid.ID, _ string) (*graph.DeltaPage, error) {
	m.driveIDs = append(m.driveIDs, driveID)

	if m.calls >= len(m.pages) {
		return nil, errors.New("mock: no more pages configured")
	}

	p := m.pages[m.calls]
	m.calls++

	return p.page, p.err
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// Validates: R-6.7.3
func TestFullDelta_NewFiles(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{
						ID: "f1", Name: "hello.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), Size: 100,
						QuickXorHash: "qxh1", ModifiedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
					},
					{
						ID: "f2", Name: "world.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), Size: 200,
						QuickXorHash: "qxh2", ModifiedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
					},
				},
				DeltaLink: "https://graph.microsoft.com/delta?token=new-token",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, token, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	assert.Equal(t, "https://graph.microsoft.com/delta?token=new-token", token, "token should be delta link URL")

	require.Len(t, events, 2)

	// First file.
	e := events[0]
	assert.False(t, e.IsDeleted)
	assert.Equal(t, "hello.txt", e.Name)
	assert.Equal(t, "qxh1", e.Hash)
	assert.Equal(t, int64(100), e.Size)

	// Second file.
	assert.Equal(t, "world.txt", events[1].Name)
}

// Validates: R-2.1.2
func TestFullDelta_MultiPage(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: twoPageDeltaPages("next", "next-page-url", "final-delta-link"),
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, token, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 2)
	assert.Equal(t, "final-delta-link", token)
	assert.Equal(t, 2, fetcher.calls)
}

func TestFullDelta_EmptyDelta(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items:     nil,
				DeltaLink: "empty-delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, token, err := obs.FullDelta(t.Context(), "prev-token")
	require.NoError(t, err, "FullDelta")

	assert.Empty(t, events)
	assert.Equal(t, "empty-delta-link", token)
}

// Validates: R-6.7.5
func TestFullDelta_DeltaExpired(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			err: graph.ErrGone,
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	_, _, err := obs.FullDelta(t.Context(), "expired-token")

	assert.ErrorIs(t, err, syncdomain.ErrDeltaExpired)
}

func TestFullDelta_FetchError(t *testing.T) {
	t.Parallel()

	fetchErr := errors.New("network timeout")
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			err: fetchErr,
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	_, _, err := obs.FullDelta(t.Context(), "token")

	require.Error(t, err, "expected error")
	assert.ErrorIs(t, err, fetchErr)
}

func TestFullDelta_SkipsRootItem(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID), Name: "root"},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	assert.Empty(t, events, "root should be skipped")
}

// Validates: R-6.7.2
func TestFullDelta_DriveIDNormalization(t *testing.T) {
	t.Parallel()

	// 15-char uppercase driveID — should be lowercased + zero-padded.
	rawDriveID := "ABC123DGH456789"

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(rawDriveID)},
					{ID: "f1", Name: "test.txt", ParentID: "root", DriveID: driveid.New(rawDriveID)},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(rawDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 1)

	want := driveid.New("0abc123dgh456789") // lowercased + zero-padded to 16
	assert.Equal(t, want, events[0].DriveID, "DriveID = %q, want %q", events[0].DriveID, want)

	// Verify the fetcher was called with the normalized driveID, not the raw one.
	require.Len(t, fetcher.driveIDs, 1, "fetcher call count")
	assert.Equal(t, want, fetcher.driveIDs[0], "fetcher received driveID = %q, want %q (normalized)", fetcher.driveIDs[0], want)
}

// Validates: R-2.13.1
func TestFullDelta_NFCNormalization(t *testing.T) {
	t.Parallel()

	// NFD decomposed: e + combining acute accent (U+0301).
	nfd := "re\u0301sume\u0301.txt"
	// NFC composed: precomposed characters.
	nfc := "r\u00e9sum\u00e9.txt"

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "f1", Name: nfd, ParentID: "root", DriveID: driveid.New(synctest.TestDriveID)},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 1)
	assert.Equal(t, nfc, events[0].Name, "NFC-normalized")
}

// Validates: R-2.2.1
func TestFullDelta_CarriesTheContentHash(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{
						ID: "f1", Name: "a.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID),
						QuickXorHash: "qxh",
					},
					{ID: "f2", Name: "b.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID)},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 2)
	assert.Equal(t, "qxh", events[0].Hash)
	assert.Empty(t, events[1].Hash)
}

// Validates: R-6.7.16, R-6.7.26
func TestFullDelta_TimestampConversion(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 6, 15, 12, 30, 45, 123456789, time.UTC)

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "f1", Name: "test.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), ModifiedAt: ts},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	assert.Equal(t, ts.UnixNano(), events[0].Mtime)
}

// Validates: R-6.7.16, R-6.7.26
func TestFullDelta_ZeroTimestampRemainsUnknown(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "f1", Name: "test.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), ModifiedAt: time.Time{}},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 1)
	assert.Equal(t, int64(0), events[0].Mtime, "unknown remote timestamps should stay zero")
}

func TestFullDelta_FolderEvent(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "d1", Name: "Photos", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), IsFolder: true},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	events, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	require.Len(t, events, 1)
	assert.Equal(t, syncdomain.ItemTypeFolder, events[0].ItemType)
	assert.Empty(t, events[0].Hash, "folders have no hash")
}

//stress:repeat
func TestFullDelta_ContextCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel() // cancel immediately

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			err: ctx.Err(),
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	_, _, err := obs.FullDelta(ctx, "token")

	require.Error(t, err, "expected error")
	assert.ErrorIs(t, err, context.Canceled)
}

// ---------------------------------------------------------------------------
// Unit tests for helper functions
// ---------------------------------------------------------------------------

// Validates: R-6.7.2
func TestDriveIDNormalization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"15-char lowercase", "abc123def456789", "0abc123def456789"},
		{"16-char lowercase", "abc123def4567890", "abc123def4567890"},
		{"uppercase", "ABC123DGH4567890", "abc123dgh4567890"},
		{"15-char uppercase", "ABC123DGH456789", "0abc123dgh456789"},
		{"already normalized", "0000000000000001", "0000000000000001"},
		{"empty", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := driveid.New(tt.in)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

func TestClassifyItemType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		item graph.Item
		want syncdomain.ItemType
	}{
		{"file", graph.Item{}, syncdomain.ItemTypeFile},
		{"folder", graph.Item{IsFolder: true}, syncdomain.ItemTypeFolder},
		{"package", graph.Item{IsPackage: true}, syncdomain.ItemTypeFolder},
		{"root", graph.Item{IsRoot: true}, syncdomain.ItemTypeRoot},
		{"root takes precedence", graph.Item{IsRoot: true, IsFolder: true}, syncdomain.ItemTypeRoot},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := classifyItemType(&tt.item)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Validates: R-2.4.3, R-2.4.8
func TestFullDeltaWithShortcutTopology_EmitsShortcutFactsAndSuppressesContent(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "shortcuts", Name: "Shortcuts", ParentID: "root", DriveID: driveID, IsFolder: true},
					{
						ID:             "binding-1",
						Name:           "Docs",
						ParentID:       "shortcuts",
						DriveID:        driveID,
						RemoteDriveID:  "remote-drive",
						RemoteItemID:   "remote-root",
						RemoteIsFolder: true,
					},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher:             fetcher,
		DriveID:             driveID,
		Logger:              synctest.TestLogger(t),
		ShortcutNamespaceID: "personal:owner-example-com",
		ProtectedRoots:      nil,
	})
	events, token, topology, err := obs.FullDeltaWithShortcutTopology(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, "delta-link", token)
	require.Len(t, events, 1, "the shared folder's record says where its shortcut is, not the tree")
	assert.Equal(t, "Shortcuts", events[0].Name)
	assert.Equal(t, "personal:owner-example-com", topology.NamespaceID)
	assert.Equal(t, syncshortcut.ShortcutTopologyObservationComplete, topology.Kind)
	require.Len(t, topology.Upserts, 1)
	assert.Equal(t, syncshortcut.ShortcutBindingUpsert{
		BindingItemID:  "binding-1",
		Online:         syncshortcut.Place{ParentItemID: "shortcuts", Name: "Docs"},
		RemoteDriveID:  "remote-drive",
		RemoteItemID:   "remote-root",
		RemoteIsFolder: true,
	}, topology.Upserts[0])
}

// Validates: R-2.4.3, R-2.4.8
func TestFullDeltaWithShortcutTopology_EnrichesSparseKnownShortcutMove(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "container", Name: "Moved", ParentID: "root", DriveID: driveID, IsFolder: true},
					{
						ID:       "binding-1",
						ParentID: "container",
						DriveID:  driveID,
					},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher:             fetcher,
		DriveID:             driveID,
		Logger:              synctest.TestLogger(t),
		ShortcutNamespaceID: "personal:owner-example-com",
		ProtectedRoots: func() []syncshortcut.ProtectedRoot {
			return []syncshortcut.ProtectedRoot{{
				Online:         syncshortcut.Place{Name: "Docs"},
				BindingID:      "binding-1",
				RemoteDriveID:  driveid.New("remote-drive"),
				RemoteItemID:   "remote-root",
				RemoteIsFolder: true,
			}}
		},
	})
	events, token, topology, err := obs.FullDeltaWithShortcutTopology(t.Context(), "saved-token")
	require.NoError(t, err)
	assert.Equal(t, "delta-link", token)
	require.Len(t, events, 1)
	assert.Equal(t, "Moved", events[0].Name)
	require.Len(t, topology.Upserts, 1)
	assert.Equal(t, syncshortcut.ShortcutBindingUpsert{
		BindingItemID:  "binding-1",
		Online:         syncshortcut.Place{ParentItemID: "container", Name: "Docs"},
		RemoteDriveID:  driveid.New("remote-drive").String(),
		RemoteItemID:   "remote-root",
		RemoteIsFolder: true,
	}, topology.Upserts[0])
	assert.Empty(t, topology.Unavailable)
}

// A folder is shared with the user while a watch runs, and its shortcut is
// deleted again: OneDrive reports that deletion without a name, a parent or
// the folder it pointed at, so only the engine's record tells it is one.
//
// Validates: R-2.4.27
func TestFullDeltaWithShortcutTopology_ReportsTheDeletionOfAShortcutAddedSinceTheStart(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	var roots []syncshortcut.ProtectedRoot
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: &mockDeltaFetcher{pages: []mockDeltaPage{{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "binding-1", DriveID: driveID, IsDeleted: true},
			},
			DeltaLink: "delta-link",
		}}}},
		DriveID:             driveID,
		Logger:              synctest.TestLogger(t),
		ShortcutNamespaceID: "personal:owner-example-com",
		ProtectedRoots:      func() []syncshortcut.ProtectedRoot { return roots },
	})
	roots = []syncshortcut.ProtectedRoot{{Online: syncshortcut.Place{Name: "Docs"}, BindingID: "binding-1", RemoteIsFolder: true}}

	_, _, topology, err := obs.FullDeltaWithShortcutTopology(t.Context(), "saved-token")

	require.NoError(t, err)
	assert.Equal(t, []syncshortcut.ShortcutBindingDelete{{BindingItemID: "binding-1"}}, topology.Deletes)
}

// Validates: R-2.4.3, R-2.4.8
//
//stress:repeat
func TestWatch_TopologyApplyFailureDoesNotAdvanceCursor(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "shortcuts", Name: "Shortcuts", ParentID: "root", DriveID: driveID, IsFolder: true},
					{
						ID:             "binding-1",
						Name:           "Docs",
						ParentID:       "shortcuts",
						DriveID:        driveID,
						RemoteDriveID:  "remote-drive",
						RemoteItemID:   "remote-root",
						RemoteIsFolder: true,
					},
				},
				DeltaLink: "token-1",
			},
		}},
	}

	applyErr := errors.New("persist topology")
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher:             fetcher,
		DriveID:             driveID,
		Logger:              synctest.TestLogger(t),
		ShortcutNamespaceID: "personal:owner-example-com",
		ProtectedRoots:      nil,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	batches := make(chan RemoteObservationBatch, 1)
	synctest.RunInBackground(t, ctx, func(consumerCtx context.Context) error {
		select {
		case batch := <-batches:
			assert.True(t, batch.ShortcutTopology.ShouldApply(), "expected applicable topology in watch batch")
			batch.FinishApplied(applyErr)
		case <-consumerCtx.Done():
		}
		return nil
	})

	err := synctest.RunWithin(t, ctx, "Watch to return the topology apply failure", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})
	require.ErrorIs(t, err, applyErr)
	assert.Empty(t, obs.CurrentDeltaToken())
}

// Something the changes tell of could not be decided: they are applied, and OneDrive is
// asked for them again from the same position.
//
// Validates: R-2.1.2, R-2.4.8
//
//stress:repeat
func TestWatch_ChangesThatAreToBeToldAgainKeepThePosition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	page := func(token string) mockDeltaPage {
		return mockDeltaPage{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, Size: 10},
			},
			DeltaLink: token,
		}}
	}
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: &sequentialFetcher{pages: []mockDeltaPage{page("token-1"), page("token-2")}},
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var after []string // the position after each poll
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(ctx context.Context, _ time.Duration) error {
		if after = append(after, obs.CurrentDeltaToken()); len(after) == 2 {
			cancel()
		}

		return ctx.Err()
	}}
	batches := make(chan RemoteObservationBatch, 1)
	synctest.RunInBackground(t, ctx, func(consumerCtx context.Context) error {
		for undecided := true; ; undecided = false {
			select {
			case batch := <-batches:
				assert.Len(t, batch.Observed, 1)
				if undecided {
					batch.AskAgain()
					assert.Empty(t, batch.CursorToken, "nothing saves the position")
				}
				batch.FinishApplied(nil)
			case <-consumerCtx.Done():
				return nil
			}
		}
	})

	err := synctest.RunWithin(t, ctx, "two polls", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "token-0", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"token-0", "token-2"}, after)
}

// Validates: R-2.1.2, R-2.4.8
func TestRemoteObservationBatch_AFullRefreshThatLeftSomethingUndecidedIsDueAgainSoon(t *testing.T) {
	t.Parallel()
	batch := RemoteObservationBatch{CursorToken: "token-1", MarkFullRemoteRefresh: true}

	batch.AskAgain()

	assert.Equal(t, "token-1", batch.CursorToken, "the next change list repeats nothing that is missing from a full one")
	assert.True(t, batch.ShortcutsUndecided)
}

// Validates: R-2.4.3, R-2.4.8
//
//stress:repeat
func TestWatch_EmptyCompleteTopologyApplyFailureDoesNotAdvanceCursor(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
				},
				DeltaLink: "token-1",
			},
		}},
	}

	applyErr := errors.New("persist topology")
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher:             fetcher,
		DriveID:             driveID,
		Logger:              synctest.TestLogger(t),
		ShortcutNamespaceID: "personal:owner-example-com",
		ProtectedRoots:      nil,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	batches := make(chan RemoteObservationBatch, 1)
	synctest.RunInBackground(t, ctx, func(consumerCtx context.Context) error {
		select {
		case batch := <-batches:
			assert.True(t, batch.ShortcutTopology.ShouldApply(), "expected empty complete topology batch to be emitted")
			batch.FinishApplied(applyErr)
		case <-consumerCtx.Done():
		}
		return nil
	})

	err := synctest.RunWithin(t, ctx, "Watch to return the topology apply failure", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})
	require.ErrorIs(t, err, applyErr)
	assert.Empty(t, obs.CurrentDeltaToken())
}

// ---------------------------------------------------------------------------
// Watch tests
// ---------------------------------------------------------------------------

// noopSleep immediately returns nil. Tests use this to skip real delays.
func noopSleep(_ context.Context, _ time.Duration) error {
	return nil
}

// startTestRemoteBatchDrain plays the watch runtime for a remote observer's
// batches: it forwards each batch's items, applies the batch with apply
// (nil applies nothing) and acknowledges it. It runs in the background until
// ctx ends (synctest.RunInBackground), and its item channel closes then.
func startTestRemoteBatchDrain(
	t *testing.T,
	ctx context.Context,
	batches <-chan RemoteObservationBatch,
	apply func(RemoteObservationBatch) error,
) <-chan syncdomain.ObservedItem {
	t.Helper()

	events := make(chan syncdomain.ObservedItem, 32)
	synctest.RunInBackground(t, ctx, func(drainCtx context.Context) error {
		defer close(events)

		for {
			select {
			case batch, ok := <-batches:
				if !ok {
					return nil
				}

				for i := range batch.Observed {
					select {
					case events <- batch.Observed[i]:
					case <-drainCtx.Done():
						return nil
					}
				}

				var err error
				if apply != nil {
					err = apply(batch)
				}
				batch.FinishApplied(err)
			case <-drainCtx.Done():
				return nil
			}
		}
	})

	return events
}

func testPrimaryWatchBatchHandler(driveID driveid.ID) remoteWatchBatchHandler {
	return func(
		_ context.Context,
		events []syncdomain.ObservedItem,
		newToken string,
		topology syncshortcut.ShortcutTopologyBatch,
	) (RemoteObservationBatch, error) {
		return RemoteObservationBatch{
			Source:           RemoteObservationBatchPrimaryWatch,
			ObservationMode:  syncdomain.RemoteObservationModeDelta,
			Observed:         events,
			CursorToken:      newToken,
			ShortcutTopology: topology,
			ApplyAck:         make(chan error, 1),
		}, nil
	}
}

// sequentialFetcher returns a different DeltaPage for each call, allowing
// tests to script multi-poll watch scenarios.
type sequentialFetcher struct {
	pages []mockDeltaPage
	calls int
}

func (f *sequentialFetcher) Delta(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
	if f.calls >= len(f.pages) {
		return nil, errors.New("mock: no more pages configured")
	}

	p := f.pages[f.calls]
	f.calls++

	return p.page, p.err
}

type signalingFetcher struct {
	mu     sync.Mutex
	pages  []mockDeltaPage
	calls  int
	called chan int
}

func newSignalingFetcher(pages []mockDeltaPage) *signalingFetcher {
	return &signalingFetcher{
		pages:  pages,
		called: make(chan int, len(pages)+1),
	}
}

func (f *signalingFetcher) Delta(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.calls >= len(f.pages) {
		f.calls++
		select {
		case f.called <- f.calls:
		default:
		}

		return nil, errors.New("mock: no more pages configured")
	}

	p := f.pages[f.calls]
	f.calls++
	select {
	case f.called <- f.calls:
	default:
	}

	return p.page, p.err
}

func (f *signalingFetcher) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

func tryWake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_PollsAtInterval(t *testing.T) {
	t.Parallel()

	fetcher := &sequentialFetcher{
		pages: twoPageDeltaPages("delta", "token-1", "token-2"),
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: noopSleep}

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	events := startTestRemoteBatchDrain(t, ctx, batches, nil)
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(obs.driveID))
	})

	synctest.ReceiveWithin(t, events, "the first poll's event")
	synctest.ReceiveWithin(t, events, "the second poll's event")
	synctest.StopWatch(t, cancel, done)

	assert.GreaterOrEqual(t, fetcher.calls, 2)
	assert.NotEmpty(t, obs.CurrentDeltaToken(), "delta token should be non-empty after successful polls")
}

// Validates: R-2.8.5
//
//stress:repeat
func TestWatch_WakeSignalTriggersImmediatePoll(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := newSignalingFetcher([]mockDeltaPage{
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f1", Name: "first.txt", ParentID: "root", DriveID: driveID, Size: 10},
			},
			DeltaLink: "token-1",
		}},
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f2", Name: "second.txt", ParentID: "root", DriveID: driveID, Size: 20},
			},
			DeltaLink: "token-2",
		}},
	})

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	wakeCh := make(chan struct{}, 1)

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	events := startTestRemoteBatchDrain(t, ctx, batches, nil)
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Hour, wakeCh, testPrimaryWatchBatchHandler(obs.driveID))
	})

	synctest.ReceiveWithin(t, events, "the first poll's event")
	tryWake(wakeCh)
	synctest.ReceiveWithin(t, events, "the event of the poll the wake started")
	synctest.StopWatch(t, cancel, done)
	assert.Equal(t, 2, fetcher.CallCount(), "wake should trigger a second delta cycle before fallback polling")
}

// Validates: R-2.8.5
//
// Wakes that pile up while a poll is pending collapse into that poll. Both
// wakes of the burst arrive while the first batch is being applied, which the
// watch waits for: the first ends the wait after that poll, and the second,
// still waiting when the next poll begins, is drained into it and reported.
// Nothing is then left to wake the watch, whose interval is an hour, so the
// second poll is the last.
//
//stress:repeat
func TestWatch_WakeSignalsCoalesce(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := newSignalingFetcher([]mockDeltaPage{
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f1", Name: "first.txt", ParentID: "root", DriveID: driveID, Size: 10},
			},
			DeltaLink: "token-1",
		}},
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f2", Name: "second.txt", ParentID: "root", DriveID: driveID, Size: 20},
			},
			DeltaLink: "token-2",
		}},
	})

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	recorder := syncfixture.NewDebugEventRecorder()
	obs.debugEvents = recorder.Record
	const burst = 2
	wakeCh := make(chan struct{}, burst)

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	applied := 0
	events := startTestRemoteBatchDrain(t, ctx, batches, func(RemoteObservationBatch) error {
		applied++
		if applied == 1 {
			for range burst {
				tryWake(wakeCh)
			}
		}
		return nil
	})
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Hour, wakeCh, testPrimaryWatchBatchHandler(driveID))
	})

	synctest.ReceiveWithin(t, events, "the first poll's event")
	recorder.WaitUntilSeen(t, func(event syncdomain.EngineDebugEvent) bool {
		return event.Type == syncdomain.EngineDebugEventRemoteWakesCoalesced && event.Count == burst-1
	}, "the second poll draining the wake left from the burst")
	synctest.ReceiveWithin(t, events, "the second poll's event")
	assert.Empty(t, wakeCh, "no wake is left to start a third poll")
	assert.Equal(t, 2, fetcher.CallCount(), "burst wakes should collapse into one pending delta cycle")
	synctest.StopWatch(t, cancel, done)
}

// fetcherFailingTwiceThenRecovering answers two polls with a transient failure
// and the third with one file.
func fetcherFailingTwiceThenRecovering() *sequentialFetcher {
	return &sequentialFetcher{
		pages: []mockDeltaPage{
			{err: errors.New("transient network error")},
			{err: errors.New("transient network error")},
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "f1", Name: "ok.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID)},
				},
				DeltaLink: "recovered-token",
			}},
		},
	}
}

// Validates: R-6.8.2, R-6.8.29
//
//stress:repeat
func TestWatch_BackoffWithAWakeChannelWaitsOnTheRunClock(t *testing.T) {
	t.Parallel()

	fetcher := fetcherFailingTwiceThenRecovering()

	// The clock fires the two backoff waits at once and never fires a later
	// one, so the test does not wait the backoffs out. The delays it records
	// are the proof: a backoff armed on wall time records nothing here.
	var waits []time.Duration

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, afterFunc: func(d time.Duration, fn func()) syncdomain.SyncTimer {
		waits = append(waits, d)
		if len(waits) <= 2 {
			fn()
		}

		return noopSyncTimer{}
	}}

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	events := startTestRemoteBatchDrain(t, ctx, batches, nil)
	wakeCh := make(chan struct{}, 1)
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Minute, wakeCh, testPrimaryWatchBatchHandler(obs.driveID))
	})

	synctest.ReceiveWithin(t, events, "the event of the poll that succeeded")
	synctest.StopWatch(t, cancel, done)

	require.GreaterOrEqual(t, len(waits), 2, "each backoff is armed on the run's clock")
	assert.Equal(t, retry.WatchRemotePolicy().Base, waits[0])
	assert.Equal(t, time.Duration(float64(retry.WatchRemotePolicy().Base)*retry.WatchRemotePolicy().Multiplier), waits[1])
}

// Validates: R-6.8.2
//
//stress:repeat
func TestWatch_BackoffOnError(t *testing.T) {
	t.Parallel()

	fetcher := fetcherFailingTwiceThenRecovering()

	var sleepDurations []time.Duration

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(_ context.Context, d time.Duration) error {
		sleepDurations = append(sleepDurations, d)
		return nil
	}}

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	events := startTestRemoteBatchDrain(t, ctx, batches, nil)
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Minute, nil, testPrimaryWatchBatchHandler(obs.driveID))
	})

	synctest.ReceiveWithin(t, events, "the event of the poll that succeeded")
	synctest.StopWatch(t, cancel, done)

	// First sleep should be 5s (initial backoff), second should be 10s (doubled).
	require.GreaterOrEqual(t, len(sleepDurations), 2, "sleep should be called for backoff")
	assert.Equal(t, retry.WatchRemotePolicy().Base, sleepDurations[0])
	assert.Equal(t, time.Duration(float64(retry.WatchRemotePolicy().Base)*retry.WatchRemotePolicy().Multiplier), sleepDurations[1])
}

// Validates: R-2.1.2, R-2.8.5
//
//stress:repeat
func TestWatch_ZeroEvents_NoTokenAdvanceAfterWake(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := newSignalingFetcher([]mockDeltaPage{
		{page: &graph.DeltaPage{
			Items:     []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}},
			DeltaLink: "new-token-1",
		}},
		{page: &graph.DeltaPage{
			Items:     []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}},
			DeltaLink: "new-token-2",
		}},
	})

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	store := syncstoretest.NewTestStore(t)
	wakeCh := make(chan struct{}, 1)

	ctx, cancel := context.WithTimeout(t.Context(), synctest.EventWait)
	defer cancel()

	batches := make(chan RemoteObservationBatch, 1)
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "old-token", batches, time.Hour, wakeCh, testPrimaryWatchBatchHandler(driveID))
	})
	_ = startTestRemoteBatchDrain(t, ctx, batches, func(batch RemoteObservationBatch) error {
		return store.CommitObservation(context.WithoutCancel(ctx), batch.Observed, batch.CursorToken, driveID)
	})

	require.Eventually(t, func() bool {
		return fetcher.CallCount() >= 1
	}, synctest.EventWait, 10*time.Millisecond)
	tryWake(wakeCh)
	require.Eventually(t, func() bool {
		return fetcher.CallCount() >= 2
	}, synctest.EventWait, 10*time.Millisecond)
	synctest.StopWatch(t, cancel, done)

	assert.Empty(t, syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, store), driveID.String()), "zero-event wake polls must not commit observations")
	assert.Equal(t, "old-token", obs.CurrentDeltaToken(), "zero-event wake polls must not advance the token")
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_CurrentDeltaToken(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)

	// Pages must include a non-root item so events > 0 (the zero-event
	// guard skips token advancement when events are empty).
	fetcher := &sequentialFetcher{
		pages: []mockDeltaPage{
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, Size: 10},
				},
				DeltaLink: "token-after-poll-1",
			}},
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, Size: 10},
				},
				DeltaLink: "token-after-poll-2",
			}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: noopSleep}

	// Before Watch starts, token is empty.
	assert.Empty(t, obs.CurrentDeltaToken(), "initial token")

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	_ = startTestRemoteBatchDrain(t, ctx, batches, nil)

	pollCount := 0
	origSleep := obs.clock.Sleep
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(ctx context.Context, d time.Duration) error {
		pollCount++
		if pollCount >= 2 {
			cancel()
			return ctx.Err()
		}
		return origSleep(ctx, d)
	}}

	err := synctest.RunWithin(t, ctx, "the second poll's sleep to end the watch", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "initial-token", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(obs.driveID))
	})
	require.NoError(t, err, "Watch returned error")

	// Token should have been updated by successful polls.
	token := obs.CurrentDeltaToken()
	assert.True(t, token == "token-after-poll-1" || token == "token-after-poll-2",
		"token = %q, want one of the poll tokens", token)
}

// TestWatch_IntervalClamping verifies that zero/negative poll intervals are
// clamped to the minimum (30s) instead of causing a tight polling loop.
//
//stress:repeat
func TestWatch_IntervalClamping(t *testing.T) {
	t.Parallel()

	fetcher := &sequentialFetcher{
		pages: []mockDeltaPage{
			{page: &graph.DeltaPage{DeltaLink: "token-1"}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})

	// Track what interval the sleep function actually receives.
	var actualSleepDuration time.Duration
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(_ context.Context, d time.Duration) error {
		actualSleepDuration = d
		return errors.New("stop after first sleep")
	}}

	batches := make(chan RemoteObservationBatch, 10)
	startTestRemoteBatchDrain(t, t.Context(), batches, nil)
	// Pass zero interval — should be clamped to MinPollInterval (30s).
	err := synctest.RunWithin(t, t.Context(), "the first sleep's error to end the watch", func(ctx context.Context) error {
		return obs.Watch(ctx, "", batches, 0, nil, testPrimaryWatchBatchHandler(obs.driveID))
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stop after first sleep")

	assert.Equal(t, syncdomain.MinPollInterval, actualSleepDuration, "clamped from 0")
}

// A change list read to its end counts as one completed poll, the count the
// observer logs when it stops.
func TestRemoteObserver_CountsACompletedPoll(t *testing.T) {
	t.Parallel()

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{{
			page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveid.New(synctest.TestDriveID)},
					{ID: "f1", Name: "doc.txt", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), Size: 10},
					{ID: "f2", Name: "img.png", ParentID: "root", DriveID: driveid.New(synctest.TestDriveID), Size: 20},
				},
				DeltaLink: "delta-link",
			},
		}},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveid.New(synctest.TestDriveID),
		Logger:  synctest.TestLogger(t),
	})

	_, _, err := obs.FullDelta(t.Context(), "")
	require.NoError(t, err, "FullDelta")

	assert.Equal(t, int64(1), obs.stats.pollsCompleted.Load())
}

// Validates: R-2.1.2, R-2.4.2
// TestWatch_CommitsObservations verifies that Watch commits observations
// after each successful FullDelta poll.
//
//stress:repeat
func TestWatch_CommitsObservations(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)

	fetcher := &sequentialFetcher{
		pages: []mockDeltaPage{
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "a.txt", ParentID: "root", DriveID: driveID, Size: 10, QuickXorHash: "hash1"},
				},
				DeltaLink: "token-1",
			}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	store := syncstoretest.NewTestStore(t)
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: noopSleep}

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 10)
	committed := make(chan struct{})
	var committedOnce sync.Once
	_ = startTestRemoteBatchDrain(t, ctx, batches, func(batch RemoteObservationBatch) error {
		err := store.CommitObservation(context.WithoutCancel(ctx), batch.Observed, batch.CursorToken, driveID)
		committedOnce.Do(func() { close(committed) })
		return err
	})

	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})

	synctest.ReceiveWithin(t, committed, "the watch's first batch to be committed")
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, "token-1", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, store), driveID.String()))
	row := syncstoretest.ReadRemoteStateRow(t, store, "f1")
	require.NotNil(t, row, "remote observation should persist mirrored state")
	assert.Equal(t, driveID, row.DriveID)
	assert.Equal(t, "a.txt", row.Path)
}

// TestWatch_BatchHandlerError_ReturnsError verifies that watch-owned batch
// policy errors stop the watch loop instead of being retried inside the
// observer.
//
//stress:repeat
func TestWatch_BatchHandlerError_ReturnsError(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)

	// Pages must include a non-root item so events > 0 (the zero-event
	// guard skips the batch handler entirely when events are empty).
	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, Size: 10},
				},
				DeltaLink: "token-1",
			}},
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "f1", Name: "file.txt", ParentID: "root", DriveID: driveID, Size: 10},
				},
				DeltaLink: "token-2",
			}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	batches := make(chan RemoteObservationBatch, 10)
	_ = startTestRemoteBatchDrain(t, ctx, batches, nil)
	err := synctest.RunWithin(t, ctx, "the batch policy failure to end the watch", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "", batches, time.Millisecond, nil, func(
			context.Context,
			[]syncdomain.ObservedItem,
			string,
			syncshortcut.ShortcutTopologyBatch,
		) (RemoteObservationBatch, error) {
			return RemoteObservationBatch{}, filepath.ErrBadPattern
		})
	})
	require.Error(t, err)
	require.ErrorIs(t, err, filepath.ErrBadPattern)
	assert.Equal(t, 1, fetcher.calls, "watch should stop on batch policy failure")
}

// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_ZeroEvents_NoTokenAdvance(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	pollCount := 0

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{
			// First poll: 0 events (only root, which is skipped).
			{page: &graph.DeltaPage{
				Items:     []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}},
				DeltaLink: "new-token-should-not-be-saved",
			}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	ctx, cancel := context.WithCancel(t.Context())
	polledAt := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	obs.clock = &observerTestClock{SyncClock: syncfixture.NewManualClock(polledAt), sleep: func(ctx context.Context, _ time.Duration) error {
		pollCount++
		if pollCount >= 1 {
			cancel()
			return ctx.Err()
		}

		return nil
	}}

	// Nothing drains the channel: a batch the watch handed over would still
	// be in it after the watch returns.
	batches := make(chan RemoteObservationBatch, 10)
	err := synctest.RunWithin(t, ctx, "the first poll's sleep to end the watch", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "old-token", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})
	require.NoError(t, err)

	require.Len(t, batches, 1, "a poll that returned no events hands over only the time it began")
	handed := <-batches
	assert.True(t, handed.PollOnly)
	assert.Equal(t, polledAt, handed.PollStartedAt)
	assert.Empty(t, handed.Observed, "nothing to commit, and nothing to replan")
	assert.Empty(t, handed.CursorToken, "no token to save")
	assert.Equal(t, "old-token", obs.CurrentDeltaToken(), "token should not advance when 0 events returned")
}

// Validates: R-5.6.15, R-2.1.2
//
// The watch loop drops the create intent of a file that is gone once a poll
// that began after the attempt ended has been applied, so every batch a poll
// hands over says when it began, on the observer's clock, before its first
// page was asked for: a poll with items as well as one that returned none.
//
//stress:repeat
func TestWatch_EveryPollHandsOverTheTimeItBegan(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	fetcher := &sequentialFetcher{pages: []mockDeltaPage{
		{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				{ID: "f1", Name: "a.txt", ParentID: "root", DriveID: driveID, Size: 10, QuickXorHash: "hash1"},
			},
			DeltaLink: "token-1",
		}},
		{page: &graph.DeltaPage{Items: []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}, DeltaLink: "token-2"}},
	}}
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	firstPoll := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	clock := syncfixture.NewManualClock(firstPoll)
	sleeps := 0
	obs.clock = &observerTestClock{SyncClock: clock, sleep: func(ctx context.Context, _ time.Duration) error {
		sleeps++
		if sleeps > 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		clock.Advance(time.Minute)
		return nil
	}}

	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan RemoteObservationBatch, 2)
	handed := make(chan RemoteObservationBatch, 2)
	_ = startTestRemoteBatchDrain(t, ctx, batches, func(batch RemoteObservationBatch) error {
		handed <- batch
		return nil
	})
	_, done := synctest.RunInBackground(t, ctx, func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "old-token", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})

	withItems := synctest.ReceiveWithin(t, handed, "the first poll's batch")
	zeroEvent := synctest.ReceiveWithin(t, handed, "the second poll's batch")
	synctest.StopWatch(t, cancel, done)

	assert.Equal(t, firstPoll, withItems.PollStartedAt)
	assert.False(t, withItems.PollOnly)
	assert.NotEmpty(t, withItems.Observed)
	assert.Equal(t, firstPoll.Add(time.Minute), zeroEvent.PollStartedAt)
	assert.True(t, zeroEvent.PollOnly)
	assert.Equal(t, "token-1", obs.CurrentDeltaToken(), "the poll that returned nothing keeps the token")
}

// Regression: a delta window whose only items are deletes of never-synced
// items converts to zero events. Treating that like an empty window kept the
// old token, so every poll replayed the same deletes forever (and warned about
// them each time). The window did carry items, so the token must advance.
//
// Validates: R-2.1.2
//
//stress:repeat
func TestWatch_OnlyUnrecoverableDeletes_AdvancesToken(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	pollCount := 0

	fetcher := &mockDeltaFetcher{
		pages: []mockDeltaPage{
			{page: &graph.DeltaPage{
				Items: []graph.Item{
					{ID: "root", IsRoot: true, DriveID: driveID},
					{ID: "gone-1", IsDeleted: true, DriveID: driveID},
					{ID: "gone-2", IsDeleted: true, DriveID: driveID},
				},
				DeltaLink: "token-after-deletes",
			}},
		},
	}

	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: fetcher,
		DriveID: driveID,
		Logger:  synctest.TestLogger(t),
	})
	store := syncstoretest.NewTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	obs.clock = &observerTestClock{SyncClock: syncdomain.RealClock{}, sleep: func(ctx context.Context, _ time.Duration) error {
		pollCount++
		if pollCount >= 1 {
			cancel()
			return ctx.Err()
		}

		return nil
	}}

	batches := make(chan RemoteObservationBatch, 10)
	_ = startTestRemoteBatchDrain(t, ctx, batches, func(batch RemoteObservationBatch) error {
		return store.CommitObservation(context.WithoutCancel(ctx), batch.Observed, batch.CursorToken, driveID)
	})
	err := synctest.RunWithin(t, ctx, "the first poll's sleep to end the watch", func(watchCtx context.Context) error {
		return obs.Watch(watchCtx, "old-token", batches, time.Millisecond, nil, testPrimaryWatchBatchHandler(driveID))
	})
	require.NoError(t, err)

	assert.Equal(t, "token-after-deletes", obs.CurrentDeltaToken(),
		"a window that returned items must advance the token even when none converted to events")
	assert.Equal(t, "token-after-deletes", syncfixture.ReadObservationCursor(t, syncstoretest.RawDB(t, store), driveID.String()),
		"the advanced token must be committed so a restart does not replay the window")
}

// FullDelta fetches all delta pages and returns the accumulated reported items
// plus the new delta token (DeltaLink URL) for the next sync pass, without the shortcut topology.
func (o *RemoteObserver) FullDelta(ctx context.Context, savedToken string) ([]syncdomain.ObservedItem, string, error) {
	events, token, _, err := o.FullDeltaWithShortcutTopology(ctx, savedToken)
	return events, token, err
}
