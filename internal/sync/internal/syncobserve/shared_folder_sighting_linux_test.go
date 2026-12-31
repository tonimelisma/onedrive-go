//go:build linux

package syncobserve

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The disk with a shared folder on it is away when the scan begins and is mounted again before any
// one thing the scan does, while another shared folder is proven gone. What was read of the disk's
// folder says that it was away, whatever is there by the time that the scan answers.
//
// Validates: R-2.4.22
func TestRealMounts_ADiskThatComesBackDuringAScanMakesNoSharedFolderGone(t *testing.T) {
	t.Parallel()
	if !synctest.RunWithMounts(t) {
		return
	}

	for at, asked := 1, 1; at <= asked; at++ {
		r := newRacedTree(t, "Box/a")
		disk, top := synctest.NewDisk(t), filepath.Join(r.root, "Disk")
		for _, folder := range []string{filepath.Join(disk, "Docs"), top, filepath.Join(r.root, "Gone")} {
			require.NoError(t, os.Mkdir(folder, 0o700))
		}
		r.isTop = func(os.FileInfo) bool { return false } // a mount is gone into, and known by itself
		unmount := synctest.BindMount(t, disk, top)
		folders := []syncshortcut.ProtectedRoot{sharedFolderAt(t, r, "first", "Gone"), sharedFolderAt(t, r, "second", "Disk/Docs")}
		require.True(t, folders[1].Identity.Mount.MountTop)
		unmount()
		require.NoError(t, os.Remove(filepath.Join(r.root, "Gone")))

		var seen []syncshortcut.FolderSighting
		asked, seen = scanDisturbed(t, r, folders, map[int]func(){at: func() { synctest.BindMount(t, disk, top) }})

		assert.NotEqual(t, syncshortcut.FolderGone, seen[1].Folder, "mounted at %d", at)
	}
}

// Two names that are one on OneDrive are both at the place of a deleted shared folder: another
// shared folder's folder, which was moved there, and one of the user's own, which stands there.
//
// Validates: R-2.4.22
func TestFullScan_OfTwoNamesAtOnePlaceTheUsersOwnStandsThere(t *testing.T) {
	t.Parallel()

	for _, own := range []string{"DOCS", "docs"} { // before and after the other
		synctest.SkipUnlessNamesCoexist(t, "Docs", own)
		r := newRacedTree(t, "Box/a")
		for _, folder := range []string{"Docs", "Theirs"} {
			require.NoError(t, os.Mkdir(filepath.Join(r.root, folder), 0o700))
		}
		folders := []syncshortcut.ProtectedRoot{sharedFolderAt(t, r, "first", "Docs"), sharedFolderAt(t, r, "second", "Theirs")}
		require.NoError(t, os.Remove(filepath.Join(r.root, "Docs")))
		r.move("Theirs", "Docs")
		require.NoError(t, os.Mkdir(filepath.Join(r.root, own), 0o700))

		_, seen := scanDisturbed(t, r, folders, nil)

		at := slices.IndexFunc(seen, func(s syncshortcut.FolderSighting) bool { return s.ID == folders[0].ID() })
		assert.Equal(t, syncshortcut.FolderReplaced, seen[at].Unsure)
		assert.Equal(t, own, seen[at].Path)
	}
}
