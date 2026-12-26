package syncstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func TestRemoteRefreshIntervalForMode_CoversDegradedAndDefault(t *testing.T) {
	t.Parallel()

	assert.Equal(t, RemoteRefreshEnumerateInterval, remoteRefreshIntervalForMode(syncdomain.RemoteObservationModeEnumerate))
	assert.Equal(t, syncdomain.FullRemoteRefreshInterval, remoteRefreshIntervalForMode(syncdomain.RemoteObservationModeDelta))
	assert.Equal(t, syncdomain.FullRemoteRefreshInterval, remoteRefreshIntervalForMode("unexpected"))
}

func TestContentDriveIDForRead_UsesFallbackAndCache(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	got, err := store.contentDriveIDForRead(ctx, driveid.ID{})
	require.NoError(t, err)
	assert.True(t, got.IsZero())

	fallback := driveid.New(syncfixture.TestDriveID)
	got, err = store.contentDriveIDForRead(ctx, fallback)
	require.NoError(t, err)
	assert.Equal(t, fallback, got)

	got, err = store.contentDriveIDForRead(ctx, driveid.ID{})
	require.NoError(t, err)
	assert.Equal(t, fallback, got)
}

func TestContentDriveIDForRead_ReadsPersistedValueFromDB(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	driveID := driveid.New(syncfixture.TestDriveID)

	require.NoError(t, store.CommitObservation(ctx, nil, "token-from-db", driveID))

	reopened, err := OpenSyncStoreForTest(
		ctx, syncStorePathForStoreScopeTest(t, store), synctest.TestLogger(t), true, nil, Hooks{})
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, reopened.Close(context.Background()))
	})

	got, err := reopened.contentDriveIDForRead(ctx, driveid.ID{})
	require.NoError(t, err)
	assert.Equal(t, driveID, got)
	assert.Equal(t, driveID, reopened.contentDriveID())
}

func TestEnsureMatchingContentDriveID_RejectsMismatch(t *testing.T) {
	t.Parallel()

	err := ensureMatchingContentDriveID(driveid.New("attempted"), driveid.New("configured"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "belongs to a different OneDrive drive")
}

func TestCommitObservationCursor_RejectsMismatchedDriveID(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.CommitObservation(ctx, nil, "token-a", driveid.New("drive-a")))

	err := store.CommitObservation(ctx, nil, "token-b", driveid.New("drive-b"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "belongs to a different OneDrive drive")
}

// A listing of everything is a full check, and says when the next is due. A
// window of changes only brings it forward, when it misses a delete: a new item
// at the path of one that OneDrive did not report gone.
//
// Validates: R-2.8.3, R-2.8.4, R-2.15.3, R-2.17.2
func TestCommitObservationWindow_SavesWhenTheNextFullCheckIsDue(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 4, 20, 15, 0, 0, 0, time.UTC)
	const soon = syncdomain.FullRefreshAfterFolderDeleteDelay
	for _, tc := range []struct {
		name          string
		covers        syncdomain.Extent
		mode          syncdomain.RemoteObservationMode
		missingDelete bool
		undecided     int           // checks in a row that left a shortcut undecided, this one too
		due, want     time.Duration // from now; no due: none was saved
	}{
		{name: "a whole change list", covers: syncdomain.ExtentWhole, mode: syncdomain.RemoteObservationModeDelta, due: time.Minute, want: syncdomain.FullRemoteRefreshInterval},
		{name: "a listed folder", covers: syncdomain.ExtentWhole, mode: syncdomain.RemoteObservationModeEnumerate, due: 5 * time.Hour, want: RemoteRefreshEnumerateInterval},
		{name: "a listing after a loss", covers: syncdomain.ExtentWholeAfterLoss, mode: syncdomain.RemoteObservationModeDelta, want: syncdomain.FullRemoteRefreshInterval},
		{name: "a shortcut undecided", covers: syncdomain.ExtentWhole, mode: syncdomain.RemoteObservationModeDelta, undecided: 1, want: syncdomain.UndecidedRefreshDelay},
		{name: "a shortcut undecided again", covers: syncdomain.ExtentWhole, mode: syncdomain.RemoteObservationModeDelta, undecided: 3, want: 4 * syncdomain.UndecidedRefreshDelay},
		{name: "a shortcut undecided for days", covers: syncdomain.ExtentWhole, mode: syncdomain.RemoteObservationModeDelta, undecided: 40, want: syncdomain.FullRemoteRefreshInterval},
		{name: "changes", mode: syncdomain.RemoteObservationModeDelta, due: time.Hour, want: time.Hour},
		{name: "changes that miss a delete", mode: syncdomain.RemoteObservationModeDelta, missingDelete: true, due: time.Hour, want: soon},
		{name: "changes that miss a delete, just before a check", mode: syncdomain.RemoteObservationModeDelta, missingDelete: true, due: time.Minute, want: time.Minute},
		{name: "changes that miss a delete, and a check due now", mode: syncdomain.RemoteObservationModeDelta, missingDelete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			ctx := t.Context()
			driveID := driveid.New(syncfixture.TestDriveID)
			item := func(id string) syncdomain.ObservedItem {
				return syncdomain.ObservedItem{DriveID: driveID, ItemID: id, Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: id, Size: 1}
			}
			require.NoError(t, store.CommitObservation(ctx, []syncdomain.ObservedItem{item("old")}, "before", driveID))
			var due int64
			if tc.due > 0 {
				due = now.Add(tc.due).UnixNano()
			}
			require.NoError(t, store.UpdateObservationStateForTest(ctx, func(state *syncdomain.ObservationState) {
				state.NextFullRemoteRefreshAt = due
				state.UndecidedRefreshStreak = max(tc.undecided-1, 0)
				if tc.covers != syncdomain.ExtentChanges && tc.undecided == 0 {
					state.UndecidedRefreshStreak = 5 // which a check that decides everything ends
				}
			}))

			window := &ObservationWindow{
				Items: []syncdomain.ObservedItem{item("old")}, Covers: tc.covers, Cursor: "after", DriveID: driveID, Mode: tc.mode, At: now,
				Undecided: tc.undecided > 0,
			}
			if tc.missingDelete {
				window.Items = []syncdomain.ObservedItem{item("new")}
			}
			did, err := store.CommitObservationWindow(ctx, window)
			require.NoError(t, err)

			var want int64
			if tc.want > 0 {
				want = now.Add(tc.want).UnixNano()
			}
			assert.Equal(t, tc.missingDelete, did.MissingDelete)
			assert.Equal(t, want != due, did.FullCheckMoved)
			state := readObservationStateForTest(t, store, ctx)
			expected := testObservationState(driveID, "after", want)
			expected.UndecidedRefreshStreak = tc.undecided
			assert.Equal(t, expected, state)
		})
	}
}
