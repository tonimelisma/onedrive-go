package sync

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.5, R-6.8.24
//
// OneDrive's Retry-After is about the drive, not about the file that met it: a
// file that goes away while it waits takes no deadline with it, and what is
// there in its place waits as long.
func TestRunOnce_ARetryAfterOutlivesTheWorkThatWaitedForIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	const pause = time.Hour
	limiter := newThrottleWindowClient(clock.Now, 0, pause)
	eng, syncRoot := newTestEngine(t, limiter.wrap(remote.client(t)))
	installManualClockForTestEngine(eng, clock)

	run := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	syncfixture.WriteLocalFile(t, syncRoot, "first.txt", "first")
	run()
	_, refused, _ := limiter.counts()
	require.Equal(t, 1, refused, "OneDrive asked for a pause")

	// The only file that waits is replaced by another.
	limiter.setBudget(100)
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "first.txt")))
	syncfixture.WriteLocalFile(t, syncRoot, "second.txt", "second")
	for range 3 {
		clock.Advance(pause / 4)
		run()
	}
	requests, _, penalized := limiter.counts()
	assert.Equal(t, 1, requests, "nothing is sent before the time OneDrive gave")
	assert.Zero(t, penalized)

	clock.Advance(pause / 4)
	run()
	assert.Equal(t, map[string]string{"second.txt": "second"}, remote.tree())
}
