package syncexec

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// symlinkBoundaryFixture builds an executor whose sync root contains "alias",
// a symlink to a directory outside the root. Every local mutation targeting a
// path beneath "alias/" is lexically inside the sync tree but physically
// outside it.
type symlinkBoundaryFixture struct {
	exec     *Executor
	syncRoot string
	outside  string
}

func newSymlinkBoundaryFixture(t *testing.T) symlinkBoundaryFixture {
	t.Helper()

	return newSymlinkBoundaryFixtureWithUploader(t, &syncfixture.ExecutorMockUploader{})
}

func newSymlinkBoundaryFixtureWithUploader(t *testing.T, ul *syncfixture.ExecutorMockUploader) symlinkBoundaryFixture {
	t.Helper()

	return newSymlinkBoundaryFixtureWith(t, &syncfixture.ExecutorMockItemClient{}, ul)
}

func newSymlinkBoundaryFixtureWith(
	t *testing.T, items *syncfixture.ExecutorMockItemClient, ul *syncfixture.ExecutorMockUploader,
) symlinkBoundaryFixture {
	t.Helper()

	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)
	cfg.contentFilter = syncdomain.NewContentFilter(syncdomain.ContentFilterConfig{FollowSymlinks: true})
	exec := NewExecution(cfg)

	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "target"), 0o700))
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(syncRoot, "alias")); err != nil {
		t.Skipf("symlink not available on this filesystem: %v", err)
	}

	return symlinkBoundaryFixture{exec: exec, syncRoot: syncRoot, outside: outside}
}

// alias is the link of that name, as a look sees it.
func (f *symlinkBoundaryFixture) alias() synctree.Link {
	return synctree.Link(filepath.Join(f.outside, "target"))
}

// outsideContent is the sentinel written to every file outside the sync root.
// Each test asserts it is still intact afterward, so a regression shows up as
// changed bytes rather than only as a missing error.
const outsideContent = "PRECIOUS"

func (f symlinkBoundaryFixture) writeTarget(t *testing.T, name string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(f.outside, "target", name), []byte(outsideContent), 0o600))
}

func (f symlinkBoundaryFixture) requireTargetIntact(t *testing.T, name string) {
	t.Helper()

	//nolint:gosec // test fixture reads a path it just created under t.TempDir.
	got, err := os.ReadFile(filepath.Join(f.outside, "target", name))
	require.NoError(t, err, "content outside the sync root must survive")
	assert.Equal(t, outsideContent, string(got), "content outside the sync root must be unmodified")
}

// Validates: R-2.4.6
func TestExecutor_Download_SymlinkedAncestorIsBlocked(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "victim.txt")

	action := &StepForTest{
		Does:   DownloadForTest,
		Path:   "alias/victim.txt",
		ItemID: "item1",
	}

	o := f.exec.ExecuteDownload(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Contains(t, o.Err.Error(), "won't download alias/victim.txt: alias is a symbolic link")
	f.requireTargetIntact(t, "victim.txt")
}

// Validates: R-2.4.6
func TestExecutor_LocalMove_SymlinkedAncestorSourceIsBlocked(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "src.txt")

	action := &StepForTest{
		Does:    LocalMoveForTest,
		OldPath: "alias/src.txt",
		Path:    "moved.txt",
		ItemID:  "item1",
	}

	o := f.exec.ExecuteLocalMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Contains(t, o.Err.Error(), "alias is a symbolic link")
	f.requireTargetIntact(t, "src.txt")
}

// Validates: R-2.4.6
func TestExecutor_LocalMove_SymlinkedAncestorDestinationIsBlocked(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "victim.txt")
	syncfixture.WriteExecTestFile(t, f.syncRoot, "src.txt", "SOURCE")

	action := &StepForTest{
		Does:    LocalMoveForTest,
		OldPath: "src.txt",
		Path:    "alias/victim.txt",
		ItemID:  "item1",
	}

	o := f.exec.ExecuteLocalMove(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Contains(t, o.Err.Error(), "alias is a symbolic link")
	f.requireTargetIntact(t, "victim.txt")
	assert.FileExists(t, filepath.Join(f.syncRoot, "src.txt"))
}

// Validates: R-2.4.6
func TestExecutor_CreateLocalFolder_SymlinkedAncestorIsBlocked(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)

	action := &StepForTest{
		Does:   LocalFolderForTest,
		Path:   "alias/newdir",
		ItemID: "item1",
	}

	o := f.exec.ExecuteFolderCreate(t.Context(), action.Work())
	require.Error(t, o.Err)
	assert.Contains(t, o.Err.Error(), "won't create folder alias/newdir: alias is a symbolic link")
	assert.NoDirExists(t, filepath.Join(f.outside, "target", "newdir"))
}

