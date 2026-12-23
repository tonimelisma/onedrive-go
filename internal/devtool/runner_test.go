package devtool

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.2
//
// A command whose context ends is interrupted and may clean up: it was
// killed, so a sync a benchmark measured could not stop cleanly.
func TestExecRunner_ACanceledCommandIsInterruptedAndMayCleanUp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var output bytes.Buffer
	go func() {
		done <- ExecRunner{}.Run(ctx, dir, os.Environ(), &output, &output, "sh", "-c",
			`trap 'echo cleaned > cleaned; exit 0' INT; : > ready; while :; do sleep 0.05; done`)
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	}, 10*time.Second, 5*time.Millisecond)

	cancel()

	require.ErrorIs(t, <-done, context.Canceled)
	assert.FileExists(t, filepath.Join(dir, "cleaned"), output.String())
}
