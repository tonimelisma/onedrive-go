package syncexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The fixture's item client is pinned to the calls the executor makes.
var _ ItemClient = (*syncfixture.ExecutorMockItemClient)(nil)

const (
	execHelloWorldContent      = "hello world"
	execHelloWorldQuickXorHash = "aCgDG9jwBhDc4Q1yawMZAAAAAAA="
)

// ---------------------------------------------------------------------------
// Mock types (prefixed to avoid collision with other test files)
// ---------------------------------------------------------------------------

type executorPathConvergenceStub struct {
	waitItem                 *graph.Item
	waitErr                  error
	waitFn                   func(remotePath string)
	waitCalls                []string
	deleteResolvedCalls      []string
	permanentDeletePathCalls []string
}

func (s *executorPathConvergenceStub) WaitPathVisible(_ context.Context, remotePath string) (*graph.Item, error) {
	s.waitCalls = append(s.waitCalls, remotePath)
	if s.waitFn != nil {
		s.waitFn(remotePath)
	}
	if s.waitErr != nil {
		return nil, s.waitErr
	}
	if s.waitItem != nil {
		return s.waitItem, nil
	}

	return &graph.Item{ID: "visible-item-id"}, nil
}

func (s *executorPathConvergenceStub) DeleteResolvedPath(_ context.Context, remotePath, _ string) error {
	s.deleteResolvedCalls = append(s.deleteResolvedCalls, remotePath)
	return nil
}

func (s *executorPathConvergenceStub) PermanentDeleteResolvedPath(_ context.Context, remotePath, _ string) error {
	s.permanentDeletePathCalls = append(s.permanentDeletePathCalls, remotePath)
	return nil
}

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

func newTestExecutorConfig(t *testing.T, items *syncfixture.ExecutorMockItemClient, dl *syncfixture.ExecutorMockDownloader, ul *syncfixture.ExecutorMockUploader) (*ExecutorConfig, string) {
	t.Helper()

	return newTestExecutorConfigWithPathConvergence(t, items, dl, ul, nil)
}

func newTestExecutorConfigWithPathConvergence(
	t *testing.T,
	items *syncfixture.ExecutorMockItemClient,
	dl *syncfixture.ExecutorMockDownloader,
	ul *syncfixture.ExecutorMockUploader,
	pathConvergence driveops.PathConvergence,
) (*ExecutorConfig, string) {
	t.Helper()

	syncRoot := t.TempDir()
	driveID := driveid.New(synctest.TestDriveID)
	logger := synctest.TestLogger(t)
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)

	cfg := mustNewExecutorConfig(t, &ExecutorInputs{
		Items: items, Transfers: driveops.NewTransferManager(dl, ul, nil, logger), SyncTree: syncTree, DriveID: driveID, Logger: logger,
		PathConvergence: pathConvergence,
		Now:             func() time.Time { return time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC) },
	})

	return cfg, syncRoot
}

// testMountRootID is the remote root item of a mount-root executor in tests.
const testMountRootID = "mount-root-id"

// mustNewExecutorConfig builds a configuration from in, filling what it
// leaves zero of the clock (the wall clock) and the
// pending-create and move-intent records (in memory, on the clock).
func mustNewExecutorConfig(t *testing.T, in *ExecutorInputs) *ExecutorConfig {
	t.Helper()

	if in.Now == nil {
		in.Now = time.Now
	}
	cfg, err := NewExecutorConfig(in)
	require.NoError(t, err)
	cfg.KeepRecordsForTest(NoRecordsForTest{})

	return cfg
}

// setTestContentFilter replaces cfg's content filter as NewExecutorConfig
// installs one.
func setTestContentFilter(cfg *ExecutorConfig, filter syncdomain.ContentFilterConfig) {
	cfg.ignoreJunkFiles = filter.IgnoreJunkFiles
	cfg.contentFilter = syncdomain.NewContentFilter(syncdomain.CloneContentFilterConfig(filter))
}

func TestNewExecutorConfig_AllowsNilPathConvergence(t *testing.T) {
	t.Parallel()

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})

	require.Nil(t, cfg.PathConvergenceForTest())
}

// ---------------------------------------------------------------------------
// Folder create tests
// ---------------------------------------------------------------------------

func TestExecutor_CreateLocalFolder(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "docs/notes",
		CreateSide: syncdomain.CreateLocal,
		Remote: &ThereForTest{
			ItemID: "folder1",
			Mtime:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(),
		},
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)

	info, err := os.Stat(filepath.Join(syncRoot, "docs", "notes"))
	require.NoError(t, err, "folder not created")
	require.True(t, info.IsDir(), "expected directory")
}

// A folder sync creates in the sync tree is asked for 0777 and gets the
// umask, like the files downloaded into it. It is not 0755 whatever the
// umask, which under 002 would leave the files group-writable and their folder
// not.
//
// Validates: R-5.10.2
func TestExecutor_CreatedFolderFollowsTheUmask(t *testing.T) {
	t.Parallel()
	if !synctest.RunUnderUmask(t, synctest.GroupWritableUmask) {
		return
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	o := e.ExecuteFolderCreate(t.Context(), (&ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "docs/notes",
		CreateSide: syncdomain.CreateLocal,
		Remote:     &ThereForTest{ItemID: "folder1"},
	}).Work())
	require.NoError(t, o.Err)

	for _, rel := range []string{"docs", "docs/notes"} {
		info, err := os.Stat(filepath.Join(syncRoot, rel))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o775), info.Mode().Perm(), "%s is 0777 minus the umask", rel)
	}
}

func TestExecutor_CreateRemoteFolder(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, parentID, name string) (*graph.Item, error) {
			assert.Equal(t, "root", parentID, "unexpected parentID")
			assert.Equal(t, "photos", name, "unexpected name")

			return &graph.Item{ID: "new-folder-id", ETag: "etag1"}, nil
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "photos",
		CreateSide: syncdomain.CreateRemote,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, "new-folder-id", o.Facts.ID)
}

func TestExecutor_CreateRemoteFolder_UsesPathConvergence(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, _ string) (*graph.Item, error) {
			return &graph.Item{ID: "new-folder-id", ETag: "etag1"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)

	action := &ActionForTest{
		Folders:    map[string]string{"shared": "shared-parent-id"},
		Type:       syncdomain.ActionFolderCreate,
		Path:       "photos",
		CreateSide: syncdomain.CreateRemote,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)

	require.Equal(t, []string{"photos"}, pathConvergence.waitCalls)
}

func TestExecutor_CreateRemoteFolder_PathConvergenceWarningIsNonFatal(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, _ string) (*graph.Item, error) {
			return &graph.Item{ID: "new-folder-id", ETag: "etag1"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{waitErr: driveops.ErrPathNotVisible}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "photos",
		CreateSide: syncdomain.CreateRemote,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)
	require.Equal(t, []string{"photos"}, pathConvergence.waitCalls)
}

func TestExecutor_CreateRemoteFolder_WaitsForParentVisibilityBeforeCreate(t *testing.T) {
	t.Parallel()

	pathConvergence := &executorPathConvergenceStub{}
	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, parentID, name string) (*graph.Item, error) {
			assert.Equal(t, "parent-id", parentID)
			assert.Equal(t, "child", name)
			assert.Equal(t, []string{"parent"}, pathConvergence.waitCalls)
			return &graph.Item{ID: "new-folder-id", ETag: "etag1"}, nil
		},
	}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)

	action := &ActionForTest{
		Folders:    map[string]string{"parent": "parent-id"},
		Type:       syncdomain.ActionFolderCreate,
		Path:       "parent/child",
		CreateSide: syncdomain.CreateRemote,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, []string{"parent", "parent/child"}, pathConvergence.waitCalls)
}

// Validates: R-2.8.10
func TestExecutor_CreateRemoteFolder_MissingParentPreflightReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "parent-id", itemID)
			return nil, graph.ErrNotFound
		},
		CreateFolderFn: func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
			require.FailNow(t, "folder create should not run after stale parent preflight")
			return nil, assert.AnError
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Folders:    map[string]string{"parent": "parent-id"},
		Type:       syncdomain.ActionFolderCreate,
		Path:       "parent/child",
		CreateSide: syncdomain.CreateRemote,
		DriveID:    driveID,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

