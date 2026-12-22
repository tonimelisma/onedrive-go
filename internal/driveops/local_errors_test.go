package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// A failure localpath returns is classified as the os error it holds: the
// failure prints the path once, and the errno beneath it still decides.
//
// Validates: R-2.10.62, R-6.6.26
func TestClassifyLocalError_ReadsALocalpathFailureAsItsOSError(t *testing.T) {
	t.Parallel()

	tooLong := filepath.Join(t.TempDir(), strings.Repeat("n", maxNameBytes+1))
	_, err := localpath.Open(tooLong)

	require.ErrorIs(t, err, syscall.ENAMETOOLONG)
	assert.Equal(t, LocalErrorNameTooLong, ClassifyLocalError(fmt.Errorf("hashing: %w", err)))
	assert.Equal(t, 1, strings.Count(err.Error(), tooLong), err.Error())
}

// maxNameBytes is the longest name a Linux or macOS filesystem stores.
const maxNameBytes = 255

// Validates: R-2.10.60, R-2.10.61, R-2.10.62, R-2.11.8
func TestClassifyLocalError_Table(t *testing.T) {
	t.Parallel()

	wrapped := func(errno syscall.Errno) error {
		return fmt.Errorf("sync: download: %w", &os.PathError{Op: "write", Path: "/sync/a", Err: errno})
	}
	// A read of a file on a network mount or a FUSE folder, as an upload's
	// hash or body read returns it.
	readFailed := func(errno syscall.Errno) error {
		return fmt.Errorf("sync: upload: hashing: %w", &fs.PathError{Op: "read", Path: "/sync/a", Err: errno})
	}
	testCases := []struct {
		name string
		err  error
		want LocalErrorKind
	}{
		{name: "nil", err: nil, want: LocalErrorOther},
		{name: "reserve sentinel", err: fmt.Errorf("x: %w", ErrDiskFull), want: LocalErrorNoSpace},
		{name: "enospc", err: wrapped(syscall.ENOSPC), want: LocalErrorNoSpace},
		{name: "edquot", err: wrapped(syscall.EDQUOT), want: LocalErrorNoSpace},
		{name: "erofs", err: wrapped(syscall.EROFS), want: LocalErrorReadOnly},
		{name: "efbig", err: wrapped(syscall.EFBIG), want: LocalErrorFileTooLarge},
		{name: "ebusy", err: wrapped(syscall.EBUSY), want: LocalErrorBusy},
		{name: "etxtbsy", err: wrapped(syscall.ETXTBSY), want: LocalErrorBusy},
		{name: "estale", err: wrapped(syscall.ESTALE), want: LocalErrorBusy},
		{name: "etimedout of a read", err: readFailed(syscall.ETIMEDOUT), want: LocalErrorBusy},
		{name: "eagain of a read", err: readFailed(syscall.EAGAIN), want: LocalErrorBusy},
		{
			name: "a transfer whose local side stalled",
			err:  fmt.Errorf("sync: upload: %w: %w", graph.ErrTransferStalled, graph.ErrLocalSideStalled),
			want: LocalErrorBusy,
		},
		{name: "a transfer whose network side stalled is not this table's", err: fmt.Errorf("sync: upload: %w", graph.ErrTransferStalled), want: LocalErrorOther},
		{name: "exdev", err: wrapped(syscall.EXDEV), want: LocalErrorCrossDevice},
		{name: "enametoolong", err: wrapped(syscall.ENAMETOOLONG), want: LocalErrorNameTooLong},
		{name: "permission is not this table's", err: wrapped(syscall.EACCES), want: LocalErrorOther},
		{name: "plain error", err: errors.New("boom"), want: LocalErrorOther},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ClassifyLocalError(tc.err))
		})
	}
}

// Validates: R-2.10.60
func TestDownloadToFile_WriteOutOfSpaceReturnsErrDiskFull(t *testing.T) {
	t.Parallel()

	dl := &tmSimpleDownloader{
		downloadFn: func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
			// What io.Copy returns when the partial file's write hits a full disk.
			return 0, &os.PathError{Op: "write", Path: "x.partial", Err: syscall.ENOSPC}
		},
	}
	tm := newTestTM(dl, &tmMockUploader{}, nil)
	targetPath := filepath.Join(t.TempDir(), "big.iso")

	_, err := tm.DownloadToFile(t.Context(), driveid.New("d1"), "item1", targetPath, DownloadOpts{})

	require.Error(t, err)
	require.ErrorIs(t, err, ErrDiskFull, "a mid-write ENOSPC is the same condition as the reserve pre-check")
	require.ErrorIs(t, err, syscall.ENOSPC)
	assert.Contains(t, err.Error(), "no space left on the local disk")
}

// relativeTarget names files from the folder root, as sync does.
type relativeTarget struct {
	localTarget
	root string
}

func (t relativeTarget) Abs(name string) (string, error) { return filepath.Join(t.root, name), nil }

// A full disk is asked for its free inodes at the folder the file goes to,
// also when the target is named from the sync folder.
//
// Validates: R-2.10.60
func TestDownloadToFile_AFullDiskIsAskedForInodesWhereTheFileGoes(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	dl := &tmMockDownloader{
		downloadFn: func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
			return 0, &os.PathError{Op: "write", Path: "x.partial", Err: syscall.ENOSPC}
		},
	}
	tm := newTestTM(dl, &tmMockUploader{}, nil)
	var asked string
	tm.inodesExhausted = func(dir string) bool {
		asked = dir
		return true
	}

	_, err := tm.DownloadToFile(t.Context(), driveid.New("d1"), "item1", "big.iso",
		DownloadOpts{Target: relativeTarget{root: "/sync/folder"}})

	require.ErrorIs(t, err, ErrDiskFull)
	assert.Contains(t, err.Error(), "no free inodes")
	assert.Equal(t, "/sync/folder", asked)
}

// Validates: R-2.10.60
func TestWrapLocalWriteError_NamesQuotaAndLeavesOthersAlone(t *testing.T) {
	t.Parallel()

	noInodes := func() bool { return true }
	quota := wrapLocalWriteError(&os.PathError{Op: "write", Path: "a", Err: syscall.EDQUOT}, noInodes)
	require.ErrorIs(t, quota, ErrDiskFull)
	assert.Contains(t, quota.Error(), "disk quota")

	other := errors.New("connection reset")
	assert.Same(t, other, wrapLocalWriteError(other, noInodes))

	already := fmt.Errorf("pre-check: %w", ErrDiskFull)
	assert.Same(t, already, wrapLocalWriteError(already, noInodes), "never double-wrap the reserve error")
}

// Validates: R-2.10.60
func TestInodesExhausted_RealFilesystemHasFreeInodes(t *testing.T) {
	t.Parallel()

	free, total, err := inodeCounts(t.TempDir())
	require.NoError(t, err)
	if total == 0 {
		// Dynamic-inode filesystems report no total; that is never exhaustion.
		assert.False(t, inodesExhausted(t.TempDir()))
		return
	}
	assert.Positive(t, free)
	assert.False(t, inodesExhausted(t.TempDir()))
}
