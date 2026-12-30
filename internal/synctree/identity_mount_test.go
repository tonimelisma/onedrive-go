package synctree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.2.15
//
// Another folder at the place of one may only stand in front of it when one of the two is
// the top of a mount. A disk can have another device number each time, two disks can have
// one inode number for their top folders, and without a birth time that number alone says it.
func TestFileIdentity_MayHide(t *testing.T) {
	t.Parallel()

	was := FileIdentity{Device: 1, Inode: 2, BirthTime: 3, MountTop: true}
	for name, c := range map[string]struct {
		was, now FileIdentity
		want     bool
	}{
		"the same":                         {was: was, now: was},
		"the same, another device number":  {was: was, now: FileIdentity{Device: 9, Inode: 2, BirthTime: 3, MountTop: true}},
		"the folder below":                 {was: was, now: FileIdentity{Device: 9, Inode: 7, BirthTime: 8}, want: true},
		"a disk on top":                    {was: FileIdentity{Device: 9, Inode: 7, BirthTime: 8}, now: was, want: true},
		"another disk with its inode":      {was: was, now: FileIdentity{Device: 1, Inode: 2, BirthTime: 8, MountTop: true}, want: true},
		"its inode, no birth time now":     {was: was, now: FileIdentity{Device: 1, Inode: 2}},
		"its inode, no birth time then":    {was: FileIdentity{Device: 1, Inode: 2, MountTop: true}, now: FileIdentity{Inode: 2, BirthTime: 8}},
		"another folder without any mount": {was: FileIdentity{Device: 1, Inode: 2, BirthTime: 3}, now: FileIdentity{Device: 1, Inode: 4, BirthTime: 5}},
	} {
		assert.Equal(t, c.want, c.was.MayHide(c.now), name)
	}
}

// unnumbered is the info of an entry on a disk that gives no numbers.
type unnumbered struct{ os.FileInfo }

func (unnumbered) Sys() any { return nil }

// Validates: R-6.2.15
//
// The top of a mount is told by the folder that has the name, also when that is a link's.
// /dev is a mount on every platform that sync runs on.
func TestIsMountTop(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	link := func(name, target string) string {
		at := filepath.Join(dir, name)
		require.NoError(t, os.Symlink(target, at))

		return at
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))
	for _, c := range []struct {
		path string
		want bool
	}{
		{path: "/dev", want: true},
		{path: link("to a mount", "/dev"), want: true},
		{path: filepath.Join(dir, "folder")},
		{path: link("to a folder", filepath.Join(dir, "folder"))},
		{path: filepath.Join(dir, "gone")},
	} {
		info, err := os.Stat(c.path)
		if err != nil {
			info, err = os.Stat(dir) // it went after its stat
		}
		require.NoError(t, err)
		assert.Equal(t, c.want, IsMountTop(AttachBirthTime(info, c.path), c.path), c.path)
		assert.Equal(t, c.want, IsMountTop(info, c.path), "%s, by the devices alone", c.path)
		assert.False(t, IsMountTop(unnumbered{info}, c.path), "%s, on a disk that numbers nothing", c.path)
	}
}