func TestExecutor_CreateRemoteFolder_MountRootUsesMountLocalPathConvergence(t *testing.T) {
	t.Parallel()

	const sharedParent = "shared-parent-id"

	var capturedDriveID driveid.ID

	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, driveID driveid.ID, parentID, _ string) (*graph.Item, error) {
			capturedDriveID = driveID
			assert.Equal(t, sharedParent, parentID)
			return &graph.Item{ID: "new-folder-id", ETag: "etag1"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)

	action := &ActionForTest{
		Folders:    map[string]string{"": sharedParent},
		Type:       syncdomain.ActionFolderCreate,
		Path:       "photos",
		CreateSide: syncdomain.CreateRemote,
		DriveID:    driveid.New("00000000000000ff"),
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, driveid.New("00000000000000ff"), capturedDriveID)
	assert.Equal(t, []string{"photos"}, pathConvergence.waitCalls)
}

func TestExecutor_CreateRemoteFolder_Error(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, _ string) (*graph.Item, error) {
			return nil, graph.ErrForbidden
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "restricted",
		CreateSide: syncdomain.CreateRemote,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteWrite, o.Capability)
}

// ---------------------------------------------------------------------------
// Move tests
// ---------------------------------------------------------------------------

func TestExecutor_LocalMove(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "old-name.txt", "content")

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "new-name.txt",
		OldPath: "old-name.txt",
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.NoFileExists(t, filepath.Join(syncRoot, "old-name.txt"), "old path still exists")
	assert.FileExists(t, filepath.Join(syncRoot, "new-name.txt"), "new path not created")
}

// Validates: R-2.12.4
func TestExecutor_LocalMove_SpellingOnlyRenameOntoSameInodeIsAllowed(t *testing.T) {
	t.Parallel()

	// A case-insensitive volume reports "EDIT.txt" present when only
	// "edit.txt" exists: both names resolve to one inode. A hard link
	// reproduces that on a case-sensitive test filesystem. The remote
	// case-only rename must not be refused as "destination exists".
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	coexist := syncfixture.NamesCoexist(t, "edit.txt", "EDIT.txt")
	syncfixture.WriteExecTestFile(t, syncRoot, "edit.txt", "content")
	if coexist {
		require.NoError(t, os.Link(filepath.Join(syncRoot, "edit.txt"), filepath.Join(syncRoot, "EDIT.txt")))
	}

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "EDIT.txt",
		OldPath: "edit.txt",
	}

	require.NoError(t, e.validateLocalMovePrecondition(t.Context(), action.Work(), action.OldPath, action.Path))
}

// Validates: R-2.12.4
func TestExecutor_LocalMove_SpellingOnlyRenameOntoDifferentFileIsStale(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.SkipUnlessNamesCoexist(t, "edit.txt", "EDIT.txt")

	syncfixture.WriteExecTestFile(t, syncRoot, "edit.txt", "content")
	syncfixture.WriteExecTestFile(t, syncRoot, "EDIT.txt", "other content")

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "EDIT.txt",
		OldPath: "edit.txt",
	}

	require.ErrorIs(t, e.validateLocalMovePrecondition(t.Context(), action.Work(), action.OldPath, action.Path), syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.12.4
func TestExecutor_LocalMove_SpellingOnlyRenameLeavesNoTemporarySibling(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "stra\u00dfe.txt", "content")

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "STRASSE.txt",
		OldPath: "stra\u00dfe.txt",
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)

	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, []string{"STRASSE.txt"}, names)
}

func TestExecutor_LocalMove_SourceMissing(t *testing.T) {
	t.Parallel()

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "target.txt",
		OldPath: "nonexistent.txt",
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10, R-2.17.7
//
// OneDrive renamed a file the user edited locally. The rename still
// applies and carries the local bytes; the step keeps the content facts it
// was decided from, so the next pass sees the local edit at the new name and
// uploads it. Refusing the move superseded it on every pass and stranded the
// edit under the old name.
func TestExecutor_LocalMove_LocallyEditedSourceStillMovesAndKeepsTheEditPending(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "old-name.txt", "new content")

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "new-name.txt",
		OldPath: "old-name.txt",
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFile, Hash: "hash-before-the-local-edit"},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.NoFileExists(t, filepath.Join(syncRoot, "old-name.txt"))
	data, err := os.ReadFile(filepath.Join(syncRoot, "new-name.txt")) //nolint:gosec // test reads its own temp tree
	require.NoError(t, err)
	assert.Equal(t, "new content", string(data), "the rename carries the local edit")
	work := action.Work()
	work.Step.Before.Facts.Hash = "hash-before-the-local-edit"
	assert.Equal(t, "hash-before-the-local-edit", work.result(o.Facts, 1).Facts.Hash, "the step must not claim the edit is synced")
}

// Validates: R-2.8.10
//
// A local move never fabricates its destination's parent: planning
// orders it after whatever puts the parent in place, so a missing parent is
// stale truth, not something to create.
func TestExecutor_LocalMove_MissingDestinationParentIsStale(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "a")

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "missing-parent/a.txt",
		OldPath: "a.txt",
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFile},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.FileExists(t, filepath.Join(syncRoot, "a.txt"))
	assert.NoDirExists(t, filepath.Join(syncRoot, "missing-parent"))
}

// Validates: R-2.8.10
func TestExecutor_LocalMove_FolderIdentityChangedReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	oldPath := filepath.Join(syncRoot, "old-folder")
	newPath := filepath.Join(syncRoot, "new-folder")
	require.NoError(t, os.MkdirAll(oldPath, 0o700))
	currentIdentity, err := e.syncTree.IdentityNoFollow("old-folder")
	require.NoError(t, err)

	action := &ActionForTest{
		Type:    syncdomain.ActionLocalMove,
		Path:    "new-folder",
		OldPath: "old-folder",
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFolder, LocalDevice: currentIdentity.Device, LocalInode: currentIdentity.Inode ^ 1, LocalHasIdentity: true},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.Capability)
	assert.DirExists(t, oldPath)
	assert.NoDirExists(t, newPath)
}

func TestExecutor_RemoteMove(t *testing.T) {
	t.Parallel()

	items := readsWithETag()
	items.MoveItemFn = func(_ context.Context, _ driveid.ID, itemID, newParentID, newName string) (*graph.Item, error) {
		assert.Equal(t, "item1", itemID)
		assert.Equal(t, "root", newParentID)
		assert.Equal(t, "renamed.txt", newName)

		return &graph.Item{ID: "item1", ETag: "etag2"}, nil
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
}

// Validates: R-2.8.10
func TestExecutor_RemoteMove_StaleSourcePreflightReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
				ETag:    "etag-current",
			}, nil
		},
		MoveItemFn: func(context.Context, driveid.ID, string, string, string) (*graph.Item, error) {
			require.FailNow(t, "remote move should not run after stale source preflight")
			return nil, assert.AnError
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     "etag-planned",
		},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10
func TestExecutor_RemoteMove_UsesConditionalETagFromPreflight(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
				ETag:    `"etag-current"`,
			}, nil
		},
		MoveItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, newParentID, newName, ifMatch string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			assert.Equal(t, GraphRootID, newParentID)
			assert.Equal(t, "renamed.txt", newName)
			assert.Equal(t, `"etag-current"`, ifMatch)
			return &graph.Item{ID: "item1", ETag: `"etag-next"`}, nil
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, `"etag-next"`, o.Facts.ETag)
}

// Validates: R-2.8.10
func TestExecutor_RemoteMove_ConditionalMismatchReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
				ETag:    `"etag-current"`,
			}, nil
		},
		MoveItemIfMatchFn: func(context.Context, driveid.ID, string, string, string, string) (*graph.Item, error) {
			return nil, graph.ErrPreconditionFailed
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteWrite, o.Capability)
}

func TestExecutor_RemoteMove_UsesPathConvergence(t *testing.T) {
	t.Parallel()

	items := readsWithETag()
	items.MoveItemFn = func(_ context.Context, _ driveid.ID, _, _, _ string) (*graph.Item, error) {
		return &graph.Item{ID: "item1", ETag: "etag2"}, nil
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)
	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	require.Equal(t, []string{"renamed.txt"}, pathConvergence.waitCalls)
}

