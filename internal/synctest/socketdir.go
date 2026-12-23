package synctest

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ShortSocketDir returns a folder under /tmp for a test's Unix sockets, gone
// when the test ends. macOS limits a socket's path to 104 bytes, and its
// per-test TMPDIR under /var/folders is too long.
func ShortSocketDir(tb testing.TB) string {
	tb.Helper()

	dir, err := os.MkdirTemp("/tmp", "odgo")
	require.NoError(tb, err)
	tb.Cleanup(func() { assert.NoError(tb, os.RemoveAll(dir)) })

	return dir
}
