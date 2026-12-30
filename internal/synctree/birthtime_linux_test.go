//go:build linux

package synctree

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// Validates: R-2.17.1
//
// On Linux the birth time is statx's STATX_BTIME, recorded only when the
// filesystem sets the mask bit; where it does not, identity has none.
func TestIdentityFromFileInfo_LinuxBirthTimeIsStatxBtime(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tree, err := Open(dir)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))

	identity, err := tree.IdentityNoFollow("folder")
	require.NoError(t, err)

	var stx unix.Statx_t
	require.NoError(t, unix.Statx(unix.AT_FDCWD, filepath.Join(dir, "folder"), unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &stx))
	if stx.Mask&unix.STATX_BTIME == 0 {
		assert.Zero(t, identity.BirthTime, "a filesystem without birth times records none")
		t.Skip("the test filesystem reports no birth time")
	}
	assert.Equal(t, stx.Btime.Sec*int64(1e9)+int64(stx.Btime.Nsec), identity.BirthTime)
}

// Validates: R-6.2.12
//
// The sync folder's own fingerprint carries its birth time, read through the
// open descriptor, wherever the filesystem records one.
func TestRootIdentity_LinuxBirthTimeIsStatxBtime(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.Mkdir(dir, 0o700))
	tree, err := Open(dir)
	require.NoError(t, err)

	identity, err := tree.RootIdentity()
	require.NoError(t, err)

	var stx unix.Statx_t
	require.NoError(t, unix.Statx(unix.AT_FDCWD, dir, 0, unix.STATX_BTIME, &stx))
	if stx.Mask&unix.STATX_BTIME == 0 {
		assert.Zero(t, identity.BirthTime, "a filesystem without birth times records none")
		t.Skip("the test filesystem reports no birth time")
	}
	assert.Equal(t, stx.Btime.Sec*int64(1e9)+int64(stx.Btime.Nsec), identity.BirthTime)
}

// Validates: R-6.2.15
//
// Linux makes the birth time of an exFAT disk's top folder up at each mount, so that folder has
// none. Any other on such a disk has the one that the disk records, and so has the top of
// another filesystem, or of one that cannot be asked.
func TestInfoFromStatx_TheTopOfAnExfatDiskHasNoBirthTime(t *testing.T) {
	t.Parallel()

	plain, err := os.Stat(t.TempDir())
	require.NoError(t, err)
	stat, isStat := plain.Sys().(*syscall.Stat_t)
	require.True(t, isStat)
	const exfat, ext4, top, birth = unix.EXFAT_SUPER_MAGIC, unix.EXT4_SUPER_MAGIC, unix.STATX_ATTR_MOUNT_ROOT, int64(5e9)
	for name, c := range map[string]struct {
		disk       int64
		attributes uint64
		err        error
		want       int64
	}{
		"the top of an exfat disk":       {disk: exfat, attributes: top},
		"a folder on one":                {disk: exfat, want: birth},
		"the top of another disk":        {disk: ext4, attributes: top, want: birth},
		"the top of a disk not answered": {disk: exfat, attributes: top, err: unix.EIO, want: birth},
	} {
		stx := &unix.Statx_t{
			Mask: unix.STATX_INO | unix.STATX_BTIME, Attributes: c.attributes, Ino: stat.Ino, Btime: unix.StatxTimestamp{Sec: 5},
			Dev_major: unix.Major(stat.Dev), Dev_minor: unix.Minor(stat.Dev),
		}
		identity, known := IdentityFromFileInfo(infoFromStatx(plain, stat, stx, func(disk *unix.Statfs_t) error {
			disk.Type = c.disk

			return c.err
		}))
		require.True(t, known)
		assert.Equal(t, c.want, identity.BirthTime, name)
	}
}

// Validates: R-6.2.15
//
// A link to any folder in another mount leads out of the one that the link is in, and in there a
// folder is an ordinary one.
func TestIsMountTop_ALinkIntoAnotherMount(t *testing.T) {
	t.Parallel()

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink("/proc/sys", link))
	for path, want := range map[string]bool{link: true, filepath.Join(link, "kernel"): false} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, want, IsMountTop(AttachBirthTime(info, path), path), path)
	}
}
