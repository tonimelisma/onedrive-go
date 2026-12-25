package devtool

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeStub writes the script content to path, for a test to run in place of
// a program. It holds syscall.ForkLock meanwhile, as the os package does
// around a descriptor a child must not get: a program another test starts
// would hold the file open for writing until its exec, and the kernel refuses
// to run a file open for writing ("text file busy").
func writeStub(t *testing.T, path, content string) {
	t.Helper()

	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte(content), 0o700) //nolint:gosec // a script the test runs has to be executable
	syscall.ForkLock.RUnlock()
	require.NoError(t, err)
}

// Validates: R-6.10.26
//
// A stub runs as soon as it is written, whatever programs the tests beside
// this one start meanwhile.
func TestWriteStub_RunsWhileOtherTestsStartPrograms(t *testing.T) {
	t.Parallel()

	const stubs, writers = 100, 8
	dir := t.TempDir()
	var group sync.WaitGroup
	for writer := range writers {
		group.Go(func() {
			for i := range stubs {
				path := filepath.Join(dir, strconv.Itoa(writer)+"-"+strconv.Itoa(i))
				writeStub(t, path, "#!/bin/sh\n")
				assert.NoError(t, exec.CommandContext(t.Context(), path).Run())
			}
		})
	}
	group.Wait()
}