// Validates: R-2.4.6
//
// The alias itself stays mutable: only descendants are refused.
func TestExecutor_LocalDelete_AliasItselfStillRemovesOnlyTheSymlink(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "keep.txt")

	action := &StepForTest{
		Does:   LocalDeleteForTest,
		Path:   "alias",
		ItemID: "item1",
	}

	o := f.exec.ExecuteLocalDelete(t.Context(), action.Work())
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged, "the look saw no link there")
	target, err := os.Readlink(filepath.Join(f.syncRoot, "alias"))
	require.NoError(t, err)
	assert.NotEmpty(t, target)

	work := action.Work()
	work.Step.Before.Facts.Identity.Link = f.alias()
	o = f.exec.ExecuteLocalDelete(t.Context(), work)
	require.NoError(t, o.Err)
	assert.NoFileExists(t, filepath.Join(f.syncRoot, "alias"))
	f.requireTargetIntact(t, "keep.txt")
}

// Validates: R-2.4.6
//
// The alias itself is renamed as the symlink it is, when the look saw one there.
func TestExecutor_LocalMove_AliasItselfIsRenamedAsALink(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "keep.txt")
	was, err := os.Readlink(filepath.Join(f.syncRoot, "alias"))
	require.NoError(t, err)
	action := &StepForTest{Does: LocalMoveForTest, OldPath: "alias", Path: "renamed", ItemID: "item1"}

	o := f.exec.ExecuteLocalMove(t.Context(), action.Work())
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged, "the look saw no link there")

	work := action.Work()
	work.Step.Type = syncdomain.ItemTypeFolder
	work.Step.Before.Facts.Identity.Link = f.alias()
	o = f.exec.ExecuteLocalMove(t.Context(), work)
	require.NoError(t, o.Err)
	is, err := os.Readlink(filepath.Join(f.syncRoot, "renamed"))
	require.NoError(t, err)
	assert.Equal(t, was, is)
	f.requireTargetIntact(t, "keep.txt")
}

// Validates: R-2.4.6
//
// Paths with no symlinked ancestor must be unaffected by the boundary check.
func TestExecutor_LocalMove_WithoutSymlinkBoundarySucceeds(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	syncfixture.WriteExecTestFile(t, f.syncRoot, "plain/src.txt", "SOURCE")

	action := &StepForTest{
		Does:    LocalMoveForTest,
		OldPath: "plain/src.txt",
		Path:    "plain/dst.txt",
		ItemID:  "item1",
	}

	o := f.exec.ExecuteLocalMove(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.FileExists(t, filepath.Join(f.syncRoot, "plain", "dst.txt"))
}

// plannedLocalStateFor builds the local view observation would have planned
// for a file read through the alias: the followed target's size, mtime and
// identity.
func plannedLocalStateFor(t *testing.T, absPath string) *HereForTest {
	t.Helper()

	info, err := os.Stat(absPath)
	require.NoError(t, err)
	identity, identityOK := synctree.IdentityFromFileInfo(info)
	require.True(t, identityOK)

	return &HereForTest{
		ItemType:         syncdomain.ItemTypeFile,
		Size:             info.Size(),
		Mtime:            info.ModTime().UnixNano(),
		LocalDevice:      identity.Device,
		LocalInode:       identity.Inode,
		LocalHasIdentity: true,
	}
}

// Validates: R-2.4.6
//
// Reading through a followed directory alias is what follow_symlinks is for:
// a file beneath an alias that points outside the sync root uploads with its
// target's content, and the target is left untouched.
func TestExecutor_Upload_UnderFollowedDirectoryAliasSucceeds(t *testing.T) {
	t.Parallel()

	var uploaded string
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, name string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Equal(t, "photo.txt", name)
			buf := make([]byte, size)
			_, err := content.ReadAt(buf, 0)
			require.NoError(t, err)
			uploaded = string(buf)
			return &graph.Item{ID: "uploaded-under-alias", ETag: "etag1"}, nil
		},
	}

	f := newSymlinkBoundaryFixtureWithUploader(t, ul)
	f.writeTarget(t, "photo.txt")
	targetPath := filepath.Join(f.outside, "target", "photo.txt")
	before, err := os.Stat(targetPath)
	require.NoError(t, err)

	action := &StepForTest{
		Does:    UploadForTest,
		Path:    "alias/photo.txt",
		Folders: map[string]string{"alias": "alias-folder-id"},
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   plannedLocalStateFor(t, targetPath),
	}

	o := f.exec.ExecuteUpload(t.Context(), action.Work())
	require.NoError(t, o.Err)
	assert.Equal(t, "uploaded-under-alias", o.Facts.ID)
	assert.Equal(t, outsideContent, uploaded)

	f.requireTargetIntact(t, "photo.txt")
	after, err := os.Stat(targetPath)
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime(), "upload must not touch the target's metadata")
}

