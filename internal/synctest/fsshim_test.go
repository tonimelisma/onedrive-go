package synctest

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func shimmedTree(t *testing.T, wrap func(synctree.Handle) synctree.Handle) (*synctree.Root, string) {
	t.Helper()

	dir := t.TempDir()
	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	return tree.Interpose(wrap), dir
}

func storedNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

func writeTreeFile(t *testing.T, tree *synctree.Root, rel, content string) {
	t.Helper()

	f, err := tree.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// Validates: R-2.12.4
func TestCaseInsensitive_VariantNamesAreTheStoredEntry(t *testing.T) {
	t.Parallel()

	tree, dir := shimmedTree(t, CaseInsensitive)
	_, mkdirErr := tree.MkdirExact("Docs")
	require.NoError(t, mkdirErr)
	writeTreeFile(t, tree, "Docs/Readme.txt", "first")

	upper, err := tree.Lstat("DOCS/README.TXT")
	require.NoError(t, err, "a case variant finds the entry")
	stored, err := tree.Lstat("Docs/Readme.txt")
	require.NoError(t, err)
	assert.True(t, synctree.SameFile(upper, stored), "a variant is the same inode, as a hard link to it would be")

	writeTreeFile(t, tree, "docs/README.txt", "second")
	assert.Equal(t, []string{"Docs"}, storedNames(t, dir))
	assert.Equal(t, []string{"Readme.txt"}, storedNames(t, filepath.Join(dir, "Docs")), "creating a variant opens the stored entry")
	data, err := os.ReadFile(filepath.Join(dir, "Docs", "Readme.txt")) //nolint:gosec // the test's own temp tree
	require.NoError(t, err)
	assert.Equal(t, "second", string(data))

	entries, err := tree.ReadDir("DOCS")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "Readme.txt", entries[0].Name(), "listings keep the stored spelling")
}

// Validates: R-2.12.4
func TestCaseInsensitive_UnicodeFormVariantsAreOneName(t *testing.T) {
	t.Parallel()

	tree, dir := shimmedTree(t, CaseInsensitive)
	composed, decomposed := "café.txt", "café.txt"
	writeTreeFile(t, tree, composed, "x")

	_, err := tree.Stat(decomposed)
	require.NoError(t, err)
	assert.Equal(t, []string{composed}, storedNames(t, dir))
}

// Validates: R-2.12.4
func TestCaseInsensitive_RenameRespellsOrReplaces(t *testing.T) {
	t.Parallel()

	tree, dir := shimmedTree(t, CaseInsensitive)
	writeTreeFile(t, tree, "edit.txt", "edit")
	_, err := tree.Rename("edit.txt", "EDIT.txt")
	require.NoError(t, err)
	assert.Equal(t, []string{"EDIT.txt"}, storedNames(t, dir), "a rename onto its own variant respells the entry")

	writeTreeFile(t, tree, "other.txt", "other")
	_, err = tree.Rename("other.txt", "edit.TXT")
	require.NoError(t, err)
	assert.Equal(t, []string{"edit.TXT"}, storedNames(t, dir), "a rename onto another entry's variant replaces it")
	data, err := os.ReadFile(filepath.Join(dir, "edit.TXT")) //nolint:gosec // the test's own temp tree
	require.NoError(t, err)
	assert.Equal(t, "other", string(data))
}

// Validates: R-2.10.60, R-2.10.61
func TestErrnoShim_FailsMatchingOperationsUntilHealed(t *testing.T) {
	t.Parallel()

	shim := NewErrnoShim(
		ErrnoRule{Op: FSOpWrite, Path: "full", Errno: syscall.ENOSPC},
		ErrnoRule{Op: FSOpRename, Path: "ro", Errno: syscall.EROFS},
		ErrnoRule{Op: FSOpOpen, Path: "bad", Errno: syscall.EIO},
	)
	tree, dir := shimmedTree(t, shim.Wrap)
	for _, sub := range []string{"full", "ro", "bad", "fine"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, sub), 0o700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fine", "f"), []byte("x"), 0o600))

	_, err := tree.OpenFile("full/new", os.O_CREATE|os.O_WRONLY, 0o600)
	require.ErrorIs(t, err, syscall.ENOSPC)
	dirFile, err := tree.Open("full")
	require.NoError(t, err, "a read under the full path is not a write")
	require.NoError(t, dirFile.Close())

	_, err = tree.Rename("fine/f", "ro/f")
	require.ErrorIs(t, err, syscall.EROFS, "a rename matches by either name")

	_, err = tree.ReadDir("bad")
	require.ErrorIs(t, err, syscall.EIO, "directory reads go through the shim too")
	walkErr := tree.WalkDir(func(_ string, _ fs.DirEntry, err error) error { return err })
	require.ErrorIs(t, walkErr, syscall.EIO)

	assert.Equal(t, 4, shim.Hits())
	shim.SetRules()
	created, err := tree.OpenFile("full/new", os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err, "no rules heals the filesystem")
	require.NoError(t, created.Close())
}

