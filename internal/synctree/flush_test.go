package synctree_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-6.5.2
//
// Whoever changes a name in the sync folder may write down at once that it is
// done: the folders it changed are on the disk when the operation returns.
func TestRoot_WhatItChangesIsOnTheDiskWhenItReturns(t *testing.T) {
	t.Parallel()

	keep := func(*os.File, os.FileInfo) error { return nil }
	mkdir := func(rel string) func(*synctree.Root) error {
		return func(r *synctree.Root) error {
			_, err := r.MkdirExact(rel)

			return err //nolint:wrapcheck // the test's own
		}
	}
	for _, c := range []struct {
		name    string
		change  func(*synctree.Root) error
		folders []string
	}{
		{"make a folder", mkdir("to/new"), []string{"to"}},
		{"make a folder and those above", mkdir("to/b/c"), []string{"to", "to/b"}},
		{"make a folder and all above", mkdir("b/c"), []string{".", "b"}},
		{"remove", func(r *synctree.Root) error { return r.Remove("from/a.txt") }, []string{"from"}},
		{"remove an empty folder", func(r *synctree.Root) error { return r.RemoveEmptyDirNoFollow("from/d") }, []string{"from"}},
		{"remove a tree", func(r *synctree.Root) error { return r.RemoveAll("from") }, []string{"."}},
		{"remove a checked file", func(r *synctree.Root) error { return r.RemoveVerifiedRegularFile("from/a.txt", keep) }, []string{"from"}},
		{"rename", func(r *synctree.Root) error { return failureOf(r.Rename("from/a.txt", "to/a.txt")) }, []string{"from", "to"}},
		{"rename in a folder", func(r *synctree.Root) error { return failureOf(r.Rename("from/a.txt", "from/b.txt")) }, []string{"from"}},
		{"rename to a free name", func(r *synctree.Root) error { return failureOf(r.RenameNoReplace("from/d", "d")) }, []string{"from", "."}},
		{"rename by way of another name", func(r *synctree.Root) error {
			return r.RenameWithTemporarySibling("from/a.txt", "from/A.txt", ".tmp", 1)
		}, []string{"from"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			dir := treeWithAFileAndAFolder(t)
			var flushed []string
			root, err := synctree.Open(dir)
			require.NoError(t, err)
			require.NoError(t, c.change(root.WithDirSyncForTest(func(folder string) error {
				rel, relErr := filepath.Rel(dir, folder)
				flushed = append(flushed, rel)

				return relErr //nolint:wrapcheck // the test's own
			})))
			assert.ElementsMatch(t, c.folders, flushed)
		})
	}
}

// Validates: R-2.2.4
//
// A rename answers with the file as it left it: what a user writes to the file
// while the folders are flushed is not in the answer.
func TestRoot_ARenameAnswersWithTheFileAsItLeftIt(t *testing.T) {
	t.Parallel()

	for name, rename := range map[string]func(r *synctree.Root, from, to string) (os.FileInfo, error){
		"over what is there": (*synctree.Root).Rename,
		"to a free name":     (*synctree.Root).RenameNoReplace,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := treeWithAFileAndAFolder(t)
			before, err := os.Stat(filepath.Join(dir, "from", "a.txt"))
			require.NoError(t, err)
			root, err := synctree.Open(dir)
			require.NoError(t, err)
			left, err := rename(root.WithDirSyncForTest(func(string) error {
				return os.WriteFile(filepath.Join(dir, "to", "a.txt"), []byte("what the user wrote since"), 0o600)
			}), "from/a.txt", "to/a.txt")
			require.NoError(t, err)

			assert.Equal(t, before.Size(), left.Size())
			assert.True(t, synctree.SameFile(before, left))
		})
	}
}

// Validates: R-6.5.2
//
// A folder that may not be on the disk is no folder made: left there, the next try
// would take it for somebody else's. A filesystem that cannot flush a folder at
// all holds nothing up.
func TestRoot_MkdirExact_TakesAwayAFolderItCouldNotSave(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		answer error
		made   bool
	}{{syscall.EIO, false}, {syscall.EINVAL, true}} {
		t.Run(c.answer.Error(), func(t *testing.T) {
			t.Parallel()

			dir := treeWithAFileAndAFolder(t)
			root, err := synctree.Open(dir)
			require.NoError(t, err)
			_, err = root.WithDirSyncForTest(func(string) error { return c.answer }).MkdirExact("to/new")
			if c.made {
				require.NoError(t, err)
				assert.DirExists(t, filepath.Join(dir, "to", "new"))

				return
			}
			require.ErrorIs(t, err, c.answer)
			assert.NoDirExists(t, filepath.Join(dir, "to", "new"))
		})
	}
}

func treeWithAFileAndAFolder(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "from", "d"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "to"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "from", "a.txt"), []byte("a"), 0o600))

	return dir
}

// failureOf drops what a rename says beside its failure.
func failureOf(_ os.FileInfo, err error) error { return err }
