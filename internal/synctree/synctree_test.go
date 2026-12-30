package synctree

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// Validates: R-2.10, R-6.2
func TestRoot_AbsRelRoundTrip(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	absPath, err := root.Abs(filepath.Join("nested", "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "nested", "file.txt"), absPath)

	relPath, err := root.Rel(absPath)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("nested", "file.txt"), relPath)
}

// Validates: R-2.10, R-6.2
func TestRoot_RejectsEscapes(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	_, err = root.Abs("../escape.txt")
	require.Error(t, err)

	outside := filepath.Join(filepath.Dir(dir), "outside.txt")
	_, err = root.Rel(outside)
	require.Error(t, err)
}

// Validates: R-2.10, R-6.2
func TestRoot_OpenAbs(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	absPath := filepath.Join(dir, "file.txt")
	require.NoError(t, os.WriteFile(absPath, []byte("payload"), 0o600))

	file, err := root.OpenAbs(absPath)
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	assert.Equal(t, int64(len("payload")), info.Size())
	require.NoError(t, file.Close())
}

// Validates: R-2.10, R-6.2
func TestRoot_IdentityNoFollowMatchesFileInfoIdentity(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "docs"), 0o700))

	info, err := root.Lstat("docs")
	require.NoError(t, err)
	expected, ok := IdentityFromFileInfo(info)
	require.True(t, ok)

	actual, err := root.IdentityNoFollow("docs")
	require.NoError(t, err)
	assert.True(t, SameIdentity(expected, actual))
}

// Validates: R-2.10, R-6.2
func TestRoot_WalkDirUsesAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nested"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nested", "file.txt"), []byte("payload"), 0o600))

	var walked []string
	err = root.WalkDir(func(path string, d fs.DirEntry, walkErr error) error {
		require.NoError(t, walkErr)
		walked = append(walked, path)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{".", "nested", filepath.Join("nested", "file.txt")}, walked)
}

// Validates: R-2.10, R-6.2
func TestRoot_FileLifecycleOperations(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)
	assert.Equal(t, dir, root.Path())

	_, err = root.MkdirExact("nested")
	require.NoError(t, err)

	file, err := root.OpenFile(filepath.Join("nested", "file.txt"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString("payload")
	require.NoError(t, err)
	require.NoError(t, file.Close())

	entries, err := root.ReadDir("nested")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "file.txt", entries[0].Name())

	_, err = root.Rename(filepath.Join("nested", "file.txt"), filepath.Join("nested", "renamed.txt"))
	require.NoError(t, err)

	info, err := root.Stat(filepath.Join("nested", "renamed.txt"))
	require.NoError(t, err)
	assert.Equal(t, int64(len("payload")), info.Size())

	require.NoError(t, root.Remove(filepath.Join("nested", "renamed.txt")))
}

// Validates: R-2.10, R-6.2
func TestRoot_PathStateNoFollow_ReportsSymlinkAsUnsafeDirectory(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "target"), 0o700))
	if symlinkErr := os.Symlink("target", filepath.Join(dir, "link")); symlinkErr != nil {
		t.Skipf("symlink not available on this filesystem: %v", symlinkErr)
	}

	state, err := root.PathStateNoFollow("link")
	require.NoError(t, err)
	assert.True(t, state.Exists)
	assert.False(t, state.IsDir)
}

// Validates: R-2.10, R-6.2
func TestRoot_MkdirExact_CreatesComponents(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	_, err = root.MkdirExact(filepath.Join("shortcuts", "docs"))
	require.NoError(t, err)

	assert.DirExists(t, filepath.Join(dir, "shortcuts", "docs"))
}

// Validates: R-2.10, R-6.2
func TestRoot_MkdirExact_RejectsSymlinkedAncestor(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	outside := t.TempDir()
	if symlinkErr := os.Symlink(outside, filepath.Join(dir, "linked")); symlinkErr != nil {
		t.Skipf("symlink not available on this filesystem: %v", symlinkErr)
	}

	_, err = root.MkdirExact(filepath.Join("linked", "docs"))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrUnsafePath)
	assert.NoDirExists(t, filepath.Join(outside, "docs"))
}

// Validates: R-2.10, R-6.2
func TestRoot_RenameWithTemporarySibling_RenamesThroughTemp(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "Docs"), 0o700))

	require.NoError(t, root.RenameWithTemporarySibling("Docs", "docs", ".tmp-docs", 3))

	assert.NoDirExists(t, filepath.Join(dir, ".tmp-docs"))
	assert.DirExists(t, filepath.Join(dir, "docs"))
}