func TestExecutor_RemoteMove_MountRootUsesMountLocalPathConvergence(t *testing.T) {
	t.Parallel()

	items := readsWithETag()
	items.MoveItemFn = func(_ context.Context, _ driveid.ID, _, _, _ string) (*graph.Item, error) {
		return &graph.Item{ID: "item1", ETag: "etag2"}, nil
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	action := &ActionForTest{
		Folders: map[string]string{"": testMountRootID},
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveid.New("00000000000000ff"),
	}

	e := NewExecution(cfg)

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, []string{"renamed.txt"}, pathConvergence.waitCalls)
}

// ---------------------------------------------------------------------------
// Download tests
// ---------------------------------------------------------------------------

// Validates: R-5.1
func TestExecutor_Download_Success(t *testing.T) {
	t.Parallel()

	execFileContent := execHelloWorldContent

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte(execFileContent))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "greetings.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote: &ThereForTest{
			ItemID: "item1",
			ETag:   "etag1",
			Mtime:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(),
		},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	data, err := localpath.ReadFile(filepath.Join(syncRoot, "greetings.txt"))
	require.NoError(t, err, "file not created")
	assert.Equal(t, execFileContent, string(data))

	// Partial file should not exist.
	assert.NoFileExists(t, filepath.Join(syncRoot, ".onedrive-go.greetings.txt.partial"), ".partial file still exists")
	assert.Equal(t, int64(len(execFileContent)), o.Size)
	assert.True(t, o.SizeKnown)
}

// Validates: R-2.8.10
func TestExecutor_Download_MountRootAllowsGraphDriveRootPath(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:              "item1",
				DriveID:         driveID,
				Name:            "shortcut-sentinel.txt",
				ParentPath:      "Writable Shared Folder",
				ParentPathKnown: true,
				Size:            int64(len(execHelloWorldContent)),
			}, nil
		},
	}
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte(execHelloWorldContent))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, items, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Folders: map[string]string{"": testMountRootID},
		Type:    syncdomain.ActionDownload,
		Path:    "shortcut-sentinel.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			Size:     int64(len(execHelloWorldContent)),
		},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.FileExists(t, filepath.Join(syncRoot, "shortcut-sentinel.txt"))
}

func TestExecutor_Download_APIError(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			return 0, graph.ErrForbidden
		},
	}

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "exec-forbidden.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
}

// Validates: R-5.10.3
func TestExecutor_Download_MissingParentIsStaleAndNotCreated(t *testing.T) {
	t.Parallel()

	var downloads int
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			downloads++
			n, err := w.Write([]byte("data"))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	// The planned parent "A" was renamed away locally after planning.
	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "A/exec-dl.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{Mtime: 1},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())

	// It used to re-create an empty A/ holding the download, splitting the
	// user's renamed folder in two.
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Zero(t, downloads)
	assert.NoDirExists(t, filepath.Join(syncRoot, "A"))
}

// Validates: R-5.10.3
func TestExecutor_Download_ParentSwappedForSymlinkAfterCheckStaysInRoot(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()
	moved := filepath.Join(outside, "moved")
	var syncRoot string
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			// Mid-download, after every check: the parent folder moves out
			// of the sync root and a symlink to it takes its place.
			parent := filepath.Join(syncRoot, "A")
			require.NoError(t, os.Rename(parent, moved))
			require.NoError(t, os.Symlink(moved, parent))

			n, err := w.Write([]byte("data"))
			return int64(n), err
		},
	}

	cfg, root := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	syncRoot = root
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "A"), 0o700))
	e := NewExecution(cfg)

	o := e.ExecuteDownload(t.Context(), (&ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "A/escape.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{Mtime: 1},
	}).Work())

	// Absolute paths followed the swapped symlink, and the download was
	// renamed into place outside the sync root.
	require.Error(t, o.Err)
	assert.NoFileExists(t, filepath.Join(moved, "escape.txt"), "nothing may be published outside the sync root")
}

func TestExecutor_Download_ZeroByte(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, _ io.Writer) (int64, error) {
			return 0, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "exec-empty.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	info, err := os.Stat(filepath.Join(syncRoot, "exec-empty.txt"))
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size(), "expected zero-byte file")
}

// Validates: R-2.8.10
func TestExecutor_Download_TargetAppearsBeforeRenameReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
			}, nil
		},
	}
	var syncRoot string
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("remote content"))
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "appeared.txt"), []byte("local drift"), 0o600))
			return int64(n), err
		},
	}

	cfg, root := newTestExecutorConfig(t, items, dl, &syncfixture.ExecutorMockUploader{})
	syncRoot = root
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "appeared.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote:  &ThereForTest{DriveID: driveID, ItemID: "item1", ItemType: syncdomain.ItemTypeFile},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.Capability)

	data, err := localpath.ReadFile(filepath.Join(syncRoot, "appeared.txt"))
	require.NoError(t, err)
	assert.Equal(t, "local drift", string(data))
	assert.FileExists(t, filepath.Join(syncRoot, ".onedrive-go.appeared.txt.partial"))
}

// ---------------------------------------------------------------------------
// Download hash mismatch tests
// ---------------------------------------------------------------------------

// Validates: R-5.1
func TestExecutor_Download_HashMismatch_Retries(t *testing.T) {
	t.Parallel()

	callCount := 0

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			callCount++
			// First two attempts return wrong content, third returns correct.
			if callCount < 3 {
				n, err := w.Write([]byte("wrong content"))
				return int64(n), err
			}

			n, err := w.Write([]byte(execHelloWorldContent))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	correctHash := execHelloWorldQuickXorHash // QuickXorHash of hello world.
	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "hash-retry.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{Hash: correctHash, Mtime: 1},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, 3, callCount, "expected 3 download calls")
	assert.Equal(t, correctHash, o.Facts.Hash)

	// File should contain correct content.
	data, err := localpath.ReadFile(filepath.Join(syncRoot, "hash-retry.txt"))
	require.NoError(t, err)
	assert.Equal(t, execHelloWorldContent, string(data))
}

// Validates: R-5.8.2
func TestExecutor_Download_DeterministicTransformRecordsRemoteHash(t *testing.T) {
	t.Parallel()

	served := []byte("served bytes")
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write(served)
			return int64(n), err
		},
	}

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	o := e.ExecuteDownload(t.Context(), (&ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "transformed.docx",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{Hash: "reported-hash", Size: int64(len(served)), Mtime: 1},
	}).Work())
	require.NoError(t, o.Err)

	// OneDrive's side keeps the hash it reports, and this side gets that of the
	// bytes, so neither looks changed next pass.
	assert.Equal(t, syncfixture.HashContentQuickXor(t, string(served)), o.Facts.Hash)
}

func TestExecutor_Download_HashMatch_NoRetry(t *testing.T) {
	t.Parallel()

	callCount := 0
	content := execHelloWorldContent

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			callCount++
			n, err := w.Write([]byte(content))
			return int64(n), err
		},
	}

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	correctHash := execHelloWorldQuickXorHash
	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "hash-ok.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{Hash: correctHash, Mtime: 1},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, 1, callCount, "expected 1 download call")
	assert.Equal(t, correctHash, o.Facts.Hash)
}

// ---------------------------------------------------------------------------
// Upload tests
// ---------------------------------------------------------------------------

// Validates: R-5.1
func TestExecutor_Upload_SimpleSuccess(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Equal(t, "root", parentID)
			assert.Equal(t, "exec-small.txt", name)

			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-small.txt", "hello")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, "uploaded1", o.Facts.ID)
}

// The negative size OneDrive reports for some items is unknown: recorded as a
// size, it made the file look edited there as soon as the real one arrived.
//
// Validates: R-2.4.16
func TestExecutor_ASizeOneDriveDoesNotReportIsRecordedAsUnknown(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		RawResponse: true,
		UploadFn: func(context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: syncfixture.HashContentQuickXor(t, "hello"), Size: -1}, nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "odd.bin", "hello")

	uploaded := e.ExecuteUpload(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionUpload, Path: "odd.bin", DriveID: driveid.New(synctest.TestDriveID),
	}).Work())
	require.NoError(t, uploaded.Err)
	assert.True(t, uploaded.Facts.SizeUnknown)
	assert.Zero(t, uploaded.Facts.Size)
}

func TestExecutor_Upload_APIError(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return nil, graph.ErrForbidden
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-small.txt", "hello")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteWrite, o.Capability)
}

