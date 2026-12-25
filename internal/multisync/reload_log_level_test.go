package multisync

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.1
//
// A config reload hands the file's log_level to the caller's setter, so a
// level changed in config.toml reaches the log file of a running watch
// without a restart (on 2026-11-02 a debug level set for a diagnosis took
// effect only at the next restart).
//
//stress:repeat
func TestOrchestrator_Reload_AppliesTheConfigLogLevel(t *testing.T) {
	rd := testStandaloneMount(t, "personal:loglevel-example-com", "LogLevel")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = filepath.Join(synctest.ShortSocketDir(t), "control.sock")
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	var applied atomic.Value
	cfg.ApplyLogLevel = func(level string) { applied.Store(level) }

	orch := NewOrchestrator(cfg)
	var started atomic.Int32
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)
	require.Eventually(t, func() bool { return started.Load() >= 1 }, synctest.EventWait, 10*time.Millisecond, "the drive starts")

	// #nosec G304 -- cfgPath is a test-owned config path from writeTestConfig.
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	// #nosec G703 -- the same test-owned path.
	require.NoError(t, os.WriteFile(cfgPath, append([]byte("log_level = \"debug\"\n"), data...), 0o600))
	postControlReload(t, cfg.ControlSocketPath)

	require.Eventually(t, func() bool {
		level, ok := applied.Load().(string)

		return ok && level == "debug"
	}, synctest.EventWait, 10*time.Millisecond, "the reload did not hand the new log_level over")

	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.8.1
//
// A reload that is rejected leaves the log level alone too, also when the
// config reads well and only its drives cannot be run.
//
//stress:repeat
func TestOrchestrator_Reload_ARejectedConfigLeavesTheLogLevelAlone(t *testing.T) {
	rd := testStandaloneMount(t, "personal:rejected-example-com", "Rejected")
	cfg := testOrchestratorConfigWithPath(t, writeTestConfig(t, rd.CanonicalID), rd)
	before := cfg.Holder.Config()
	var applied []string
	cfg.ApplyLogLevel = func(level string) { applied = append(applied, level) }
	cfg.ReloadStandaloneMounts = func(*config.Config) (StandaloneMountSelection, error) {
		return StandaloneMountSelection{Mounts: []StandaloneMountConfig{{}}}, nil
	}
	orch := NewOrchestrator(cfg)

	err := orch.reload(t.Context(), syncdomain.SyncBidirectional, syncengine.WatchOptions{},
		map[mountID]*watchRunner{}, make(chan watchRunnerEvent, 1), newParentChildWorkSnapshots())

	require.Error(t, err)
	assert.Empty(t, applied)
	assert.Same(t, before, orch.cfg.Holder.Config())
	require.Len(t, orch.cfg.StandaloneMounts, 1)
	assert.Equal(t, rd.CanonicalID, orch.cfg.StandaloneMounts[0].CanonicalID)
}