// Validates: R-2.10, R-6.2
func TestRoot_DirEmptyNoFollow(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "empty"), 0o700))
	empty, err := root.DirEmptyNoFollow("empty")
	require.NoError(t, err)
	assert.True(t, empty)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "nonempty"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nonempty", "file.txt"), []byte("data"), 0o600))
	empty, err = root.DirEmptyNoFollow("nonempty")
	require.NoError(t, err)
	assert.False(t, empty)
}

// Validates: R-2.8.10, R-6.2.4
func TestRoot_RemoveEmptyDirNoFollow(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	require.NoError(t, os.Mkdir(filepath.Join(dir, "empty"), 0o700))

	require.NoError(t, root.RemoveEmptyDirNoFollow("empty"))
	assert.NoDirExists(t, filepath.Join(dir, "empty"))
}

// Validates: R-2.8.10, R-6.2.4
func TestRoot_RemoveEmptyDirNoFollow_ConcurrentChildCreationFailsClosed(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	target := filepath.Join(dir, "raced")
	child := filepath.Join(target, "new-child.txt")
	require.NoError(t, os.Mkdir(target, 0o700))

	// Simulate a child appearing after the emptiness check, immediately
	// before the rooted rmdir runs.
	root.ops.rmdir = func(handle Handle, name string) error {
		require.Equal(t, "raced", name)
		require.NoError(t, os.WriteFile(child, []byte("new content"), 0o600))

		return removeEmptyDirRooted(handle, name)
	}

	err = root.RemoveEmptyDirNoFollow("raced")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "removing empty directory")
	assert.DirExists(t, target)
	assert.FileExists(t, child)
}

// Validates: R-2.8.10, R-6.2.4
func TestRoot_RemoveEmptyDirNoFollow_TargetReplacementFailsClosed(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	target := filepath.Join(dir, "raced")
	require.NoError(t, os.Mkdir(target, 0o700))

	// Simulate the directory being swapped for a regular file after the
	// emptiness check. The rooted rmdir must refuse it rather than unlink it.
	root.ops.rmdir = func(handle Handle, name string) error {
		require.Equal(t, "raced", name)
		require.NoError(t, os.Remove(target))
		require.NoError(t, os.WriteFile(target, []byte("new content"), 0o600))

		return removeEmptyDirRooted(handle, name)
	}

	err = root.RemoveEmptyDirNoFollow("raced")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "removing empty directory")
	assert.FileExists(t, target)
}