func TestExecutor_Upload_UsesPathConvergence(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-small.txt", "hello")

	action := &ActionForTest{
		Folders: map[string]string{"folder": "parent-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	require.Equal(t, []string{"folder"}, pathConvergence.waitCalls, "the parent path goes through the convergence boundary")
}

func TestExecutor_Upload_CreateByParentWaitsForParentVisibilityBeforeUpload(t *testing.T) {
	t.Parallel()

	pathConvergence := &executorPathConvergenceStub{}
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Equal(t, "parent-id", parentID)
			assert.Equal(t, "exec-small.txt", name)
			assert.Equal(t, []string{"folder"}, pathConvergence.waitCalls)
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-small.txt", "hello")

	action := &ActionForTest{
		Folders: map[string]string{"folder": "parent-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	require.Equal(t, []string{"folder"}, pathConvergence.waitCalls)
}

// Validates: R-2.8.10, R-2.16.2
func TestExecutor_Upload_CreateByParentWaitsBeforeParentPrecondition(t *testing.T) {
	t.Parallel()

	parentWaited := false
	getItemCalls := 0
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
			require.Equal(t, driveid.New(synctest.TestDriveID), driveID)
			require.Equal(t, "parent-id", itemID)
			getItemCalls++
			if !parentWaited {
				return nil, graph.ErrNotFound
			}
			return &graph.Item{ID: "parent-id", DriveID: driveID, IsFolder: true}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{
		waitFn: func(remotePath string) {
			if remotePath == "folder" {
				parentWaited = true
			}
		},
	}
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.True(t, parentWaited, "parent path convergence should run before parent preflight and upload")
			assert.Equal(t, "parent-id", parentID)
			assert.Equal(t, "exec-small.txt", name)
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-small.txt", "hello")

	action := &ActionForTest{
		Folders: map[string]string{"folder": "parent-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, 1, getItemCalls)
	assert.Equal(t, []string{"folder"}, pathConvergence.waitCalls, "the parent is probed; the uploaded file is not")
}

// Validates: R-2.8.7, R-2.8.10
func TestExecutor_Upload_CreateByParentMissingAfterVisibilityWaitReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
			require.Equal(t, driveid.New(synctest.TestDriveID), driveID)
			require.Equal(t, "parent-id", itemID)
			return nil, graph.ErrNotFound
		},
	}
	pathConvergence := &executorPathConvergenceStub{waitErr: driveops.ErrPathNotVisible}
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			require.FailNow(t, "upload should not start when parent preflight proves stale work")
			return nil, assert.AnError
		},
	}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, items, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-small.txt", "hello")

	action := &ActionForTest{
		Folders: map[string]string{"folder": "parent-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
	assert.Equal(t, []string{"folder"}, pathConvergence.waitCalls)
}

// Validates: R-2.8.7, R-2.8.10
func TestExecutor_CreateRemoteFolder_ParentGoneAfterTheVisibilityWaitIsAParentGoneFact(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return nil, graph.ErrNotFound
		},
		CreateFolderFn: func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
			require.FailNow(t, "a folder is not created in a parent that is gone")
			return nil, assert.AnError
		},
	}
	pathConvergence := &executorPathConvergenceStub{waitErr: driveops.ErrPathNotVisible}
	cfg, _ := newTestExecutorConfigWithPathConvergence(t, items,
		&syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{}, pathConvergence)
	e := NewExecution(cfg)

	o := e.ExecuteFolderCreate(t.Context(), (&ActionForTest{
		Folders:    map[string]string{"folder": "parent-id"},
		Type:       syncdomain.ActionFolderCreate,
		CreateSide: syncdomain.CreateRemote,
		Path:       "folder/new",
		DriveID:    driveid.New(synctest.TestDriveID),
	}).Work())

	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
}

// Validates: R-2.8.10
//
// An upload's response carries its item, and sync reads no file by path
// afterwards, so the uploaded path is not probed for visibility: a probe
// that fails must not be able to touch the outcome, and the request is not
// spent.
func TestExecutor_Upload_DoesNotProbeItsOwnPathAfterTheUpload(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{waitErr: errors.New("metadata probe failed")}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-small.txt", "hello")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "exec-small.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Empty(t, pathConvergence.waitCalls, "a top-level upload makes no visibility probe at all")
}

func TestExecutor_Upload_CrossDriveParentUsesTargetScopedPathConvergence(t *testing.T) {
	t.Parallel()

	const sharedParent = "shared-parent-id"

	var capturedDriveID driveid.ID

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, driveID driveid.ID, parentID, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			capturedDriveID = driveID
			assert.Equal(t, "parent-id", parentID)
			return &graph.Item{ID: "uploaded1", ETag: "etag1", QuickXorHash: "abc"}, nil
		},
	}
	pathConvergence := &executorPathConvergenceStub{}

	cfg, syncRoot := newTestExecutorConfigWithPathConvergence(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul, pathConvergence)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-small.txt", "hello")

	action := &ActionForTest{
		Folders: map[string]string{"": sharedParent, "folder": "parent-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-small.txt",
		DriveID: driveid.New("00000000000000ff"),
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, driveid.New("00000000000000ff"), capturedDriveID)
	assert.Equal(t, []string{"folder"}, pathConvergence.waitCalls, "the parent is probed by its mount-relative path")
}

func TestExecutor_Upload_ParentFromSyncedState(t *testing.T) {
	t.Parallel()

	var capturedParentID string

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			capturedParentID = parentID
			return &graph.Item{ID: "uploaded3", ETag: "e3"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-existing-dir/exec-doc.txt", "content")

	action := &ActionForTest{
		Folders: map[string]string{"exec-existing-dir": "synced-folder-id"},
		Type:    syncdomain.ActionUpload,
		Path:    "exec-existing-dir/exec-doc.txt",
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, "synced-folder-id", capturedParentID)
}

// readsWithETag is OneDrive with a file under every ID asked for.
func readsWithETag() *syncfixture.ExecutorMockItemClient {
	return &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
			item := syncfixture.DefaultMockGetItem(driveID, itemID)
			item.ETag = "e1"

			return item, nil
		},
	}
}

func TestExecutor_Upload_KnownItemUsesItemOverwrite(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			require.FailNow(t, "parent-path upload should not be used when item ID is known")
			return nil, errors.New("unexpected Upload call")
		},
		UploadToItemFn: func(_ context.Context, _ driveid.ID, itemID, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Equal(t, "known-item-id", itemID)

			return &graph.Item{
				ID:           "known-item-id",
				ParentID:     "parent-from-item",
				ETag:         "etag-overwrite",
				QuickXorHash: "overwrite-hash",
			}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, readsWithETag(), &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "known.txt", "known content")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "known.txt",
		ItemID:  "known-item-id",
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   &HereForTest{},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, "known-item-id", o.Facts.ID)
}