// Validates: R-2.17.1
//
// The identity shim reports a rule's inode and birth time through every read
// of the entry (Lstat, Stat, a listing, a walk) and leaves other entries as
// the filesystem reports them.
func TestIdentityShim_ReportsTheRuledIdentityEverywhere(t *testing.T) {
	t.Parallel()

	const (
		reportedInode = 4242
		reportedBirth = int64(1_700_000_000_000_000_001)
	)
	shim := NewIdentityShim(IdentityRule{Path: "dir/new.txt", Inode: reportedInode, BirthTime: reportedBirth})
	tree, dir := shimmedTree(t, shim.Wrap)
	_, mkdirErr := tree.MkdirExact("dir")
	require.NoError(t, mkdirErr)
	writeTreeFile(t, tree, "dir/new.txt", "new")
	writeTreeFile(t, tree, "dir/other.txt", "other")

	want := func(t *testing.T, info fs.FileInfo, read string) {
		t.Helper()
		identity, ok := synctree.IdentityFromFileInfo(info)
		require.True(t, ok, read)
		assert.Equal(t, uint64(reportedInode), identity.Inode, read)
		assert.Equal(t, reportedBirth, identity.BirthTime, read)
	}

	lstat, err := tree.Lstat("dir/new.txt")
	require.NoError(t, err)
	want(t, lstat, "Lstat")
	stat, err := tree.Stat("dir/new.txt")
	require.NoError(t, err)
	want(t, stat, "Stat")

	entries, err := tree.ReadDir("dir")
	require.NoError(t, err)
	require.Len(t, entries, 2)
	listed, err := entries[0].Info()
	require.NoError(t, err)
	want(t, listed, "ReadDir")

	walked := 0
	require.NoError(t, tree.WalkDir(func(path string, d fs.DirEntry, walkErr error) error {
		require.NoError(t, walkErr)
		if path == filepath.Join("dir", "new.txt") {
			info, infoErr := d.Info()
			require.NoError(t, infoErr)
			want(t, info, "WalkDir")
			walked++
		}
		return nil
	}))
	assert.Equal(t, 1, walked)

	other, err := tree.Lstat("dir/other.txt")
	require.NoError(t, err)
	onDisk, err := os.Lstat(filepath.Join(dir, "dir", "other.txt"))
	require.NoError(t, err)
	assert.True(t, synctree.SameFile(other, onDisk), "an entry without a rule keeps its real identity")
	onDiskIdentity, ok := synctree.IdentityFromFileInfo(onDisk)
	require.True(t, ok)
	assert.NotEqual(t, uint64(reportedInode), onDiskIdentity.Inode)
}

// Validates: R-2.17.1
//
// A download's temporary file is the file it becomes, so it reports that one's
// rule. No other file does.
func TestIdentityShim_ADownloadHasTheRuleOfItsTarget(t *testing.T) {
	t.Parallel()

	const reportedBirth = int64(1_700_000_000_000_000_001)
	shim := NewIdentityShimWithoutBirthTimes(IdentityRule{Path: "dir/a.txt", BirthTime: reportedBirth})
	tree, _ := shimmedTree(t, shim.Wrap)
	_, mkdirErr := tree.MkdirExact("dir")
	require.NoError(t, mkdirErr)
	for name, birth := range map[string]int64{
		"dir/.onedrive-go.a.txt~v0123456789.partial": reportedBirth, "dir/.onedrive-go.a.txt.b~v0123456789.partial": 0,
		".onedrive-go.a.txt~v0123456789.partial": 0, "dir/a.txt.partial": 0,
	} {
		writeTreeFile(t, tree, name, "a")
		info, err := tree.Lstat(name)
		require.NoError(t, err)
		identity, ok := synctree.IdentityFromFileInfo(info)
		require.True(t, ok)
		assert.Equal(t, birth, identity.BirthTime, name)
	}
}

// Validates: R-2.17.1
//
// The shim without birth times stands for a filesystem that records none:
// every entry without a rule keeps its real device and inode and reports no
// birth time, and a ruled entry reports its rule.
func TestIdentityShimWithoutBirthTimes_EveryUnruledEntryReportsNone(t *testing.T) {
	t.Parallel()

	const reportedBirth = int64(1_700_000_000_000_000_001)
	shim := NewIdentityShimWithoutBirthTimes(IdentityRule{Path: "ruled.txt", BirthTime: reportedBirth})
	tree, dir := shimmedTree(t, shim.Wrap)
	writeTreeFile(t, tree, "plain.txt", "plain")
	writeTreeFile(t, tree, "ruled.txt", "ruled")

	plain, err := tree.Lstat("plain.txt")
	require.NoError(t, err)
	identity, ok := synctree.IdentityFromFileInfo(plain)
	require.True(t, ok)
	assert.Zero(t, identity.BirthTime, "no birth time is recorded")
	onDisk, err := os.Lstat(filepath.Join(dir, "plain.txt"))
	require.NoError(t, err)
	assert.True(t, synctree.SameFile(plain, onDisk), "device and inode are the real ones")

	ruled, err := tree.Lstat("ruled.txt")
	require.NoError(t, err)
	identity, ok = synctree.IdentityFromFileInfo(ruled)
	require.True(t, ok)
	assert.Equal(t, reportedBirth, identity.BirthTime)
}
