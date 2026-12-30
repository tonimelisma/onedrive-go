//go:build linux

package synctest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CI runs this one by itself to prove that the tests with real mounts run there
// (scripts/ci-allow-mounts.sh).
//
// Validates: R-6.2.15
func TestRunWithMounts_MountsAFolderAndADisk(t *testing.T) {
	t.Parallel()
	if !RunWithMounts(t) {
		return
	}

	disk, target := NewDisk(t), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(disk, "a.txt"), []byte("a"), 0o600))
	unmount := BindMount(t, disk, target)
	assert.FileExists(t, filepath.Join(target, "a.txt"))
	unmount()
	assert.NoFileExists(t, filepath.Join(target, "a.txt"))
}

// Without a mount namespace of its own the child is refused every mount, as on a system that
// lets anybody make the namespaces and nobody mount in them. The test is skipped before
// it begins: a skip later on can come from a goroutine that is not the test's.
//
// Validates: R-6.2.15
func TestRunWithMounts_WhereMountsAreRefusedTheTestDoesNotBegin(t *testing.T) {
	t.Parallel()
	const began = "the test began"
	if InChild(t) {
		RunWithMounts(t)
		assert.Fail(t, began)

		return
	}

	namespace := namespacesOf(syscall.CLONE_NEWUSER)
	skipWithoutNamespaces(t, namespace)
	result := runInChildWithin(t, childTestTimeout, namespace)
	assert.Equal(t, 0, result.ExitCode, result.Output)
	assert.NotContains(t, result.Output, began)
	assert.Contains(t, result.Output, "--- SKIP: "+t.Name()+" ")
}