// Sent without a condition, a change on OneDrive would also hit what another
// device writes meanwhile. No answer on record leaves the eTag out, so the
// step is tried again later. A folder's move is never held to an eTag: what
// happens beneath the folder changes it.
//
// Validates: R-5.6.2, R-2.8.10
func TestExecutor_AnItemReadWithoutAnETagIsNotChangedOnOneDrive(t *testing.T) {
	t.Parallel()

	const path = "exists.txt"
	for _, tt := range []struct {
		name   string
		action ActionForTest
		run    func(*Executor, context.Context, *StepWork) Outcome
		folder bool
		goes   bool
	}{
		{name: "overwrite", run: (*Executor).ExecuteUpload, action: ActionForTest{Type: syncdomain.ActionUpload, Path: path}},
		{name: "file delete", run: (*Executor).ExecuteRemoteDelete, action: ActionForTest{Type: syncdomain.ActionRemoteDelete, Path: path}},
		{name: "folder delete", run: (*Executor).ExecuteRemoteDelete, action: ActionForTest{Type: syncdomain.ActionRemoteDelete, Path: path}, folder: true},
		{name: "file move", run: (*Executor).ExecuteMove, action: ActionForTest{Type: syncdomain.ActionRemoteMove, Path: "moved.txt", OldPath: path}},
		{
			name: "folder move", run: (*Executor).ExecuteMove, folder: true, goes: true,
			action: ActionForTest{Type: syncdomain.ActionRemoteMove, Path: "moved.txt", OldPath: path},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			changes := 0
			driveID := driveid.New(synctest.TestDriveID)
			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
					return &graph.Item{ID: itemID, Name: path, ParentPathKnown: true, IsFolder: tt.folder}, nil
				},
				ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
				DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
					changes++
					return nil
				},
				MoveItemIfMatchFn: func(context.Context, driveid.ID, string, string, string, string) (*graph.Item, error) {
					changes++
					return &graph.Item{ID: "item-existing", ETag: "e2"}, nil
				},
			}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{
				UploadToItemFn: func(context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc) (*graph.Item, error) {
					changes++
					return &graph.Item{ID: "item-existing", ETag: "e2"}, nil
				},
			})
			e, action := NewExecution(cfg), tt.action
			action.ItemID, action.DriveID = "item-existing", driveID
			itemType := syncdomain.ItemTypeFile
			if tt.folder {
				itemType = syncdomain.ItemTypeFolder
			}
			action.Remote = &ThereForTest{DriveID: driveID, ItemID: "item-existing", ItemType: itemType}

			if action.Type == syncdomain.ActionUpload {
				syncfixture.WriteExecTestFile(t, syncRoot, path, "overwrite")
			}

			o := tt.run(e, t.Context(), action.Work())

			if tt.goes {
				require.NoError(t, o.Err)
				assert.Equal(t, 1, changes)

				return
			}
			require.ErrorContains(t, o.Err, "has no eTag")
			require.NotErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged, "tried again later, not decided again at once")
			assert.Zero(t, changes)
		})
	}
}

func TestExecutor_Upload_ZeroDriveIDIsFilled(t *testing.T) {
	t.Parallel()

	var capturedDriveID driveid.ID

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, driveID driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			capturedDriveID = driveID
			return &graph.Item{ID: "up1"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-new-file.txt", "data")

	// New local item has zero DriveID until execution binds the mounted drive.
	action := &ActionForTest{
		Type: syncdomain.ActionUpload,
		Path: "exec-new-file.txt",
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	// Executor should have filled driveID from its own context.
	assert.Equal(t, driveid.New(synctest.TestDriveID), capturedDriveID)
}

// Validates: R-5.1
func TestExecutor_Upload_LargeFileSuccess(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _ string, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "chunked1", ETag: "ce1", QuickXorHash: "hash1"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	// Create a file > 4 MiB to exercise Upload for large files.
	bigContent := strings.Repeat("x", 5*1024*1024) // 5 MiB
	syncfixture.WriteExecTestFile(t, syncRoot, "exec-big-file.bin", bigContent)

	action := &ActionForTest{
		Type: syncdomain.ActionUpload,
		Path: "exec-big-file.bin",
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, "chunked1", o.Facts.ID)
}

// Validates: R-2.8.10
func TestExecutor_Upload_SourceHashChangedBeforeTransferReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc) (*graph.Item, error) {
			require.FailNow(t, "upload should not start after local source precondition changes")
			return nil, assert.AnError
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "changed-before-upload.txt", "local drift")

	action := &ActionForTest{
		Type: syncdomain.ActionUpload,
		Path: "changed-before-upload.txt",
		Local: &HereForTest{
			ItemType: syncdomain.ItemTypeFile,
			Hash:     execHelloWorldQuickXorHash,
		},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalRead, o.Capability)
}

// Validates: R-2.8.10, R-2.2.4
//
// A file edited while it is sent, whose size and modification time are what
// they were, shows it in its change time alone: the content was hashed before
// the edit, and what is sent is read after it.
func TestExecutor_Upload_AnEditWhileItIsSentShowsInTheChangeTimeAlone(t *testing.T) {
	t.Parallel()

	var path string
	var before os.FileInfo
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			for { // the filesystem's clock may not have moved since the file was written
				require.NoError(t, os.WriteFile(path, []byte("edited\n"), 0o600))
				require.NoError(t, os.Chtimes(path, before.ModTime(), before.ModTime()))
				now, err := os.Stat(path)
				require.NoError(t, err)
				if syncdomain.FileChangeTime(now) != syncdomain.FileChangeTime(before) {
					break
				}
			}
			if _, err := content.ReadAt(make([]byte, size), 0); err != nil {
				return nil, fmt.Errorf("reading the source: %w", err)
			}

			return &graph.Item{ID: "sent"}, nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	path = syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "first!\n")
	before, err := os.Stat(path)
	require.NoError(t, err)
	if syncdomain.FileChangeTime(before) == 0 {
		t.Skip("this platform tells no change time")
	}

	o := NewExecution(cfg).ExecuteUpload(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionUpload, Path: "a.txt", DriveID: driveid.New(synctest.TestDriveID),
		Local: &HereForTest{
			ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.HashContentQuickXor(t, "first!\n"),
			Size: before.Size(), Mtime: before.ModTime().UnixNano(), LocalCtime: syncdomain.FileChangeTime(before),
		},
	}).Work())

	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.ErrorContains(t, o.Err, "changed since it was observed")
}

// Validates: R-2.4.6, R-2.8.10
func TestExecutor_Upload_SymlinkAliasSourceUsesFollowedTargetPrecondition(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, name string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Equal(t, "alias.txt", name)
			assert.Equal(t, int64(len(execHelloWorldContent)), size)
			buf := make([]byte, size)
			_, err := content.ReadAt(buf, 0)
			require.NoError(t, err)
			assert.Equal(t, execHelloWorldContent, string(buf))
			return &graph.Item{ID: "uploaded-alias", ETag: "etag1", QuickXorHash: execHelloWorldQuickXorHash}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	targetPath := syncfixture.WriteExecTestFile(t, syncRoot, "target.txt", execHelloWorldContent)
	aliasPath := filepath.Join(syncRoot, "alias.txt")
	if err := os.Symlink(targetPath, aliasPath); err != nil {
		t.Skipf("symlink not available on this filesystem: %v", err)
	}
	info, err := os.Stat(aliasPath)
	require.NoError(t, err)
	identity, identityOK := synctree.IdentityFromFileInfo(info)
	require.True(t, identityOK)

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "alias.txt",
		DriveID: driveid.New(synctest.TestDriveID),
		Local: &HereForTest{
			ItemType:         syncdomain.ItemTypeFile,
			Hash:             execHelloWorldQuickXorHash,
			Size:             info.Size(),
			Mtime:            info.ModTime().UnixNano(),
			LocalDevice:      identity.Device,
			LocalInode:       identity.Inode,
			LocalHasIdentity: true,
		},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
}

// ---------------------------------------------------------------------------
// Local delete tests
// ---------------------------------------------------------------------------

// Validates: R-6.2.4, R-6.4.1
func TestExecutor_LocalDelete_HashMatch(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	absPath := syncfixture.WriteExecTestFile(t, syncRoot, "exec-delete-me.txt", "content")

	hash, err := driveops.ComputeQuickXorHashContext(t.Context(), absPath)
	require.NoError(t, err)

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-delete-me.txt",
		ItemID: "item1",
		Local:  &HereForTest{Hash: hash},
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.NoError(t, o.Err)

	_, statErr := os.Stat(absPath)
	assert.True(t, os.IsNotExist(statErr), "file should have been deleted")
}

// Validates: R-2.17.2, R-6.2.4, R-6.4.9
//
// What the user put at the name since the look is newer than the delete, also
// with the content of the file that was there.
func TestExecutor_LocalDelete_AnEqualFilePutThereSinceIsKept(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	absPath := syncfixture.WriteExecTestFile(t, syncRoot, "report.txt", "content")
	hash, err := driveops.ComputeQuickXorHashContext(t.Context(), absPath)
	require.NoError(t, err)
	looked, err := e.syncTree.IdentityNoFollow("report.txt")
	require.NoError(t, err)
	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "report.txt",
		ItemID: "item1",
		Local:  &HereForTest{Hash: hash, LocalDevice: looked.Device, LocalInode: looked.Inode, LocalBirthTime: looked.BirthTime, LocalHasIdentity: true},
	}
	require.NoError(t, os.Rename(syncfixture.WriteExecTestFile(t, syncRoot, "copy.txt", "content"), absPath))

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.FileExists(t, absPath)
}