// Validates: R-2.4.6
//
// The followed source is still checked against what observation planned, so
// a target that changed after planning is a stale precondition, not an upload
// of content nobody observed.
func TestExecutor_Upload_UnderFollowedDirectoryAliasDetectsChangedTarget(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			require.FailNow(t, "a changed source must not upload")
			return nil, errors.New("unexpected upload")
		},
	}

	f := newSymlinkBoundaryFixtureWithUploader(t, ul)
	f.writeTarget(t, "photo.txt")
	targetPath := filepath.Join(f.outside, "target", "photo.txt")
	planned := plannedLocalStateFor(t, targetPath)
	require.NoError(t, os.WriteFile(targetPath, []byte(outsideContent+" and more"), 0o600))

	action := &StepForTest{
		Does:    UploadForTest,
		Path:    "alias/photo.txt",
		Folders: map[string]string{"alias": "alias-folder-id"},
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   planned,
	}

	o := f.exec.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	assert.Contains(t, o.Err.Error(), "upload source alias/photo.txt changed size")
}

// Validates: R-2.4.6
//
// Allowing the read does not open a write path: the same alias path that
// just uploaded still refuses a download, and the content outside the sync
// root survives.
func TestExecutor_UnderFollowedDirectoryAlias_UploadReadsButDownloadStaysRefused(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "uploaded-under-alias", ETag: "etag1"}, nil
		},
	}

	f := newSymlinkBoundaryFixtureWithUploader(t, ul)
	f.writeTarget(t, "photo.txt")
	targetPath := filepath.Join(f.outside, "target", "photo.txt")

	upload := &StepForTest{
		Does:    UploadForTest,
		Path:    "alias/photo.txt",
		Folders: map[string]string{"alias": "alias-folder-id"},
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   plannedLocalStateFor(t, targetPath),
	}
	uploadOutcome := f.exec.ExecuteUpload(t.Context(), upload.Work())
	require.NoError(t, uploadOutcome.Err)

	download := &StepForTest{
		Does:   DownloadForTest,
		Path:   "alias/photo.txt",
		ItemID: "uploaded-under-alias",
	}
	downloadOutcome := f.exec.ExecuteDownload(t.Context(), download.Work())
	require.Error(t, downloadOutcome.Err)
	assert.Contains(t, downloadOutcome.Err.Error(), "won't download alias/photo.txt: alias is a symbolic link")
	f.requireTargetIntact(t, "photo.txt")
}

// Validates: R-2.4.6
//
// Following an alias for a read never widens what an upload path may name:
// a path that lexically leaves the sync root is refused before any stat.
func TestExecutor_Upload_PathLeavingSyncRootIsRefused(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "photo.txt")

	action := &StepForTest{
		Does:    UploadForTest,
		Path:    "../photo.txt",
		DriveID: driveid.New(synctest.TestDriveID),
	}

	o := f.exec.ExecuteUpload(t.Context(), action.Work())
	require.Error(t, o.Err)
	require.ErrorContains(t, o.Err, "path leaves the sync folder")
	require.ErrorIs(t, o.Err, synctree.ErrUnsafePath)
}

