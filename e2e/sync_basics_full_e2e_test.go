//go:build e2e && e2e_full

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestE2E_Sync_Conflicts(t *testing.T) {
	registerLogDump(t)

	syncDir := t.TempDir()
	cfgPath, env := writeIsolatedSharedRootSyncConfig(t, syncDir)

	testFolder := fmt.Sprintf("e2e-fast-conflict-%d", time.Now().UnixNano())

	localDir := filepath.Join(syncDir, testFolder)
	require.NoError(t, os.MkdirAll(localDir, 0o700))
	conflictFile := filepath.Join(localDir, "conflict.txt")
	require.NoError(t, os.WriteFile(conflictFile, []byte("original"), 0o600))

	runSyncThroughTransientFailures(t, cfgPath, env, "--upload-only")
	waitForRemoteFixtureSeedVisible(t, cfgPath, env, drive, "/"+testFolder+"/conflict.txt")

	require.NoError(t, os.WriteFile(conflictFile, []byte("local edit"), 0o600))
	putRemoteFile(t, cfgPath, env, "/"+testFolder+"/conflict.txt", "remote edit")
	// Single pass by design: this pass's own summary must report the conflict
	// it resolved; a conflict copy is not work left, and the pass may leave
	// work a transient failure causes.
	out, _ := runSyncPass(t, cfgPath, env)
	assertOutputContains(t, out, "Conflict, kept both versions of")

	content := mustReadFile(t, conflictFile)
	assert.Equal(t, "remote edit", string(content))
	// conflict.txt existed before the put replaced it, so its name proves
	// nothing: wait for the content the put wrote.
	waitForRemoteFileContent(t, cfgPath, env, "/"+testFolder+"/conflict.txt", "remote edit")
	assertConflictCopyContains(t, localDir, "conflict", "local edit")
	// Single pass by design: the next pass after convergence must change nothing.
	assertSyncLeavesLocalTreeStable(t, cfgPath, env, localDir, "sync")
}

func TestE2E_Sync_DriveRemoveAndReAdd(t *testing.T) {
	registerLogDump(t)

	syncDir := t.TempDir()

	env := isolatedClient(t, drive)

	testFolder := fmt.Sprintf("e2e-sync-readd-%d", time.Now().UnixNano())
	t.Cleanup(func() { cleanupRemoteFolder(t, testFolder) })

	writeConfig := func(t *testing.T) string {
		t.Helper()

		content := fmt.Sprintf(`["%s"]
sync_dir = %q
`, drive, syncDir)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))

		return cfgPath
	}

	localDir := filepath.Join(syncDir, testFolder)
	require.NoError(t, os.MkdirAll(localDir, 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(localDir, "file1.txt"), []byte("first file\n"), 0o600))

	cfgPath := writeConfig(t)
	out, _ := runSyncThroughTransientFailures(t, cfgPath, env, "--upload-only")
	assertOutputContains(t, out, "(upload only)")

	firstRelPath := filepath.ToSlash(filepath.Join(testFolder, "file1.txt"))
	requireBaselinePathPresent(t, env, firstRelPath)

	emptyConfig := filepath.Join(t.TempDir(), "empty.toml")
	require.NoError(t, os.WriteFile(emptyConfig, []byte(""), 0o600))

	cfgPath2 := writeConfig(t)

	require.NoError(t, os.WriteFile(
		filepath.Join(localDir, "file2.txt"), []byte("second file\n"), 0o600))

	out, _ = runSyncThroughTransientFailures(t, cfgPath2, env, "--upload-only")
	assertOutputContains(t, out, "(upload only)")

	secondRelPath := filepath.ToSlash(filepath.Join(testFolder, "file2.txt"))
	requireBaselinePathPresent(t, env, firstRelPath)
	requireBaselinePathPresent(t, env, secondRelPath)
}
