package synctree_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// checkAncestors is the one walk that makes no folder.
const checkAncestors = "ValidateNoSymlinkAncestors"

// folderWalks are the operations that walk down to a folder: each reaches
// the folder a/b/c, the parent of a/b/c/new.
func folderWalks() map[string]func(tree *synctree.Root) error {
	return map[string]func(tree *synctree.Root) error{
		"MkdirExact": func(tree *synctree.Root) error {
			_, err := tree.MkdirExact(filepath.Join("a", "b", "c", "new"))
			return err //nolint:wrapcheck // the error under test
		},
		"MkdirAllNoFollow": func(tree *synctree.Root) error {
			return tree.MkdirAllNoFollow(filepath.Join("a", "b", "c"))
		},
		checkAncestors: func(tree *synctree.Root) error {
			return tree.ValidateNoSymlinkAncestors(filepath.Join("a", "b", "c", "new"))
		},
	}
}

// walkLevels are the folders on the way to a/b/c, from the sync root down.
func walkLevels() []string {
	return []string{"a", filepath.Join("a", "b"), filepath.Join("a", "b", "c")}
}

// linkInside puts at level, a folder of dir, a link that stays inside dir: to
// its folder "behind". The rooted handle follows such a link, so only the walk
// refuses it.
func linkInside(dir, level string) error {
	path := filepath.Join(dir, level)
	target, err := filepath.Rel(filepath.Dir(path), filepath.Join(dir, "behind"))
	if err != nil {
		return err //nolint:wrapcheck // test setup
	}

	return os.Symlink(target, path) //nolint:wrapcheck // test setup
}

// Validates: R-2.4.6, R-6.4.8
//
// A symbolic link or a file in place of any folder on the way stops the walk,
// and nothing is made behind it.
func TestFolderWalk_RefusesALinkOrAFileAtEachLevel(t *testing.T) {
	t.Parallel()

	for name, walk := range folderWalks() {
		for _, level := range walkLevels() {
			for kind, put := range map[string]func(dir, level string) error{
				"is a symbolic link": linkInside,
				"is not a folder": func(dir, level string) error {
					return os.WriteFile(filepath.Join(dir, level), nil, 0o600)
				},
			} {
				t.Run(name+"/"+level+" "+kind, func(t *testing.T) {
					t.Parallel()

					dir := t.TempDir()
					behind := filepath.Join(dir, "behind")
					require.NoError(t, os.Mkdir(behind, 0o700))
					require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, level)), 0o700))
					require.NoError(t, put(dir, level))
					tree, err := synctree.Open(dir)
					require.NoError(t, err)

					err = walk(tree)

					require.ErrorIs(t, err, synctree.ErrUnsafePath)
					assert.Equal(t, "folder "+level+" "+kind, err.Error())
					assert.Empty(t, namesIn(t, behind))
				})
			}
		}
	}
}

// swappingHandle puts a link (linkInside) at the folder swapAt around the
// mkdir of that folder, as another process could.
type swappingHandle struct {
	synctree.Handle
	dir, swapAt string
	// afterMkdir swaps the folder the mkdir just made; otherwise the link is
	// there first and the mkdir fails.
	afterMkdir bool
	t          *testing.T
}

func (h *swappingHandle) Mkdir(name string, perm os.FileMode) error {
	if name != h.swapAt {
		return h.Handle.Mkdir(name, perm) //nolint:wrapcheck // test pass-through
	}
	if !h.afterMkdir {
		require.NoError(h.t, linkInside(h.dir, h.swapAt))
		return h.Handle.Mkdir(name, perm) //nolint:wrapcheck // test pass-through
	}
	require.NoError(h.t, h.Handle.Mkdir(name, perm))
	require.NoError(h.t, os.Remove(filepath.Join(h.dir, h.swapAt)))

	return linkInside(h.dir, h.swapAt)
}

// Validates: R-2.4.6, R-6.4.8
//
// A link that takes a missing folder's place after the walk found it missing
// stops the walk like one that was there before, at each level, whether it
// comes right before the folder is made or right after.
func TestFolderWalk_RefusesALinkSwappedInWhileItMakesAFolder(t *testing.T) {
	t.Parallel()

	for name, walk := range folderWalks() {
		if name == checkAncestors {
			continue
		}
		for _, level := range walkLevels() {
			for when, afterMkdir := range map[string]bool{"before": false, "after": true} {
				t.Run(name+"/"+level+" "+when, func(t *testing.T) {
					t.Parallel()

					dir := t.TempDir()
					behind := filepath.Join(dir, "behind")
					require.NoError(t, os.Mkdir(behind, 0o700))
					tree, err := synctree.Open(dir)
					require.NoError(t, err)
					tree = tree.Interpose(func(h synctree.Handle) synctree.Handle {
						return &swappingHandle{Handle: h, dir: dir, swapAt: level, afterMkdir: afterMkdir, t: t}
					})

					err = walk(tree)

					require.ErrorIs(t, err, synctree.ErrUnsafePath)
					assert.Equal(t, "folder "+level+" is a symbolic link", err.Error())
					assert.Empty(t, namesIn(t, behind))
				})
			}
		}
	}
}

// Validates: R-2.4.6, R-5.10.2
//
// A folder on the way that is missing, at each level, is made by the
// operations that make folders, with all below it; the check of the ancestors
// finds nothing wrong and makes nothing.
func TestFolderWalk_AMissingParent(t *testing.T) {
	t.Parallel()

	for name, walk := range folderWalks() {
		for _, level := range walkLevels() {
			t.Run(name+"/"+level, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, level)), 0o700))
				tree, err := synctree.Open(dir)
				require.NoError(t, err)

				require.NoError(t, walk(tree))

				if name == checkAncestors {
					assert.NoDirExists(t, filepath.Join(dir, level))
					return
				}
				assert.DirExists(t, filepath.Join(dir, "a", "b", "c"))
			})
		}
	}
}