// Validates: R-2.4.6, R-2.4.12
//
// A delete on OneDrive changes nothing here, so a followed link on the way is no
// reason to refuse it. What the look saw must still hold: the file is gone in the
// folder that the look read, and a link that leads nowhere, elsewhere or is not
// followed says nothing of it.
func TestExecuteRemoteDelete_BehindAFollowedLink(t *testing.T) {
	t.Parallel()

	inTarget := func(name string) func(t *testing.T, f *symlinkBoundaryFixture) {
		return func(t *testing.T, f *symlinkBoundaryFixture) {
			t.Helper()
			f.writeTarget(t, name)
		}
	}
	relink := func(to string) func(t *testing.T, f *symlinkBoundaryFixture) {
		return func(t *testing.T, f *symlinkBoundaryFixture) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(f.outside, "empty"), 0o700))
			require.NoError(t, os.Remove(filepath.Join(f.syncRoot, "alias")))
			require.NoError(t, os.Symlink(filepath.Join(f.outside, to), filepath.Join(f.syncRoot, "alias")))
		}
	}
	for name, tc := range map[string]struct {
		since   func(t *testing.T, f *symlinkBoundaryFixture)
		deletes bool
	}{
		"nothing changed":                     {since: func(*testing.T, *symlinkBoundaryFixture) {}, deletes: true},
		"another file came":                   {since: inTarget("other"), deletes: true},
		"the file is back":                    {since: inTarget("caf\u00e9")},
		"the file is back, spelled otherwise": {since: inTarget("cafe\u0301")},
		"the link leads nowhere":              {since: relink("gone")},
		"the link leads to another folder":    {since: relink("empty")},
		"the target is away, an empty folder in its place": {since: func(t *testing.T, f *symlinkBoundaryFixture) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(f.outside, "target"), filepath.Join(f.outside, "away")))
			require.NoError(t, os.Mkdir(filepath.Join(f.outside, "target"), 0o700))
		}},
		"an empty folder takes the target's place between the look at the link and the opening": {
			since: func(t *testing.T, f *symlinkBoundaryFixture) {
				t.Helper()
				target, isAway := filepath.Join(f.outside, "target"), false
				f.exec.isSharedFolder = func(string, fs.FileInfo) bool { // asked in between
					if !isAway {
						isAway = true
						assert.NoError(t, os.Rename(target, filepath.Join(f.outside, "away")))
						assert.NoError(t, os.Mkdir(target, 0o700))
					}

					return false
				}
			},
		},
		"links are not followed": {since: func(_ *testing.T, f *symlinkBoundaryFixture) {
			f.exec.contentFilter = syncdomain.NewContentFilter(syncdomain.ContentFilterConfig{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			deleted := false
			f := newSymlinkBoundaryFixtureWith(t, &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
					return &graph.Item{ID: "item-f", Name: "caf\u00e9", ETag: "e1"}, nil
				},
				DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
					deleted = true

					return nil
				},
			}, &syncfixture.ExecutorMockUploader{})
			in := plannedLocalStateFor(t, filepath.Join(f.outside, "target"))
			in.At, in.ItemType = "alias", syncdomain.ItemTypeFolder
			tc.since(t, &f)

			outcome := f.exec.ExecuteRemoteDelete(t.Context(), (&StepForTest{
				Does: RemoteDeleteForTest, Path: "alias/caf\u00e9", DriveID: driveid.New(synctest.TestDriveID), ItemID: "item-f",
				Remote: &ThereForTest{ItemID: "item-f", ItemType: syncdomain.ItemTypeFile, ETag: "e1"}, In: in,
			}).Work())

			assert.Equal(t, tc.deletes, deleted)
			if tc.deletes {
				require.NoError(t, outcome.Err)
			} else {
				require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
			}
		})
	}
}

// Validates: R-2.4.12
//
// What the link leads to goes away while the path is read. That says nothing of what was in
// it: only a folder that is there can lack a name.
func TestFindAsObserved_AFolderThatGoesAwayWhileItIsReadIsUnknown(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	_, err := f.exec.findAsObserved("alias/f", func(*observedEntry) error {
		return os.Rename(filepath.Join(f.outside, "target"), filepath.Join(f.outside, "away"))
	})

	require.ErrorIs(t, err, syncdomain.ErrActionPreconditionChanged)
	require.NotErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-2.4.6, R-2.4.12
//
// Once the link is known to lead to the folder the look saw, the name is looked up in that
// folder, whatever has its path by then: an unmount leaves an empty folder there.
func TestFindAsObserved_LooksInTheFolderThatWasCompared(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixture(t)
	f.writeTarget(t, "f")
	target := filepath.Join(f.outside, "target")
	was, _, err := synctree.StatFollowed(target)
	require.NoError(t, err)
	same, _ := synctree.IdentityFromFileInfo(was)

	found, err := f.exec.findAsObserved("alias/f", func(link *observedEntry) error {
		is, known := synctree.IdentityFromFileInfo(link.info)
		require.True(t, known)
		assert.True(t, synctree.SameIdentity(same, is))
		require.NoError(t, os.Rename(target, filepath.Join(f.outside, "away")))

		return os.Mkdir(target, 0o700)
	})

	require.NoError(t, err, "the file is where the look saw it")
	assert.True(t, found.info.Mode().IsRegular())
}

// Validates: R-2.4.12
//
// Nothing is missing below what is a file now, nor in a sync folder that cannot be read.
func TestFindAsObserved_WhatCannotHoldTheEntryTellsNothing(t *testing.T) {
	t.Parallel()

	for name, since := range map[string]func(t *testing.T, f *symlinkBoundaryFixture){
		"a file above it": func(t *testing.T, f *symlinkBoundaryFixture) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(f.syncRoot, "d"), nil, 0o600))
		},
		"a sync folder that is away": func(t *testing.T, f *symlinkBoundaryFixture) {
			t.Helper()
			require.NoError(t, os.Rename(f.syncRoot, f.syncRoot+".away"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSymlinkBoundaryFixture(t)
			since(t, &f)
			_, err := f.exec.findAsObserved("d/f", nil)

			require.ErrorIs(t, err, syncdomain.ErrActionPreconditionChanged)
			require.NotErrorIs(t, err, os.ErrNotExist)
		})
	}
}

