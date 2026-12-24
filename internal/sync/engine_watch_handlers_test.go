package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.8.22
//
//stress:repeat
func TestWatchRuntime_ASnapshotTakenBeforeShutdownIsStillCommitted(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := testWatchRuntime(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := rt.handleWatchLocalObservationBatch(ctx, &syncobserve.LocalObservation{
		Kind: syncobserve.LocalSnapshot,
		Findings: []syncdomain.SkippedItem{{
			Path:   "bad?.txt",
			Reason: syncdomain.IssueInvalidFilename,
			Detail: "invalid filename",
		}},
	})
	require.NoError(t, err)

	issues, err := eng.baseline.ListObservationIssues(t.Context())
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, "bad?.txt", issues[0].Path)
}
