package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// sanitizeTestName replaces characters invalid in filenames.
func sanitizeTestName(name string) string {
	return strings.NewReplacer("/", "_", " ", "_", ":", "_").Replace(name)
}

// debugLogFileName is a test's debug log file name.
func debugLogFileName(testName string) string {
	return sanitizeTestName(testName) + ".log"
}

// appendDebugLogChunk appends content to a per-test debug log.
func appendDebugLogChunk(path, content string) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // the per-test debug log under the suite's own log dir
	if err != nil {
		return fmt.Errorf("opening debug log %s: %w", path, err)
	}
	defer func() {
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
	}()

	if _, err = f.WriteString(content); err != nil {
		return fmt.Errorf("writing debug log %s: %w", path, err)
	}

	return nil
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // callers pass paths inside their own sync dir or temp dir
	require.NoError(t, err)
	return data
}
