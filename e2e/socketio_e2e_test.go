//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Validates: R-2.8.5
func TestE2E_SyncWatch_WebsocketDisabledLongPollRegression(t *testing.T) {
	registerLogDump(t)

	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfigWithOptions(t, syncDir, "poll_interval = \"5m\"\nwebsocket = false\n")
	env, eventsPath := withSocketIODebugEvents(t, env)
	opsCfgPath := writeMinimalConfig(t)

	testFolder := fmt.Sprintf("e2e-watch-nowebsocket-%d", time.Now().UnixNano())
	t.Cleanup(func() { cleanupRemoteFolder(t, testFolder) })

	daemon := startDaemon(t, cfgPath, env,
		"--drive", drive, "sync", "--watch", "--upload-only")

	const uploadContent = "websocket disabled regression\n"
	localDir := filepath.Join(syncDir, testFolder)
	require.NoError(t, os.MkdirAll(localDir, 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(localDir, "upload.txt"),
		[]byte(uploadContent),
		0o600,
	))

	// Wait for the full size, not only the name: the upload creates the file
	// empty first, and stopping the daemon in between leaves it empty
	// (LI-20261110-01).
	waitForRemoteStatSize(t, opsCfgPath, nil, "/"+testFolder+"/upload.txt", int64(len(uploadContent)), 3*time.Minute)

	require.NoError(t, daemon.Process.Signal(syscall.SIGTERM))
	waitForDaemonExit(t, daemon)
	assertNoSocketIOConnected(t, eventsPath)
}
