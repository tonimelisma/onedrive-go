package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// A watch's bootstrap cleans up after its first sync before the loop can make
// the first full check, so the check never walks a tree housekeeping has not
// cleaned.
//
// Validates: R-2.4.10
//
//stress:repeat
func TestRunWatch_HousekeepingRunsBeforeTheFirstFullCheck(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	partial := filepath.Join(syncRoot, testOwnedPartialName("left.txt"))
	require.NoError(t, os.WriteFile(partial, []byte("left"), 0o600))

	require.NoError(t, rt.finishBootstrap(t.Context(), &passes{executed: true, report: &Report{}}, rt.deps.now()))

	assert.NoFileExists(t, partial, "removed by the start, before the loop can begin the check that is due")
	assert.NotZero(t, rt.resources.refreshAt)
}
