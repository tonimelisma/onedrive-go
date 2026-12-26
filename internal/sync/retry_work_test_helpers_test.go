package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func listRetryWorkForTest(t *testing.T, store *syncstore.SyncStore, ctx context.Context) []syncstore.RetryWorkRow {
	t.Helper()

	rows, err := store.ListRetryWork(ctx)
	require.NoError(t, err)
	return rows
}

func actionableObservationIssuesForTest(t *testing.T, store *syncstore.SyncStore, ctx context.Context) []syncdomain.ObservationIssueRow {
	t.Helper()

	rows, err := store.ListObservationIssues(ctx)
	require.NoError(t, err)
	return rows
}

// testRetryWork is the work does says (syncstore.RetryWorkForTest) of the item at path.
func testRetryWork(path, oldPath, does string) syncstore.RetryWork {
	return syncstore.RetryWorkForTest(syncfixture.ItemAt(path), does, path, oldPath)
}

func testDelayedRetryWorkRow(path, oldPath, does string, attempts int, nextRetryAt int64) *syncstore.RetryWorkRow {
	return &syncstore.RetryWorkRow{RetryWork: testRetryWork(path, oldPath, does), AttemptCount: attempts, NextRetryAt: nextRetryAt}
}
