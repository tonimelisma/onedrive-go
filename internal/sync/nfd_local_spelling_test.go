package sync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Scenarios on the real filesystem with names whose bytes are in Unicode NFD
// (R-2.13.2). Every stored path is NFC (R-2.13.1); on a byte-exact filesystem
// (Linux ext4, the CI runners) opening the NFC spelling of an NFD-named entry
// fails with ENOENT, so every operation on an existing entry has to find the
// spelling on disk. The emulated case-insensitive volume (internal/synctest)
// folds the two forms like macOS does and could not catch this.

// syncedNFDFileHarness syncs a local corpus/<NFD café> nfd.txt to an empty
// fake OneDrive and returns the harness once the upload has converged.
func syncedNFDFileHarness(t *testing.T) *syncHarness {
	t.Helper()
	syncfixture.SkipUnlessByteExactNames(t)

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("corpus", syncfixture.NfdCafe+" nfd.txt"), "nfd content\n")
	h.beginRound(t)

	report := runScenarioPass(t, h.eng)
	require.Equal(t, 1, report.Uploads, "the NFD-named file uploads in one pass")

	return h
}

// Validates: R-2.13.1, R-2.13.2
//
// An NFD-named local file uploads in the first pass, under its NFC name, and
// the next pass is quiet. The upload must not be superseded on every pass
// ("upload source ... is missing") while the sync reports success.
func TestRunOnce_LocalNFDNamedFileUploadsInOnePass(t *testing.T) {
	t.Parallel()

	h := syncedNFDFileHarness(t)

	assert.Equal(t, map[string]string{
		"corpus": syncfixture.ModelFolderSentinel,
		"corpus/" + syncfixture.NfcCafe + " nfd.txt": "nfd content\n",
	}, h.remote.tree())
	assert.Equal(t, []string{syncfixture.NfdCafe + " nfd.txt"}, syncfixture.LocalNames(t, filepath.Join(h.syncRoot, "corpus")),
		"the local file keeps its own spelling")
	assert.True(t, assertQuietNextPass(t, h.eng))
}

// nfcLocalTree is the sync root as path -> content with every name in NFC,
// the form OneDrive's tree is compared in.
func nfcLocalTree(t *testing.T, syncRoot string) map[string]string {
	t.Helper()

	out := map[string]string{}
	for p, content := range harnessLocalTree(t, syncRoot) {
		out[namekey.StoredPath(p)] = content
	}

	return out
}

// assertNFDConverged is assertSyncInvariants for a tree holding NFD names:
// the trees are compared in NFC, and nothing is lost.
func assertNFDConverged(t *testing.T, h *syncHarness) {
	t.Helper()

	assert.True(t, assertQuietNextPass(t, h.eng))
	assert.Equal(t, h.remote.tree(), nfcLocalTree(t, h.syncRoot), "local and OneDrive trees converge")
	assertNothingLost(t, h, harnessLocalTree(t, h.syncRoot))
	assertStoreIntegrity(t, h.eng)
}

// Validates: R-2.13.2
//
// A remote edit of a file that is NFD-named on disk replaces that file, in
// place, keeping its spelling. Writing the stored NFC spelling would leave a
// second file beside it.
func TestRunOnce_RemoteEditReplacesTheNFDNamedLocalFile(t *testing.T) {
	t.Parallel()

	h := syncedNFDFileHarness(t)
	h.remote.putFileAt(t, "corpus/"+syncfixture.NfcCafe+" nfd.txt", "edited online\n")
	h.beginRound(t)

	report := runScenarioPass(t, h.eng)

	assert.Equal(t, 1, report.Downloads)
	assert.Equal(t, []string{syncfixture.NfdCafe + " nfd.txt"}, syncfixture.LocalNames(t, filepath.Join(h.syncRoot, "corpus")),
		"the download replaced the NFD-named file instead of writing an NFC sibling")
	content, err := os.ReadFile(filepath.Join(h.syncRoot, "corpus", syncfixture.NfdCafe+" nfd.txt"))
	require.NoError(t, err)
	assert.Equal(t, "edited online\n", string(content))
	assertNFDConverged(t, h)
}