// Validates: R-6.2.4, R-6.4.1, R-2.8.10
func TestExecutor_LocalDelete_HashMismatch_ReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	uploadCalled := false
	uploader := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			uploadCalled = true
			assert.Equal(t, GraphRootID, parentID)
			assert.Equal(t, "exec-modified.txt", name)
			return &graph.Item{ID: "uploaded-item", ETag: "etag1", QuickXorHash: "remote-hash"}, nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, uploader)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-modified.txt", "new content")

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-modified.txt",
		ItemID: "item1",
		Local:  &HereForTest{Hash: "old-hash-that-wont-match"},
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.Capability)

	contents, err := localpath.ReadFile(filepath.Join(syncRoot, "exec-modified.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new content", string(contents), "local file should remain in place")

	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.NotContains(t, entry.Name(), ".conflict-", "edit-delete recreate upload should not create a conflict copy")
	}
	assert.False(t, uploadCalled, "executor should not invent upload intent for stale local delete")
}

// Validates: R-6.2.4, R-6.4.1
func TestExecutor_LocalDelete_HashMismatch_DoesNotCreateConflictCopy(t *testing.T) {
	t.Parallel()

	uploadCalled := false
	uploader := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, parentID, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			uploadCalled = true
			assert.Equal(t, GraphRootID, parentID)
			assert.Equal(t, "exec-modified.txt", name)
			return &graph.Item{ID: "uploaded-item", ETag: "etag1", QuickXorHash: "remote-hash"}, nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, uploader)
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-modified.txt", "new content")
	syncfixture.WriteExecTestFile(t, syncRoot, "exec-modified.conflict-20260115-120000.txt", "existing conflict")

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-modified.txt",
		ItemID: "item1",
		Local:  &HereForTest{Hash: "old-hash-that-wont-match"},
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)

	currentData, err := localpath.ReadFile(filepath.Join(syncRoot, "exec-modified.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new content", string(currentData))

	existingData, err := localpath.ReadFile(filepath.Join(syncRoot, "exec-modified.conflict-20260115-120000.txt"))
	require.NoError(t, err)
	assert.Equal(t, "existing conflict", string(existingData))

	_, statErr := os.Stat(filepath.Join(syncRoot, "exec-modified.conflict-20260115-120000-2.txt"))
	assert.True(t, os.IsNotExist(statErr), "stale local delete should not create a suffixed conflict copy")
	assert.False(t, uploadCalled, "executor should not invent upload intent for stale local delete")
}

// Validates: R-2.8.10
func TestExecutor_LocalDelete_AlreadyGone(t *testing.T) {
	t.Parallel()

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-already-gone.txt",
		ItemID: "item1",
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.Capability)
}

func TestExecutor_LocalDelete_FolderEmpty(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "exec-empty-dir"), 0o700))

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-empty-dir",
		ItemID: "item1",
		Local:  &HereForTest{ItemType: syncdomain.ItemTypeFolder},
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.NoError(t, o.Err)

	_, statErr := os.Stat(filepath.Join(syncRoot, "exec-empty-dir"))
	assert.True(t, os.IsNotExist(statErr), "directory should have been removed")
}

// Validates: R-2.8.10
func TestExecutor_LocalDelete_FolderIdentityChangedReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	dirPath := filepath.Join(syncRoot, "exec-folder-recreated")
	require.NoError(t, os.MkdirAll(dirPath, 0o700))
	currentIdentity, err := e.syncTree.IdentityNoFollow("exec-folder-recreated")
	require.NoError(t, err)

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-folder-recreated",
		ItemID: "item1",
		Local:  &HereForTest{ItemType: syncdomain.ItemTypeFolder, LocalDevice: currentIdentity.Device, LocalInode: currentIdentity.Inode ^ 1, LocalHasIdentity: true},
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.Capability)
	assert.DirExists(t, dirPath)
}

func TestExecutor_LocalDelete_FolderNotEmpty(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-non-empty-dir/child.txt", "data")

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "exec-non-empty-dir",
		ItemID: "item1",
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
}

// Validates: R-2.8.10, R-6.2.4
func TestExecutor_LocalDelete_SymlinkedAncestorReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	outside := t.TempDir()
	outsideFile := syncfixture.WriteExecTestFile(t, outside, "target/file.txt", "outside data")
	aliasPath := filepath.Join(syncRoot, "alias")
	if err := os.Symlink(filepath.Join(outside, "target"), aliasPath); err != nil {
		t.Skipf("symlink not available on this filesystem: %v", err)
	}

	action := &ActionForTest{
		Type:   syncdomain.ActionLocalDelete,
		Path:   "alias/file.txt",
		ItemID: "item1",
	}

	o := e.ExecuteLocalDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Contains(t, o.Err.Error(), "won't delete alias/file.txt: alias is a symbolic link")
	assert.FileExists(t, outsideFile)
	assert.FileExists(t, filepath.Join(syncRoot, "alias", "file.txt"))
}

// ---------------------------------------------------------------------------
// Remote delete tests
// ---------------------------------------------------------------------------

func TestExecutor_RemoteDelete_Success(t *testing.T) {
	t.Parallel()

	items := readsWithETag()
	items.DeleteItemFn = func(_ context.Context, _ driveid.ID, itemID string) error {
		assert.Equal(t, "item1", itemID, "unexpected itemID")

		return nil
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    "exec-remote-file.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteRemoteDelete(t.Context(), action.Work())
	require.NoError(t, o.Err)
}

// Validates: R-2.8.10
func TestExecutor_RemoteDelete_UsesConditionalETagFromPreflight(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
				ETag:    `"etag-current"`,
			}, nil
		},
		DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, ifMatch string) error {
			assert.Equal(t, "item1", itemID)
			assert.Equal(t, `"etag-current"`, ifMatch)
			return nil
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    "exec-remote-file.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteRemoteDelete(t.Context(), action.Work())
	require.NoError(t, o.Err)
}

// Validates: R-2.8.10
func TestExecutor_RemoteDelete_ConditionalMismatchReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveID,
				ETag:    `"etag-current"`,
			}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			return graph.ErrPreconditionFailed
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    "exec-remote-file.txt",
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteRemoteDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteWrite, o.Capability)
}

// Validates: R-2.8.10, R-6.2.4
func TestExecutor_RemoteDelete_WrongDrivePreflightReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	plannedDriveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:      "item1",
				DriveID: driveid.New("other-drive"),
				ETag:    `"etag-current"`,
			}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			require.FailNow(t, "remote delete should not run after wrong-drive preflight")
			return assert.AnError
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    "exec-remote-file.txt",
		ItemID:  "item1",
		DriveID: plannedDriveID,
		Remote: &ThereForTest{
			DriveID:  plannedDriveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteRemoteDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
}

// A folder that became a notebook since the look is one sync leaves alone, though
// it can hold items as a folder can.
//
// Validates: R-2.4.16, R-2.8.10
func TestExecutor_RemoteDelete_AFolderThatBecameANotebookStays(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return &graph.Item{ID: "item1", DriveID: driveID, Name: "Notes", IsPackage: true, ETag: `"etag-current"`}, nil
		},
		ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			require.FailNow(t, "a notebook is never deleted")
			return assert.AnError
		},
	}
	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	action := &ActionForTest{
		Type: syncdomain.ActionRemoteDelete, Path: "Notes", ItemID: "item1", DriveID: driveID,
		Remote: &ThereForTest{DriveID: driveID, ItemID: "item1", ItemType: syncdomain.ItemTypeFolder},
	}

	o := NewExecution(cfg).ExecuteRemoteDelete(t.Context(), action.Work())

	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10, R-6.2.4
func TestExecutor_RemoteDelete_StalePathPreflightReturnsStalePrecondition(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			assert.Equal(t, "item1", itemID)
			return &graph.Item{
				ID:              "item1",
				DriveID:         driveID,
				Name:            "file.txt",
				ParentID:        "moved-id",
				ParentPath:      "Moved",
				ParentPathKnown: true,
				ETag:            `"etag-current"`,
			}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			require.FailNow(t, "remote delete should not run after stale-path preflight")
			return assert.AnError
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteDelete,
		Path:    "Docs/file.txt",
		Folders: map[string]string{"Docs": "docs-id"},
		ItemID:  "item1",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID:  driveID,
			ItemID:   "item1",
			ItemType: syncdomain.ItemTypeFile,
			ETag:     `"etag-current"`,
		},
	}

	o := e.ExecuteRemoteDelete(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteRead, o.Capability)
}

