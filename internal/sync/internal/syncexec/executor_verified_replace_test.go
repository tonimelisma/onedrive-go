package syncexec

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// syncedContent is what the file a local delete test removes holds, as its
// synced state records it.
const syncedContent = "synced\n"

// localDeleteStepFor is the local delete of path, a file whose the synced state
// records syncedContent.
func localDeleteStepFor(t *testing.T, path string) *StepForTest {
	t.Helper()

	hash := syncfixture.HashContentQuickXor(t, syncedContent)
	return &StepForTest{
		Does:    LocalDeleteForTest,
		Path:    path,
		ItemID:  "item-" + path,
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFile, Hash: hash, Size: int64(len(syncedContent))},
	}
}

// Validates: R-6.4.9
func TestDeleteLocalFile_RemovesTheVerifiedFile(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, "docs/a.txt", syncedContent)

	outcome := NewExecution(cfg).ExecuteLocalDelete(t.Context(), localDeleteStepFor(t, "docs/a.txt").Work())

	require.NoError(t, outcome.Err)
	assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(syncRoot, "docs")), "neither the file nor a set-aside copy is left")
}

// The user saves a new version (an editor's write-then-rename) while sync is
// hashing the old one for a delete. The old shape hashed by path and then
// removed by path, unlinking the new content.
//
// Validates: R-6.2.4
func TestDeleteLocalFile_FileReplacedMidHashSurvives(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	target := syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", syncedContent)
	cfg.hooks.HashReader = func(ctx context.Context, r io.Reader) (string, error) {
		hash, err := driveops.ComputeQuickXorHashFromReaderContext(ctx, r)
		replacement := syncfixture.WriteExecTestFile(t, syncRoot, "a.txt.save", "new edit\n")
		require.NoError(t, os.Rename(replacement, target))
		if err != nil {
			return "", fmt.Errorf("hashing in test: %w", err)
		}
		return hash, nil
	}

	outcome := NewExecution(cfg).ExecuteLocalDelete(t.Context(), localDeleteStepFor(t, "a.txt").Work())

	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrStepPreconditionChanged)
	data, err := os.ReadFile(target) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "new edit\n", string(data), "the new content must survive")
}

// An editor saves a new version while the replaced one is being checked, right
// before the finished download is renamed over it: the save is kept and the
// download is superseded.
//
// Validates: R-2.2.5, R-6.4.9
func TestExecutor_Download_TargetSavedDuringTheLastCheckIsKept(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("new"))
			return int64(n), err
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	target := syncfixture.WriteExecTestFile(t, syncRoot, "app.db", "old")
	checks := 0
	cfg.hooks.HashReader = func(ctx context.Context, r io.Reader) (string, error) {
		hash, err := driveops.ComputeQuickXorHashFromReaderContext(ctx, r)
		if err != nil {
			return "", fmt.Errorf("hashing in test: %w", err)
		}
		checks++
		if checks == 2 {
			replacement := syncfixture.WriteExecTestFile(t, syncRoot, "app.db.save", "new edit\n")
			require.NoError(t, os.Rename(replacement, target))
		}
		return hash, nil
	}

	o := NewExecution(cfg).ExecuteDownload(t.Context(), databaseDownload().Work())

	assert.Equal(t, 2, checks, "checked before the download and again before the rename")
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrStepPreconditionChanged)
	requireExecFileContent(t, syncRoot, "app.db", "new edit\n")
}

// afterCheckHandle calls then once the last check of the file called name has found
// nothing there: the check looks for the log of a database beside it only after that.
type afterCheckHandle struct {
	synctree.Handle
	name string
	then func()
}

func (h afterCheckHandle) Lstat(name string) (os.FileInfo, error) {
	if name == h.name+"-wal" {
		h.then()
	}

	return h.Handle.Lstat(name) //nolint:wrapcheck // stands in for the filesystem
}

