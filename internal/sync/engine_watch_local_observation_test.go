package sync

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.8.8, R-6.6.17
//
//stress:repeat
func TestLoop_AScanReplacesLocalTruth(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(inputs *engineInputs) {
		inputs.PerfCollector = perf.NewCollector(nil)
	})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	require.NoError(t, eng.store.ReplaceLocalStateForTest(t.Context(), []syncdomain.LocalStateRow{
		{Path: "stale.txt", ItemType: syncdomain.ItemTypeFile},
	}))

	err := rt.handleLocalScan(t.Context(), &syncobserve.ScanResult{
		Rows: []syncdomain.LocalStateRow{
			{Path: "fresh.txt", ItemType: syncdomain.ItemTypeFile, Hash: "fresh"},
		},
	})
	require.NoError(t, err)

	rows, err := eng.store.ListLocalState(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []syncdomain.LocalStateRow{{Path: "fresh.txt", ItemType: syncdomain.ItemTypeFile, Hash: "fresh"}}, rows)

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate())
	assert.Equal(t, 1, eng.collector().Snapshot().LocalObservationFullSnapshotReplacementCount)
}

// Validates: R-6.6.30
// The initial pass's periodic wait line repeats only when its counts moved;
// an unchanged tick goes to Debug.
//
//stress:repeat
func TestLoop_BootstrapWaitLogsOnlyWhenCountsChange(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	var logBuf bytes.Buffer
	rt.deps.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	for range 3 {
		rt.logPassWait(t.Context())
	}
	assert.Equal(t, 1, strings.Count(logBuf.String(), "Waiting for the remaining changes to finish"))

	rt.sched.Running(&syncexec.StepWork{ID: 1 << 40, Step: syncexec.UploadForTest(0), Path: "running.txt"})
	rt.logPassWait(t.Context())
	assert.Equal(t, 2, strings.Count(logBuf.String(), "Waiting for the remaining changes to finish"))
}
