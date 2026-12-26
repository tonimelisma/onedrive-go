package syncstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// seedBlockScopeForTest writes key's block_scopes row, which work blocked
// under key references (the database refuses the blocked row without it).
func seedBlockScopeForTest(t *testing.T, store *SyncStore, key syncdomain.ScopeKey) {
	t.Helper()

	require.NoError(t, store.UpsertBlockScope(t.Context(),
		syncfixture.TestBlockScope(key, time.Minute, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))))
}

func testBlockedRetryWorkRow(path, oldPath, does string, scopeKey syncdomain.ScopeKey, attempts int) *RetryWorkRow {
	return &RetryWorkRow{RetryWork: testRetryWork(path, oldPath, does), ScopeKey: scopeKey, AttemptCount: attempts}
}

func testObservationState(
	contentDriveID driveid.ID,
	cursor string,
	nextFullRemoteRefreshAt int64,
) syncdomain.ObservationState {
	return syncdomain.ObservationState{
		ContentDriveID:          contentDriveID,
		Cursor:                  cursor,
		NextFullRemoteRefreshAt: nextFullRemoteRefreshAt,
	}
}

// testRetryWork is the work does says (syncstore.RetryWorkForTest) of the item at path.
func testRetryWork(path, oldPath, does string) RetryWork {
	return RetryWorkForTest(syncfixture.ItemAt(path), does, path, oldPath)
}

func testDelayedRetryWorkRow(path, oldPath, does string, attempts int, nextRetryAt int64) *RetryWorkRow {
	return &RetryWorkRow{RetryWork: testRetryWork(path, oldPath, does), AttemptCount: attempts, NextRetryAt: nextRetryAt}
}
