package syncstoretest

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func SaveObservationCursorForTest(t *testing.T, mgr *syncstore.SyncStore, ctx context.Context, driveID string, cursor string) {
	t.Helper()
	require.NoError(t, CommitObservation(ctx, mgr, nil, cursor, driveid.New(driveID)))
}

// SaveNextFullCheckForTest makes the next full check of OneDrive due at.
func SaveNextFullCheckForTest(t *testing.T, mgr *syncstore.SyncStore, at time.Time) {
	t.Helper()
	require.NoError(t, mgr.UpdateObservationStateForTest(t.Context(), func(state *syncdomain.ObservationState) {
		state.NextFullRemoteRefreshAt = syncdomain.StoredTimeNano(at)
	}))
}

func ReadObservationCursorForTest(t *testing.T, mgr *syncstore.SyncStore, ctx context.Context, expectedDriveID string) string {
	t.Helper()

	state, err := mgr.ReadObservationState(ctx)
	require.NoError(t, err)
	if expectedDriveID != "" && (!state.ContentDriveID.IsZero() || state.Cursor != "") {
		require.Equal(t, driveid.New(expectedDriveID).String(), state.ContentDriveID.String())
	}

	return state.Cursor
}

//nolint:gochecknoglobals // sync tests share one schema template cache to amortize repeated store initialization cost.
var (
	testStoreTemplateOnce stdsync.Once
	testStoreTemplateData []byte
	errTestStoreTemplate  error
)

// TestStoreHooks are the hooks of a test's store: it skips the waits for
// the disk, which a store thrown away with its temp directory does not need,
// and keeps its database for RawDB.
func TestStoreHooks(tb testing.TB) syncstore.Hooks {
	tb.Helper()

	return WithRawDB(tb, syncstore.Hooks{SkipFsync: true})
}

// NewTestStore opens a store of the canonical schema in a temp directory, on
// the wall clock.
func NewTestStore(tb testing.TB) *syncstore.SyncStore {
	tb.Helper()

	return NewTestStoreOn(tb, nil)
}

// NewTestStoreOn is NewTestStore on the clock now, which dates the store's
// delete-ledger rows, retry timing and pending-create intents.
func NewTestStoreOn(tb testing.TB, now func() time.Time) *syncstore.SyncStore {
	tb.Helper()

	dbPath := filepath.Join(tb.TempDir(), "test.db")
	ctx := synctest.TestContext(tb)
	require.NoError(tb, os.WriteFile(dbPath, LoadTestStoreTemplate(tb), 0o600), "WriteFile(%q)", dbPath)

	mgr, err := syncstore.OpenSyncStoreForTest(ctx, dbPath, synctest.TestLogger(tb), false, now, TestStoreHooks(tb))
	require.NoError(tb, err, "NewSyncStore(%q)", dbPath)

	tb.Cleanup(func() {
		assert.NoError(tb, mgr.Close(context.Background()), "Close()")
	})

	return mgr
}

func LoadTestStoreTemplate(tb testing.TB) []byte {
	tb.Helper()

	testStoreTemplateOnce.Do(func() {
		templateDir, err := os.MkdirTemp("", "sync-store-template-")
		if err != nil {
			errTestStoreTemplate = fmt.Errorf("create sync store template dir: %w", err)
			return
		}
		defer os.RemoveAll(templateDir) //nolint:errcheck // a leftover template directory under the test temp root costs nothing

		templatePath := filepath.Join(templateDir, "template.db")
		store, err := syncstore.NewSyncStore(context.Background(), templatePath, slog.New(slog.DiscardHandler))
		if err != nil {
			errTestStoreTemplate = fmt.Errorf("create sync store template: %w", err)
			return
		}
		if closeErr := store.Close(context.Background()); closeErr != nil {
			errTestStoreTemplate = fmt.Errorf("close sync store template: %w", closeErr)
			return
		}

		//nolint:gosec // templatePath is created by this helper inside a private temp dir.
		testStoreTemplateData, err = os.ReadFile(templatePath)
		if err != nil {
			errTestStoreTemplate = fmt.Errorf("read sync store template: %w", err)
		}
	})

	require.NoError(tb, errTestStoreTemplate)

	return append([]byte(nil), testStoreTemplateData...)
}
