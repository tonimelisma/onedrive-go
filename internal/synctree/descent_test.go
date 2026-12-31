package synctree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linkedTree is a sync folder with a link "l" to the folder "target" beside it, which has
// a file "f" and a link "up" to the sync folder.
func linkedTree(t *testing.T) (sync *Folder, target string) {
	t.Helper()

	tree, target := linkedRoot(t)
	sync, err := tree.Folder()
	require.NoError(t, err)

	return sync, target
}

// linkedRoot is the tree of linkedTree.
func linkedRoot(t *testing.T) (tree *Root, target string) {
	t.Helper()

	dir := t.TempDir()
	root := filepath.Join(dir, "sync")
	target = filepath.Join(dir, "target")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.Mkdir(target, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(target, "f"), nil, 0o600))
	require.NoError(t, os.Symlink(target, filepath.Join(root, "l")))
	require.NoError(t, os.Symlink(root, filepath.Join(target, "up")))
	tree, err := Open(root)
	require.NoError(t, err)

	return tree, target
}

// Validates: R-2.4.6
func TestFolder_GoesThroughAFollowedLink(t *testing.T) {
	t.Parallel()

	sync, _ := linkedTree(t)
	link, isLink, err := sync.Entry("l", true)
	require.NoError(t, err)
	assert.True(t, isLink)
	assert.True(t, link.IsDir(), "a followed link is what it leads to")
	itself, isLink, err := sync.Entry("l", false)
	require.NoError(t, err)
	assert.True(t, isLink)
	assert.False(t, itself.IsDir(), "one that is not followed is a link")

	behind, err := sync.Enter("l", true)
	require.NoError(t, err)
	assert.True(t, behind.IsBehindLink())
	entries, err := behind.ReadDir()
	require.NoError(t, err)
	assert.Len(t, entries, 2)
	_, _, err = behind.Entry("missing", true)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = behind.Enter("up", true)
	require.ErrorIs(t, err, ErrLeadsBack)
}

// Validates: R-2.4.12
//
// Where the target cannot be read, nothing is missing.
func TestFolder_ATargetThatIsAwayIsNotMissing(t *testing.T) {
	t.Parallel()

	sync, target := linkedTree(t)
	behind, err := sync.Enter("l", true)
	require.NoError(t, err)
	require.NoError(t, os.Rename(target, target+".away"))

	_, isLink, linkErr := sync.Entry("l", true)
	assert.True(t, isLink)
	_, enterErr := sync.Enter("l", true)
	_, _, inErr := behind.Entry("f", true)

	for _, err := range []error{linkErr, enterErr, inErr} {
		require.ErrorIs(t, err, ErrTargetUnread)
		require.NotErrorIs(t, err, os.ErrNotExist)
	}
}

// askedHandle notes the names that are asked of it.
type askedHandle struct {
	Handle
	asked *[]string
}

func (h askedHandle) Lstat(name string) (os.FileInfo, error) {
	*h.asked = append(*h.asked, name)

	return h.Handle.Lstat(name) //nolint:wrapcheck // the error is the one of the handle beneath
}

// Validates: R-2.4.6, R-2.4.19
//
// What a followed link leads to is read through what is interposed, as the sync folder is, also
// while the sync folder is held. It is not the folder that the tree is bound to.
func TestFolder_WhatALinkLeadsToIsReadThroughWhatIsInterposed(t *testing.T) {
	t.Parallel()

	for name, holds := range map[string]bool{"held": true, "not held": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tree, _ := linkedRoot(t)
			identity, err := tree.FolderIdentity(".")
			require.NoError(t, err)
			var asked []string
			tree = tree.Interpose(func(h Handle) Handle { return askedHandle{Handle: h, asked: &asked} }).BoundTo(identity.File())
			sync, err := tree.Folder()
			require.NoError(t, err)
			if holds {
				_, release, holdErr := sync.Hold()
				require.NoError(t, holdErr)
				t.Cleanup(release)
			}
			behind, err := sync.Enter("l", true)
			require.NoError(t, err)

			_, _, err = behind.Entry("f", true)

			require.NoError(t, err)
			assert.Contains(t, asked, "f")
		})
	}
}
