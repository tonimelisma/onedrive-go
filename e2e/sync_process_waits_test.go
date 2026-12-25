package e2e

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file has no build tags, so its test runs in the untagged quick lane
// without an account.

// syncProcessTests names the top-level tests that have a sync process of
// their own running (noteSyncProcess).
//
//nolint:gochecknoglobals // a started process and a later wait share nothing narrower than the test's name.
var syncProcessTests sync.Map

// errNameOnlyWait refuses a wait for a name while the test's own sync process
// may be uploading the file.
var errNameOnlyWait = errors.New("a sync process this test started may still be uploading the file, " +
	"whose name shows before its content: wait with waitForRemoteStatSize or waitForRemoteFileContent")

// noteSyncProcess records that t's top-level test started a sync process,
// until t ends. Every helper that starts one calls it.
func noteSyncProcess(t *testing.T) {
	t.Helper()

	name := topLevelTestName(t)
	syncProcessTests.Store(name, true)
	t.Cleanup(func() { syncProcessTests.Delete(name) })
}

// nameOnlyWaitRefusal returns errNameOnlyWait when t's top-level test has a
// sync process: a new file is created empty under its final name and filled
// by a second request, so a test that stops the process on the name alone can
// leave the empty file behind (LI-20261110-01).
func nameOnlyWaitRefusal(t *testing.T) error {
	t.Helper()

	if _, running := syncProcessTests.Load(topLevelTestName(t)); running {
		return errNameOnlyWait
	}

	return nil
}

func topLevelTestName(t *testing.T) string {
	t.Helper()

	name, _, _ := strings.Cut(t.Name(), "/")

	return name
}

// Validates: R-6.10.17
func TestNameOnlyWaitIsRefusedWhileTheTestHasASyncProcess(t *testing.T) {
	t.Parallel()

	require.NoError(t, nameOnlyWaitRefusal(t))

	t.Run("a subtest starts one", func(t *testing.T) {
		noteSyncProcess(t)
		require.ErrorIs(t, nameOnlyWaitRefusal(t), errNameOnlyWait)
		t.Run("its own subtest waits", func(t *testing.T) {
			require.ErrorIs(t, nameOnlyWaitRefusal(t), errNameOnlyWait)
		})
	})

	assert.NoError(t, nameOnlyWaitRefusal(t), "the process ended with the subtest that started it")
}
