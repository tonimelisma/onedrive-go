package sync

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.6.28, R-2.1.7
//
// An upload that fails in passing and whose retry goes through while the same
// pass still runs is not work the run left: the run leaves what is not done
// when it ends, not what failed on the way.
func TestRunOnce_AFailureTheSamePassFinishesIsNotLeft(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client := remote.client(t)
	client.UploadCreatingFn = nil // creates go through Upload
	upload := client.UploadFn
	clock := syncfixture.NewManualClock(time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC))
	var calls atomic.Int32
	client.UploadFn = func(
		ctx context.Context, d driveid.ID, parentID, name string, content io.ReaderAt, size int64,
		mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if calls.Add(1) == 1 {
			return nil, &graph.GraphError{StatusCode: http.StatusBadGateway, Message: "bad gateway", Err: graph.ErrServerError}
		}
		clock.Advance(time.Minute) // the other upload takes longer than the retry waits

		return upload(ctx, d, parentID, name, content, size, mtime, progress)
	}
	eng, syncRoot := newTestEngine(t, client)
	eng.hooks.serializeWorkers = true // the failure is recorded before the other upload starts
	installManualClockForTestEngine(eng, clock)
	syncfixture.WriteLocalFile(t, syncRoot, "a.txt", "alpha\n")
	syncfixture.WriteLocalFile(t, syncRoot, "b.txt", "beta\n")

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 2, remote.uploads, "both files are on OneDrive")
	assert.Equal(t, 1, report.Failed, "the first try: %v", report.Errors)
	assert.False(t, report.LeftWork().Any(), "%+v", report.LeftWork())
}
