package multisync

import (
	"context"
	"testing"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// runWatchOf is orch.RunWatch, bidirectional with default options as every
// test here runs it, as a run for RunInBackground or RunWithin.
func runWatchOf(orch *Orchestrator) func(context.Context) error {
	return func(ctx context.Context) error {
		return orch.RunWatch(ctx, syncdomain.SyncBidirectional, syncengine.WatchOptions{})
	}
}

// runWatchInBackground runs orch.RunWatch in the background
// (RunInBackground, runWatchOf).
func runWatchInBackground(t *testing.T, orch *Orchestrator) (context.CancelFunc, <-chan error) {
	t.Helper()

	return synctest.RunInBackground(t, t.Context(), runWatchOf(orch))
}

// runOnceInBackground runs orch.RunOnce, bidirectional with default options,
// in the background (RunInBackground). The pass writes the result before its
// nil arrives on the channel, so the test reads the result after receiving.
func runOnceInBackground(t *testing.T, orch *Orchestrator) (*RunOnceResult, <-chan error) {
	t.Helper()

	result := &RunOnceResult{}
	_, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
		*result = orch.RunOnce(ctx, syncdomain.SyncBidirectional, syncengine.RunOptions{})
		return nil
	})

	return result, done
}
