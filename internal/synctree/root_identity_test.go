package synctree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// Validates: R-6.2.12
func TestSameRoot_MatchesByFileSystemIDAcrossDeviceRenumbering(t *testing.T) {
	t.Parallel()

	recorded := RootIdentity{Device: 2049, Inode: 42, FileSystemID: 0xabc}

	assert.True(t, SameRoot(recorded, RootIdentity{Device: 2065, Inode: 42, FileSystemID: 0xabc}),
		"the same filesystem after a device-number reshuffle is the same root")
	assert.False(t, SameRoot(recorded, RootIdentity{Device: 2049, Inode: 42, FileSystemID: 0xdef}),
		"a different filesystem at the same device number is a different root")
	assert.False(t, SameRoot(recorded, RootIdentity{Device: 2049, Inode: 43, FileSystemID: 0xabc}))
	assert.True(t, SameRoot(RootIdentity{Device: 7, Inode: 9}, RootIdentity{Device: 7, Inode: 9, FileSystemID: 0xabc}),
		"without an fsid on one side the device number decides")
	assert.False(t, SameRoot(RootIdentity{Device: 7, Inode: 9}, RootIdentity{Device: 8, Inode: 9}))
}

// Validates: R-6.2.12
func TestRootIdentity_DistinguishesReplacedFolder(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.Mkdir(dir, 0o750))
	root, err := Open(dir)
	require.NoError(t, err)

	before, err := root.RootIdentity()
	require.NoError(t, err)
	again, err := root.RootIdentity()
	require.NoError(t, err)
	assert.True(t, SameRoot(before, again))

	require.NoError(t, os.Rename(dir, dir+".old"))
	require.NoError(t, os.Mkdir(dir, 0o750))
	after, err := root.RootIdentity()
	require.NoError(t, err)
	assert.False(t, SameRoot(before, after), "a new folder at the same path is a different root")
}

// Validates: R-6.2.12
func TestSameRoot_TokenDecidesWhenRecorded(t *testing.T) {
	t.Parallel()

	recorded := RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc, Token: "t1"}

	assert.True(t, SameRoot(recorded, RootIdentity{Device: 9, Inode: 99, FileSystemID: 0xdef, Token: "t1"}),
		"a matching token is the same folder even after FUSE or SMB inode churn")
	assert.False(t, SameRoot(recorded, RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc}),
		"rm -rf and mkdir can reuse the inode; a folder without the token is a different folder")
	assert.False(t, SameRoot(recorded, RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc, Token: "t2"}))
}

// Validates: R-6.2.12
func TestSameRoot_BtrfsSubvolumeRootAlsoNeedsDevice(t *testing.T) {
	t.Parallel()

	recorded := RootIdentity{Device: 40, Inode: btrfsSubvolumeRootInode, FileSystemID: 0xabc}
	assert.False(t, SameRoot(recorded, RootIdentity{Device: 41, Inode: btrfsSubvolumeRootInode, FileSystemID: 0xabc}),
		"another subvolume of the same btrfs filesystem shares fsid and root inode")
	assert.True(t, SameRoot(recorded, RootIdentity{Device: 40, Inode: btrfsSubvolumeRootInode, FileSystemID: 0xabc}))
	assert.True(t, SameRoot(RootIdentity{Device: 40, Inode: 300, FileSystemID: 0xabc},
		RootIdentity{Device: 41, Inode: 300, FileSystemID: 0xabc}), "an ordinary folder still survives renumbering")
}

// Validates: R-6.2.12
func TestMarkRoot_WritesTokenThatRootIdentityReads(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	token, err := root.MarkRoot()
	require.NoError(t, err)
	require.NotEmpty(t, token)
	identity, err := root.RootIdentity()
	require.NoError(t, err)
	assert.Equal(t, token, identity.Token)
}

// Validates: R-6.2.12
func TestMarkRoot_FilesystemWithoutXattrsFallsBack(t *testing.T) {
	t.Parallel()

	for _, refusal := range []unix.Errno{unix.ENOTSUP, unix.EPERM} {
		root, err := Open(t.TempDir())
		require.NoError(t, err)
		root.ops.setRootMark = func(*os.File, string) error { return refusal }
		root.ops.getRootMark = func(*os.File) (string, error) { return "", refusal }

		_, err = root.MarkRoot()
		require.ErrorIs(t, err, ErrRootMarkUnsupported, refusal.Error())
		identity, err := root.RootIdentity()
		require.NoError(t, err, refusal.Error())
		assert.Empty(t, identity.Token, "no token: inode and fsid decide")
		assert.NotZero(t, identity.Inode)
	}
}

