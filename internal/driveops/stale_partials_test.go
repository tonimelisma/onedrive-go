package driveops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func TestCleanStalePartials(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Create an owned partial file (should be deleted).
	partialPath := filepath.Join(dir, synctree.TransferArtifactPrefix+"download.txt"+downloadPartialSuffix)
	require.NoError(t, os.WriteFile(partialPath, []byte("partial"), 0o600))

	// Create a regular file (should be preserved).
	regularPath := filepath.Join(dir, "document.txt")
	require.NoError(t, os.WriteFile(regularPath, []byte("content"), 0o600))
	userPartialPath := filepath.Join(dir, "user.partial")
	require.NoError(t, os.WriteFile(userPartialPath, []byte("user"), 0o600))

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	// .partial file should be gone.
	_, statErr := os.Stat(partialPath)
	assert.True(t, os.IsNotExist(statErr), "partial file should have been deleted")

	// Regular file should still exist.
	_, statErr = os.Stat(regularPath)
	require.NoError(t, statErr, "regular file should be preserved")
	assert.FileExists(t, userPartialPath, "arbitrary user .partial file should be preserved by default")
}

func TestCleanStalePartials_EmptyDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

func TestCleanStalePartials_NestedDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Create nested directories with .partial files.
	subDir := filepath.Join(dir, "a", "b")
	require.NoError(t, os.MkdirAll(subDir, 0o700))

	partialPath := filepath.Join(subDir, synctree.TransferArtifactPrefix+"deep.bin"+downloadPartialSuffix)
	require.NoError(t, os.WriteFile(partialPath, []byte("nested"), 0o600))

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	_, statErr := os.Stat(partialPath)
	assert.True(t, os.IsNotExist(statErr), "nested partial should have been deleted")
}

// Validates: R-2.4.10, R-6.2.7
func TestCleanStalePartials_LeavesAFolderThatIsNotSynced(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	childDir := filepath.Join(dir, "Shortcuts", "Docs")
	require.NoError(t, os.MkdirAll(childDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(childDir, synctree.TransferArtifactPrefix+"child.txt"+downloadPartialSuffix), []byte("child"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, synctree.TransferArtifactPrefix+"root.txt"+downloadPartialSuffix), []byte("root"), 0o600))

	n, err := CleanStalePartials(
		mustOpenSyncTree(t, dir),
		testLogger(t),
		PartialCleanupOptions{
			IsSynced: func(relPath string) bool { return relPath != "Shortcuts/Docs" },
		},
	)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	assert.NoFileExists(t, filepath.Join(dir, synctree.TransferArtifactPrefix+"root.txt"+downloadPartialSuffix))
	assert.FileExists(t, filepath.Join(childDir, synctree.TransferArtifactPrefix+"child.txt"+downloadPartialSuffix))
}

func TestCleanStalePartials_MultipleFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Create 3 .partial files.
	for _, name := range []string{
		synctree.TransferArtifactPrefix + "a.txt" + downloadPartialSuffix,
		synctree.TransferArtifactPrefix + "b.txt" + downloadPartialSuffix,
		synctree.TransferArtifactPrefix + "c.txt" + downloadPartialSuffix,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600))
	}

	// Create a non-partial file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep"), 0o600))

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	// All partials gone.
	for _, name := range []string{
		synctree.TransferArtifactPrefix + "a.txt" + downloadPartialSuffix,
		synctree.TransferArtifactPrefix + "b.txt" + downloadPartialSuffix,
		synctree.TransferArtifactPrefix + "c.txt" + downloadPartialSuffix,
	} {
		_, statErr := os.Stat(filepath.Join(dir, name))
		assert.True(t, os.IsNotExist(statErr), "%s should have been deleted", name)
	}

	// Non-partial preserved.
	_, statErr := os.Stat(filepath.Join(dir, "keep.txt"))
	assert.NoError(t, statErr)
}

func TestCleanStalePartials_KeepsPartialsItDoesNotOwn(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	userPartialPath := filepath.Join(dir, "user.partial")
	require.NoError(t, os.WriteFile(userPartialPath, []byte("user"), 0o600))

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.FileExists(t, userPartialPath)
}