// Validates: R-2.4.6
//
// A link is known by its text, also one that leads nowhere or out of the sync folder.
func TestRoot_LinkAt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	for name, text := range map[string]string{"near": "folder", "none": "none/there", "out": "/", "folder/up": "../../.."} {
		require.NoError(t, os.Symlink(text, filepath.Join(dir, name)))
		link, linkErr := root.LinkAt(name)
		require.NoError(t, linkErr, name)
		assert.Equal(t, Link(text), link)
		assert.Equal(t, text != "/", link.IsRelative(), name)
	}
	for _, name := range []string{"folder", "file"} {
		link, linkErr := root.LinkAt(name)
		require.NoError(t, linkErr, name)
		assert.Equal(t, NoLink, link)
		assert.False(t, link.IsRelative())
	}
	_, err = root.LinkAt("missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.10, R-6.2
func TestRoot_RemoveAllAndChtimes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	_, err = root.MkdirExact(filepath.Join("nested", "child"))
	require.NoError(t, err)

	file, err := root.OpenFile(filepath.Join("nested", "child", "file.txt"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString("payload")
	require.NoError(t, err)
	require.NoError(t, file.Close())

	targetTime := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)
	require.NoError(t, root.Chtimes(filepath.Join("nested", "child", "file.txt"), targetTime, targetTime))

	info, err := root.Stat(filepath.Join("nested", "child", "file.txt"))
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(targetTime), "mtime should be updated")

	require.NoError(t, root.RemoveAll("nested"))
	_, err = root.Stat("nested")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.10, R-6.2
func TestRoot_NotExistErrors(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)

	_, err = root.Open("missing.txt")
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = root.Stat("missing.txt")
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = root.ReadDir("missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.10, R-6.2
func TestRoot_Open_FailureInjection(t *testing.T) {
	t.Parallel()

	runRootHandleErrorCase(t,
		func(root *Root, targetErr error) {
			root.ops.openRoot = func(dir string) (Handle, error) {
				return &fakeRootHandle{openFileErr: targetErr}, nil
			}
		},
		func(root *Root) error {
			file, err := root.Open("file.txt")
			assert.Nil(t, file)

			return err
		},
		errors.New("open failed"),
		"open failed",
	)
}

// Validates: R-2.10, R-6.2
func TestRoot_OpenRootFailureInjection(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	openRootErr := errors.New("open root failed")
	root.ops.openRoot = func(dir string) (Handle, error) {
		return nil, openRootErr
	}

	file, err := root.Open("file.txt")
	require.Error(t, err)
	assert.Nil(t, file)
	require.ErrorIs(t, err, openRootErr)
	assert.Contains(t, err.Error(), "opening sync folder")
}

// Validates: R-2.10, R-6.2
func TestRoot_Stat_FailureInjection(t *testing.T) {
	t.Parallel()

	runRootHandleErrorCase(t,
		func(root *Root, targetErr error) {
			root.ops.openRoot = func(dir string) (Handle, error) {
				return &fakeRootHandle{statErr: targetErr}, nil
			}
		},
		func(root *Root) error {
			info, err := root.Stat("file.txt")
			assert.Nil(t, info)

			return err
		},
		errors.New("stat failed"),
		"stating",
	)
}

// Validates: R-2.10, R-6.2
func TestRoot_ReadDir_FailureInjection(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	readDirErr := errors.New("readdir failed")
	root.ops.openRoot = func(dir string) (Handle, error) {
		return &fakeRootHandle{fsys: errorFS{err: readDirErr}}, nil
	}

	entries, err := root.ReadDir("nested")
	require.Error(t, err)
	assert.Nil(t, entries)
	require.ErrorIs(t, err, readDirErr)
	assert.Contains(t, err.Error(), "reading directory")
}

// Validates: R-2.10, R-6.2
func TestRoot_WalkDir_FailureInjection(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	walkErr := errors.New("walk failed")
	root.ops.openRoot = func(dir string) (Handle, error) {
		return &fakeRootHandle{fsys: errorFS{err: walkErr}}, nil
	}

	err = root.WalkDir(func(path string, d fs.DirEntry, walkErr error) error {
		return walkErr
	})
	require.Error(t, err)
	require.ErrorIs(t, err, walkErr)
	assert.Contains(t, err.Error(), "walking sync folder")
}

// Validates: R-2.10, R-6.2
func TestRoot_Remove_FailureInjection(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	removeErr := errors.New("remove failed")
	root.ops.remove = func(_ Handle, _ string) error {
		return removeErr
	}

	err = root.Remove("file.txt")
	require.Error(t, err)
	require.ErrorIs(t, err, removeErr)
	assert.Contains(t, err.Error(), "removing")
}

// Validates: R-2.10, R-6.2
func TestRoot_Rename_FailureInjection(t *testing.T) {
	t.Parallel()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	renameErr := errors.New("rename failed")
	root.ops.rename = func(_ Handle, _, _ string) error {
		return renameErr
	}

	_, err = root.Rename("old.txt", "new.txt")
	require.Error(t, err)
	require.ErrorIs(t, err, renameErr)
	assert.Contains(t, err.Error(), "renaming")
}

// modeRecordingHandle fails every mkdir with ENOSPC and records the mode it
// was asked for.
type modeRecordingHandle struct {
	Handle
	requested *os.FileMode
}

func (h modeRecordingHandle) Mkdir(name string, perm os.FileMode) error {
	*h.requested = perm
	return &os.PathError{Op: "mkdirat", Path: name, Err: syscall.ENOSPC}
}

// MkdirExact makes its folder through the handle like every other rooted
// mutation, and asks it for the user-tree folder mode: a caller has no mode
// to pass. A failure that is not a name taken keeps its errno.
//
// Validates: R-2.10, R-5.10.2
func TestRoot_MkdirExact_FailureInjection(t *testing.T) {
	t.Parallel()

	base, err := Open(t.TempDir())
	require.NoError(t, err)
	var requested os.FileMode
	root := base.Interpose(func(h Handle) Handle { return modeRecordingHandle{Handle: h, requested: &requested} })

	_, err = root.MkdirExact("new-folder")
	require.ErrorIs(t, err, syscall.ENOSPC)
	require.NotErrorIs(t, err, ErrTargetExists)
	assert.Contains(t, err.Error(), "creating directory new-folder")
	assert.Equal(t, localpath.UserTreeDirPerm, requested)
}

type fakeRootHandle struct {
	openFileErr error
	statErr     error
	lstatErr    error
	mkdirErr    error
	removeErr   error
	renameErr   error
	chtimesErr  error
	closeErr    error
	fsys        fs.FS
}

func (h *fakeRootHandle) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	if h.openFileErr != nil {
		return nil, h.openFileErr
	}

	return nil, errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Stat(name string) (os.FileInfo, error) {
	if h.statErr != nil {
		return nil, h.statErr
	}

	return nil, errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Lstat(name string) (os.FileInfo, error) {
	if h.lstatErr != nil {
		return nil, h.lstatErr
	}

	return nil, errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Readlink(string) (string, error) { return "", errUnexpectedFakeRootCall }

func (h *fakeRootHandle) Mkdir(name string, perm os.FileMode) error {
	if h.mkdirErr != nil {
		return h.mkdirErr
	}

	return errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Remove(name string) error {
	if h.removeErr != nil {
		return h.removeErr
	}

	return errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) RemoveAll(name string) error {
	if h.removeErr != nil {
		return h.removeErr
	}

	return errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Rename(oldname, newname string) error {
	if h.renameErr != nil {
		return h.renameErr
	}

	return errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) Chtimes(name string, atime time.Time, mtime time.Time) error {
	if h.chtimesErr != nil {
		return h.chtimesErr
	}

	return errUnexpectedFakeRootCall
}

func (h *fakeRootHandle) FS() fs.FS {
	return h.fsys
}

func (h *fakeRootHandle) Close() error {
	return h.closeErr
}

type errorFS struct {
	err error
}

var errUnexpectedFakeRootCall = errors.New("unexpected fake root success path")

func runRootHandleErrorCase(
	t *testing.T,
	configure func(root *Root, targetErr error),
	run func(root *Root) error,
	targetErr error,
	wantContains string,
) {
	t.Helper()

	root, err := Open(t.TempDir())
	require.NoError(t, err)

	configure(root, targetErr)

	err = run(root)
	require.Error(t, err)
	require.ErrorIs(t, err, targetErr)
	assert.Contains(t, err.Error(), wantContains)
}

func (f errorFS) Open(name string) (fs.File, error) {
	return nil, f.err
}

// A refusal keeps its sentinel classification for callers that branch on it,
// while the innermost error a user sees says what is wrong with which path
// rather than only "path is not safe".
//
// Validates: R-2.10, R-6.2
func TestRootRefusals_KeepSentinelAndShowTheDetailAsInnermostError(t *testing.T) {
	root, err := Open(t.TempDir())
	require.NoError(t, err)

	_, err = root.Stat("../outside.txt")
	require.ErrorIs(t, err, ErrUnsafePath)
	require.NotErrorIs(t, err, ErrUnsupportedTreeEntry)
	innermost := err
	for unwrapped := errors.Unwrap(innermost); unwrapped != nil; unwrapped = errors.Unwrap(innermost) {
		innermost = unwrapped
	}
	assert.Equal(t, `"../outside.txt" points outside the sync folder`, innermost.Error())

	refusal := unsupportedEntryf("%s is a symbolic link", "a/link")
	require.ErrorIs(t, refusal, ErrUnsupportedTreeEntry)
	assert.Equal(t, "a/link is a symbolic link", refusal.Error())
	assert.NoError(t, errors.Unwrap(refusal), "a refusal must not unwrap to its sentinel")
}

// failingCreateHandle fails every write-open and mkdir with errno, as a full
// or read-only filesystem does for a name that does not exist yet.
type failingCreateHandle struct {
	Handle
	errno syscall.Errno
}

func (h failingCreateHandle) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	if flag&(os.O_CREATE|os.O_WRONLY|os.O_RDWR) != 0 {
		return nil, &os.PathError{Op: "openat", Path: name, Err: h.errno}
	}

	return h.Handle.OpenFile(name, flag, perm) //nolint:wrapcheck // stands in for the filesystem
}

func (h failingCreateHandle) Mkdir(name string, _ os.FileMode) error {
	return &os.PathError{Op: "mkdirat", Path: name, Err: h.errno}
}

// Validates: R-2.10.60, R-2.10.61
//
// A create fails on a name that does not exist yet, so "the target is
// missing" says nothing about why. Reporting every such failure as not-exist
// turned a full disk (ENOSPC), a read-only mount (EROFS) or a permission
// change (EACCES) under a new file or folder into "file does not exist",
// which no disk, read-only or permission handling recognizes (found by the
// errno shim).
func TestRoot_CreateFailureKeepsItsErrno(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{syscall.ENOSPC, syscall.EROFS, syscall.EACCES, syscall.EIO, syscall.ENAMETOOLONG} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			root, err := Open(dir)
			require.NoError(t, err)
			root = root.Interpose(func(h Handle) Handle { return failingCreateHandle{Handle: h, errno: errno} })

			_, err = root.OpenFile("new.partial", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			require.ErrorIs(t, err, errno)
			require.NotErrorIs(t, err, os.ErrNotExist)

			_, err = root.MkdirExact("new-folder")
			require.ErrorIs(t, err, errno)
			require.NotErrorIs(t, err, os.ErrNotExist)
		})
	}
}

// Validates: R-2.4.12
//
// A folder is read with each entry as it is then, and described as the folder that was read.
func TestRoot_ReadFolder_SaysWhatWasReadWhen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "in", "b"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in", "a"), nil, 0o600))
	root, err := Open(dir)
	require.NoError(t, err)
	want, err := root.IdentityNoFollow("in")
	require.NoError(t, err)

	is, entries, err := root.ReadFolder("in")
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "in")))

	read, known := IdentityFromFileInfo(is)
	require.True(t, known)
	assert.Equal(t, want, read)
	require.Len(t, entries, 2)
	assert.Equal(t, "a", entries[0].Name())
	for _, entry := range entries {
		_, err = entry.Info()
		require.NoError(t, err)
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	_, _, err = root.ReadFolder("file")
	require.Error(t, err)
	_, _, err = root.ReadFolder("in")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.4.12
//
// A file is opened only as the one that was seen there, wherever a link in its path leads.
func TestOpenFileOf_OpensOnlyTheFileThatWasSeen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, folder := range []string{"in", "other"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, folder), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, folder, "a"), []byte(folder), 0o600))
	}
	require.NoError(t, os.Symlink("in", filepath.Join(dir, "link")))
	root, err := Open(dir)
	require.NoError(t, err)
	seen, err := root.IdentityNoFollow("in/a")
	require.NoError(t, err)
	other, err := root.IdentityNoFollow("other/a")
	require.NoError(t, err)
	disk := seen
	disk.Device++

	for _, c := range []struct {
		name, path string
		seen       FileIdentity
		want       error
	}{
		{"the same", "in/a", seen, nil},
		{"the same behind a link", "link/a", seen, nil},
		{"nobody knows which", "in/a", FileIdentity{}, nil},
		{"another", "in/a", other, ErrReplaced},
		{"another behind a link", "link/a", other, ErrReplaced},
		{"another disk", "in/a", disk, ErrReplaced},
		{"none", "in/b", seen, fs.ErrNotExist},
		{"a folder", "in", seen, localpath.ErrNotRegularFile},
	} {
		file, openErr := OpenFileOf(filepath.Join(dir, c.path), c.seen)
		require.ErrorIs(t, openErr, c.want, c.name)
		if c.want == nil {
			content, readErr := io.ReadAll(file)
			require.NoError(t, readErr)
			assert.Equal(t, "in", string(content), c.name)
			require.NoError(t, file.Close())
		}
	}
}

// Validates: R-2.4.12
//
// Without birth times a disk may number anew what it has at every look, and only another disk
// tells another file or folder. What has no number at all is anyone's.
func TestIsAnother_GoesByTheDiskWhereNoBirthTimesAre(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "a")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	unborn := unbornInfo{info}
	seen, known := IdentityFromFileInfo(unborn)
	require.True(t, known)
	number, disk := seen, seen
	number.Inode++
	disk.Device++

	assert.False(t, IsAnother(unborn, seen))
	assert.False(t, IsAnother(unborn, number))
	assert.True(t, IsAnother(unborn, disk))
	assert.False(t, IsAnother(unnumberedInfo{info}, disk))
}

type unbornInfo struct{ fs.FileInfo }

func (unbornInfo) BirthTime() (int64, bool) { return 0, false }

type unnumberedInfo struct{ fs.FileInfo }

func (unnumberedInfo) Sys() any { return nil }