// Validates: R-6.2.12
func TestRootIdentity_AMarkerThatCannotBeReadIsNotAMissingOne(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	_, err = root.WithUnreadableRootMarkForTest(unix.EIO).RootIdentity()

	require.ErrorIs(t, err, unix.EIO)
}

// Validates: R-6.2.12
func TestMarkRoot_TokenThatDoesNotReadBackIsUnsupported(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)
	root.ops.setRootMark = func(*os.File, string) error { return nil }
	root.ops.getRootMark = func(*os.File) (string, error) { return "", nil }

	_, err = root.MarkRoot()
	require.ErrorIs(t, err, ErrRootMarkUnsupported, "a write that keeps nothing must not be bound as a token")
}

// Validates: R-6.2.12
func TestSameRoot_BirthTimeMustMatchWhenBothSidesKnowOne(t *testing.T) {
	t.Parallel()

	recorded := RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc, BirthTime: 1000}

	assert.False(t, SameRoot(recorded, RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc, BirthTime: 2000}),
		"rm -rf and mkdir can reuse the inode; without a token the new birth time tells the folders apart")
	assert.True(t, SameRoot(recorded, RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc, BirthTime: 1000}))
	assert.True(t, SameRoot(recorded, RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc}),
		"a side without a birth time falls back to inode and filesystem")
	assert.True(t, SameRoot(RootIdentity{Device: 7, Inode: 42, FileSystemID: 0xabc}, recorded))
	assert.True(t, SameRoot(RootIdentity{Token: "t1", BirthTime: 1000}, RootIdentity{Token: "t1", BirthTime: 2000}),
		"a recorded token still decides alone")
}

// Validates: R-6.2.12, R-2.4.22
func TestFolderIdentity_IsTheFoldersOwnFingerprint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a", "b"), 0o750))
	root, err := Open(dir)
	require.NoError(t, err)

	whole, err := root.RootIdentity()
	require.NoError(t, err)
	folder, err := root.FolderIdentity(filepath.Join("a", "b"))
	require.NoError(t, err)
	file, err := root.IdentityNoFollow(filepath.Join("a", "b"))
	require.NoError(t, err)

	assert.Equal(t, whole.FileSystemID, folder.FileSystemID)
	assert.Equal(t, file, folder.File())
	_, err = root.FolderIdentity("missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.4.22
func TestSameFolder(t *testing.T) {
	t.Parallel()

	const no, maybe, same = "another folder", "maybe the folder", "the folder"
	whole := RootIdentity{Device: 1, Inode: 7, FileSystemID: 3, BirthTime: 11}
	noBirthTime := RootIdentity{Device: 1, Inode: 7, FileSystemID: 3}
	subvolume := RootIdentity{Device: 1, Inode: btrfsSubvolumeRootInode, FileSystemID: 3, BirthTime: 11}
	for name, tc := range map[string]struct {
		recorded, found RootIdentity
		want            string
	}{
		"nothing changed":                    {recorded: whole, found: whole, want: same},
		"a renumbered disk":                  {recorded: whole, found: RootIdentity{Device: 2, Inode: 7, FileSystemID: 3, BirthTime: 11}, want: same},
		"a renumbered disk with xfs":         {recorded: whole, found: RootIdentity{Device: 2, Inode: 7, FileSystemID: 4, BirthTime: 11}, want: same},
		"a renumbered disk without an ID":    {recorded: whole, found: RootIdentity{Device: 2, Inode: 7, BirthTime: 11}, want: same},
		"another number":                     {recorded: whole, found: RootIdentity{Device: 1, Inode: 8, FileSystemID: 3, BirthTime: 11}, want: no},
		"made at another time":               {recorded: whole, found: RootIdentity{Device: 1, Inode: 7, FileSystemID: 3, BirthTime: 12}, want: no},
		"moved while it was read":            {recorded: whole, found: RootIdentity{Device: 2, Inode: 7}, want: maybe},
		"no birth times":                     {recorded: noBirthTime, found: noBirthTime, want: same},
		"no birth times, renumbered":         {recorded: noBirthTime, found: RootIdentity{Device: 2, Inode: 7, FileSystemID: 3}, want: same},
		"no birth times, another ID":         {recorded: noBirthTime, found: RootIdentity{Device: 2, Inode: 7, FileSystemID: 4}, want: maybe},
		"a snapshot of a btrfs subvolume":    {recorded: subvolume, found: RootIdentity{Device: 2, Inode: btrfsSubvolumeRootInode, FileSystemID: 3, BirthTime: 11}, want: maybe},
		"a btrfs subvolume, nothing changed": {recorded: subvolume, found: subvolume, want: same},
	} {
		got := no
		if SameFolder(tc.recorded, tc.found) {
			got = same
		} else if MayBeFolder(tc.recorded, tc.found) {
			got = maybe
		}
		assert.Equal(t, tc.want, got, name)
	}
}
