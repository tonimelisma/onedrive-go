package multisync

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The end of a watch leaves why it ended.
//
// Validates: R-6.6.42
//
//stress:repeat
func TestRunWatch_LogsWhyItStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, socketPath string, cancel context.CancelFunc)
		want logWant
	}{
		{
			name: "stop request",
			stop: func(t *testing.T, socketPath string, _ context.CancelFunc) {
				t.Helper()
				status, _ := sendControlRequest(t, socketPath, http.MethodPost, synccontrol.PathStop)
				assert.Equal(t, http.StatusOK, status)
			},
			want: logWant{level: slog.LevelInfo, message: "Stopping: a stop was requested"},
		},
		{
			name: "interrupt",
			stop: func(_ *testing.T, _ string, cancel context.CancelFunc) { cancel() },
			want: logWant{level: slog.LevelInfo, message: "Stopping: interrupted", has: []string{"cause"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rd := testStandaloneMount(t, "personal:watch-end-example-com", "End")
			cfgPath := writeTestConfig(t, rd.CanonicalID)
			require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
			rd.Paused = true
			cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
			cfg.ControlSocketPath = filepath.Join(synctest.ShortSocketDir(t), "control.sock")
			capture, logger := synctest.NewLogCapture()
			cfg.Logger = logger
			ready := make(chan struct{}, 1)
			cfg.WatchLifecycle = func(event *WatchLifecycleEvent) {
				if event.Phase == WatchReady {
					ready <- struct{}{}
				}
			}

			cancel, done := runWatchInBackground(t, NewOrchestrator(cfg))
			synctest.ReceiveWithin(t, ready, "the watch to be ready")
			tc.stop(t, cfg.ControlSocketPath, cancel)
			require.NoError(t, synctest.ReceiveWithin(t, done, "RunWatch to return"))

			assertLogged(t, capture, []logWant{tc.want})
		})
	}
}