// Validates: R-2.13.2
//
// A remote delete removes the NFD-named local file.
func TestRunOnce_RemoteDeleteRemovesTheNFDNamedLocalFile(t *testing.T) {
	t.Parallel()

	h := syncedNFDFileHarness(t)
	h.remote.deleteAt(t, "corpus/"+syncfixture.NfcCafe+" nfd.txt")
	h.beginRound(t)

	report := runScenarioPass(t, h.eng)

	assert.Equal(t, 1, report.LocalDeletes)
	assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(h.syncRoot, "corpus")))
	assertNFDConverged(t, h)
}

// Validates: R-2.13.2
//
// A remote rename, and a remote move to another folder, move the NFD-named
// local file. A moved file is a new entry at its destination and takes the
// stored spelling there.
func TestRunOnce_RemoteMoveMovesTheNFDNamedLocalFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		to   string
		// left is what corpus holds after the move.
		left []string
	}{
		{name: "rename", to: "corpus/renamed.txt", left: []string{"renamed.txt"}},
		{name: "other folder", to: "other/" + syncfixture.NfcCafe + " nfd.txt", left: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := syncedNFDFileHarness(t)
			require.NoError(t, os.Mkdir(filepath.Join(h.syncRoot, "other"), 0o750))
			runScenarioPass(t, h.eng)

			h.remote.moveAt(t, "corpus/"+syncfixture.NfcCafe+" nfd.txt", tc.to)
			h.beginRound(t)
			report := runScenarioPass(t, h.eng)

			assert.Equal(t, 1, report.Moves)
			assert.Equal(t, tc.left, syncfixture.LocalNames(t, filepath.Join(h.syncRoot, "corpus")), "the source left")
			content, err := os.ReadFile(filepath.Join(h.syncRoot, filepath.FromSlash(tc.to)))
			require.NoError(t, err)
			assert.Equal(t, "nfd content\n", string(content))
			assertNFDConverged(t, h)
		})
	}
}

// Validates: R-2.13.2
//
// An NFD-named local folder syncs, receives remote additions inside itself
// (a file and a subfolder, not an NFC-named twin folder), and is removed
// when it is deleted online.
func TestRunOnce_NFDNamedLocalFolderReceivesAdditionsAndIsDeleted(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessByteExactNames(t)

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(syncfixture.NfdCafe+" dir", "inside.txt"), "inside\n")
	// A file outside the folder keeps the folder delete below from emptying
	// the drive, which the delete-safety hold would hold for confirmation.
	syncfixture.WriteLocalFile(t, h.syncRoot, "keep.txt", "keep\n")
	h.beginRound(t)
	runScenarioPass(t, h.eng)
	require.Equal(t, map[string]string{
		syncfixture.NfcCafe + " dir":            syncfixture.ModelFolderSentinel,
		syncfixture.NfcCafe + " dir/inside.txt": "inside\n",
		"keep.txt":                              "keep\n",
	}, remote.tree())

	remote.putFileAt(t, syncfixture.NfcCafe+" dir/new.txt", "new online\n")
	remote.mkdirAt(t, syncfixture.NfcCafe+" dir/sub")
	h.beginRound(t)
	report := runScenarioPass(t, h.eng)

	assert.Equal(t, 1, report.Downloads)
	assert.Equal(t, 1, report.FolderCreates)
	assert.Equal(t, []string{syncfixture.NfdCafe + " dir", "keep.txt"}, syncfixture.LocalNames(t, h.syncRoot), "no NFC-named twin folder")
	assert.ElementsMatch(t, []string{"inside.txt", "new.txt", "sub"}, syncfixture.LocalNames(t, filepath.Join(h.syncRoot, syncfixture.NfdCafe+" dir")))
	assertNFDConverged(t, h)

	remote.deleteAt(t, syncfixture.NfcCafe+" dir")
	h.beginRound(t)
	runScenarioPass(t, h.eng)

	assert.Equal(t, []string{"keep.txt"}, syncfixture.LocalNames(t, h.syncRoot), "the folder delete removed the NFD-named folder")
	assertNFDConverged(t, h)
}