// Validates: R-2.8.10
func TestExecutor_RemoteDelete_ErrorHandling(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		path                  string
		itemID                string
		deleteErr             error
		wantOK                bool
		wantErrIs             error
		wantFailureCapability syncdomain.PermissionCapability
	}{
		{
			name:                  "404AfterPreflightIsSuperseded",
			path:                  "exec-already-deleted.txt",
			itemID:                "item2",
			deleteErr:             graph.ErrNotFound,
			wantErrIs:             syncdomain.ErrActionPreconditionChanged,
			wantFailureCapability: syncdomain.PermissionCapabilityRemoteWrite,
		},
		{
			name:                  "403Skip",
			path:                  "exec-forbidden-del.txt",
			itemID:                "item3",
			deleteErr:             graph.ErrForbidden,
			wantErrIs:             graph.ErrForbidden,
			wantFailureCapability: syncdomain.PermissionCapabilityRemoteWrite,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			items := readsWithETag()
			items.DeleteItemFn = func(_ context.Context, _ driveid.ID, _ string) error {
				return tt.deleteErr
			}

			cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			e := NewExecution(cfg)

			action := &ActionForTest{
				Type:    syncdomain.ActionRemoteDelete,
				Path:    tt.path,
				ItemID:  tt.itemID,
				DriveID: driveid.New(synctest.TestDriveID),
			}

			o := e.ExecuteRemoteDelete(t.Context(), action.Work())
			if tt.wantOK {
				require.NoError(t, o.Err)
				return
			}

			require.Error(t, o.Err)
			if tt.wantErrIs != nil {
				require.ErrorIs(t, o.Err, tt.wantErrIs)
			}
			assert.Equal(t, tt.wantFailureCapability, o.Capability)
		})
	}
}

// ---------------------------------------------------------------------------
// Conflict tests
// ---------------------------------------------------------------------------

func TestExecutor_Conflict_EditDelete_RecreatesRemoteFromLocal(t *testing.T) {
	t.Parallel()

	var uploadCalled bool
	var uploadToItemCalled bool

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _ string, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			uploadCalled = true

			return &graph.Item{
				ID:   "new-item",
				Name: name,
				ETag: "etag-new",
			}, nil
		},
		UploadToItemFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			uploadToItemCalled = true
			return nil, errors.New("unexpected UploadToItem call")
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	// Local file exists with modified content (edit-delete: local modified,
	// remote deleted).
	syncfixture.WriteExecTestFile(t, syncRoot, "folder/exec-ed-file.txt", "locally modified data")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "folder/exec-ed-file.txt",
		Folders: map[string]string{"folder": "parent-folder"},
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   &HereForTest{ItemType: syncdomain.ItemTypeFile},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.True(t, uploadCalled, "expected edit-delete handling to recreate the remote file")
	assert.False(t, uploadToItemCalled, "edit-delete handling should not overwrite a deleted item ID")
	assert.Equal(t, "new-item", o.Facts.ID)

	// Local file should still exist with original content (not modified by upload).
	data, err := localpath.ReadFile(filepath.Join(syncRoot, "folder", "exec-ed-file.txt"))
	require.NoError(t, err)
	assert.Equal(t, "locally modified data", string(data))
}

// Validates: R-2.8.10
//
// A folder OneDrive does not have cannot receive anything: the step asks
// OneDrive to make nothing, and the next pass plans it again.
func TestExecutor_AStepIntoAFolderOneDriveDoesNotHaveIsStale(t *testing.T) {
	t.Parallel()

	live := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, DriveID: driveID, Name: "a.txt"}, nil
		},
	}
	for _, action := range []*ActionForTest{
		{Type: syncdomain.ActionUpload, Path: "unknown/a.txt"},
		{Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateRemote, Path: "unknown/a"},
		{Type: syncdomain.ActionRemoteMove, OldPath: "a.txt", Path: "unknown/a.txt", ItemID: "a"},
	} {
		cfg, syncRoot := newTestExecutorConfig(t, live, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
		syncfixture.WriteExecTestFile(t, syncRoot, "unknown/a.txt", "content")

		o := dispatchStep(t.Context(), NewExecution(cfg), action.Work())

		require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged, action.Type.String())
	}
}

// ---------------------------------------------------------------------------
// Conflict copy names
// ---------------------------------------------------------------------------

func TestConflictStemExt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		wantStem string
		wantExt  string
	}{
		{"normal", "exec-file.txt", "exec-file", ".txt"},
		{"dotfile", ".bashrc", ".bashrc", ""},
		{"multi-dot", "archive.tar.gz", "archive.tar", ".gz"},
		{"no-ext", "Makefile", "Makefile", ""},
		{"hidden-multi-dot", ".config.toml", ".config", ".toml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stem, ext := syncdomain.ConflictStemExt(tt.input)
			assert.Equal(t, tt.wantStem, stem, "stem mismatch for %q", tt.input)
			assert.Equal(t, tt.wantExt, ext, "ext mismatch for %q", tt.input)
		})
	}
}