func TestCleanStalePartials_PermissionError(t *testing.T) {
	t.Parallel()

	if os.Getuid() == 0 {
		t.Skip("test requires non-root user")
	}

	dir := t.TempDir()

	// Create a restricted subdirectory containing a .partial file.
	restricted := filepath.Join(dir, "restricted")
	require.NoError(t, os.MkdirAll(restricted, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(restricted, synctree.TransferArtifactPrefix+"hidden.txt"+downloadPartialSuffix), []byte("x"), 0o600))

	// Create an accessible .partial at the top level.
	topPartial := filepath.Join(dir, synctree.TransferArtifactPrefix+"top.txt"+downloadPartialSuffix)
	require.NoError(t, os.WriteFile(topPartial, []byte("y"), 0o600))

	// Remove read+execute permission on the subdirectory.
	setTestDirPermissions(t, restricted, 0o000)
	t.Cleanup(func() { setTestDirPermissions(t, restricted, 0o700) })

	// Should still delete the accessible .partial and not panic.
	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	// Top-level partial deleted.
	_, statErr := os.Stat(topPartial)
	assert.True(t, os.IsNotExist(statErr), "accessible partial should have been deleted")
}

// Validates: R-6.6.30
//
// A partial the cleanup cannot remove is returned, named, and does not stop
// the walk: the partials it can remove still go, and the count says how many.
// The caller can so tell a clean run from a refused one and warn once.
func TestCleanStalePartials_ReturnsEveryPartialItCannotRemove(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}

	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o700))
	firstStuck := synctree.TransferArtifactPrefix + "first.txt" + downloadPartialSuffix
	secondStuck := synctree.TransferArtifactPrefix + "second.txt" + downloadPartialSuffix
	require.NoError(t, os.WriteFile(filepath.Join(locked, firstStuck), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(locked, secondStuck), []byte("x"), 0o600))
	removable := filepath.Join(dir, synctree.TransferArtifactPrefix+"top.txt"+downloadPartialSuffix)
	require.NoError(t, os.WriteFile(removable, []byte("y"), 0o600))

	// The walk sees both partials and neither can be unlinked.
	makeReadOnlyForTest(t, locked)

	n, err := CleanStalePartials(mustOpenSyncTree(t, dir), testLogger(t), PartialCleanupOptions{})

	require.Error(t, err)
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), filepath.Join("locked", firstStuck))
	assert.Contains(t, err.Error(), filepath.Join("locked", secondStuck))
	assert.Equal(t, 1, n, "the count is what was removed, failures or not")
	assert.NoFileExists(t, removable)
	assert.FileExists(t, filepath.Join(locked, firstStuck))
	assert.FileExists(t, filepath.Join(locked, secondStuck))
}

func TestCleanStalePartials_NonexistentDir(t *testing.T) {
	t.Parallel()

	_, err := CleanStalePartials(
		mustOpenSyncTree(t, "/nonexistent/path/that/does/not/exist"),
		testLogger(t),
		PartialCleanupOptions{},
	)
	assert.Error(t, err)
}

// Two partials are of one download when they hold the same version of the same
// file, however a disk spells it and whether a stuck write held the first one.
//
// Validates: R-5.2.2
func TestPartialOf_IsOneForAVersionOfAFile(t *testing.T) {
	t.Parallel()

	v1 := DownloadOpts{RemoteETag: "v1"}
	long := strings.Repeat("\u00e9", 125)
	for _, tc := range []struct {
		name, partial, want string
		same                bool
	}{
		{name: "the same", partial: DownloadPartialPath("docs/a", v1), want: DownloadPartialPath("docs/a", v1), same: true},
		{name: "decomposed", partial: DownloadPartialPath("e\u0301/e\u0301", v1), want: DownloadPartialPath("\u00e9/\u00e9", v1), same: true},
		{
			name:    "long and decomposed",
			partial: DownloadPartialPath(strings.Repeat("e\u0301", 125), v1), want: DownloadPartialPath(long, v1), same: true,
		},
		{
			name:    "single-use",
			partial: downloadPartialName("a", partialVersionTag(v1)+singleUsePartialTag+"7", v1), want: DownloadPartialPath("a", v1), same: true,
		},
		{name: "another version", partial: DownloadPartialPath("a", v1), want: DownloadPartialPath("a", DownloadOpts{RemoteETag: "v2"})},
		{name: "another folder", partial: DownloadPartialPath("docs/a", v1), want: DownloadPartialPath("a", v1)},
		{name: "another file", partial: DownloadPartialPath("a", v1), want: DownloadPartialPath("b", v1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.same, PartialOf(tc.partial) == PartialOf(tc.want), "%s, %s", tc.partial, tc.want)
		})
	}
}