// Validates: R-2.13.2
//
// Edits on both sides of an NFD-named file keep both versions: the conflict
// copy is made from the file on disk, not reported done because the stored
// spelling was missing.
func TestRunOnce_ConflictingEditsOfAnNFDNamedFileKeepBoth(t *testing.T) {
	t.Parallel()

	h := syncedNFDFileHarness(t)
	h.eng.hooks.clock = newModelClock(1)
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join("corpus", syncfixture.NfdCafe+" nfd.txt"), "edited here\n")
	h.remote.putFileAt(t, "corpus/"+syncfixture.NfcCafe+" nfd.txt", "edited online\n")
	h.beginRound(t)

	for range 3 {
		_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}

	local := nfcLocalTree(t, h.syncRoot)
	assert.Contains(t, modelContents(local), "edited here\n")
	assert.Contains(t, modelContents(local), "edited online\n")
	assertNFDConverged(t, h)
}

// Validates: R-2.13.2, R-2.10.61
//
// The local permission probe inspects an NFD-named folder by its spelling on
// disk and reports the boundary in the stored NFC form. Probing the NFC
// spelling found a "denied" folder that was only absent under that spelling.
func TestPermHandler_HandleLocalPermission_ProbesTheNFDNamedFolder(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessByteExactNames(t)

	t.Run("accessible folder keeps the denial per file", func(t *testing.T) {
		t.Parallel()

		ph, syncRoot := newTestPermHandler(t, nil)
		require.NoError(t, os.Mkdir(filepath.Join(syncRoot, syncfixture.NfdCafe), 0o750))

		evidence := ph.handleLocalPermission(t.Context(), &syncexec.Completion{
			StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: syncfixture.NfcCafe + "/file.txt"},
			ErrMsg:   "permission denied",
		})

		assert.Equal(t, permissionEvidenceFileDenied, evidence.Kind)
		assert.Equal(t, syncfixture.NfcCafe+"/file.txt", evidence.TriggerPath)
	})

	t.Run("read-only mount is one stored boundary", func(t *testing.T) {
		t.Parallel()

		syncRoot := newTestPermSyncRoot(t)
		mount := filepath.Join(syncRoot, syncfixture.NfdCafe)
		require.NoError(t, os.MkdirAll(filepath.Join(mount, "photos"), 0o750))
		ph := newTestPermHandlerIn(t, nil, syncRoot, func(absDir string) bool {
			return absDir == mount || strings.HasPrefix(absDir, mount+string(filepath.Separator))
		})

		evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
			StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: syncfixture.NfcCafe + "/photos/a.jpg"},
			Err:      &os.PathError{Op: "open", Path: "a.jpg", Err: syscall.EROFS},
		}))

		assert.Equal(t, permissionEvidenceBoundaryDenied, evidence.Kind)
		assert.Equal(t, syncfixture.NfcCafe, evidence.BoundaryPath)
	})
}

// Validates: R-2.13.2, R-2.8.10
//
// A remote delete planned from local absence is superseded when the file is
// back locally under its NFD spelling: absence is judged on disk, not by the
// stored NFC spelling alone.
func TestExecuteRemoteDelete_NFDNamedLocalFileBackIsSuperseded(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessByteExactNames(t)

	driveID := driveid.New(synctest.TestDriveID)
	stored := syncfixture.NfcCafe + ".txt"
	var deleted []string
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, Name: stored, ParentID: "root", DriveID: driveID, ETag: "etag-a", QuickXorHash: "hash-a"}, nil
		},
		DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, _ string) error {
			deleted = append(deleted, itemID)
			return nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	syncfixture.WriteExecTestFile(t, syncRoot, syncfixture.NfdCafe+".txt", "back again\n")

	step := &syncexec.StepForTest{
		Does:    syncexec.RemoteDeleteForTest,
		Path:    stored,
		ItemID:  "item-a",
		DriveID: driveID,
		Remote:  &syncexec.ThereForTest{ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, ETag: "etag-a", Hash: "hash-a"},
	}
	outcome := syncexec.NewExecution(cfg).ExecuteRemoteDelete(t.Context(), step.Work())

	require.Error(t, outcome.Err)
	require.ErrorIs(t, outcome.Err, syncdomain.ErrStepPreconditionChanged)
	assert.Empty(t, deleted, "a file that is back locally must not be deleted on OneDrive")
}