// The user moves a file to the name of a new download after the last check found
// that name free: the file stays and the download is superseded, whatever the
// filesystem offers for a rename that replaces nothing.
//
// Validates: R-2.8.10, R-6.4.8
func TestExecutor_Download_AFileThatTakesTheFreeNameAfterTheLastCheckIsKept(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		system func(*synctree.Root) *synctree.Root
	}{
		{"with the flag", func(r *synctree.Root) *synctree.Root { return r }},
		{"with neither the flag nor hard links", (*synctree.Root).WithoutNoReplaceFlagOrHardLinksForTest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dl := &syncfixture.ExecutorMockDownloader{
				DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
					n, err := w.Write([]byte("from OneDrive"))
					return int64(n), err
				},
			}
			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
			own := syncfixture.WriteExecTestFile(t, syncRoot, "draft.txt", "the user's")
			noted, arrived := false, false
			cfg.KeepRecordsForTest(&stepLog{recorded: map[string]*syncdecide.Result{}, onNote: func() { noted = true }})
			cfg.syncTree = tt.system(cfg.syncTree.Interpose(func(h synctree.Handle) synctree.Handle {
				return afterCheckHandle{Handle: h, name: "report.txt", then: func() {
					if noted && !arrived {
						arrived = true
						assert.NoError(t, os.Rename(own, filepath.Join(syncRoot, "report.txt")))
					}
				}}
			}))
			step := &StepForTest{
				Does: DownloadForTest, Path: "report.txt", ItemID: "item1", DriveID: driveid.New(synctest.TestDriveID),
				Remote: &ThereForTest{Hash: syncfixture.HashContentQuickXor(t, "from OneDrive"), Size: int64(len("from OneDrive"))},
			}

			o := NewExecution(cfg).ExecuteDownload(t.Context(), step.Work())

			require.True(t, arrived)
			requireExecFileContent(t, syncRoot, "report.txt", "the user's")
			require.ErrorIs(t, o.Err, syncdomain.ErrStepPreconditionChanged)
		})
	}
}

// A download may replace a local file only when that file is still the
// synced version. The plan's local hash is checked when it has one; when it
// has none, the synced state's local hash stands in, so an edit that kept size and
// mtime (a `cp -p` or `touch -r` edit) is never overwritten. When neither has
// one, nothing proves the file was synced and it is kept.
//
// Validates: R-2.2.5
func TestExecutor_Download_LocalContentDiffersFromSyncedIsSuperseded(t *testing.T) {
	t.Parallel()

	const (
		synced = "synced version"
		edited = "EDITED version"
		remote = "remote version"
	)
	for _, tt := range []struct {
		name        string
		plannedHash bool
	}{
		{name: "planned hash", plannedHash: true},
		{name: "no planned hash"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dl := &syncfixture.ExecutorMockDownloader{
				DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
					n, err := w.Write([]byte(remote))
					return int64(n), err
				},
			}
			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
			target := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", edited)
			info, err := os.Stat(target)
			require.NoError(t, err)

			planned := &HereForTest{ItemType: syncdomain.ItemTypeFile, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
			if tt.plannedHash {
				// The scan reused the stale synced hash for the edited file.
				planned.Hash = syncfixture.TestQuickXor(synced)
			}
			step := &StepForTest{
				Does:    DownloadForTest,
				Path:    "doc.txt",
				ItemID:  "item-doc",
				DriveID: driveid.New(synctest.TestDriveID),
				Local:   planned,
				Remote: &ThereForTest{
					ItemID: "item-doc", ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor(remote),
					Size: int64(len(remote)), Mtime: 1,
				},
			}

			o := NewExecution(cfg).ExecuteDownload(t.Context(), step.Work())

			require.Error(t, o.Err)
			require.ErrorIs(t, o.Err, syncdomain.ErrStepPreconditionChanged)
			data, err := os.ReadFile(target) //nolint:gosec // test reads its own temp tree
			require.NoError(t, err)
			assert.Equal(t, edited, string(data), "the unsynced local edit survives")
		})
	}
}
