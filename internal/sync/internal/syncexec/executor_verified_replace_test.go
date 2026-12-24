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
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// syncedContent is what the file a local delete test removes holds, as its
// baseline records it.
const syncedContent = "synced\n"

// localDeleteActionFor is the local delete of path, a file whose baseline
// records syncedContent.
func localDeleteActionFor(t *testing.T, path string) *syncdomain.Action {
	t.Helper()

	hash := syncfixture.HashContentQuickXor(t, syncedContent)
	return &syncdomain.Action{
		Type:    syncdomain.ActionLocalDelete,
		Path:    path,
		ItemID:  "item-" + path,
		DriveID: driveid.New(synctest.TestDriveID),
		View: &syncdomain.PathView{
			Path: path,
			Baseline: &syncdomain.BaselineEntry{
				Path: path, ItemID: "item-" + path, ItemType: syncdomain.ItemTypeFile,
				LocalHash: hash, RemoteHash: hash,
				LocalSize: int64(len(syncedContent)), LocalSizeKnown: true,
			},
		},
	}
}

// Validates: R-6.4.9
func TestDeleteLocalFile_RemovesTheVerifiedFile(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, "docs/a.txt", syncedContent)

	outcome := NewExecution(cfg, syncfixture.EmptyBaseline()).ExecuteLocalDelete(t.Context(), localDeleteActionFor(t, "docs/a.txt"))

	syncfixture.RequireOutcomeSuccess(t, &outcome)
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

	outcome := NewExecution(cfg, syncfixture.EmptyBaseline()).ExecuteLocalDelete(t.Context(), localDeleteActionFor(t, "a.txt"))

	syncfixture.RequireOutcomeFailure(t, &outcome)
	require.ErrorIs(t, outcome.Error, syncdomain.ErrActionPreconditionChanged)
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

	o := NewExecution(cfg, syncfixture.EmptyBaseline()).ExecuteDownload(t.Context(), syncfixture.DatabaseDownloadAction())

	assert.Equal(t, 2, checks, "checked before the download and again before the rename")
	syncfixture.RequireOutcomeFailure(t, &o)
	require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
	requireExecFileContent(t, syncRoot, "app.db", "new edit\n")
}

// A download may replace a local file only when that file is still the
// synced version. The plan's local hash is checked when it has one; when it
// has none, the baseline's local hash stands in, so an edit that kept size and
// mtime (a `cp -p` or `touch -r` edit) is never overwritten. When neither has
// one, nothing proves the file was synced and it is kept.
//
// Validates: R-2.2.5
func TestExecutor_Download_LocalContentDiffersFromBaselineIsSuperseded(t *testing.T) {
	t.Parallel()

	const (
		synced = "synced version"
		edited = "EDITED version"
		remote = "remote version"
	)
	for _, tt := range []struct {
		name         string
		plannedHash  bool
		noSyncedHash bool
	}{
		{name: "planned hash", plannedHash: true},
		{name: "no planned hash"},
		{name: "no hash at all", noSyncedHash: true},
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

			syncedHash := syncfixture.TestQuickXor(synced)
			planned := &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFile, Size: info.Size(), Mtime: info.ModTime().UnixNano()}
			if tt.plannedHash {
				// The scan reused the stale baseline hash for the edited file.
				planned.Hash = syncedHash
			}
			if tt.noSyncedHash {
				syncedHash = ""
			}
			action := &syncdomain.Action{
				Type:    syncdomain.ActionDownload,
				Path:    "doc.txt",
				ItemID:  "item-doc",
				DriveID: driveid.New(synctest.TestDriveID),
				View: &syncdomain.PathView{
					Local: planned,
					Remote: &syncdomain.RemoteState{
						ItemID: "item-doc", ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor(remote),
						Size: int64(len(remote)), Mtime: 1,
					},
					Baseline: &syncdomain.BaselineEntry{
						Path: "doc.txt", ItemID: "item-doc", ItemType: syncdomain.ItemTypeFile,
						LocalHash: syncedHash, LocalSize: info.Size(), LocalSizeKnown: true,
						LocalMtime: info.ModTime().UnixNano(),
					},
				},
			}

			o := NewExecution(cfg, syncfixture.EmptyBaseline()).ExecuteDownload(t.Context(), action)

			syncfixture.RequireOutcomeFailure(t, &o)
			require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
			data, err := os.ReadFile(target) //nolint:gosec // test reads its own temp tree
			require.NoError(t, err)
			assert.Equal(t, edited, string(data), "the unsynced local edit survives")
		})
	}
}

// Validates: R-2.17.9
//
// A replacing local move checks its source before it touches the destination.
// A source that is no longer the synced item supersedes the move, and the
// verified file at the destination stays where it is instead of having been
// deleted first for a move that then never ran.
func TestExecutor_LocalMove_StaleSourceLeavesTheReplacedDestinationInPlace(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg, syncfixture.EmptyBaseline())
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "alpha\n")
	syncfixture.WriteExecTestFile(t, syncRoot, "b.txt", "bravo\n")
	plannedHash, err := e.hashFile(t.Context(), filepath.Join(syncRoot, "b.txt"))
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(syncRoot, "b.txt"))
	require.NoError(t, err)
	source, err := e.syncTree.IdentityNoFollow("a.txt")
	require.NoError(t, err)

	action := &syncdomain.Action{
		Type:               syncdomain.ActionLocalMove,
		Path:               "b.txt",
		OldPath:            "a.txt",
		ReplaceLocalTarget: true,
		View: &syncdomain.PathView{
			Path:  "b.txt",
			Local: &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFile, Hash: plannedHash, Size: info.Size()},
			// The synced item had another inode: a.txt is not it any more.
			Baseline: &syncdomain.BaselineEntry{
				Path: "a.txt", ItemType: syncdomain.ItemTypeFile,
				LocalDevice: source.Device, LocalInode: source.Inode + 1, LocalHasIdentity: true,
			},
		},
	}

	o := e.ExecuteMove(t.Context(), action)
	syncfixture.RequireOutcomeFailure(t, &o)
	require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
	data, err := os.ReadFile(filepath.Join(syncRoot, "b.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "bravo\n", string(data), "the destination is untouched")
}