// Validates: R-2.13.2
//
// A second local file beside a synced one, whose name differs only in Unicode
// form, is a name collision in which neither file is chosen: no pass uploads
// the twin over the synced file, the collision is reported for the stored
// path, and once the twin is removed the synced file syncs as before.
func TestRunOnce_UnicodeFormTwinOfSyncedFileUploadsNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSyncedName, syncfixture.TwinSyncedContent)
	h.beginRound(t)
	require.Equal(t, 1, runScenarioPass(t, h.eng).Uploads)

	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSecondName, "twin content, longer\n")
	for pass := range 2 {
		report := runScenarioPass(t, h.eng)
		assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes,
			"pass %d acts on neither file: %+v", pass+1, report)
	}
	assert.Equal(t, map[string]string{syncfixture.TwinSyncedName: syncfixture.TwinSyncedContent}, remote.tree())

	issues, err := h.eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, syncfixture.TwinSyncedName, issues[0].Path)
	assert.Equal(t, syncdomain.IssueCaseCollision, issues[0].IssueType)

	require.NoError(t, os.Remove(filepath.Join(h.syncRoot, syncfixture.TwinSecondName)))
	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSyncedName, "edited after the twin went\n")
	assert.Equal(t, 1, runScenarioPass(t, h.eng).Uploads)
	assert.Equal(t, map[string]string{syncfixture.TwinSyncedName: "edited after the twin went\n"}, remote.tree())
	issues, err = h.eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, issues)
}

// syncedFileWithRemovedTwin syncs the synced file, records its Unicode-form
// twin as a collision, then removes the twin from disk and returns the
// harness. The twin's delete event is still to be handled.
func syncedFileWithRemovedTwin(t *testing.T) *syncHarness {
	t.Helper()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	h := newSyncHarness(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)))
	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSyncedName, syncfixture.TwinSyncedContent)
	require.Equal(t, 1, runScenarioPass(t, h.eng).Uploads)
	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSecondName, "twin content, longer\n")
	runScenarioPass(t, h.eng)
	require.NoError(t, os.Remove(filepath.Join(h.syncRoot, syncfixture.TwinSecondName)))

	return h
}

// Validates: R-2.8.8, R-2.13.2
//
// Removing the Unicode-form twin of a synced file is no delete of the synced
// file, whose stored path the twin shared: the event asks for a plan, whose scan
// finds the synced file.
func TestWatch_RemovingAUnicodeFormTwinKeepsTheSyncedFilesRow(t *testing.T) {
	t.Parallel()

	h := syncedFileWithRemovedTwin(t)
	setupWatchEngine(t, h.eng)
	rt := testEngineFlow(t, h.eng)
	noteChangesForTest(rt)

	handleWatchEvent(t, rt, syncfixture.TwinSecondName, fsnotify.Remove)

	assert.Equal(t, []syncdomain.LocalStateRow{{Path: syncfixture.TwinSyncedName, ItemType: syncdomain.ItemTypeFile}},
		rowsAfterTheEvents(t, rt))
}

// Validates: R-2.13.2
//
// A folder beside a synced folder whose name differs only in Unicode form
// uploads nothing into the synced folder and deletes nothing from it.
func TestRunOnce_UnicodeFormFolderTwinOfSyncedFolderUploadsNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(syncfixture.NfcCafe, "kept.txt"), "kept\n")
	require.Equal(t, 1, runScenarioPass(t, h.eng).Uploads)
	before := remote.tree()

	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(syncfixture.NfdCafe, "kept.txt"), "twin's own kept.txt\n")
	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(syncfixture.NfdCafe, "new.txt"), "new\n")
	for pass := range 2 {
		report := runScenarioPass(t, h.eng)
		assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes,
			"pass %d acts on neither folder: %+v", pass+1, report)
	}
	assert.Equal(t, before, remote.tree())

	issues, err := h.eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, syncdomain.IssueCaseCollision, issues[0].IssueType)
	assert.Equal(t, syncfixture.NfcCafe, issues[0].Path)
}