func TestExecutor_RemoteMove_Error(t *testing.T) {
	t.Parallel()

	items := readsWithETag()
	items.MoveItemFn = func(_ context.Context, _ driveid.ID, _, _, _ string) (*graph.Item, error) {
		return nil, graph.ErrForbidden
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "renamed.txt",
		OldPath: "original.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)

	require.ErrorIs(t, o.Err, graph.ErrForbidden)
	assert.Equal(t, syncdomain.PermissionCapabilityRemoteWrite, o.Capability)
}

func TestInferFailureCapabilityFromError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		err              error
		localCapability  syncdomain.PermissionCapability
		remoteCapability syncdomain.PermissionCapability
		want             syncdomain.PermissionCapability
	}{
		{
			name:             "wrapped local permission",
			err:              fmt.Errorf("opening local file: %w", os.ErrPermission),
			localCapability:  syncdomain.PermissionCapabilityLocalRead,
			remoteCapability: syncdomain.PermissionCapabilityRemoteWrite,
			want:             syncdomain.PermissionCapabilityLocalRead,
		},
		{
			name:             "wrapped remote forbidden",
			err:              fmt.Errorf("uploading remote file: %w", graph.ErrForbidden),
			localCapability:  syncdomain.PermissionCapabilityLocalRead,
			remoteCapability: syncdomain.PermissionCapabilityRemoteWrite,
			want:             syncdomain.PermissionCapabilityRemoteWrite,
		},
		{
			name:             "non permission error",
			err:              errors.New("something else"),
			localCapability:  syncdomain.PermissionCapabilityLocalRead,
			remoteCapability: syncdomain.PermissionCapabilityRemoteWrite,
			want:             syncdomain.PermissionCapabilityUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := inferFailureCapabilityFromError(tt.err, tt.localCapability, tt.remoteCapability)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Fix 12: Test large-file upload delegates to Uploader with correct size.
func TestExecutor_Upload_LargeFileSizePassedToUploader(t *testing.T) {
	t.Parallel()

	var capturedSize int64

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			capturedSize = size
			return &graph.Item{ID: "multi-chunk1", ETag: "mc1", QuickXorHash: "h1"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	// 25 MiB file — Uploader receives the exact size.
	expectedSize := int64(25 * 1024 * 1024)
	bigContent := strings.Repeat("x", int(expectedSize))
	syncfixture.WriteExecTestFile(t, syncRoot, "exec-multi-chunk.bin", bigContent)

	action := &ActionForTest{
		Type: syncdomain.ActionUpload,
		Path: "exec-multi-chunk.bin",
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	assert.Equal(t, expectedSize, capturedSize)
}

// ---------------------------------------------------------------------------
// ItemType propagation tests (Fixes 3, 4, 5)
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Partial file cleaned on download error after write
// ---------------------------------------------------------------------------

// TestExecutor_Download_PartialFileCleanedOnMidStreamError verifies that when a
// download fails mid-stream after writing some bytes, the .partial file is
// removed. Existing tests cover the API error (no bytes written) and success
// paths, but not the "partial write succeeded, then network error" variant.
func TestExecutor_Download_PartialFileCleanedOnMidStreamError(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			// Write some bytes first (partial content written to disk).
			n, writeErr := w.Write([]byte("partial data"))
			if writeErr != nil {
				return int64(n), writeErr
			}

			// Fail mid-stream — simulates network error after partial write.
			return int64(n), errors.New("connection reset after partial write")
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionDownload,
		Path:    "partial-cleanup.txt",
		ItemID:  "item-partial",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{},
	}

	o := e.ExecuteDownload(t.Context(), action.Work())
	require.Error(t, o.Err)

	// The .partial file must not remain on disk after the error.
	partialPath := filepath.Join(syncRoot, ".onedrive-go.partial-cleanup.txt.partial")
	_, statErr := os.Stat(partialPath)
	assert.True(t, os.IsNotExist(statErr), ".partial file should be cleaned up on download error, but it still exists")

	// The final file should also not exist.
	_, statErr2 := os.Stat(filepath.Join(syncRoot, "partial-cleanup.txt"))
	assert.True(t, os.IsNotExist(statErr2), "final file should not exist after failed download")
}

// ---------------------------------------------------------------------------
// Executor propagates file mtime to Uploader
// ---------------------------------------------------------------------------

// TestExecutor_Upload_MtimePassedToUploader verifies that ExecuteUpload reads
// the local file's modification time and passes it to the Uploader.Upload call.
func TestExecutor_Upload_MtimePassedToUploader(t *testing.T) {
	t.Parallel()

	var capturedMtime time.Time

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, mtime time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			capturedMtime = mtime

			return &graph.Item{ID: "up-mtime", ETag: "e1"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)

	// Write a file and set a specific mtime.
	syncfixture.WriteExecTestFile(t, syncRoot, "mtime-test.txt", "mtime content")

	targetMtime := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)
	absPath := filepath.Join(syncRoot, "mtime-test.txt")

	require.NoError(t, os.Chtimes(absPath, targetMtime, targetMtime))

	action := &ActionForTest{
		Type: syncdomain.ActionUpload,
		Path: "mtime-test.txt",
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)

	// Verify the uploader received the file's mtime.
	assert.True(t, capturedMtime.Equal(targetMtime), "uploader received mtime %v, want %v", capturedMtime, targetMtime)

	// Verify the outcome also records the mtime.
}

// Validates: R-6.4.8
func TestCreateLocalFolder_TraversalBlocked(t *testing.T) {
	t.Parallel()

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "../escape",
		CreateSide: syncdomain.CreateLocal,
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.ErrorIs(t, o.Err, errPathEscapesSyncRoot)
}

// ---------------------------------------------------------------------------
// Upload freshness check tests
// ---------------------------------------------------------------------------

func TestExecutor_Upload_ETagMismatch(t *testing.T) {
	t.Parallel()

	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.Item, error) {
			// Remote has a different eTag — someone else edited the file.
			return &graph.Item{ID: "item1", ETag: "etag-remote-changed"}, nil
		},
	}

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			require.FailNow(t, "upload should not be called when eTag mismatches")
			return nil, errors.New("unexpected upload call")
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)

	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "conflict.txt", "local content")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "conflict.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{ItemID: "item1", ETag: "etag-synced"},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Contains(t, o.Err.Error(), "upload overwrite remote item item1 changed since planning")
}

func TestExecutor_Upload_AlwaysChecksFreshnessWhenSyncedETagKnown(t *testing.T) {
	t.Parallel()

	getItemCalls := 0
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.Item, error) {
			getItemCalls++
			return &graph.Item{ID: "item1", ETag: "etag-synced"}, nil
		},
	}

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "item1", ETag: "etag1", QuickXorHash: "qxh"}, nil
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)

	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "normal.txt", "content")

	action := &ActionForTest{
		Type:    syncdomain.ActionUpload,
		Path:    "normal.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &ThereForTest{ItemID: "item1", ETag: "etag-synced"},
	}

	o := e.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, 1, getItemCalls, "expected one freshness probe before upload")
}

// Validates: R-2.17.1
func TestExecutor_CreateLocalFolder_RecordsFilesystemIdentity(t *testing.T) {
	t.Parallel()

	cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:       syncdomain.ActionFolderCreate,
		Path:       "deep/er",
		CreateSide: syncdomain.CreateLocal,
		ItemID:     "item-er",
		DriveID:    driveid.New(synctest.TestDriveID),
		Remote:     &ThereForTest{ItemID: "item-er", ItemType: syncdomain.ItemTypeFolder},
	}

	o := e.ExecuteFolderCreate(t.Context(), action.Work())
	require.NoError(t, o.Err)

	identity, err := e.syncTree.IdentityNoFollow("deep/er")
	require.NoError(t, err)
	assert.True(t, o.Facts.HasIdentity, "folder synced states need identity so a later local rename pairs as one move")
	assert.Equal(t, identity.Device, o.Facts.Identity.Device)
	assert.Equal(t, identity.Inode, o.Facts.Identity.Inode)
}

// Validates: R-2.8.10, R-2.17.1
func TestExecutor_RemoteMove_FolderETagChurnFromChildrenDoesNotSupersede(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	var sentIfMatch string
	items := &syncfixture.ExecutorMockItemClient{
		// The folder's eTag moved on when children were uploaded into it
		// after its synced-state/remote row was recorded.
		GetItemFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.Item, error) {
			return &graph.Item{ID: "item-dir", DriveID: driveID, IsFolder: true, ETag: `"etag-after-children"`}, nil
		},
		MoveItemIfMatchFn: func(_ context.Context, _ driveid.ID, _, _, _, ifMatch string) (*graph.Item, error) {
			sentIfMatch = ifMatch
			return &graph.Item{ID: "item-dir", IsFolder: true, ETag: `"etag-moved"`}, nil
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "movedst",
		OldPath: "movesrc",
		ItemID:  "item-dir",
		DriveID: driveID,
		Remote: &ThereForTest{
			DriveID: driveID, ItemID: "item-dir", ItemType: syncdomain.ItemTypeFolder, ETag: `"etag-at-create"`,
		},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Empty(t, sentIfMatch, "a folder move must not be conditional on a churning folder eTag")
}

// Validates: R-2.8.10
func TestExecutor_RemoteMove_FileETagMismatchStillSupersedes(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.Item, error) {
			return &graph.Item{ID: "item-file", DriveID: driveID, ETag: `"etag-changed"`}, nil
		},
		MoveItemIfMatchFn: func(_ context.Context, _ driveid.ID, _, _, _, _ string) (*graph.Item, error) {
			assert.Fail(t, "a changed file must not be moved")
			return nil, errors.New("unexpected move")
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "b.txt",
		OldPath: "a.txt",
		ItemID:  "item-file",
		DriveID: driveID,
		Remote:  &ThereForTest{DriveID: driveID, ItemID: "item-file", ItemType: syncdomain.ItemTypeFile, ETag: `"etag-planned"`},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10, R-2.17.2
func TestExecutor_RemoteMove_ItemAlreadyAtDestinationSucceedsWithoutMoving(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(synctest.TestDriveID)
	items := &syncfixture.ExecutorMockItemClient{
		// An earlier try whose answer was lost moved it already.
		GetItemFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.Item, error) {
			return &graph.Item{
				ID: "item-inner", DriveID: driveID, IsFolder: true, Name: "inner",
				ParentID: "dst-id", ParentPath: "movedst", ParentPathKnown: true, ETag: `"etag-after-parent-move"`,
			}, nil
		},
		MoveItemIfMatchFn: func(_ context.Context, _ driveid.ID, _, _, _, _ string) (*graph.Item, error) {
			assert.Fail(t, "an item already at its destination must not be moved again")
			return nil, errors.New("unexpected move")
		},
	}

	cfg, _ := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	action := &ActionForTest{
		Type:    syncdomain.ActionRemoteMove,
		Path:    "movedst/inner",
		Folders: map[string]string{"movesrc": "src-id", "movedst": "dst-id"},
		OldPath: "movesrc/inner",
		ItemID:  "item-inner",
		DriveID: driveID,
		Remote:  &ThereForTest{DriveID: driveID, ItemID: "item-inner", ItemType: syncdomain.ItemTypeFolder, ETag: `"etag-planned"`},
	}

	o := e.ExecuteMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, `"etag-after-parent-move"`, o.Facts.ETag)
}
