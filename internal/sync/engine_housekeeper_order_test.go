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
// the first full check.
//
// Validates: R-2.4.10
//
//stress:repeat
func TestRunWatch_HousekeepingRunsBeforeTheFirstFullCheck(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	sessions := saveStaleEngineSession(t, filepath.Join(filepath.Dir(syncRoot), "data"))

	rt.finishBootstrap(t.Context(), &passes{executed: true, report: &Report{}}, rt.deps.now())

	left, err := os.ReadDir(sessions)
	require.NoError(t, err)
	assert.Empty(t, left, "removed by the start, before the loop can begin the check that is due")
	until, err := rt.untilFullCheck(t.Context())
	require.NoError(t, err)
	assert.Zero(t, until, "the check is still to come")
}
