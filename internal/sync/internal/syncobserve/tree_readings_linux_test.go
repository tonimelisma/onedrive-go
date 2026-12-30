//go:build linux

package syncobserve

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// coarseHandle is a disk that counts change times in steps, or keeps none.
type coarseHandle struct {
	synctree.Handle

	step time.Duration
	// whileRead, if set, is called once a folder's entries are read, and says which name the
	// listing misses.
	whileRead func() string
}

func (h coarseHandle) Lstat(name string) (os.FileInfo, error) {
	return h.coarse(h.Handle.Lstat(name))
}

func (h coarseHandle) FS() fs.FS { return coarseFS{FS: h.Handle.FS(), disk: h} }

func (h coarseHandle) coarse(info fs.FileInfo, err error) (fs.FileInfo, error) {
	if err != nil {
		return nil, err
	}
	stat, isStat := info.Sys().(*syscall.Stat_t)
	if !isStat {
		return info, nil
	}
	is := *stat
	is.Ctim = syscall.NsecToTimespec(0)
	if h.step > 0 {
		is.Ctim = syscall.NsecToTimespec(stat.Ctim.Nano() / int64(h.step) * int64(h.step))
	}

	return coarseInfo{FileInfo: info, stat: &is}, nil
}

type coarseInfo struct {
	fs.FileInfo

	stat *syscall.Stat_t
}

func (i coarseInfo) Sys() any { return i.stat }

type coarseFS struct {
	fs.FS

	disk coarseHandle
}

func (f coarseFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // the file system's own answer
	}

	return coarseFile{ReadDirFile: file.(fs.ReadDirFile), disk: f.disk}, nil //nolint:forcetypeassert,errcheck // folders alone are opened
}

type coarseFile struct {
	fs.ReadDirFile

	disk coarseHandle
}

func (f coarseFile) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := f.ReadDirFile.ReadDir(n)
	if f.disk.whileRead != nil {
		missed := f.disk.whileRead()
		entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return e.Name() == missed })
	}

	return entries, err //nolint:wrapcheck // the file system's own answer
}

func (f coarseFile) Stat() (fs.FileInfo, error) { return f.disk.coarse(f.ReadDirFile.Stat()) }

// Validates: R-2.4.12
//
// FAT counts change times in two seconds, and some disks keep none. A file that moves while the
// folders are read again leaves the time it left before. So a scan waits until another change shows,
// and where none ever does, it reads every folder twice. What was deleted is gone at once.
func TestFullScan_CoarseChangeTimesHideNoMoveAndNoDelete(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		step time.Duration
		at   int // which reading of z the move happens at
	}{
		"two seconds": {step: 2 * time.Second, at: 2}, "none": {at: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "m/b", "z/f")
			r.tree = r.tree.Interpose(func(h synctree.Handle) synctree.Handle { return coarseHandle{Handle: h, step: c.step} })
			require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
			readings := 0
			r.onOpen = func(folder string) {
				if folder != "z" {
					return
				}
				readings++
				if readings == c.at {
					r.move("z/f", "m/f")
				}
			}

			result, err := r.obs.FullScan(t.Context(), r.tree)

			require.NoError(t, err)
			assert.False(t, result.IsUnsettled)
			var found []string
			for i := range result.Rows {
				if result.Rows[i].ItemType == syncdomain.ItemTypeFile {
					found = append(found, result.Rows[i].Path)
				}
			}
			assert.Equal(t, []string{"m/b", "m/f"}, found)
		})
	}
}

// Validates: R-2.4.12
//
// A listing can miss a file that gets another name in the folder while it is read. When that
// happens at every reading of the folder, the file is not gone.
func TestFullScan_AFileRenamedInEveryReadingOfItsFolderIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "m/b", "z/f")
	names := []string{"f", "g"}
	r.tree = r.tree.Interpose(func(h synctree.Handle) synctree.Handle {
		return coarseHandle{Handle: h, step: 1, whileRead: func() string {
			if _, err := os.Lstat(filepath.Join(r.root, "z", names[0])); err != nil {
				return ""
			}
			r.move("z/"+names[0], "z/"+names[1])
			slices.Reverse(names)

			return names[1]
		}}
	})

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	assert.True(t, result.IsUnsettled)
}

// Validates: R-2.4.12
//
// The wait for a disk that counts in two seconds ends with the scan.
func TestFullScan_AScanThatIsStoppedDoesNotWaitForTheDisk(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "a", "z/f")
	r.tree = r.tree.Interpose(func(h synctree.Handle) synctree.Handle { return coarseHandle{Handle: h, step: 2 * time.Second} })
	require.NoError(t, os.Remove(filepath.Join(r.root, "a")))
	ctx, stop := context.WithCancel(t.Context())
	timer := time.AfterFunc(100*time.Millisecond, stop)
	defer timer.Stop()

	_, err := r.obs.FullScan(ctx, r.tree)

	require.ErrorIs(t, err, context.Canceled)
}