// Validates: R-2.13.2, R-2.4.12
//
// What was moved into a folder that stands beside a synced item of its stored name is out of
// sight and not deleted, and neither folder syncs until one has a name of its own.
func TestRunOnce_WhatMovedIntoATwinFolderIsNotDeleted(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	for _, tt := range []struct{ name, synced string }{
		{name: "beside a synced file", synced: syncfixture.NfcCafe},
		{name: "beside a synced folder", synced: syncfixture.NfcCafe + "/in.txt"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			h := newSyncHarness(t, remote)
			at := func(path string) string { return filepath.Join(h.syncRoot, path) }
			syncfixture.WriteLocalFile(t, h.syncRoot, "moved.txt", "moved into it\n")
			syncfixture.WriteLocalFile(t, h.syncRoot, tt.synced, "synced\n")
			runScenarioPass(t, h.eng)
			before := remote.tree()

			require.NoError(t, os.Mkdir(at(syncfixture.NfdCafe), 0o750))
			require.NoError(t, os.Rename(at("moved.txt"), at(syncfixture.NfdCafe+"/moved.txt")))
			syncfixture.WriteLocalFile(t, h.syncRoot, tt.synced, "edited beside the twin\n")
			runScenarioPassTwice(t, h.eng)
			assert.Equal(t, before, remote.tree())
			requireScenarioIssue(t, h.eng, syncfixture.NfcCafe, syncdomain.IssueCaseCollision)

			require.NoError(t, os.Rename(at(syncfixture.NfdCafe), at("own")))
			runScenarioPassTwice(t, h.eng)
			delete(before, "moved.txt")
			before["own"], before["own/moved.txt"], before[tt.synced] = "/", "moved into it\n", "edited beside the twin\n"
			assert.Equal(t, before, remote.tree())
			assert.Empty(t, remote.recycled)
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.13.2
//
// A new folder and a new file with one stored path hold nothing else up, whichever of
// the two the sync folder lists first. Once one has a name of its own, both sync.
func TestRunOnce_ANewFolderAndFileOfOneStoredNameHoldUpNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	for _, tt := range []struct{ name, folder, file string }{
		{name: "the folder is composed", folder: syncfixture.NfcCafe, file: syncfixture.NfdCafe},
		{name: "the file is composed", folder: syncfixture.NfdCafe, file: syncfixture.NfcCafe},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			h := newSyncHarness(t, remote)
			syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(tt.folder, "child.txt"), "child\n")
			syncfixture.WriteLocalFile(t, h.syncRoot, tt.file, "file\n")
			syncfixture.WriteLocalFile(t, h.syncRoot, "other.txt", "other\n")
			runScenarioPass(t, h.eng)
			assert.Equal(t, map[string]string{"other.txt": "other\n"}, remote.tree())
			requireScenarioIssue(t, h.eng, syncfixture.NfcCafe, syncdomain.IssueCaseCollision)

			require.NoError(t, os.Rename(filepath.Join(h.syncRoot, tt.file), filepath.Join(h.syncRoot, "own.txt")))
			runScenarioPass(t, h.eng)
			assert.Equal(t, map[string]string{
				"other.txt": "other\n", "own.txt": "file\n",
				syncfixture.NfcCafe: "/", syncfixture.NfcCafe + "/child.txt": "child\n",
			}, remote.tree())
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.13.2
func TestRunOnce_UnicodeFormFolderTwinOfSyncedFileFailsNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	syncfixture.WriteLocalFile(t, h.syncRoot, syncfixture.TwinSyncedName, syncfixture.TwinSyncedContent)
	require.Equal(t, 1, runScenarioPass(t, h.eng).Uploads)

	syncfixture.WriteLocalFile(t, h.syncRoot, filepath.Join(syncfixture.TwinSecondName, "child.txt"), "child\n")
	for pass := range 2 {
		report := runScenarioPass(t, h.eng)
		assert.Zero(t, report.Uploads+report.Downloads+report.LocalDeletes+report.RemoteDeletes,
			"pass %d acts on neither entry: %+v", pass+1, report)
	}
	assert.Equal(t, map[string]string{syncfixture.TwinSyncedName: syncfixture.TwinSyncedContent}, remote.tree())

	issues, err := h.eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, syncdomain.IssueCaseCollision, issues[0].IssueType)
}
