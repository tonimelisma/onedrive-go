//go:build e2e

package e2e

import (
	"os/exec"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// syncBuffer is a thread-safe bytes.Buffer for capturing subprocess output.
// os/exec writes to cmd.Stdout/Stderr from a goroutine; reading the buffer
// (e.g., in waitForDaemonReady) from the test goroutine is a data race
// without synchronization.
type syncBuffer struct {
	mu  sync.Mutex
	buf []byte
}

// Write implements io.Writer for use as cmd.Stdout/Stderr.
func (sb *syncBuffer) Write(p []byte) (int, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	sb.buf = append(sb.buf, p...)

	return len(p), nil
}

// String returns the accumulated output.
func (sb *syncBuffer) String() string {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	return string(sb.buf)
}

// daemonHandle bundles the command and stderr buffer for daemon tests that
// need to poll daemon output (e.g., waiting for pause acknowledgment).
type daemonHandle struct {
	Cmd        *exec.Cmd
	Stderr     *syncBuffer
	EventsPath string // structured debug-event stream; see ensureDebugEvents
}

// startDaemon starts the sync daemon as a background process and waits for
// it to become ready. It registers a cleanup function that sends SIGTERM and
// logs output. Returns the command handle for signal control.
func startDaemon(
	t *testing.T, cfgPath string, env map[string]string, args ...string,
) *exec.Cmd {
	t.Helper()

	h := startDaemonWithStderr(t, cfgPath, env, args...)

	return h.Cmd
}

// startDaemonWithStderr is like startDaemon but also returns the stderr buffer
// for tests that need to poll daemon output.
func startDaemonWithStderr(
	t *testing.T, cfgPath string, env map[string]string, args ...string,
) *daemonHandle {
	t.Helper()

	daemonArgs := []string{"--config", cfgPath, "--debug"}
	daemonArgs = append(daemonArgs, args...)

	env, eventsPath := ensureDebugEvents(t, env)
	cmd := makeCmd(daemonArgs, env)

	var stdout syncBuffer
	stderr := &syncBuffer{}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr

	noteSyncProcess(t)
	require.NoError(t, cmd.Start(), "failed to start daemon")

	t.Cleanup(func() {
		stopDaemon(t, cmd)

		logCLIExecution(t, daemonArgs, stdout.String(), stderr.String())
	})

	waitForDaemonReady(t, eventsPath)

	return &daemonHandle{Cmd: cmd, Stderr: stderr, EventsPath: eventsPath}
}
