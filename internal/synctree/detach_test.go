package synctree

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

func newDetachTree(t *testing.T) (*Root, string) {
	t.Helper()

	dir := t.TempDir()
	root, err := Open(dir)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "a.txt"), []byte("synced\n"), 0o600))
	return root, dir
}

// verifiedOperation is an operation that acts only on the inode its check
// approved: removing the file, or proving it before a rename replaces it.
type verifiedOperation struct {
	name string
	run  func(root *Root, rel string, verify VerifyFunc) error
}

func verifiedOperations() []verifiedOperation {
	return []verifiedOperation{
		{name: "remove", run: (*Root).RemoveVerifiedRegularFile},
		{name: "verify", run: (*Root).VerifyRegularFile},
	}
}

// Validates: R-6.4.9
func TestRemoveVerifiedRegularFile_RemovesTheVerifiedFile(t *testing.T) {
	t.Parallel()

	root, dir := newDetachTree(t)
	var checked string

	require.NoError(t, root.RemoveVerifiedRegularFile("docs/a.txt", func(f *os.File, _ os.FileInfo) error {
		data := make([]byte, len("synced\n"))
		_, err := f.Read(data)
		checked = string(data)
		return err //nolint:wrapcheck // the test's own read
	}))

	assert.Equal(t, "synced\n", checked, "the check reads the file it approves")
	assert.Empty(t, entryNames(t, filepath.Join(dir, "docs")), "neither the file nor a set-aside sibling is left")
}

// Validates: R-6.4.9
func TestVerifyRegularFile_LeavesTheFileAsItWas(t *testing.T) {
	t.Parallel()

	root, dir := newDetachTree(t)
	target := filepath.Join(dir, "docs", "a.txt")
	before, err := os.Lstat(target)
	require.NoError(t, err)

	require.NoError(t, root.VerifyRegularFile("docs/a.txt", nil))

	after, err := os.Lstat(target)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after))
	requireFileContent(t, target, "synced\n")
	assert.Equal(t, []string{"a.txt"}, entryNames(t, filepath.Join(dir, "docs")))
}

// Validates: R-6.2.4
func TestVerifiedOperations_VerifyRefusalLeavesTheFile(t *testing.T) {
	t.Parallel()

	for _, operation := range verifiedOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()

			root, dir := newDetachTree(t)
			refused := errors.New("changed")

			err := operation.run(root, "docs/a.txt", func(*os.File, os.FileInfo) error { return refused })

			require.ErrorIs(t, err, refused)
			assert.FileExists(t, filepath.Join(dir, "docs", "a.txt"))
		})
	}
}

// An editor's atomic save lands while the old file is being verified: the
// path now names a new inode. Only the verified inode may be removed or
// replaced, so nothing moves and the new content stays.
//
// Validates: R-6.2.4
func TestVerifiedOperations_FileReplacedDuringVerifyIsKept(t *testing.T) {
	t.Parallel()

	for _, operation := range verifiedOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()

			root, dir := newDetachTree(t)
			target := filepath.Join(dir, "docs", "a.txt")

			err := operation.run(root, "docs/a.txt", func(*os.File, os.FileInfo) error {
				replacement := filepath.Join(dir, "docs", "a.txt.new")
				require.NoError(t, os.WriteFile(replacement, []byte("user's new edit\n"), 0o600))
				require.NoError(t, os.Rename(replacement, target))
				return nil
			})

			require.ErrorIs(t, err, ErrDetachRaced)
			requireFileContent(t, target, "user's new edit\n")
			assert.Equal(t, []string{"a.txt"}, entryNames(t, filepath.Join(dir, "docs")), "no set-aside file is left behind")
		})
	}
}

// An in-place write (same inode) between the content check and the removal or
// replacement: the inode check alone would let it through and the new bytes
// would be lost as if they were the verified ones.
//
// Validates: R-6.2.4
func TestVerifiedOperations_InPlaceWriteAfterVerifyIsKept(t *testing.T) {
	t.Parallel()

	for _, operation := range verifiedOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()

			root, dir := newDetachTree(t)
			target := filepath.Join(dir, "docs", "a.txt")

			err := operation.run(root, "docs/a.txt", func(*os.File, os.FileInfo) error {
				f, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // the test writes a file it created
				require.NoError(t, err)
				_, err = f.WriteString("appended by the user\n")
				require.NoError(t, err)
				require.NoError(t, f.Close())
				return nil
			})

			require.ErrorIs(t, err, ErrDetachRaced)
			requireFileContent(t, target, "synced\nappended by the user\n")
		})
	}
}

// writtenInPlaceOnceSetAside makes root's set-aside rename append to the file
// right after it, in folder, the tree folder that holds it: an in-place write
// that lands between setting the file aside and the check that it is still
// the verified file.
func writtenInPlaceOnceSetAside(t *testing.T, root *Root, folder string) {
	t.Helper()

	renameAt := root.ops.renameAt
	root.ops.renameAt = func(fromDir *os.File, from string, toDir *os.File, to string) error {
		if err := renameAt(fromDir, from, toDir, to); err != nil || !IsDetachArtifactName(to) {
			return err
		}
		f, err := os.OpenFile(filepath.Join(folder, to), os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // the test writes a file it created
		require.NoError(t, err)
		_, err = f.WriteString("appended by the user\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return nil
	}
}

// Validates: R-6.4.9
//
// A file written while it was set aside goes back to its name with its
// content, and to that name only, whatever the filesystem offers. Where it has
// the no-replace flag, the way back is that one rename: it needs no second
// step that can fail or be cut off and leave the file under two names.
func TestRemoveVerifiedRegularFile_PutsBackAFileWrittenOnceSetAside(t *testing.T) {
	t.Parallel()

	for name, on := range map[string]func(*Root) *Root{
		"the no-replace flag, and no name can be removed": func(root *Root) *Root {
			root.ops.unlink = func(*os.File, string) error { return unix.EBUSY }

			return root
		},
		"hard links alone": func(root *Root) *Root {
			root.ops.renameExclusive = refuseNoReplaceFlag

			return root
		},
		"neither": (*Root).WithoutNoReplaceFlagOrHardLinksForTest,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root, dir := newDetachTree(t)
			root = on(root)
			writtenInPlaceOnceSetAside(t, root, filepath.Join(dir, "docs"))

			err := root.RemoveVerifiedRegularFile("docs/a.txt", nil)

			require.ErrorIs(t, err, ErrDetachRaced)
			requireFileContent(t, filepath.Join(dir, "docs", "a.txt"), "synced\nappended by the user\n")
			assert.Equal(t, []string{"a.txt"}, entryNames(t, filepath.Join(dir, "docs")), "no set-aside file is left")
		})
	}
}