// Validates: R-2.4.6, R-2.13.2
//
// The name on disk of a file behind a link can be spelled otherwise than the stored one.
func TestExecutor_Upload_UnderFollowedDirectoryAliasReadsTheNameAsItIsSpelled(t *testing.T) {
	t.Parallel()

	uploaded := ""
	f := newSymlinkBoundaryFixtureWithUploader(t, &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, name string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			uploaded = name

			return &graph.Item{ID: "uploaded", ETag: "etag1"}, nil
		},
	})
	const decomposed = "cafe\u0301"
	f.writeTarget(t, decomposed)

	outcome := f.exec.ExecuteUpload(t.Context(), (&StepForTest{
		Does: UploadForTest, Path: "alias/caf\u00e9", DriveID: driveid.New(synctest.TestDriveID),
		Folders: map[string]string{"alias": "alias-folder-id"},
		Local:   plannedLocalStateFor(t, filepath.Join(f.outside, "target", decomposed)),
	}).Work())

	require.NoError(t, outcome.Err)
	assert.Equal(t, "caf\u00e9", uploaded)
}

// Validates: R-2.4.12
//
// Where the disk numbers no folders, nothing says that a link still leads to the folder
// that the look read.
func TestExecuteRemoteDelete_BehindALinkToAFolderWithoutANumber(t *testing.T) {
	t.Parallel()

	f := newSymlinkBoundaryFixtureWith(t, &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			return &graph.Item{ID: "item-f", Name: "f", ETag: "e1"}, nil
		},
		DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
			assert.Fail(t, "nothing is deleted behind a link that may lead elsewhere")

			return nil
		},
	}, &syncfixture.ExecutorMockUploader{})

	outcome := f.exec.ExecuteRemoteDelete(t.Context(), (&StepForTest{
		Does: RemoteDeleteForTest, Path: "alias/f", DriveID: driveid.New(synctest.TestDriveID), ItemID: "item-f",
		Remote: &ThereForTest{ItemID: "item-f", ItemType: syncdomain.ItemTypeFile, ETag: "e1"},
		In:     &HereForTest{At: "alias", ItemType: syncdomain.ItemTypeFolder},
	}).Work())

	require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
}

// Validates: R-2.8.10
//
// Nor does anything say, there, that a folder in place of a deleted one is another: it can
// be that one come back. A folder in place of a deleted file is not that file.
func TestExecuteRemoteDelete_AFolderWithoutANumberInTheItemsPlace(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		was     syncdomain.ItemType
		deletes bool
	}{
		"of a folder": {was: syncdomain.ItemTypeFolder},
		"of a file":   {was: syncdomain.ItemTypeFile, deletes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			deleted := false
			f := newSymlinkBoundaryFixtureWith(t, &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
					return &graph.Item{ID: "item-x", Name: "x", ETag: "e1", IsFolder: tc.was == syncdomain.ItemTypeFolder}, nil
				},
				DeleteItemIfMatchFn: func(context.Context, driveid.ID, string, string) error {
					deleted = true

					return nil
				},
				ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil },
			}, &syncfixture.ExecutorMockUploader{})
			require.NoError(t, os.Mkdir(filepath.Join(f.syncRoot, "x"), 0o700))

			outcome := f.exec.ExecuteRemoteDelete(t.Context(), (&StepForTest{
				Does: RemoteDeleteForTest, Path: "x", DriveID: driveid.New(synctest.TestDriveID), ItemID: "item-x",
				Remote:     &ThereForTest{ItemID: "item-x", ItemType: tc.was, ETag: "e1"},
				ReplacedBy: seenHere(t, f.syncRoot, "x"),
			}).Work())

			assert.Equal(t, tc.deletes, deleted)
			if !tc.deletes {
				require.ErrorIs(t, outcome.Err, syncdomain.ErrActionPreconditionChanged)
			}
		})
	}
}