// Validates: R-6.4.9
//
// A file the system refuses to remove once it is set aside is back at its own
// name, under that name only, instead of staying under its temporary one.
func TestRemoveVerifiedRegularFile_PutsBackAFileThatCannotBeRemoved(t *testing.T) {
	t.Parallel()

	root, dir := newDetachTree(t)
	root.ops.unlink = func(*os.File, string) error { return unix.EBUSY }

	err := root.RemoveVerifiedRegularFile("docs/a.txt", nil)

	require.ErrorIs(t, err, unix.EBUSY)
	requireFileContent(t, filepath.Join(dir, "docs", "a.txt"), "synced\n")
	assert.Equal(t, []string{"a.txt"}, entryNames(t, filepath.Join(dir, "docs")))
}

// lstatReportsFolder answers a lstat of name with folder, a real folder's
// stat, whatever is there: the parent the ancestor walk checked as a folder
// and that was swapped for something else before it was opened.
type lstatReportsFolder struct {
	Handle
	name   string
	folder os.FileInfo
}

func (h lstatReportsFolder) Lstat(name string) (os.FileInfo, error) {
	if name == h.name {
		return h.folder, nil
	}

	return h.Handle.Lstat(name) //nolint:wrapcheck // passes the wrapped handle's answer through
}

// Validates: R-6.4.8
//
// A parent folder swapped for a FIFO after the ancestor walk checked it fails
// the operation without blocking: the parent is opened as a folder and never
// waits for a writer.
func TestVerifiedOperations_AFIFOInPlaceOfTheParentFailsWithoutBlocking(t *testing.T) {
	t.Parallel()

	for _, operation := range verifiedOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()

			root, dir := openTestRoot(t)
			require.NoError(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
			folder, err := os.Lstat(t.TempDir())
			require.NoError(t, err)
			root = root.Interpose(func(h Handle) Handle {
				return lstatReportsFolder{Handle: h, name: "fifo", folder: folder}
			})

			err = returnsWithoutWaitingOnFIFO(t, filepath.Join(dir, "fifo"), func() error {
				return operation.run(root, filepath.Join("fifo", "a.txt"), nil)
			})

			require.ErrorIs(t, err, unix.ENOTDIR)
		})
	}
}

// fifoWaitBound is how long a call that must not open a FIFO for reading gets
// to return before the test takes it as waiting for a writer. The call makes
// a few system calls, so the bound only has to outlast a loaded machine.
const fifoWaitBound = 30 * time.Second

// returnsWithoutWaitingOnFIFO runs call and returns its result. A call that
// has not returned within fifoWaitBound is taken as waiting in an open of
// fifo for a writer: the test opens fifo for writing itself, which releases
// that open, and fails, so a regression fails this test instead of hanging
// the package until its deadline.
func returnsWithoutWaitingOnFIFO(t *testing.T, fifo string, call func() error) error {
	t.Helper()

	done := make(chan error, 1)
	go func() {
		done <- call()
	}()

	bound := time.NewTimer(fifoWaitBound)
	defer bound.Stop()
	select {
	case err := <-done:
		return err
	case <-bound.C:
	}

	// O_RDWR opens a FIFO without waiting for a reader, and its writing end
	// releases a reader that waits in open.
	writer, err := localpath.OpenFile(fifo, os.O_RDWR, 0)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	select {
	case <-done:
		require.FailNow(t, "the call waited in an open of the FIFO in place of its parent folder until the test opened it for writing")
	case <-time.After(fifoWaitBound):
		require.FailNow(t, "the call waited on the FIFO in place of its parent folder and still had not returned after the test opened it for writing")
	}

	return nil
}

// Validates: R-6.4.8
func TestVerifiedOperations_RefuseSymlinks(t *testing.T) {
	t.Parallel()

	for _, operation := range verifiedOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()

			root, dir := newDetachTree(t)
			link := filepath.Join(dir, "link.txt")
			require.NoError(t, os.Symlink(filepath.Join(dir, "docs", "a.txt"), link))

			require.Error(t, operation.run(root, "link.txt", nil))
			assert.FileExists(t, filepath.Join(dir, "docs", "a.txt"))
			_, err := os.Lstat(link)
			require.NoError(t, err, "the link stays")
		})
	}
}

// Validates: R-6.4.9
func TestIsDetachArtifactName(t *testing.T) {
	t.Parallel()

	name, err := detachTempName()
	require.NoError(t, err)
	assert.True(t, IsDetachArtifactName(name))
	assert.False(t, IsDetachArtifactName(".onedrive-go.abc.partial"), "a download partial is a different artifact")
	assert.False(t, IsDetachArtifactName("notes.detach"))
}
