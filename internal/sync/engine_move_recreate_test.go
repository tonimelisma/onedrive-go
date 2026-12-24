package sync

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

// scenarioRunLimit bounds the one-shot runs runScenarioUntilDone makes.
const scenarioRunLimit = 3

// recreatedFolderMoveCase is one way to reach the same end state: docs moved
// into destParent as "photos", a new docs made at its old path, and one entry
// of the moved folder moved into the new docs.
type recreatedFolderMoveCase struct {
	name string
	// fileName names the entry the second move takes into the new docs: a
	// file, or with folder set a folder holding inner.txt.
	fileName string
	// folder makes that entry a folder.
	folder bool
	// destParent is the folder the first move puts docs into.
	destParent string
	// oneRun makes both moves before a single run instead of a run after each.
	oneRun bool
	// keepName moves the entry into the new docs under the name it had.
	keepName bool
	// onOneDrive makes the moves on OneDrive instead of on this computer.
	onOneDrive bool
}

// Validates: R-2.17.6, R-2.17.1
//
// docs is moved into its own former child, before one sync, here or on
// OneDrive: docs moved to tmp, a new docs made, tmp/sub moved into it and tmp
// moved to docs/sub/docs2. No order of plain moves exists: the new docs takes
// docs's path only once docs has left it, and docs lands below sub, which
// lands in the new docs. Both moves waited for each other's decision and were
// deferred on every pass. docs now moves aside first, carrying sub, and the
// next pass makes the new docs and moves sub into it and docs below sub. One
// sync finishes it: both sides hold the tree made, docs and sub are still the
// items they were, nothing is uploaded or downloaded again, and no plan drops
// an action as a dependency cycle.
func TestRunOnce_FolderMovedIntoItsOwnFormerChildConverges(t *testing.T) {
	t.Parallel()

	for _, onOneDrive := range []bool{false, true} {
		t.Run(fmt.Sprintf("on OneDrive: %v", onOneDrive), func(t *testing.T) {
			t.Parallel()

			remote := newSubfolderScenarioRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			uploads, downloads := remote.uploads, remote.downloads
			if onOneDrive {
				remote.moveAt(t, "docs", "tmp")
				remote.mkdirAt(t, "docs")
				remote.moveAt(t, "tmp/sub", "docs/sub")
				remote.moveAt(t, "tmp", "docs/sub/docs2")
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("docs"), local("tmp")))
				require.NoError(t, os.Mkdir(local("docs"), 0o750))
				require.NoError(t, os.Rename(local("tmp/sub"), local("docs/sub")))
				require.NoError(t, os.Rename(local("tmp"), local("docs/sub/docs2")))
			}

			runs, _ := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it")
			want := map[string]string{
				"docs": "/", "docs/sub": "/", "docs/sub/inner.txt": "inner\n",
				"docs/sub/docs2": "/", "docs/sub/docs2/kept.txt": "kept\n",
				"photos": "/", "photos/photo.jpg": "photo\n",
			}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "docs/sub/docs2", remote.pathOf("item-docs"), "docs is still the folder it was")
			assert.Equal(t, "docs/sub", remote.pathOf("item-sub"), "sub is still the folder it was")
			assert.Equal(t, uploads, remote.uploads, "nothing is uploaded again")
			assert.Equal(t, downloads, remote.downloads, "nothing is downloaded again")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// docs is moved to archive, a new docs made, archive/sub/inner.txt moved into
// it and the emptied archive/sub removed, all before one sync, here or on
// OneDrive. Made here, SQLite deletes sub online at docs/sub: the delete
// waits for inner.txt to leave it, docs's move for the delete below its
// source, inner.txt's move for the new docs and the new docs for docs's move,
// a cycle the planner dropped on every pass, so nothing moved on OneDrive and
// every sync left work. The delete now waits a pass: docs's move carries sub
// with inner.txt in it, and the next pass moves inner.txt and then deletes
// sub. One sync finishes it on either side: both hold the tree made, inner.txt
// is still the item it was, nothing is uploaded again, and no content is lost
// to OneDrive's recycle bin.
func TestRunOnce_FileMovedOutOfASubfolderIntoTheRemadeFolderWithTheSubfolderRemovedConverges(t *testing.T) {
	t.Parallel()

	for _, onOneDrive := range []bool{false, true} {
		t.Run(fmt.Sprintf("on OneDrive: %v", onOneDrive), func(t *testing.T) {
			t.Parallel()

			remote := newSubfolderScenarioRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			if onOneDrive {
				remote.moveAt(t, "docs", "archive")
				remote.mkdirAt(t, "docs")
				remote.moveAt(t, "archive/sub/inner.txt", "docs/inner.txt")
				remote.deleteAt(t, "archive/sub")
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("docs"), local("archive")))
				require.NoError(t, os.Mkdir(local("docs"), 0o750))
				require.NoError(t, os.Rename(local("archive/sub/inner.txt"), local("docs/inner.txt")))
				require.NoError(t, os.Remove(local("archive/sub")))
			}

			runs, _ := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it")
			want := map[string]string{
				"archive": "/", "archive/kept.txt": "kept\n", "docs": "/", "docs/inner.txt": "inner\n",
				"photos": "/", "photos/photo.jpg": "photo\n",
			}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "docs/inner.txt", remote.pathOf("item-inner"), "inner.txt is still the item it was")
			assert.Zero(t, remote.uploads, "nothing is uploaded again")
			assert.NotContains(t, remote.retainedContents(), "inner\n", "inner.txt is not in OneDrive's recycle bin")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// docs is moved into photos as photos/photos and a new docs is made, then a
// file or folder of the moved folder is moved into the new docs, under a new
// name or back under the one it had, on this computer or on OneDrive, with a
// sync after each step or one sync for both. One sync finishes the moves: both
// sides end with the tree the user left, each move is made once on the other
// side rather than sent again, no action is planned from a source the folder's
// move took away, and no plan drops an action as a dependency cycle.
func TestRunOnce_MoveIntoAFolderRecreatedAtAMovedFoldersPathConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []recreatedFolderMoveCase{
		{name: "two runs", fileName: "50%.txt", destParent: "photos"},
		{name: "one run", fileName: "50%.txt", destParent: "photos", oneRun: true},
		{name: "two runs plain name", fileName: "plain.txt", destParent: "photos"},
		{name: "one run plain name", fileName: "plain.txt", destParent: "photos", oneRun: true},
		{name: "two runs two levels deep", fileName: "50%.txt", destParent: "photos/album"},
		{name: "one run two levels deep", fileName: "50%.txt", destParent: "photos/album", oneRun: true},
		{name: "two runs same name", fileName: "50%.txt", destParent: "photos", keepName: true},
		{name: "two runs on OneDrive", fileName: "50%.txt", destParent: "photos", onOneDrive: true},
		{name: "one run on OneDrive", fileName: "50%.txt", destParent: "photos", oneRun: true, onOneDrive: true},
		{
			name: "one run on OneDrive two levels deep", fileName: "plain.txt", destParent: "photos/album",
			oneRun: true, onOneDrive: true,
		},
		{name: "one run same name", fileName: "50%.txt", destParent: "photos", oneRun: true, keepName: true},
		{
			name: "one run same name on OneDrive", fileName: "50%.txt", destParent: "photos",
			oneRun: true, keepName: true, onOneDrive: true,
		},
		{name: "one run folder same name", fileName: "sub", folder: true, destParent: "photos", oneRun: true, keepName: true},
		{
			name: "one run folder same name on OneDrive", fileName: "sub", folder: true, destParent: "photos",
			oneRun: true, keepName: true, onOneDrive: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runMoveThroughRecreatedFolder(t, &tc)
		})
	}
}

// steps returns the two changes of the case: docs moved to moved and a new
// docs made, then the entry moved from the moved folder to renamed.
func (tc *recreatedFolderMoveCase) steps(
	t *testing.T, remote *moveScenarioRemote, syncRoot, moved, renamed string,
) (moveFolderAndRecreate, moveFile func()) {
	t.Helper()

	if tc.onOneDrive {
		return func() {
				remote.moveAt(t, "docs", moved)
				remote.mkdirAt(t, "docs")
			}, func() {
				remote.moveAt(t, path.Join(moved, tc.fileName), renamed)
			}
	}

	local := scenarioLocalPath(syncRoot)

	return func() {
			require.NoError(t, os.Rename(local("docs"), local(moved)))
			require.NoError(t, os.Mkdir(local("docs"), 0o750))
		}, func() {
			require.NoError(t, os.Rename(local(path.Join(moved, tc.fileName)), local(renamed)))
		}
}

// wantTree is the tree both sides hold once the moves are done: docs at
// moved, the new docs, and the entry at renamed.
func (tc *recreatedFolderMoveCase) wantTree(moved, renamed string) map[string]string {
	want := map[string]string{
		"photos": "/", "photos/photo.jpg": "photo\n", "docs": "/",
		moved: "/", path.Join(moved, "kept.txt"): "kept\n", tc.destParent: "/",
	}
	if tc.folder {
		want[renamed] = "/"
		want[path.Join(renamed, "inner.txt")] = "inner\n"
	} else {
		want[renamed] = "moved\n"
	}

	return want
}

func runMoveThroughRecreatedFolder(t *testing.T, tc *recreatedFolderMoveCase) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	if tc.folder {
		remote.addFolder("item-moved", "item-docs", tc.fileName)
		remote.addFile(t, "item-inner", "item-moved", "inner.txt", "inner\n")
	} else {
		remote.addFile(t, "item-moved", "item-docs", tc.fileName, "moved\n")
	}
	remote.addFile(t, "item-kept", "item-docs", "kept.txt", "kept\n")
	remote.addFolder("item-photos", "root", "photos")
	remote.addFile(t, "item-photo", "item-photos", "photo.jpg", "photo\n")
	if tc.destParent != "photos" {
		remote.addFolder("item-album", "item-photos", path.Base(tc.destParent))
	}
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)

	moved := path.Join(tc.destParent, "photos")
	renamed := path.Join("docs", "renamed-"+tc.fileName)
	if tc.keepName {
		renamed = path.Join("docs", tc.fileName)
	}
	downloadsBefore := remote.downloads
	moveFolderAndRecreate, moveFile := tc.steps(t, remote, syncRoot, moved, renamed)
	moveFolderAndRecreate()
	if !tc.oneRun {
		runScenarioPass(t, eng)
	}
	moveFile()
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded, "no move names a source the folder's move took away")

	want := tc.wantTree(moved, renamed)
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, renamed, remote.pathOf("item-moved"), "the entry is moved on OneDrive, not uploaded again")
	wantGraphMoves := []string{"item-docs->photos", "item-moved->" + path.Base(renamed)}
	if tc.onOneDrive {
		wantGraphMoves = nil
	}
	assert.Equal(t, wantGraphMoves, remote.moves, "each move made here is one move on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the entry is moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here notes.txt moved out of docs and docs into archive, while OneDrive
// replaced notes.txt with a folder of that name and moved archive into it.
// OneDrive's nesting is kept (R-2.17.6): docs leaves archive here, and the new
// folder is made in docs where docs sits here at first, archive/docs/notes.txt.
// Its baseline row follows docs out of archive. Left at
// archive/docs/notes.txt, it put the folder below archive in the baseline, so
// archive's move into it read as a move into archive's own subtree and waited
// on every pass. The moves finish with nothing moved on OneDrive.
func TestRunOnce_AFolderMadeInAFolderMovingBackFollowsIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-notes", "item-docs", "notes.txt", "notes\n")
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-n", "item-archive", "n.txt", "n\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs/notes.txt"), local("notes.txt")))
	require.NoError(t, os.Rename(local("docs"), local("archive/docs")))
	remote.deleteAt(t, "docs/notes.txt")
	remote.mkdirAt(t, "docs/notes.txt")
	remote.moveAt(t, "archive", "docs/notes.txt/archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	want := map[string]string{
		"docs": "/", "docs/notes.txt": "/", "docs/notes.txt/archive": "/", "docs/notes.txt/archive/n.txt": "n\n",
		"notes.txt": "notes\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// docs moved into archive here, while OneDrive made archive/docs, moved
// archive into docs and made docs/new.txt. OneDrive's nesting is kept
// (R-2.17.6): docs leaves archive here, archive moves into docs, and OneDrive's
// new folder and file are made in them. new.txt lands in docs where docs sits
// here at first, before it leaves archive; read as a file of the new folder
// OneDrive made at that path, it waited for that folder, the folder for docs
// to leave, and docs's move for new.txt: a cycle dropped on every pass. One
// sync converges with nothing moved on OneDrive and no cycle.
func TestRunOnce_AFileOneDriveMadeInAFolderMovingBackLandsInIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("archive/docs")))
	remote.mkdirAt(t, "archive/docs")
	remote.moveAt(t, "archive", "docs/archive")
	remote.addFile(t, "item-new", "item-docs", "new.txt", "new\n")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	want := map[string]string{
		"docs": "/", "docs/a.txt": "a\n", "docs/new.txt": "new\n", "docs/archive": "/", "docs/archive/docs": "/",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// The file b moved here into the folder p, a new folder b was made at its old
// path, and p moved into it. On OneDrive the file still holds the path the new
// folder needs, and the folder it goes to moves only once that folder is
// there: each waited for the other on every pass, while the new folder's own
// files were refused for want of it. The file steps aside on OneDrive first.
func TestRunOnce_AFileMovedIntoAFolderThatMovedIntoTheNewFolderAtItsPathConverges(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, into, want string }{
		{"into the folder itself", "p/c", "b/q/c"},
		{"into a folder inside it", "p/d/c", "b/q/d/c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-b", "root", "b", "bee\n")
			remote.addFolder("item-p", "root", "p")
			remote.addFolder("item-d", "item-p", "d")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			local := scenarioLocalPath(h.syncRoot)
			require.NoError(t, os.Rename(local("b"), local(tt.into)))
			syncfixture.WriteLocalFile(t, h.syncRoot, "b/inside.txt", "in\n")
			require.NoError(t, os.Rename(local("p"), local("b/q")))
			runScenarioUntilDone(t, h.eng)

			want := map[string]string{"b": "/", "b/inside.txt": "in\n", "b/q": "/", "b/q/d": "/", tt.want: "bee\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, h.syncRoot), "this computer")
			assert.Equal(t, tt.want, remote.pathOf("item-b"), "the file is still the item it was")
			assert.Equal(t, "b/q", remote.pathOf("item-p"), "the folder is still the item it was")
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// A folder deleted here while OneDrive made a file in it, and renamed the
// folder above it. The delete here is not a delete of what it never saw, so
// the folder comes back here with the new file. The file was planned as a
// download into the folder at its place before the rename, which nothing
// made there, and the rename waited for the download: no pass did anything.
func TestRunOnce_ANewFileInAFolderDeletedHereArrivesWhenOneDriveRenamesTheFolderAbove(t *testing.T) {
	t.Parallel()

	for _, newName := range []string{"q", "P"} {
		t.Run(newName, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-p", "root", "p")
			remote.addFile(t, "item-k", "item-p", "keep.txt", "keep\n")
			remote.addFolder("item-x", "item-p", "x")
			remote.addFile(t, "item-a", "item-x", "a.txt", "alpha\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			require.NoError(t, os.RemoveAll(scenarioLocalPath(h.syncRoot)("p/x")))
			remote.putFileAt(t, "p/x/new.txt", "new\n")
			remote.moveAt(t, "p", newName)
			runScenarioUntilDone(t, h.eng)

			want := map[string]string{
				newName: "/", newName + "/keep.txt": "keep\n", newName + "/x": "/", newName + "/x/new.txt": "new\n",
			}
			assert.Equal(t, want, harnessLocalTree(t, h.syncRoot), "this computer")
			assert.Equal(t, want, remote.tree(), "OneDrive")
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive, docs is moved to archive and its subfolder sub is then moved to
// docs, the path its parent left, before one sync. One sync finishes both
// moves on this computer: both sides end with the same tree, nothing is
// downloaded again, and no plan drops an action as a dependency cycle.
func TestRunOnce_SubfolderMovedOnOneDriveToThePathItsMovedParentLeftConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFolder("item-sub", "item-docs", "sub")
	remote.addFile(t, "item-inner", "item-sub", "inner.txt", "inner\n")
	remote.addFile(t, "item-kept", "item-docs", "kept.txt", "kept\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "docs", "archive")
	remote.moveAt(t, "archive/sub", "docs")
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded, "no move names a source the folder's move took away")

	want := map[string]string{"archive": "/", "archive/kept.txt": "kept\n", "docs": "/", "docs/inner.txt": "inner\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved back on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the folders are moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// nestingRotationCase is one rotation through nesting made on OneDrive: an
// entry moved into a folder, and the folder then moved to the entry's old
// path.
type nestingRotationCase struct {
	name        string
	entry, into string
	// folderTo is where the folder then moves.
	folderTo string
	want     map[string]string
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive docs is moved into archive and archive then to docs, or
// docs/a.txt into archive and archive onto docs/a.txt, or notes.txt into docs
// and docs onto notes.txt, before one sync. Here the entry still holds the
// path the folder's move lands on and was held for good with the folder's
// move. One sync moves the entry into the folder at the folder's path here
// and then the folder: both sides end with the same tree, nothing is moved
// back on OneDrive, uploaded or downloaded again, and no plan drops an
// action as a dependency cycle.
func TestRunOnce_ARotationThroughNestingMadeOnOneDriveConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []nestingRotationCase{
		{
			name: "a folder into a folder that takes its path", entry: "docs", into: "archive", folderTo: "docs",
			want: map[string]string{"docs": "/", "docs/docs": "/", "docs/docs/a.txt": "a\n", "notes.txt": "notes\n"},
		},
		{
			name: "a file into a folder moved onto its path", entry: "docs/a.txt", into: "archive", folderTo: "docs/a.txt",
			want: map[string]string{"docs": "/", "docs/a.txt": "/", "docs/a.txt/a.txt": "a\n", "notes.txt": "notes\n"},
		},
		{
			name: "a file into a folder moved onto its path at the top", entry: "notes.txt", into: "docs", folderTo: "notes.txt",
			want: map[string]string{
				"archive": "/", "notes.txt": "/", "notes.txt/a.txt": "a\n", "notes.txt/notes.txt": "notes\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runNestingRotationMadeOnOneDrive(t, &tc)
		})
	}
}

func runNestingRotationMadeOnOneDrive(t *testing.T, tc *nestingRotationCase) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, tc.entry, path.Join(tc.into, path.Base(tc.entry)))
	remote.moveAt(t, tc.into, tc.folderTo)
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the rotation")
	assert.Zero(t, superseded, "no move names a source a folder's move took away")

	assert.Equal(t, tc.want, remote.tree(), "OneDrive")
	assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved back on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the entries are moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// docs is moved into archive here while OneDrive moves archive into docs and
// notes.txt onto the path archive left: a rotation through nesting split
// across the two sides. OneDrive's moves are kept and this computer's undone
// (R-2.17.6), so here docs leaves archive first, archive then moves into
// docs, and notes.txt onto archive's old path, all in one plan. Without it, the
// move of docs out of archive would wait for the move onto archive's path, the
// path's own move for archive to leave, and archive's move for docs: a cycle
// dropped on every pass. One sync converges: both sides end
// with OneDrive's tree, nothing moved on OneDrive, uploaded or downloaded
// again, and no plan drops a cycle.
func TestRunOnce_ARotationThroughNestingSplitAcrossTheSidesKeepsOneDrivesNesting(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "archive", "docs/archive")
	remote.moveAt(t, "notes.txt", "archive")
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("archive/docs")))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)

	want := map[string]string{"docs": "/", "docs/a.txt": "a\n", "docs/archive": "/", "archive": "notes\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the entries are moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// An earlier sync parked d/c.md at d/c.swap-1.md for a swap on OneDrive, and
// OneDrive has since put that file at c.md, moved the file at c.md into d as
// d/c.md and moved d into e. Here the parked file leaves d for c.md, the file
// at c.md moves into d at d's path here, and d's move carries it into e, all
// in one plan. Without it, the file at c.md would wait for d's move, d for the parked
// file to leave, and the parked file for c.md: a cycle dropped on every pass
// (chaos seeds 189 and 232). One sync converges with nothing moved on
// OneDrive, uploaded or downloaded.
func TestRunOnce_AParkedFileLeavesItsFolderBeforeTheFolderMovesOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-c", "item-d", "c.swap-1.md", "c\n")
	remote.addFolder("item-e", "root", "e")
	remote.addFile(t, "item-r", "root", "c.md", "r\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "c.md", "t.md")
	remote.moveAt(t, "d/c.swap-1.md", "c.md")
	remote.moveAt(t, "d", "e/d")
	remote.moveAt(t, "t.md", "e/d/c.md")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)

	want := map[string]string{"c.md": "c\n", "e": "/", "e/d": "/", "e/d/c.md": "r\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the files are moved here, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.2
//
// Here x moved into Q as Q/renamed-x, with a file written into it, a new x
// was made and Q moved into it, while OneDrive moved Q into the old x.
// OneDrive's move wins, so the old x goes back onto x, which the new folder
// holds while holding the old x's source too. The new folder is renamed to
// a conflict copy and kept; the next pass moves the old x and Q out of it
// into place and uploads the new file into the old x. Without it, the old x
// would wait for good and every pass would fail the create of the new file,
// whose parent the baseline does not have (chaos seed 275). One sync converges:
// every file once, at OneDrive's place, and the conflict copy, empty now,
// on both sides.
func TestRunOnce_AFolderMovedBackOutOfANewFolderAtItsPathKeepsTheNewFolderAsAConflictCopy(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-xf", "item-x", "xf.txt", "xf\n")
	remote.addFolder("item-Q", "root", "Q")
	remote.addFile(t, "item-qf", "item-Q", "qf.txt", "qf\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("x"), local("Q/renamed-x")))
	require.NoError(t, os.WriteFile(local("Q/renamed-x/new.txt"), []byte("new\n"), 0o600))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local("Q"), local("x/Q")))
	remote.moveAt(t, "Q", "x/Q")

	runs, _ := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")

	tree := remote.tree()
	assert.Equal(t, tree, harnessLocalTree(t, syncRoot), "both sides end equal")
	var copies []string
	for p := range tree {
		if strings.HasPrefix(p, "x.conflict-") {
			copies = append(copies, p)
			delete(tree, p)
		}
	}
	assert.Len(t, copies, byPlanner(t, 1, 0), "the new folder, which holds nothing, is kept as one conflict copy; by item it gives way")
	want := map[string]string{"x": "/", "x/xf.txt": "xf\n", "x/new.txt": "new\n", "x/Q": "/", "x/Q/qf.txt": "qf\n"}
	assert.Equal(t, want, tree, "every file once, at OneDrive's place")
	assert.Equal(t, "x", remote.pathOf("item-x"), "the old x is the folder at x")
	assert.NotContains(t, logs.String(), "has not been synced yet")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.9, R-2.17.2
//
// OneDrive deleted the folder archive, which held a synced file, and moved
// notes.txt onto its path. The folder is unchanged here, so the plan deletes
// it here too, and the move of notes.txt onto archive waits for that delete
// and then runs here. Without it, a folder at a move's destination would make the move
// wait, while notes.txt was downloaded at archive and its copy here uploaded
// again: the file twice on both sides. One sync converges with notes.txt
// once, at archive, the folder's file in the recycle bin as OneDrive left it,
// and nothing uploaded or downloaded.
func TestRunOnce_AFileMovedOnOneDriveOntoAFolderItDeletedReplacesTheFolderHere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-old", "item-archive", "old.txt", "old\n")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.deleteAt(t, "archive")
	remote.moveAt(t, "notes.txt", "archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded)

	want := map[string]string{"archive": "notes\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "archive", remote.pathOf("item-notes"), "notes.txt is the item OneDrive moved")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "notes.txt is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.9, R-2.17.2
//
// OneDrive deleted the folder archive, which held a synced file, and moved
// the folder notes onto its path. SQLite reconciles archive as one folder
// replaced by another, so the plan deletes the old folder here (it is as
// synced) and the move of notes waits for that delete, and the delete of
// archive/old.txt stays at archive here, where the file is, rather than
// going into notes. Without it, the delete would be addressed at notes/old.txt and
// the move would wait for good. One sync converges with notes at archive,
// nothing uploaded or downloaded.
func TestRunOnce_AFolderMovedOnOneDriveOntoAFolderItDeletedReplacesTheFolderHere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-old", "item-archive", "old.txt", "old\n")
	remote.addFolder("item-notes", "root", "notes")
	remote.addFile(t, "item-n", "item-notes", "n.txt", "n\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.deleteAt(t, "archive")
	remote.moveAt(t, "notes", "archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded)

	want := map[string]string{"archive": "/", "archive/n.txt": "n\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "archive", remote.pathOf("item-notes"), "archive is the folder OneDrive moved")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "notes is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.9, R-2.17.6
//
// The folder docs was renamed docs2 here, carrying a.txt, while OneDrive
// deleted the folder archive and moved docs/a.txt onto its path. The row of
// a.txt is a local move, which names no OneDrive target, so the item ID
// places a.txt at archive on OneDrive: the moves compose, OneDrive's place
// wins, archive is deleted here and a.txt moved onto it, and docs is renamed
// docs2 on OneDrive. Without it, a.txt would have no OneDrive position: it would be
// downloaded at archive while its copy in docs2 went back to OneDrive as a
// new file. One sync converges with a.txt once on each side, nothing
// uploaded or downloaded.
func TestRunOnce_AFileOfAFolderRenamedHereMovedOnOneDriveOntoAFolderItDeletedEndsOnce(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("docs2")))
	remote.deleteAt(t, "archive")
	remote.moveAt(t, "docs/a.txt", "archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded)

	want := map[string]string{"archive": "a\n", "docs2": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "archive", remote.pathOf("item-a"), "a.txt is the item OneDrive moved")
	assert.Equal(t, "docs2", remote.pathOf("item-docs"), "docs is renamed on OneDrive")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "a.txt is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here the folder docs was renamed shared, while OneDrive renamed the folder
// archive to shared and moved docs/a.txt onto archive's old path. The two
// shared folders merge as one made on both sides, so SQLite never read
// archive's move, and a.txt, which OneDrive moved onto a path another synced
// item had, read as a new file there: it was downloaded at archive while its
// copy here went up again at shared/a.txt. The item ID places it at archive
// on OneDrive, so its moves compose: OneDrive's place wins and a.txt moves
// there here. One sync converges with a.txt once, nothing uploaded or
// downloaded.
func TestRunOnce_AFileOneDriveMovedOntoAPathItsFolderLeftWhileTheFolderMergedHereEndsOnce(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("shared")))
	remote.moveAt(t, "archive", "shared")
	remote.moveAt(t, "docs/a.txt", "archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded)

	want := map[string]string{"archive": "a\n", "shared": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "archive", remote.pathOf("item-a"), "a.txt is the item OneDrive moved")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "a.txt is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the folder archive was moved into docs, and docs then renamed to
// archive (a rotation through nesting), while OneDrive moved docs/a.txt into
// archive. SQLite pairs a local move only onto a path no synced item had, so
// it read docs as gone, deleted it on OneDrive, and a.txt, which this
// computer carried along in docs, went up again as a new file beside
// OneDrive's copy. The folder's identity places docs at archive here, and
// the rotation is replayed on OneDrive: archive moves into docs at the path
// docs has there, docs's move to archive then carries it, and a.txt moves
// here into archive/archive, where OneDrive keeps it. One sync converges
// with a.txt once, nothing uploaded or downloaded.
func TestRunOnce_AFolderRotatedThroughNestingHereIsRotatedOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("archive"), local("docs/archive")))
	require.NoError(t, os.Rename(local("docs"), local("archive")))
	remote.moveAt(t, "docs/a.txt", "archive/a.txt")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.LessOrEqual(t, runs, 2, "the syncs finish")
	assert.Zero(t, superseded)

	want := map[string]string{"archive": "/", "archive/archive": "/", "archive/archive/a.txt": "a\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "archive", remote.pathOf("item-docs"), "docs is renamed on OneDrive")
	assert.Equal(t, "archive/archive", remote.pathOf("item-archive"), "archive is moved into docs on OneDrive")
	assert.Equal(t, "archive/archive/a.txt", remote.pathOf("item-a"), "a.txt is the item OneDrive moved")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "a.txt is moved here, not downloaded")
	assert.Empty(t, remote.deletes, "nothing is deleted")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.8
//
// Here the folder archive was deleted and notes.txt moved onto its path,
// while OneDrive renamed notes.txt to final.txt. SQLite pairs a local move
// only onto a path no synced item had, so it read notes.txt at archive as
// new content and final.txt as a new file on OneDrive; the file's identity
// places it at archive here, so its moves compose: OneDrive's name wins,
// notes.txt is moved to final.txt here, and archive is deleted on OneDrive.
// Without it, final.txt would be downloaded and archive uploaded as a new file:
// the content twice on both sides. One sync converges with the file once,
// nothing uploaded or downloaded.
func TestRunOnce_AFileMovedHereOntoAFolderDeletedHereAndRenamedOnOneDriveEndsOnce(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Remove(local("archive")))
	require.NoError(t, os.Rename(local("notes.txt"), local("archive")))
	remote.moveAt(t, "notes.txt", "final.txt")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded)

	want := map[string]string{"final.txt": "notes\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "final.txt", remote.pathOf("item-notes"), "final.txt is the item OneDrive renamed")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloadsBefore, remote.downloads, "notes.txt is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.9, R-2.17.10
//
// OneDrive deleted the folder archive and moved notes.txt onto its path,
// while a new file was saved in archive here. The folder holds more than was
// synced, so it is renamed to a conflict copy with everything in it, the
// move of notes.txt lands at archive here, and the conflict copy goes to
// OneDrive as a new folder. Without it, notes.txt would be downloaded at archive
// while its copy here went back to OneDrive as a new file: the file twice on
// both sides. One sync converges with notes.txt once, at archive, and the
// new file kept in the conflict copy on both sides.
func TestRunOnce_AFolderWrittenIntoHereThatOneDriveReplacedByAMovedFileIsKeptAsAConflictCopy(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-old", "item-archive", "old.txt", "old\n")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.WriteFile(local("archive/new.txt"), []byte("new\n"), 0o600))
	remote.deleteAt(t, "archive")
	remote.moveAt(t, "notes.txt", "archive")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.LessOrEqual(t, runs, 2, "the conflict copy goes up in the sync after the rename")
	assert.Zero(t, superseded)

	tree := harnessLocalTree(t, syncRoot)
	assert.Equal(t, tree, remote.tree(), "both sides hold the same")
	assert.Equal(t, "notes\n", tree["archive"], "notes.txt is at archive")
	var copies []string
	for p, content := range tree {
		if content == "notes\n" && p != "archive" {
			copies = append(copies, p)
		}
		if strings.HasSuffix(p, "/new.txt") {
			assert.Equal(t, "new\n", content)
			assert.True(t, strings.HasPrefix(p, "archive.conflict"), "the new file is kept in the conflict copy: %s", p)
		}
	}
	assert.Empty(t, copies, "notes.txt is once on each side")
	// By item the folder comes back with only what OneDrive never had.
	assert.Len(t, tree, byPlanner(t, 4, 3), "notes.txt and the conflict copy with its files: %v", tree)
	assert.Contains(t, slices.Collect(maps.Values(tree)), "new\n", "the new file is kept")
	assert.Equal(t, "archive", remote.pathOf("item-notes"), "notes.txt is the item OneDrive moved")
	assert.Equal(t, downloadsBefore, remote.downloads, "notes.txt is moved here, not downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.1.7
//
// Three folders moved into each other's new folders here: H moved aside,
// Y/f moved into a new Y/f/a/f, Y moved into a new folder H as H/Y, and the
// old H into H/Y/f/a/H, while OneDrive kept all three. Y's move on OneDrive
// lands in the new H, at the path OneDrive still gives the old H, whose own
// target lies below Y: the old H moves aside on OneDrive first, the new H is
// made there and Y moved into it, and later passes do the same for f below
// Y and then move f and the old H into the new f/a. Without it, Y's move would wait
// while the old H held the path and the old H wait for Y, so every sync
// would leave the moves for the next one (or move Y into the old H on
// OneDrive). One sync converges: both sides hold the tree made here, each
// folder is the item that was moved there, so nothing was moved into or made
// inside an old folder on OneDrive, and nothing is uploaded or downloaded
// again.
func TestRunOnce_ThreeFoldersMovedIntoEachOthersNewFoldersConverge(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-H", "root", "H")
	remote.addFile(t, "item-h", "item-H", "h.txt", "h\n")
	remote.addFolder("item-Y", "root", "Y")
	remote.addFolder("item-f", "item-Y", "f")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("H"), local("H2")))
	require.NoError(t, os.Rename(local("Y/f"), local("tmp")))
	require.NoError(t, os.MkdirAll(local("Y/f/a"), 0o750))
	require.NoError(t, os.Rename(local("tmp"), local("Y/f/a/f")))
	require.NoError(t, os.Rename(local("Y"), local("tmp2")))
	require.NoError(t, os.Mkdir(local("H"), 0o750))
	require.NoError(t, os.Rename(local("tmp2"), local("H/Y")))
	require.NoError(t, os.Rename(local("H2"), local("H/Y/f/a/H")))
	want := harnessLocalTree(t, syncRoot)

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)

	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	for id, at := range map[string]string{"item-H": "H/Y/f/a/H", "item-Y": "H/Y", "item-f": "H/Y/f/a/f"} {
		assert.Equal(t, at, remote.pathOf(id), "%s is the folder moved there", id)
	}
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "the folders are moved on OneDrive, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.1.7
//
// f is moved into a new folder at its own path on each side: here into
// f/a/f, on OneDrive into f/b/f. OneDrive's place wins (R-2.17.6), so f moves
// to f/b/f here, and the new f made here and the one made on OneDrive are
// one folder by path: the create of the one made here adopts OneDrive's,
// f/a is made on OneDrive and f/b here. Planned without OneDrive's view of the path, which
// OneDrive's new f holds, that create would be superseded on every pass by the
// worker's freshness check, and f's move, waiting for f/b, would never come. One sync converges: both sides hold both new folders
// and f inside f/b, nothing is moved on OneDrive, and nothing is uploaded or
// downloaded again.
func TestRunOnce_AFolderMovedIntoDifferentNewFoldersAtItsOwnPathOnEachSideConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "f", "tmp")
	remote.mkdirAt(t, "f")
	remote.mkdirAt(t, "f/b")
	remote.moveAt(t, "tmp", "f/b/f")
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("f"), local("tmp")))
	require.NoError(t, os.MkdirAll(local("f/a"), 0o750))
	require.NoError(t, os.Rename(local("tmp"), local("f/a/f")))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")
	assert.Zero(t, superseded, "no create is superseded")

	want := map[string]string{"f": "/", "f/a": "/", "f/b": "/", "f/b/f": "/", "f/b/f/c.txt": "c\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "f is moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.9
//
// notes.txt is moved into docs here and renamed g.txt on OneDrive, while a
// new g.txt is made here: two different files given one name, one on each
// side. OneDrive's name wins for the moved file, and the new file is kept
// under a conflict name and uploaded: both sides end with the same tree,
// each content exactly once, and the moved file is still the item OneDrive
// renamed. Without it, the moved file would be downloaded at g.txt beside its copy in
// docs, and every later sync would plan the same again.
func TestRunOnce_AFileMadeHereUnderTheNameOneDriveGaveAMovedFileIsKeptAsAConflictCopy(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "notes.txt", "g.txt")
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("notes.txt"), local("docs/notes.txt")))
	require.NoError(t, os.WriteFile(local("g.txt"), []byte("new\n"), 0o600))

	runScenarioUntilDone(t, eng)

	tree := remote.tree()
	assert.Equal(t, tree, harnessLocalTree(t, syncRoot), "both sides end with the same tree")
	assert.Equal(t, "g.txt", remote.pathOf("item-notes"), "the moved file is the item OneDrive renamed")
	contents := map[string]int{}
	for p, content := range tree {
		if content != "/" {
			contents[content]++
			assert.NotEqual(t, "docs/notes.txt", p, "the moved file leaves docs")
		}
	}
	assert.Equal(t, map[string]int{"notes\n": 1, "new\n": 1}, contents, "each content once: the new file is kept, the moved one not copied")
	assert.Equal(t, 1, remote.uploads, "only the new file is uploaded")
	assert.Equal(t, downloadsBefore, remote.downloads, "the moved file is moved here, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// folderMadeHereCase is one way OneDrive takes a.txt out of docs while this
// computer moved it into a new folder docs/new.
type folderMadeHereCase struct {
	name string
	// movedTo is where OneDrive moves docs.
	movedTo string
	// recreate makes a new docs on OneDrive before a.txt is moved.
	recreate bool
	// target is where OneDrive then moves a.txt.
	target string
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive docs is moved away and its a.txt moved to the path docs left,
// into a new docs made there or onto that path itself, while on this computer
// a.txt was moved into a new folder docs/new before the sync. One sync
// finishes it, and no move is superseded: both sides end with the same tree,
// a.txt once, where OneDrive put it, and docs/new inside the folder it was
// made in, made on OneDrive; nothing is moved, deleted, uploaded or
// downloaded again, and no plan drops an action as a dependency cycle. The
// into case holds that the moves converge, with or without the wait that
// orders a.txt's move after docs's; the onto case holds that wait too
// (TestComposeMoves_FileMovedOnOneDriveOutOfAFolderMadeHereWaitsForItsFolder):
// without it, every pass drops a cycle.
func TestRunOnce_FileMovedOnOneDriveOutOfAFolderMadeHereConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []folderMadeHereCase{
		{name: "into the folder made at its folder's path", movedTo: "photos/photos", recreate: true, target: "docs/a.txt"},
		{name: "onto its folder's path", movedTo: "archive", target: "docs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runFileMovedOutOfAFolderMadeHere(t, &tc)
		})
	}
}

func runFileMovedOutOfAFolderMadeHere(t *testing.T, tc *folderMadeHereCase) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-moved", "item-docs", "a.txt", "moved\n")
	remote.addFile(t, "item-kept", "item-docs", "kept.txt", "kept\n")
	remote.addFolder("item-photos", "root", "photos")
	remote.addFile(t, "item-photo", "item-photos", "photo.jpg", "photo\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	remote.moveAt(t, "docs", tc.movedTo)
	if tc.recreate {
		remote.mkdirAt(t, "docs")
	}
	remote.moveAt(t, path.Join(tc.movedTo, "a.txt"), tc.target)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Mkdir(local("docs/new"), 0o750))
	require.NoError(t, os.Rename(local("docs/a.txt"), local("docs/new/a.txt")))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded, "no move names a source a folder's move took away")

	want := map[string]string{
		"photos": "/", "photos/photo.jpg": "photo\n", tc.movedTo: "/", path.Join(tc.movedTo, "kept.txt"): "kept\n",
		path.Join(tc.movedTo, "new"): "/", tc.target: "moved\n",
	}
	if tc.recreate {
		want[path.Dir(tc.target)] = "/"
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, tc.target, remote.pathOf("item-moved"), "a.txt is still the item OneDrive moved")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.Equal(t, []string{"new"}, remote.folderCreates, "the folder made here is made on OneDrive")
	assert.Empty(t, remote.deletes)
	assert.Empty(t, remote.retainedContents(), "nothing goes to OneDrive's recycle bin")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "a.txt is moved on this computer, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// docs/sub is renamed docs/sub2, docs is moved into photos as photos/photos, a
// new docs is made, and photos/photos/sub2/inner.txt is moved into the new
// docs, on this computer or on OneDrive, before one sync. One sync finishes
// the moves (assertOneSyncLeavesTree), each move made here is one move on
// OneDrive, and inner.txt is not downloaded again.
func TestRunOnce_FileMovedOutOfARenamedSubfolderIntoTheRecreatedFolderConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		onOneDrive bool
	}{
		{name: "made here"},
		{name: "made on OneDrive", onOneDrive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newSubfolderScenarioRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			downloadsBefore := remote.downloads
			var wantGraphMoves []string
			if tc.onOneDrive {
				remote.moveAt(t, "docs/sub", "docs/sub2")
				remote.moveAt(t, "docs", "photos/photos")
				remote.mkdirAt(t, "docs")
				remote.moveAt(t, "photos/photos/sub2/inner.txt", "docs/inner.txt")
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("docs/sub"), local("docs/sub2")))
				require.NoError(t, os.Rename(local("docs"), local("photos/photos")))
				require.NoError(t, os.Mkdir(local("docs"), 0o750))
				require.NoError(t, os.Rename(local("photos/photos/sub2/inner.txt"), local("docs/inner.txt")))
				wantGraphMoves = []string{"item-docs->photos", "item-sub->sub2", "item-inner->inner.txt"}
			}

			assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
				"photos": "/", "photos/photo.jpg": "photo\n", "photos/photos": "/",
				"photos/photos/kept.txt": "kept\n", "photos/photos/sub2": "/", "docs": "/", "docs/inner.txt": "inner\n",
			})
			assert.ElementsMatch(t, wantGraphMoves, remote.moves, "each move made here is one move on OneDrive")
			assert.Equal(t, downloadsBefore, remote.downloads, "inner.txt is moved, not downloaded again")
		})
	}
}

// vacatedPathCase is one side a scenario's moves are made on: its name, and
// the moves OneDrive receives when they are made here (nil when they are made
// on OneDrive, which receives none).
type vacatedPathCase struct {
	name           string
	onOneDrive     bool
	wantGraphMoves []string
}

// Validates: R-2.17.6, R-2.17.1
//
// docs/sub is renamed docs/sub2, docs is moved to archive, and
// archive/sub2/inner.txt is moved onto the path docs left, on this computer
// or on OneDrive, before one sync. No folder is made at docs, so nothing
// ordered inner.txt's move: made here, docs's move on OneDrive waited for
// inner.txt to leave it first and inner.txt's move onto docs for docs's, a
// cycle the planner dropped on every pass, and nothing moved on OneDrive.
// inner.txt's move now waits a pass (landsPastARelocatedFolder): docs's and
// sub's moves carry it, and the next pass moves it onto docs. One sync
// finishes it on either side (assertOneSyncLeavesTree), each move made here
// is one move on OneDrive, and inner.txt is moved, not downloaded again.
func TestRunOnce_FileMovedOutOfARenamedSubfolderOntoTheMovedFoldersPathConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []vacatedPathCase{
		{name: "made here", wantGraphMoves: []string{"item-sub->sub2", "item-docs->archive", "item-inner->docs"}},
		{name: "made on OneDrive", onOneDrive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newSubfolderScenarioRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			downloadsBefore := remote.downloads
			if tc.onOneDrive {
				remote.moveAt(t, "docs/sub", "docs/sub2")
				remote.moveAt(t, "docs", "archive")
				remote.moveAt(t, "archive/sub2/inner.txt", "docs")
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("docs/sub"), local("docs/sub2")))
				require.NoError(t, os.Rename(local("docs"), local("archive")))
				require.NoError(t, os.Rename(local("archive/sub2/inner.txt"), local("docs")))
			}

			assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
				"archive": "/", "archive/kept.txt": "kept\n", "archive/sub2": "/", "docs": "inner\n",
				"photos": "/", "photos/photo.jpg": "photo\n",
			})
			assert.ElementsMatch(t, tc.wantGraphMoves, remote.moves, "each move made here is one move on OneDrive")
			assert.Equal(t, downloadsBefore, remote.downloads, "inner.txt is moved, not downloaded again")
			assert.Equal(t, "docs", remote.pathOf("item-inner"), "inner.txt is still the item it was")
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive docs/sub is renamed docs/sub2, docs is moved to archive, photos
// is moved onto the path docs left, and archive/sub2/inner.txt is moved into
// it as docs/inner.txt, before one sync. No folder is made at docs: here the
// move of docs waited for inner.txt to leave it first, inner.txt's for
// photos's move onto docs, and that move for docs's, a cycle the planner
// dropped on every pass. inner.txt's move now waits a pass
// (landsPastARelocatedFolder), and the rename of sub, which runs inside docs
// before docs moves, no longer waits for photos's move as if it landed in
// photos. One sync finishes it (assertOneSyncLeavesTree), nothing is
// downloaded again, and OneDrive receives no move.
func TestRunOnce_FileMovedOutOfARenamedSubfolderIntoAFolderMovedOntoTheMovedFoldersPathConverges(t *testing.T) {
	t.Parallel()

	remote := newSubfolderScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	remote.moveAt(t, "docs/sub", "docs/sub2")
	remote.moveAt(t, "docs", "archive")
	remote.moveAt(t, "photos", "docs")
	remote.moveAt(t, "archive/sub2/inner.txt", "docs/inner.txt")

	assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"archive": "/", "archive/kept.txt": "kept\n", "archive/sub2": "/",
		"docs": "/", "docs/inner.txt": "inner\n", "docs/photo.jpg": "photo\n",
	})
	assert.Empty(t, remote.moves, "OneDrive receives no move")
	assert.Equal(t, downloadsBefore, remote.downloads, "nothing is downloaded again")
}

// Validates: R-2.17.6, R-2.17.1
//
// docs is moved to archive, a new docs is made, archive/sub is moved out of
// the moved folder to photos/sub, and photos/sub/inner.txt is moved into the
// new docs, on this computer or on OneDrive, before one sync. Made here, sub's
// move on OneDrive waited for inner.txt to leave it first, inner.txt's move
// for the new docs, the new docs for docs's move, and docs's move for sub to
// leave it, a cycle the planner dropped on every pass. inner.txt's move now
// waits a pass (landsPastARelocatedFolder): docs and sub move, the new docs
// is made, and the next pass moves inner.txt into it. One sync finishes it on
// either side (assertOneSyncLeavesTree), each move made here is one move on
// OneDrive, and inner.txt is moved, not uploaded or downloaded again.
func TestRunOnce_FileMovedOutOfASubfolderThatLeftTheMovedFolderIntoTheRemadeFolderConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []vacatedPathCase{
		{name: "made here", wantGraphMoves: []string{"item-docs->archive", "item-sub->sub", "item-inner->inner.txt"}},
		{name: "made on OneDrive", onOneDrive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newSubfolderScenarioRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			downloadsBefore := remote.downloads
			if tc.onOneDrive {
				remote.moveAt(t, "docs", "archive")
				remote.mkdirAt(t, "docs")
				remote.moveAt(t, "archive/sub", "photos/sub")
				remote.moveAt(t, "photos/sub/inner.txt", "docs/inner.txt")
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("docs"), local("archive")))
				require.NoError(t, os.Mkdir(local("docs"), 0o750))
				require.NoError(t, os.Rename(local("archive/sub"), local("photos/sub")))
				require.NoError(t, os.Rename(local("photos/sub/inner.txt"), local("docs/inner.txt")))
			}

			assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
				"archive": "/", "archive/kept.txt": "kept\n", "docs": "/", "docs/inner.txt": "inner\n",
				"photos": "/", "photos/photo.jpg": "photo\n", "photos/sub": "/",
			})
			assert.ElementsMatch(t, tc.wantGraphMoves, remote.moves, "each move made here is one move on OneDrive")
			assert.Equal(t, downloadsBefore, remote.downloads, "inner.txt is moved, not downloaded again")
			assert.Equal(t, "docs/inner.txt", remote.pathOf("item-inner"), "inner.txt is still the item it was")
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// On this computer docs is moved to archive, a new docs is made, inner.txt is
// moved from archive/sub into it and the emptied archive/sub is removed, while
// a new file is added to docs/sub on OneDrive, before one sync. One sync
// finishes it (assertOneSyncLeavesTree): inner.txt ends in the new docs and
// the new file in archive/sub on both sides, and each move made here is one
// move on OneDrive.
func TestRunOnce_FileMovedOutOfASubfolderRemovedHereButAddedToOnOneDriveConverges(t *testing.T) {
	t.Parallel()

	remote := newSubfolderScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("archive")))
	require.NoError(t, os.Mkdir(local("docs"), 0o750))
	require.NoError(t, os.Rename(local("archive/sub/inner.txt"), local("docs/inner.txt")))
	require.NoError(t, os.Remove(local("archive/sub")))
	remote.addFile(t, "item-new", "item-sub", "new.txt", "new\n")

	assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"photos": "/", "photos/photo.jpg": "photo\n", "archive": "/", "archive/kept.txt": "kept\n",
		"archive/sub": "/", "archive/sub/new.txt": "new\n", "docs": "/", "docs/inner.txt": "inner\n",
	})
	assert.ElementsMatch(t, []string{"item-docs->archive", "item-inner->inner.txt"}, remote.moves,
		"each move made here is one move on OneDrive")
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive the file x is moved to zz/a/x2, a folder x is made at the path
// it left and folder f is moved into the new x, before one sync. On this
// computer a file cannot carry f, so f's move waits for x's: one sync finishes
// it, with both sides holding the tree OneDrive has, and nothing moved or
// uploaded on OneDrive.
func TestRunOnce_FolderMovedOnOneDriveIntoAFolderMadeWhereAFileLeftConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-x", "root", "x", "x\n")
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")
	remote.addFolder("item-zz", "root", "zz")
	remote.addFolder("item-a", "item-zz", "a")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	remote.moveAt(t, "x", "zz/a/x2")
	remote.mkdirAt(t, "x")
	remote.moveAt(t, "f", "x/f")

	assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"zz": "/", "zz/a": "/", "zz/a/x2": "x\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n",
	})
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive x is moved to x2, folders x and x/sub are made at the path it
// left, and folder f is moved into x/sub, before one sync. On this computer
// the new x is made only once x has left (SQLite plans no create at a path
// the baseline still gives x), so f's move waits for the next pass rather
// than run after x's and find no x/sub. The new x/sub is made in the first
// pass inside the old x, whose move waits for the work below it, so x carries
// it to x2/sub and the next pass moves it to x/sub. One sync finishes it with
// no action superseded (assertChainOfNewFoldersConverges): both sides hold
// the tree OneDrive has, and nothing is moved or uploaded on OneDrive.
func TestRunOnce_FolderMovedOnOneDriveIntoAChainOfNewFoldersConverges(t *testing.T) {
	t.Parallel()

	assertChainOfNewFoldersConverges(t, newFolderPairScenarioRemote(t), "x2", map[string]string{
		"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/sub": "/", "x/sub/f": "/", "x/sub/f/c.txt": "c\n",
	})
}

// Validates: R-2.17.6, R-2.17.1
//
// On OneDrive x is moved deeper, to zz/a/x2, folders x and x/sub are made at
// the path it left, and folder f is moved into x/sub, before one sync. On
// this computer f, decided before x, moves into the x/sub made inside the old
// x, and x waits for that move; x then moves, carrying x/sub and f, and the
// next pass moves x/sub, with f in it, to the new x. One sync finishes it with
// no action superseded (assertChainOfNewFoldersConverges): both sides hold
// the tree OneDrive has, and nothing is moved or uploaded on OneDrive.
func TestRunOnce_FolderMovedOnOneDriveIntoNewFoldersWhereAFolderMovedDeeperLeftConverges(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-zz", "root", "zz")
	remote.addFolder("item-a", "item-zz", "a")
	assertChainOfNewFoldersConverges(t, remote, "zz/a/x2", map[string]string{
		"zz": "/", "zz/a": "/", "zz/a/x2": "/", "zz/a/x2/keep.txt": "keep\n",
		"x": "/", "x/sub": "/", "x/sub/f": "/", "x/sub/f/c.txt": "c\n",
	})
}

// assertChainOfNewFoldersConverges syncs remote's tree, then on OneDrive moves
// x to movedTo, makes folders x and x/sub at the path it left and moves f into
// x/sub, and asserts that one sync finishes it with no action superseded,
// both sides holding want (assertOneSyncLeavesTree), and nothing moved on
// OneDrive.
func assertChainOfNewFoldersConverges(t *testing.T, remote *moveScenarioRemote, movedTo string, want map[string]string) {
	t.Helper()

	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	remote.moveAt(t, "x", movedTo)
	remote.mkdirAt(t, "x")
	remote.mkdirAt(t, "x/sub")
	remote.moveAt(t, "f", "x/sub/f")

	superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, want)
	assert.Zero(t, superseded, "no move is planned before its folder exists here")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
}

// Validates: R-2.17.6, R-2.17.1
//
// Here x is renamed x2, a new x is made and f is moved into it, while X2,
// which OneDrive takes for the same name as x2, is made on OneDrive. The
// rename collides with X2, so x stays where OneDrive has it and waits, its
// way back held by the new x; f's move, which would land in the old x on
// OneDrive, waits with it: the sync moves and makes nothing on OneDrive. Once
// X2 is gone, one sync finishes it with no action superseded: both sides hold
// the tree made here, x and f are each moved once on OneDrive and the new x
// is made there, and no plan drops an action as a dependency cycle.
func TestRunOnce_MoveIntoAFolderMadeHereWaitsWhileOneDriveKeepsTheOldFolderThere(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFIntoANewXHere(t, syncRoot)
	inTheWay := remote.emptyFolderInTheWay(t, "X2")

	assertHeldUntilTheCollisionClears(t, eng, remote, syncRoot, logs, &collisionHold{
		inTheWay: inTheWay,
		want:     map[string]string{"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"},
		moves:    []string{"item-x->x2", "item-f->f"},
		creates:  []string{"x"},
	})
}

// Validates: R-2.17.6, R-2.17.1
//
// Here x is renamed x2, a new x is made and f is moved into it, while a
// folder named exactly x2 is made on OneDrive, before one sync. The two x2
// are one path, and the sync makes them one folder: keep.txt, which x held,
// moves into the x2 OneDrive made, and x stays where OneDrive has it, holding
// f. One sync finishes it with no action superseded: both sides hold the same
// tree, x is still the item at x on OneDrive, and keep.txt and f are each
// moved once there. By item the empty x2 OneDrive made gives way, and x moves
// there as it did here.
func TestRunOnce_MoveIntoAFolderMadeHereWhileOneDriveMakesTheRenamedPathConverges(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFIntoANewXHere(t, syncRoot)
	inTheWay := remote.emptyFolderInTheWay(t, "x2")
	want := map[string]string{"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"}
	if byItemInTests(t) {
		assertOneSyncSends(t, eng, remote, syncRoot, logs, &sentOnce{
			want:    want,
			deletes: []string{inTheWay.id},
			moves:   []string{"item-x->x2", "item-f->f"},
			creates: []string{"x"},
		})
		assert.Equal(t, "x2", remote.pathOf("item-x"), "x is moved, as the user moved it")
		assert.Equal(t, "x2/keep.txt", remote.pathOf("item-keep"))

		return
	}

	superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, want)
	assert.Zero(t, superseded)
	assert.Equal(t, "x", remote.pathOf("item-x"), "x stays where OneDrive has it")
	assert.Equal(t, "x/f", remote.pathOf("item-f"))
	assert.Equal(t, "x2/keep.txt", remote.pathOf("item-keep"))
	assert.ElementsMatch(t, []string{"item-keep->keep.txt", "item-f->f"}, remote.moves)
	assert.Empty(t, remote.folderCreates)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here x is renamed x2, a new x is made and the folder f is moved into it,
// while X2, which OneDrive takes for x2's name, and a file g.txt in f are made
// on OneDrive. f's move waits for x's, and so does g.txt's download, rebased
// to where f sits here: the plan holds every write rebased through a folder
// whose OneDrive move waits, and does not tell this one, a new file under a
// free name, from those the hold is for, such as a download that applies a
// move OneDrive made into the folder
// (TestRunOnce_AFileMovedOnOneDriveIntoAFolderWhoseMoveWaitsIsMovedHereOnce).
// This test pins the wait, which is the hold's cost, and its end: while X2
// lasts, the sync moves and makes nothing on OneDrive and g.txt waits there.
// Once X2 is gone, one sync finishes it: both sides hold the tree made here
// with g.txt in f, and f and g.txt are the items they were. The download may
// be superseded once, as a download below a folder that the same pass moves
// on OneDrive is without any collision, and is planned again in that sync.
func TestRunOnce_AFileMadeOnOneDriveInAFolderWhoseMoveWaitsIsDownloadedOnceItMoves(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFIntoANewXHere(t, syncRoot)
	inTheWay := remote.emptyFolderInTheWay(t, "X2")
	remote.addFile(t, "item-g", "item-f", "g.txt", "g\n")

	inTheWay.whileItWaits(t, func() {
		report := runScenarioPass(t, eng)
		assert.Zero(t, report.Superseded)
		assert.Empty(t, remote.moves)
		assert.Empty(t, remote.folderCreates)
		assert.NotContains(t, harnessLocalTree(t, syncRoot), "x/f/g.txt", "g.txt waits with f's move")
	})
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it once X2 is gone")
	assert.LessOrEqual(t, superseded, 1, "at most the download, planned again")
	want := map[string]string{
		"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n", "x/f/g.txt": "g\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.Equal(t, "x/f/g.txt", remote.pathOf("item-g"), "g.txt is still the item it was")
	assert.ElementsMatch(t, []string{"item-x->x2", "item-f->f"}, remote.moves)
	inTheWay.assertDeletesAre(t)
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here x is renamed x2, a new x is made, the file pf.txt is moved out of the
// folder P into it and P too, while X2, which OneDrive takes for x2's name, is
// made on OneDrive, pf.txt is deleted there and z.txt is moved into P under
// pf.txt's name. P's move waits for x's, and so does z.txt's move here into
// x/P: the download OneDrive's move would otherwise be applied as waits with
// it. Run, it wrote a second copy of z.txt into x/P while z.txt stayed here,
// and z.txt went back to OneDrive as a new file. While X2 lasts, z.txt stays
// where it is here. Once X2 is gone, one sync finishes it with no action
// superseded: both sides hold the tree made here with z.txt's content once,
// at x/P/pf.txt, the item OneDrive moved.
func TestRunOnce_AFileMovedOnOneDriveIntoAFolderWhoseMoveWaitsIsMovedHereOnce(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-pf", "item-P", "pf.txt", "pf\n")
	remote.addFile(t, "item-z", "root", "z.txt", "z\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("x"), local("x2")))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local("P/pf.txt"), local("x/pf.txt")))
	require.NoError(t, os.Rename(local("P"), local("x/P")))
	inTheWay := remote.emptyFolderInTheWay(t, "X2")
	remote.deleteAt(t, "P/pf.txt")
	remote.moveAt(t, "z.txt", "P/pf.txt")

	inTheWay.whileItWaits(t, func() {
		report := runScenarioPass(t, eng)
		assert.Zero(t, report.Superseded)
		here := harnessLocalTree(t, syncRoot)
		assert.Equal(t, "z\n", here["z.txt"], "z.txt stays here while its move waits")
		assert.NotContains(t, here, "x/P/pf.txt", "no second copy of z.txt")
	})
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it once X2 is gone")
	assert.Zero(t, superseded)
	want := map[string]string{
		"x2": "/", "x2/keep.txt": "keep\n", "f": "/", "f/c.txt": "c\n",
		"x": "/", "x/pf.txt": "pf\n", "x/P": "/", "x/P/pf.txt": "z\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x/P/pf.txt", remote.pathOf("item-z"), "z.txt is the item OneDrive moved")
	assert.Equal(t, 1, remote.uploads, "only pf.txt, deleted there and kept here, is uploaded")
	inTheWay.assertDeletesAre(t)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// moveFIntoANewXHere renames x to x2 on this computer, makes a new x and moves
// f into it.
func moveFIntoANewXHere(t *testing.T, syncRoot string) {
	t.Helper()

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("x"), local("x2")))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local("f"), local("x/f")))
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the synced file x2 is deleted, x is renamed x2, a new x is made and f
// is moved into it, before one sync. The sync makes x2 a new folder, as when
// OneDrive makes the renamed path itself
// (TestRunOnce_MoveIntoAFolderMadeHereWhileOneDriveMakesTheRenamedPathConverges):
// on OneDrive it deletes the file x2, makes the folder x2 and moves keep.txt,
// which x held, into it, and x stays where OneDrive has it, holding f. One
// sync finishes it with no action superseded: both sides hold the tree made
// here, x is still the item at x on OneDrive, and keep.txt and f are each
// moved once there.
func TestRunOnce_MoveIntoAFolderMadeHereAfterARenameOntoADeletedFileConverges(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFile(t, "item-x2", "root", "x2", "x2\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	require.NoError(t, os.Remove(scenarioLocalPath(syncRoot)("x2")))
	moveFIntoANewXHere(t, syncRoot)

	assertOneSyncSends(t, eng, remote, syncRoot, logs, &sentOnce{
		want:    map[string]string{"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"},
		deletes: []string{"item-x2"},
		moves:   byPlanner(t, []string{"item-keep->keep.txt", "item-f->f"}, []string{"item-x->x2", "item-f->f"}),
		creates: byPlanner(t, []string{"x2"}, []string{"x"}),
	})
	assert.Equal(t, byPlanner(t, "x", "x2"), remote.pathOf("item-x"), "the planner lets x stay; by item it moves as the user moved it")
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the synced file a/x is deleted, x is moved into a in its place, a is
// renamed b, a new x is made and f is moved into it, before one sync. On
// OneDrive x's move to b/x, which is a/x until a's move runs, waits for the
// file the plan deletes there, so x stays at x on OneDrive this pass, and f's
// move into the new x, decided while x waits, is taken back when x is
// deferred: run, it would land in the old x and be carried to b/x/f. One sync
// finishes it with no action superseded: both sides hold the tree made here,
// the file is deleted and the new x made on OneDrive, and a, x and f are each
// moved once there, f straight into the new x.
func TestRunOnce_MoveIntoAFolderMadeHereWhileTheOldFolderWaitsForADeleteConverges(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-a", "root", "a")
	remote.addFile(t, "item-w", "item-a", "x", "w\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Remove(local("a/x")))
	require.NoError(t, os.Rename(local("x"), local("a/x")))
	require.NoError(t, os.Rename(local("a"), local("b")))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local("f"), local("x/f")))

	assertOneSyncSends(t, eng, remote, syncRoot, logs, &sentOnce{
		want: map[string]string{
			"b": "/", "b/x": "/", "b/x/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n",
		},
		deletes: []string{"item-w"},
		moves:   []string{"item-a->b", "item-x->x", "item-f->f"},
		creates: []string{"x"},
	})
	assert.Equal(t, "b/x", remote.pathOf("item-x"), "x is still the item it was")
}

// heldMoveOutOfADeletedFolderCase is a folder P deleted here after f, which
// it held, was moved into a new x, while a rename made here collides with an
// entry made on OneDrive, so f's move waits.
type heldMoveOutOfADeletedFolderCase struct {
	name string
	// setup adds to OneDrive what the steps need beside P.
	setup func(t *testing.T, remote *moveScenarioRemote)
	// steps are the changes made here, local giving a path in the sync root.
	steps     func(t *testing.T, local func(string) string)
	collision string
	want      map[string]string
	moves     []string
	creates   []string
	deletes   []string
}

// Validates: R-2.17.2, R-2.17.6
//
// Here f, which the folder P holds, is moved into a new x and P is deleted,
// while f's move waits: x is renamed x2 and the rename collides with X2, made
// on OneDrive, or x is moved into a new y whose rename collides with Y2, which
// takes f's move back. On OneDrive P still holds f, so P's delete waits with
// f's move, and so does the delete of every folder above f: run, it deleted f
// with P, and once the collision was gone f was made and its content uploaded
// again as new items. The sync deletes, moves and makes nothing on OneDrive.
// Once the collision is gone, one sync finishes it with no action superseded:
// both sides hold the tree made here, f is moved once on OneDrive and is
// still the item it was, P is deleted after it, and nothing reaches the
// recycle bin.
func TestRunOnce_AFolderDeletedHereStaysOnOneDriveWhileAMoveOutOfItWaits(t *testing.T) {
	t.Parallel()

	xMovedTo := func(into string) map[string]string {
		return map[string]string{into: "/", into + "/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"}
	}
	for _, tc := range []heldMoveOutOfADeletedFolderCase{
		{
			name: "f's move waits for x",
			steps: func(t *testing.T, local func(string) string) {
				t.Helper()
				moveFOutOfPIntoANewX(t, local, "P/f")
				require.NoError(t, os.Remove(local("P")))
			},
			collision: "X2", want: xMovedTo("x2"),
			moves: []string{"item-x->x2", "item-f->f"}, creates: []string{"x"}, deletes: []string{"item-P"},
		},
		{
			name: "f's move waits for x, two folders deep",
			setup: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.addFolder("item-Q", "item-P", "Q")
				remote.move("item-f", "item-Q", "f")
			},
			steps: func(t *testing.T, local func(string) string) {
				t.Helper()
				moveFOutOfPIntoANewX(t, local, "P/Q/f")
				require.NoError(t, os.Remove(local("P/Q")))
				require.NoError(t, os.Remove(local("P")))
			},
			collision: "X2", want: xMovedTo("x2"),
			moves: []string{"item-x->x2", "item-f->f"}, creates: []string{"x"}, deletes: []string{"item-Q", "item-P"},
		},
		{
			name: "f's move taken back while x waits in a new y",
			setup: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.addFolder("item-y", "root", "y")
				remote.addFile(t, "item-yfile", "item-y", "y.txt", "y\n")
			},
			steps: func(t *testing.T, local func(string) string) {
				t.Helper()
				require.NoError(t, os.Rename(local("y"), local("y2")))
				require.NoError(t, os.Mkdir(local("y"), 0o750))
				require.NoError(t, os.Rename(local("x"), local("y/x")))
				require.NoError(t, os.Mkdir(local("x"), 0o750))
				require.NoError(t, os.Rename(local("P/f"), local("x/f")))
				require.NoError(t, os.Remove(local("P")))
			},
			collision: "Y2",
			want: map[string]string{
				"y2": "/", "y2/y.txt": "y\n", "y": "/", "y/x": "/", "y/x/keep.txt": "keep\n",
				"x": "/", "x/f": "/", "x/f/c.txt": "c\n",
			},
			moves: []string{"item-y->y2", "item-x->x", "item-f->f"}, creates: []string{"y", "x"}, deletes: []string{"item-P"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runHeldMoveOutOfADeletedFolder(t, &tc)
		})
	}
}

// moveFOutOfPIntoANewX renames x to x2 on this computer, makes a new x and
// moves f from source into it.
func moveFOutOfPIntoANewX(t *testing.T, local func(string) string, source string) {
	t.Helper()

	require.NoError(t, os.Rename(local("x"), local("x2")))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local(source), local("x/f")))
}

// Validates: R-2.17.6
//
// Here the file f, which the folder P holds, is moved into a new x while x's
// rename to x2 collides with X2, made on OneDrive, so f's move here waits;
// meanwhile OneDrive moves f out of P into X2, and:
//   - P is deleted here: its delete runs, and the store removes only P's row,
//     so the next pass still knows f;
//   - OneDrive moves z onto P/f, f's synced path: z's move here waits for
//     f's, as its commit would record z's row at that path and take f's,
//     and the next pass, no longer knowing f, downloaded it into X2 and
//     uploaded it again from x;
//   - z is moved onto P/f here while OneDrive moves it into x: its download
//     into x, where x sits here, waits with its move, as it wrote a second
//     copy of z beside the one here.
//
// While the collision lasts nothing is uploaded. Once X2 is renamed away,
// the syncs finish with each file once on each side, where OneDrive put it,
// still the item it was, and nothing uploaded.
func TestRunOnce_AFileWhoseMoveWaitsKeepsItsSyncedRowAndIsNeverCopied(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		local, remote func(t *testing.T, local func(string) string, remote *moveScenarioRemote)
		want          map[string]string
		paths         map[string]string
		deletes       []string
	}{
		{
			name: "P deleted here",
			local: func(t *testing.T, local func(string) string, _ *moveScenarioRemote) {
				t.Helper()
				require.NoError(t, os.Remove(local("P")))
			},
			remote: func(t *testing.T, _ func(string) string, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "P/f", "X2/f")
			},
			want:    map[string]string{"z": "z\n"},
			paths:   map[string]string{"item-f": "r1/f"},
			deletes: []string{"item-P"},
		},
		{
			name: "z moved onto P/f on OneDrive",
			remote: func(t *testing.T, _ func(string) string, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "P/f", "X2/f")
				remote.moveAt(t, "z", "P/f")
			},
			want:  map[string]string{"P": "/", "P/f": "z\n"},
			paths: map[string]string{"item-f": "r1/f", "item-z": "P/f"},
		},
		{
			name: "z moved onto P/f here and into x on OneDrive",
			local: func(t *testing.T, local func(string) string, _ *moveScenarioRemote) {
				t.Helper()
				require.NoError(t, os.Rename(local("z"), local("P/f")))
			},
			remote: func(t *testing.T, _ func(string) string, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "z", "x/z")
			},
			want:  map[string]string{"P": "/", "x/f": "f\n", "x2/z": "z\n"},
			paths: map[string]string{"item-f": "x/f", "item-z": "x2/z"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-x", "root", "x")
			remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
			remote.addFolder("item-P", "root", "P")
			remote.addFile(t, "item-f", "item-P", "f", "f\n")
			remote.addFile(t, "item-z", "root", "z", "z\n")
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			local := scenarioLocalPath(syncRoot)
			moveFOutOfPIntoANewX(t, local, "P/f")
			if tc.local != nil {
				tc.local(t, local, remote)
			}
			inTheWay := remote.emptyFolderInTheWay(t, "X2")
			tc.remote(t, local, remote)

			runScenarioPass(t, eng)
			assert.Zero(t, remote.uploads, "nothing is uploaded while f's move waits")

			want := map[string]string{"x": "/", "x2": "/", "x2/keep.txt": "keep\n"}
			deletes := tc.deletes
			if _, holdsF := remote.tree()["X2/f"]; inTheWay.givesWay && !holdsF {
				// Nothing was in X2, so x2 has the name already.
				deletes = append([]string{inTheWay.id}, deletes...)
			} else {
				if inTheWay.givesWay {
					// x2 and X2 are one name on OneDrive, and each side made one.
					want = map[string]string{"x": "/", "x2.conflict": "/", "x2.conflict/keep.txt": "keep\n"}
				}
				remote.moveAt(t, "X2", "r1")
				want["r1"] = "/"
			}
			runs, superseded := runScenarioUntilDone(t, eng)
			assert.LessOrEqual(t, runs, 2, "the syncs finish once X2 is renamed away")
			assert.Zero(t, superseded)
			if tc.paths["item-f"] == "r1/f" {
				want["r1/f"] = "f\n"
			}
			maps.Copy(want, tc.want)
			assert.Equal(t, want, undated(remote.tree()), "OneDrive")
			assert.Equal(t, want, undated(harnessLocalTree(t, syncRoot)), "this computer")
			for item, at := range tc.paths {
				assert.Equal(t, at, remote.pathOf(item), "%s is still the item it was", item)
			}
			assert.Zero(t, remote.uploads, "nothing is uploaded again")
			assert.ElementsMatch(t, deletes, remote.deletes)
			assert.Equal(t, slices.Contains(slices.Collect(maps.Keys(want)), "x2"), remote.pathOf("item-x") == "x2", "x is still the item it was")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.13
//
// Here x is renamed x2, a new x is made and f is moved into it out of P,
// which is left empty, while OneDrive deletes x and moves P onto its path.
// The new x here and P, which OneDrive moved there, are one folder by path:
// the new x takes P's item and the empty P here is deleted; x2, the synced x
// renamed here that OneDrive deleted, is kept, as a move is over a delete,
// and made again on OneDrive. One sync finishes it, with nothing moved or
// uploaded on OneDrive, and P and f still the items they were. Without it, P's
// move here would wait for good for the new x to leave the path.
func TestRunOnce_ANewFolderHereMergesWithTheFolderOneDriveMovedOntoItsPath(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	remote.addFile(t, "item-z", "root", "z", "z\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFOutOfPIntoANewX(t, scenarioLocalPath(syncRoot), "P/f")
	remote.deleteAt(t, "x")
	remote.moveAt(t, "P", "x")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{"x": "/", "x/f": "f\n", "x2": "/", "z": "z\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x", remote.pathOf("item-P"), "the folder is still the item OneDrive moved")
	assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.Equal(t, []string{"x2"}, remote.folderCreates, "only the kept x2 is made on OneDrive")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.13
//
// Here e is deleted and an empty e made in its place, while OneDrive renames
// e to e2, moves the empty d onto e and puts something new into it. The new e here takes
// d's item, so what OneDrive added lands in the new e. Sent to the old copy
// of d, which the same plan deletes, it kept d from going: d came back on
// both sides, and with a new folder the sync failed on "folder still
// contains files that are not on OneDrive".
func TestRunOnce_WhatOneDriveAddedToAMergedFolderLandsInTheNewFolderHere(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		added func(t *testing.T, remote *moveScenarioRemote)
		want  map[string]string
	}{
		{
			name: "a file",
			added: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.putFileAt(t, "e/b", "b\n")
			},
			want: map[string]string{"e": "/", "e/b": "b\n", "e2": "/", "z": "z\n"},
		},
		{
			name: "a folder with a file",
			added: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.mkdirAt(t, "e/s")
				remote.putFileAt(t, "e/s/b", "b\n")
			},
			want: map[string]string{"e": "/", "e/s": "/", "e/s/b": "b\n", "e2": "/", "z": "z\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-d", "root", "d")
			remote.addFolder("item-e", "root", "e")
			remote.addFile(t, "item-z", "root", "z", "z\n")
			eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Remove(local("e")))
			require.NoError(t, os.Mkdir(local("e"), 0o700))
			remote.moveAt(t, "e", "e2")
			remote.moveAt(t, "d", "e")
			tc.added(t, remote)

			runs, superseded := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it")
			assert.Zero(t, superseded)
			assert.Equal(t, tc.want, remote.tree(), "OneDrive")
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "e", remote.pathOf("item-d"), "the folder is still the item OneDrive moved")
			assert.Empty(t, remote.folderCreates, "nothing is made on OneDrive")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.10, R-2.17.6
//
// Here x is renamed x2, a new x is made and f is moved into it, while X2,
// which OneDrive takes for x2's name, is made on OneDrive, so x's move
// waits; a file g is made in the new x here and one in the old x on
// OneDrive. The two are in different folders: OneDrive's g is downloaded
// into x2, where the old x sits here, and nothing is renamed to a conflict
// copy. The copy, rebased to x2/g with the download, found nothing to keep
// the first sync and renamed the downloaded g every sync after. Once X2 is
// gone, the syncs finish with both files on both sides and no conflict copy.
func TestRunOnce_AFileOneDriveMadeInAFolderWhoseMoveWaitsIsDownloadedWithoutAConflictCopy(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFIntoANewXHere(t, syncRoot)
	syncfixture.WriteLocalFile(t, syncRoot, "x/g", "here\n")
	inTheWay := remote.emptyFolderInTheWay(t, "X2")
	remote.addFile(t, "item-g", "item-x", "g", "online\n")

	for range 2 {
		runScenarioPass(t, eng)
		local := harnessLocalTree(t, syncRoot)
		assert.Equal(t, "online\n", local["x2/g"], "OneDrive's g is downloaded into the old x")
		assert.Equal(t, "here\n", local["x/g"], "the g made here stays in the new x")
		for p := range local {
			assert.NotContains(t, p, ".conflict-", "nothing is kept as a conflict copy")
		}
	}

	inTheWay.clear(t)
	_, superseded := runScenarioUntilDone(t, eng)
	assert.Zero(t, superseded)
	want := map[string]string{
		"x2": "/", "x2/keep.txt": "keep\n", "x2/g": "online\n",
		"x": "/", "x/g": "here\n", "x/f": "/", "x/f/c.txt": "c\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x2/g", remote.pathOf("item-g"), "OneDrive's g is still the item it was")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// runHeldMoveOutOfADeletedFolder syncs once while OneDrive holds
// tc.collision and asserts that nothing is deleted, moved or made there and
// that f stays in P. It then deletes the collision and asserts that one sync
// finishes it with no action superseded, both sides holding tc.want, exactly
// tc.moves, tc.creates and tc.deletes sent to OneDrive, f still the item it
// was, nothing uploaded or recycled, no plan dropping an action as a
// dependency cycle, and a quiet next plan.
func runHeldMoveOutOfADeletedFolder(t *testing.T, tc *heldMoveOutOfADeletedFolderCase) {
	t.Helper()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-P", "root", "P")
	remote.move("item-f", "item-P", "f")
	if tc.setup != nil {
		tc.setup(t, remote)
	}
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	heldAt := remote.pathOf("item-f")
	tc.steps(t, scenarioLocalPath(syncRoot))
	inTheWay := remote.emptyFolderInTheWay(t, tc.collision)

	inTheWay.whileItWaits(t, func() {
		report := runScenarioPass(t, eng)
		assert.Zero(t, report.Superseded)
		assert.Empty(t, remote.deletes, "P is not deleted on OneDrive while it holds f")
		assert.Empty(t, remote.retainedContents(), "nothing reaches the recycle bin")
		assert.Equal(t, heldAt, remote.pathOf("item-f"), "f stays where OneDrive has it")
		assert.Empty(t, remote.moves)
		assert.Empty(t, remote.folderCreates)
	})
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it once %s is gone", tc.collision)
	assert.Zero(t, superseded)
	assert.Equal(t, tc.want, remote.tree(), "OneDrive")
	assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
	assert.ElementsMatch(t, tc.moves, remote.moves, "each move made here is one move on OneDrive")
	assert.ElementsMatch(t, tc.creates, remote.folderCreates)
	inTheWay.assertDeletesAre(t, tc.deletes...)
	assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.Empty(t, remote.retainedContents(), "nothing reaches the recycle bin")
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2, R-2.17.6
//
// On OneDrive x is renamed x2, a new x is made, f is moved out of the folder P
// into it and P is deleted, before one sync. On this computer f's move into
// the new x waits for the next pass, which sees x moved away and the new x
// made, so P, which still holds f here, waits with it: run, its delete failed
// on every pass of the sync, as the folder is not empty. One sync finishes it
// with no action superseded or failed: both sides hold OneDrive's tree, f is
// moved here and not downloaded again, and nothing is sent to OneDrive.
func TestRunOnce_AFolderDeletedOnOneDriveStaysHereWhileAMoveOutOfItWaits(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-P", "root", "P")
	remote.move("item-f", "item-P", "f")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	remote.moveAt(t, "x", "x2")
	remote.mkdirAt(t, "x")
	remote.moveAt(t, "P/f", "x/f")
	remote.deleteAt(t, "P")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, downloadsBefore, remote.downloads, "nothing is downloaded again")
	assert.Empty(t, remote.moves)
	assert.Empty(t, remote.deletes)
	assert.Empty(t, remote.folderCreates)
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2, R-2.17.6
//
// Here the folder A is renamed B, the file a1.txt in it is edited and new.txt
// made, and f, which B/P holds, is moved into a new x while B/P is deleted; x
// is renamed x2 and the rename collides with X2, made on OneDrive, so f's
// move waits and so does P's delete. SQLite plans the edited a1.txt as a
// delete of A/a1.txt, which runs before A's rename, and an upload of
// B/a1.txt after it. The rename carries P, and f, along, so it does not wait
// with P's delete: every sync while the collision lasts leaves A renamed B on
// OneDrive with the edited a1.txt and new.txt in it and f still in P. Held
// with P's delete, the rename and both uploads waited for as long as the
// collision lasted, while the delete of a1.txt ran, so OneDrive held no
// a1.txt at all. Once X2 is gone, one sync finishes it with no action
// superseded: both sides hold the tree made here, f is moved once and is
// still the item it was, P is deleted after it, and only a1.txt's old version
// reaches the recycle bin. The filesystem records no birth times, which is
// what makes the edited a1.txt new content (R-2.17.1): with a birth time it
// is the item, its edit uploaded to it, and nothing of it is deleted.
func TestRunOnce_AFolderRenamedHereIsRenamedOnOneDriveWhileAMoveOutOfAFolderDeletedInItWaits(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-A", "root", "A")
	remote.addFolder("item-P", "item-A", "P")
	remote.move("item-f", "item-P", "f")
	remote.addFile(t, "item-a1", "item-A", "a1.txt", "a1\n")
	eng, syncRoot, logs := newRecreateScenarioEngineWithoutBirthTimes(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("A"), local("B")))
	require.NoError(t, os.WriteFile(local("B/a1.txt"), []byte("a1 edited\n"), 0o600))
	require.NoError(t, os.WriteFile(local("B/new.txt"), []byte("new\n"), 0o600))
	moveFOutOfPIntoANewX(t, local, "B/P/f")
	require.NoError(t, os.Remove(local("B/P")))
	inTheWay := remote.emptyFolderInTheWay(t, "X2")

	inTheWay.whileItWaits(t, func() {
		for sync := 1; sync <= 2; sync++ {
			report := runScenarioPass(t, eng)
			assert.Zero(t, report.Superseded, "sync %d", sync)
			assert.Equal(t, "B", remote.pathOf("item-A"), "sync %d renames A on OneDrive", sync)
			tree := remote.tree()
			assert.Equal(t, "a1 edited\n", tree["B/a1.txt"], "sync %d leaves the edited a1.txt on OneDrive", sync)
			assert.Equal(t, "new\n", tree["B/new.txt"], "sync %d", sync)
			assert.Equal(t, "B/P/f", remote.pathOf("item-f"), "sync %d keeps f in P on OneDrive", sync)
			assert.Equal(t, []string{"item-a1"}, remote.deletes, "sync %d deletes only a1.txt's old copy", sync)
			assert.Equal(t, []string{"a1\n"}, remote.recycled, "sync %d recycles only a1.txt's old copy", sync)
		}
	})
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it once X2 is gone")
	assert.Zero(t, superseded)
	want := map[string]string{
		"B": "/", "B/a1.txt": "a1 edited\n", "B/new.txt": "new\n",
		"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.ElementsMatch(t, []string{"item-A->B", "item-x->x2", "item-f->f"}, remote.moves)
	assert.Equal(t, []string{"x"}, remote.folderCreates)
	if byItemInTests(t) {
		// The folder a1.txt is in says which item it is, without a birth time.
		assert.Equal(t, "B/a1.txt", remote.pathOf("item-a1"), "a1.txt is still the item it was")
		inTheWay.assertDeletesAre(t, "item-P")
		assert.Empty(t, remote.recycled)
	} else {
		assert.Equal(t, []string{"item-a1", "item-P"}, remote.deletes)
		assert.Equal(t, []string{"a1\n"}, remote.recycled, "only a1.txt's old copy is recycled")
	}
	assert.Equal(t, 2, remote.uploads, "a1.txt and new.txt, once each")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2, R-2.17.6
//
// The same on OneDrive before one sync: A renamed B, B/a1.txt edited, x
// renamed x2, a new x made, B/P/f moved into it and B/P deleted. On this
// computer f's move into the new x waits a pass, and so does the delete of P,
// which holds f here, but A's rename here carries P and f along and does not
// wait with it. One sync finishes it with no action superseded or failed:
// both sides hold OneDrive's tree, only the edited a1.txt is downloaded, and
// nothing is sent to OneDrive.
func TestRunOnce_AFolderRenamedOnOneDriveIsRenamedHereWhileAMoveOutOfAFolderDeletedInItWaits(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-A", "root", "A")
	remote.addFolder("item-P", "item-A", "P")
	remote.move("item-f", "item-P", "f")
	remote.addFile(t, "item-a1", "item-A", "a1.txt", "a1\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	remote.moveAt(t, "A", "B")
	remote.putFileAt(t, "B/a1.txt", "a1 edited\n")
	remote.moveAt(t, "x", "x2")
	remote.mkdirAt(t, "x")
	remote.moveAt(t, "B/P/f", "x/f")
	remote.deleteAt(t, "B/P")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{
		"B": "/", "B/a1.txt": "a1 edited\n", "x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, downloadsBefore+1, remote.downloads, "only the edited a1.txt is downloaded")
	assert.Empty(t, remote.moves)
	assert.Empty(t, remote.deletes)
	assert.Empty(t, remote.folderCreates)
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2, R-2.17.6
//
// Here the file K is replaced by a folder K, f is moved out of the folder P
// into it and P is deleted, while K is edited on OneDrive. The plan keeps both
// K: the folder made here is renamed to a conflict copy, and the work below K
// waits for the next pass, f's move into it included, so P, which still holds
// f on OneDrive, waits with it: run, P's delete took f into the recycle bin
// and f and its file were made again as new items. One sync finishes it with
// no action superseded: f is moved once into the conflict copy and is still
// the item it was, P is deleted after it, OneDrive keeps its edited K with
// its old version in its history, and nothing reaches the recycle bin.
func TestRunOnce_AFolderDeletedHereStaysOnOneDriveWhileAMoveOutOfItWaitsBelowAKeptConflict(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-P", "root", "P")
	remote.move("item-f", "item-P", "f")
	remote.addFile(t, "item-K", "root", "K", "k\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Remove(local("K")))
	require.NoError(t, os.Mkdir(local("K"), 0o750))
	require.NoError(t, os.Rename(local("P/f"), local("K/f")))
	require.NoError(t, os.Remove(local("P")))
	remote.putFileAt(t, "K", "k edited\n")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	require.Len(t, remote.folderCreates, 1, "the conflict copy of the folder K")
	kept := remote.folderCreates[0]
	assert.True(t, strings.HasPrefix(kept, "K.conflict-"), "the folder made here is kept as %s", kept)
	want := map[string]string{
		"K": "k edited\n", kept: "/", kept + "/f": "/", kept + "/f/c.txt": "c\n", "x": "/", "x/keep.txt": "keep\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, kept+"/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.Equal(t, kept+"/f/c.txt", remote.pathOf("item-c"))
	assert.Equal(t, []string{"item-f->f"}, remote.moves, "f is moved once")
	assert.Equal(t, []string{"item-P"}, remote.deletes)
	assert.Empty(t, remote.recycled, "nothing reaches the recycle bin")
	assert.Equal(t, []string{"k\n"}, remote.retainedContents(), "K's old version stays in its history")
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2, R-2.17.6
//
// Here f, which the folder P holds, is moved into a new x whose rename
// collides with X2, made on OneDrive, so f's move waits, and the file z.txt is
// renamed onto a path that OneDrive keeps for f until f's move runs: P itself,
// once P is deleted here, or f's own old path in P. SQLite cannot pair the
// rename while OneDrive holds another item at that path, so it plans an upload
// there and z.txt's delete on OneDrive, and the upload waits with f's move. The
// delete waits with the upload: run, it left OneDrive without z.txt's content
// for as long as the collision lasted. While it lasts, the sync deletes,
// moves, makes and uploads nothing on OneDrive, and z.txt is still there. Once
// the collision is gone, one sync finishes it with no action superseded: both
// sides hold the tree made here, and f is moved once on OneDrive and is still
// the item it was.
func TestRunOnce_AFileRenamedHereOntoAPathAWaitingMoveLeavesStaysOnOneDriveUntilItsUploadRuns(t *testing.T) {
	t.Parallel()

	for _, tc := range renamedOntoAWaitingMovesPathCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newRenamedOntoAWaitingMovesPathRemote(t)
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			tc.makeChangesHere(t, scenarioLocalPath(syncRoot))
			inTheWay := remote.emptyFolderInTheWay(t, "X2")

			inTheWay.whileItWaits(t, func() {
				report := runScenarioPass(t, eng)
				assert.Zero(t, report.Superseded)
				assert.Equal(t, "z.txt", remote.pathOf("item-z"), "z.txt stays on OneDrive while its upload waits")
				assert.Empty(t, remote.deletes)
				assert.Empty(t, remote.moves)
				assert.Empty(t, remote.folderCreates)
				assert.Zero(t, remote.uploads)
			})
			runs, superseded := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it once X2 is gone")
			assert.Zero(t, superseded)
			want := tc.wantTree()
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
			assert.Equal(t, []string{"item-f->f"}, filterMoves(remote.moves, "item-f"), "f is moved once")
			if byItemInTests(t) {
				assert.Equal(t, tc.at, remote.pathOf("item-z"), "z.txt is moved, still the item it was")
				assert.Zero(t, remote.uploads, "nothing is uploaded again")
				inTheWay.assertDeletesAre(t, tc.deletes...)
			}
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// The same two renames of z.txt, with X2 gone and OneDrive refusing, once,
// the create of the new x in the sync that plans f's move into it and the
// upload at the path f leaves. The move waits for the create, the upload for
// the move, and z.txt's delete for the upload, which carries its content, so
// none of them runs while the create fails: run before the upload, the
// delete left OneDrive with no copy of z.txt's content after that sync. After
// every sync z.txt's content is on OneDrive, and once the refused create's
// retry is due the syncs finish with both sides holding the tree made here.
func TestRunOnce_AFileRenamedHereOntoAPathAWaitingMoveLeavesStaysOnOneDriveWhileACreateBeforeItsUploadFails(t *testing.T) {
	t.Parallel()

	for _, tc := range renamedOntoAWaitingMovesPathCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newRenamedOntoAWaitingMovesPathRemote(t)
			logs := &syncfixture.SyncLockedBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
			eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
			clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			runScenarioPass(t, eng)
			tc.makeChangesHere(t, scenarioLocalPath(syncRoot))
			inTheWay := remote.emptyFolderInTheWay(t, "X2")
			inTheWay.whileItWaits(t, func() {
				runScenarioPass(t, eng)
				assertOneDriveHolds(t, remote, "z\n", "while the collision lasts")
			})
			dropping := countDeletesDropping(remote, "z\n")
			var creates atomic.Int32
			remote.mu.Lock()
			remote.refuseCreate = func(_, name string) error {
				if name != "x" || creates.Add(1) > 1 {
					return nil
				}
				return &graph.GraphError{StatusCode: http.StatusBadRequest, Code: "invalidRequest", Err: graph.ErrBadRequest}
			}
			remote.mu.Unlock()

			report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.Equal(t, 1, report.Failed, "the refused create: %v", report.Errors)
			assertOneDriveHolds(t, remote, "z\n", "after the sync whose create OneDrive refused")
			for run := 1; report.LeftWork().Any(); run++ {
				require.LessOrEqual(t, run, scenarioRunLimit, "the syncs never finish: %+v", report.LeftWork())
				clock.Advance(time.Hour)
				report = runScenarioPass(t, eng)
				assertOneDriveHolds(t, remote, "z\n", "after sync %d", run)
			}
			assert.Zero(t, dropping(), "no delete leaves OneDrive without z.txt's content")
			want := tc.wantTree()
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// Here the file f in P is deleted and z.txt renamed onto its path, while
// OneDrive renames P to q or moves it into x. SQLite cannot pair the rename,
// as OneDrive keeps f at that path, so it plans an upload there, which goes
// to where OneDrive has P, and z.txt's delete on OneDrive. The upload would
// land on f, which OneDrive keeps until f's delete runs, so it waits a pass,
// and z.txt's delete waits with it: run in the first pass, it left OneDrive
// without z.txt's content until the second. No delete the sync sends leaves
// OneDrive without z.txt's content, and one sync finishes it: both sides hold
// P where OneDrive put it, with z.txt's content at f.
func TestRunOnce_AFileRenamedHereOntoADeletedFileInAFolderMovedOnOneDriveStaysThereUntilItsUploadRuns(t *testing.T) {
	t.Parallel()

	for _, movedTo := range []string{"q", "x/P"} {
		t.Run("P moved to "+movedTo, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-x", "root", "x")
			remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
			remote.addFolder("item-P", "root", "P")
			remote.addFile(t, "item-f", "item-P", "f", "f\n")
			remote.addFile(t, "item-z", "root", "z.txt", "z\n")
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Remove(local("P/f")))
			require.NoError(t, os.Rename(local("z.txt"), local("P/f")))
			remote.moveAt(t, "P", movedTo)
			dropping := countDeletesDropping(remote, "z\n")

			runs, _ := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it")
			assert.Zero(t, dropping(), "no delete leaves OneDrive without z.txt's content")
			want := map[string]string{"x": "/", "x/keep.txt": "keep\n", movedTo: "/", movedTo + "/f": "z\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, movedTo, remote.pathOf("item-P"), "P is still the item it was")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// An item is moved into a new folder made at its own path, before one sync:
// the file g.txt into a new folder g.txt, or the folder f, with c.txt in it,
// into a new folder f, each here or on OneDrive. The side that has the item at
// that path keeps it there until it moves, and the item moves into the
// folder, so it first moves aside there to a free name beside its path, and
// a later pass makes the folder at the path it left and moves the item into
// it. Waiting for itself, the file stayed where it was on every sync, and the
// folder's move and the create of the folder it lands in waited for each
// other, a cycle dropped on every pass. One sync finishes it: both sides hold
// the tree the user made, the item is still the item it was, and nothing is
// uploaded or downloaded again.
func TestRunOnce_AnItemMovedIntoANewFolderAtItsOwnPathMovesAsideFirst(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, item, at, into string
		onOneDrive           bool
		want                 map[string]string
	}{
		{
			name: "a file, here", item: "item-g", at: "g.txt", into: "g.txt/g.txt",
			want: map[string]string{"x": "/", "x/keep.txt": "keep\n", "f": "/", "f/c.txt": "c\n", "g.txt": "/", "g.txt/g.txt": "g\n"},
		},
		{
			name: "a folder, here", item: "item-f", at: "f", into: "f/f",
			want: map[string]string{"x": "/", "x/keep.txt": "keep\n", "f": "/", "f/f": "/", "f/f/c.txt": "c\n", "g.txt": "g\n"},
		},
		{
			name: "a file, on OneDrive", item: "item-g", at: "g.txt", into: "g.txt/g.txt", onOneDrive: true,
			want: map[string]string{"x": "/", "x/keep.txt": "keep\n", "f": "/", "f/c.txt": "c\n", "g.txt": "/", "g.txt/g.txt": "g\n"},
		},
		{
			name: "a folder, on OneDrive", item: "item-f", at: "f", into: "f/f", onOneDrive: true,
			want: map[string]string{"x": "/", "x/keep.txt": "keep\n", "f": "/", "f/f": "/", "f/f/c.txt": "c\n", "g.txt": "g\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newFolderPairScenarioRemote(t)
			remote.addFile(t, "item-g", "root", "g.txt", "g\n")
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			uploads, downloads := remote.uploads, remote.downloads
			if tc.onOneDrive {
				remote.moveAt(t, tc.at, "aside")
				remote.mkdirAt(t, tc.at)
				remote.moveAt(t, "aside", tc.into)
			} else {
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local(tc.at), local("aside")))
				require.NoError(t, os.Mkdir(local(tc.at), 0o750))
				require.NoError(t, os.Rename(local("aside"), local(tc.into)))
			}

			runs, superseded := runScenarioUntilDone(t, eng)
			assert.Equal(t, 1, runs, "one sync finishes it")
			assert.Zero(t, superseded)
			assert.Equal(t, tc.want, remote.tree(), "OneDrive")
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, tc.into, remote.pathOf(tc.item), "the item is still the item it was")
			assert.Equal(t, uploads, remote.uploads, "nothing is uploaded again")
			assert.Equal(t, downloads, remote.downloads, "nothing is downloaded again")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the folder P is moved into x, x is renamed P, so the old P sits at
// P/P, and the file f in it is edited. SQLite cannot pair x's rename while
// OneDrive keeps the old P at P, so it plans x's delete and a new folder P,
// and the old P's move lands in that folder at its own path: the old P moves
// aside on OneDrive first, and the upload of the edited f, below where the
// old P is going, waits with it. Run, the upload found no folder there and
// failed on every pass, and the delete of f's old copy and the old P's move
// waited for it. One sync finishes it: both sides hold the tree made here,
// the old P is still the folder it was, and f's edit is on OneDrive.
func TestRunOnce_AFolderMovedIntoTheFolderThatTakesItsPathConvergesWithAnEditInIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("P"), local("x/P")))
	require.NoError(t, os.Rename(local("x"), local("P")))
	require.NoError(t, os.WriteFile(local("P/P/f"), []byte("f edited\n"), 0o600))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{"P": "/", "P/keep.txt": "keep\n", "P/P": "/", "P/P/f": "f edited\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "P/P", remote.pathOf("item-P"), "the old P is still the folder it was")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here the folder f, with c.txt in it, is moved into a new folder at its own
// path: deeper (f/a/f, with the new folder f/a between), beside a new file
// (f/f, with f/new.txt), or deeper below a folder Y renamed Z in the same
// sync (Z/f/a/f, or Z/P/f/a/f with P between), and OneDrive refuses, once or
// not at all, the move that takes the old f aside. Nothing is made at or
// below f's path, where the new folder goes, until the old f has left it: run
// with the move aside, the create of f/a or the upload of new.txt went into
// the old f while that move failed, and after f/a was made there the old f
// could never move into its own subfolder, so the syncs stalled with nothing
// above Debug; below the renamed Z, the create of the new f also collided with
// the old f that Z's move carried there. OneDrive gets nothing made inside the
// old f and holds nothing new in it after the refused sync, and one sync, the
// next one when the move was refused, finishes it with no action superseded:
// both sides hold the tree made here, and the old f, still the folder it was,
// is moved aside and into place. Below the renamed Z, Z's move comes first:
// the old f waits for it, and the next pass finds it in Z. The same rename
// and move made on OneDrive is held the same way on this computer: the create
// of Z/f/a, addressed here at Y/f/a until Y has moved, went into the old f,
// which could then never move into its own subfolder, and every later sync
// waited with only Debug lines. Nothing is sent to OneDrive then, the old f
// here is still the folder it was, and c.txt is not downloaded again. A move
// here cannot be refused by OneDrive, so that case runs without the refusal.
func TestRunOnce_NothingIsMadeInAFolderMovingAsideForTheNewFolderAtItsPath(t *testing.T) {
	t.Parallel()

	for _, tc := range ownLandingCases(t) {
		for _, refused := range []bool{false, true} {
			if refused && tc.onOneDrive {
				continue
			}
			t.Run(fmt.Sprintf("%s, moved aside refused once: %v", tc.name, refused), func(t *testing.T) {
				t.Parallel()

				runNothingMadeInTheOldF(t, &tc, refused)
			})
		}
	}
}

// ownLandingCase is one way to move the folder f, item-f with c.txt in it,
// into a new folder made here at its own path.
type ownLandingCase struct {
	name string
	// parents are the folders above f on OneDrive, outermost first ("Y/P");
	// renamed renames Y to Z here, or on OneDrive with onOneDrive, which
	// makes every change of the case there.
	parents    string
	renamed    bool
	onOneDrive bool
	// into is where f goes here, made the new folders it lands in, newFile a
	// file made here, want the tree both sides end with, and moves the moves
	// sent to OneDrive, in order.
	into, made, newFile string
	want                map[string]string
	moves               []string
}

func ownLandingCases(t *testing.T) []ownLandingCase {
	t.Helper()

	parked := []string{"item-f->" + asideName(t, "f"), "item-f->f"}
	renamedFirst := []string{"item-Y->Z", "item-f->" + asideName(t, "f"), "item-f->f"}

	return []ownLandingCase{
		{
			name: "deeper", into: "f/a/f", made: "f/a", moves: parked,
			want: map[string]string{"f": "/", "f/a": "/", "f/a/f": "/", "f/a/f/c.txt": "c\n"},
		},
		{
			name: "beside a new file", into: "f/f", made: "f", newFile: "f/new.txt", moves: parked,
			want: map[string]string{"f": "/", "f/f": "/", "f/f/c.txt": "c\n", "f/new.txt": "new\n"},
		},
		{
			name: "deeper below its renamed folder", parents: "Y", renamed: true,
			into: "Z/f/a/f", made: "Z/f/a", moves: renamedFirst,
			want: map[string]string{"Z": "/", "Z/f": "/", "Z/f/a": "/", "Z/f/a/f": "/", "Z/f/a/f/c.txt": "c\n"},
		},
		{
			name: "deeper below its folder renamed on OneDrive", parents: "Y", renamed: true, onOneDrive: true,
			into: "Z/f/a/f", made: "Z/f/a",
			want: map[string]string{"Z": "/", "Z/f": "/", "Z/f/a": "/", "Z/f/a/f": "/", "Z/f/a/f/c.txt": "c\n"},
		},
		{
			name: "deeper below a folder in its renamed folder", parents: "Y/P", renamed: true,
			into: "Z/P/f/a/f", made: "Z/P/f/a", moves: renamedFirst,
			want: map[string]string{
				"Z": "/", "Z/P": "/", "Z/P/f": "/", "Z/P/f/a": "/", "Z/P/f/a/f": "/", "Z/P/f/a/f/c.txt": "c\n",
			},
		},
	}
}

// remote is OneDrive's tree for the case: f/c.txt below its parents.
func (tc *ownLandingCase) remote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	parentID := syncdomain.StrRoot
	if tc.parents != "" {
		for _, name := range strings.Split(tc.parents, "/") {
			remote.addFolder("item-"+name, parentID, name)
			parentID = "item-" + name
		}
	}
	remote.addFolder("item-f", parentID, "f")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")

	return remote
}

// makeChangesHere renames the outermost parent Z if the case does, then moves
// f aside, makes the new folders and moves f into them.
func (tc *ownLandingCase) makeChangesHere(t *testing.T, local func(string) string) {
	t.Helper()

	at := "f"
	if tc.parents != "" {
		at = tc.parents + "/f"
	}
	if tc.renamed {
		require.NoError(t, os.Rename(local("Y"), local("Z")))
		at = "Z" + strings.TrimPrefix(at, "Y")
	}
	require.NoError(t, os.Rename(local(at), local("aside")))
	require.NoError(t, os.MkdirAll(local(tc.made), 0o750))
	require.NoError(t, os.Rename(local("aside"), local(tc.into)))
	if tc.newFile != "" {
		require.NoError(t, os.WriteFile(local(tc.newFile), []byte("new\n"), 0o600))
	}
}

// makeChangesOnOneDrive is makeChangesHere made on OneDrive, for a case
// without a new file.
func (tc *ownLandingCase) makeChangesOnOneDrive(t *testing.T, remote *moveScenarioRemote) {
	t.Helper()

	at := "f"
	if tc.parents != "" {
		at = tc.parents + "/f"
	}
	if tc.renamed {
		remote.moveAt(t, "Y", "Z")
		at = "Z" + strings.TrimPrefix(at, "Y")
	}
	remote.moveAt(t, at, "aside")
	made := ""
	for _, name := range strings.Split(tc.made, "/") {
		made = joinScenarioPath(made, name)
		remote.mkdirAt(t, made)
	}
	remote.moveAt(t, "aside", tc.into)
}

// joinScenarioPath joins a slash-separated parent path and a name.
func joinScenarioPath(dir, name string) string {
	if dir == "" {
		return name
	}

	return dir + "/" + name
}

// runNothingMadeInTheOldF runs tc, with OneDrive refusing the old f's move
// aside once when refused.
func runNothingMadeInTheOldF(t *testing.T, tc *ownLandingCase, refused bool) {
	t.Helper()

	remote := tc.remote(t)
	logs := &syncfixture.SyncLockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
	eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	local := scenarioLocalPath(syncRoot)
	oldF, oldErr := os.Stat(local(path.Join(tc.parents, "f")))
	require.NoError(t, oldErr)
	downloads := remote.downloads
	if tc.onOneDrive {
		tc.makeChangesOnOneDrive(t, remote)
	} else {
		tc.makeChangesHere(t, local)
	}
	madeInTheOldF := watchCreatesIn(remote, "item-f")
	if refused {
		refuseMoveAsideOnce(remote, "item-f")
		report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		assert.Equal(t, 1, report.Failed, "the refused move: %v", report.Errors)
		remote.mu.Lock()
		assert.Equal(t, []string{"item-c"}, remote.childIDs("item-f"), "the old f holds nothing new after the refused sync")
		remote.mu.Unlock()
		clock.Advance(time.Hour)
	}

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	assert.Empty(t, madeInTheOldF(), "nothing is made inside the old f on OneDrive")
	assert.Equal(t, tc.want, remote.tree(), "OneDrive")
	assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, tc.into, remote.pathOf("item-f"), "the old f is still the folder it was")
	assert.Equal(t, tc.moves, remote.moves, "the moves sent to OneDrive, in order")
	if tc.onOneDrive {
		movedF, statErr := os.Stat(local(tc.into))
		require.NoError(t, statErr)
		assert.True(t, os.SameFile(oldF, movedF), "the old f here is still the folder it was")
		assert.Equal(t, downloads, remote.downloads, "c.txt is not downloaded again")
	}
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// refuseMoveAsideOnce makes remote refuse the first move of itemID to a
// parking name.
func refuseMoveAsideOnce(remote *moveScenarioRemote, itemID string) {
	var parks atomic.Int32
	remote.mu.Lock()
	defer remote.mu.Unlock()
	remote.refuseMove = func(id, newName string) error {
		if id != itemID || !strings.Contains(newName, ".swap-") || parks.Add(1) > 1 {
			return nil
		}
		return &graph.GraphError{StatusCode: http.StatusBadRequest, Code: "invalidRequest", Err: graph.ErrBadRequest}
	}
}

// watchCreatesIn watches the creates the engine sends to remote, folders and
// files, and returns the names of those sent into the item parentID.
func watchCreatesIn(remote *moveScenarioRemote, parentID string) func() []string {
	var made []string
	remote.mu.Lock()
	defer remote.mu.Unlock()
	remote.refuseCreate = func(parent, name string) error {
		if parent == parentID {
			remote.mu.Lock()
			made = append(made, name)
			remote.mu.Unlock()
		}
		return nil
	}

	return func() []string {
		remote.mu.Lock()
		defer remote.mu.Unlock()

		return slices.Clone(made)
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// Here the folder P is renamed Q and the file f in it moved up to P, the path
// the folder left. SQLite cannot pair f's rename while OneDrive keeps the
// folder at P; f's identity and synced content prove it is the item, moved
// onto the path of a synced folder this computer moved away, so the moves
// compose: P moves to Q on OneDrive, carrying f, and f moves from Q/f to P.
// SQLite's upload at P and delete of P/f must not run: the delete, which
// P's move waits for as children leave first, could not also wait for the
// upload, and run first it would leave OneDrive without f's content until the
// upload ran, and for as long as the upload failed. No delete the sync sends leaves
// OneDrive without f's content, whether every create succeeds or OneDrive
// refuses one once, nothing is deleted at all, and the syncs finish with
// both sides holding the tree made here and f still the item it was.
func TestRunOnce_AFileMovedUpOntoItsRenamedFoldersPathStaysOnOneDriveUntilItsUploadRuns(t *testing.T) {
	t.Parallel()

	for _, refuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload refused once: %v", refuse), func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-P", "root", "P")
			remote.addFile(t, "item-f", "item-P", "f", "f\n")
			logs := &syncfixture.SyncLockedBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
			eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
			clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			runScenarioPass(t, eng)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Rename(local("P"), local("Q")))
			require.NoError(t, os.Rename(local("Q/f"), local("P")))
			dropping := countDeletesDropping(remote, "f\n")
			var uploads atomic.Int32
			remote.mu.Lock()
			remote.refuseCreate = func(_, name string) error {
				if !refuse || name != "P" || uploads.Add(1) > 1 {
					return nil
				}
				return &graph.GraphError{StatusCode: http.StatusBadRequest, Code: "invalidRequest", Err: graph.ErrBadRequest}
			}
			remote.mu.Unlock()

			report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assertOneDriveHolds(t, remote, "f\n", "after the first sync")
			for run := 1; report.LeftWork().Any(); run++ {
				require.LessOrEqual(t, run, scenarioRunLimit, "the syncs never finish: %+v", report.LeftWork())
				clock.Advance(time.Hour)
				report = runScenarioPass(t, eng)
				assertOneDriveHolds(t, remote, "f\n", "after sync %d", run)
			}
			assert.Zero(t, dropping(), "no delete leaves OneDrive without f's content")
			want := map[string]string{"Q": "/", "P": "f\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "Q", remote.pathOf("item-P"), "Q is still the folder it was")
			assert.Empty(t, remote.deletes)
			assert.Equal(t, "P", remote.pathOf("item-f"), "f is moved, still the item it was")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.12, R-2.17.2
//
// Here the file f is moved up out of its folder P, P deleted and f moved onto
// P's path. SQLite plans the delete of P/f, the delete of P, and the upload of
// f at P, which waits for P's delete, which waits for P/f's: the delete of
// P/f cannot also wait for the upload. Run first, it left OneDrive without f's
// content for as long as the upload failed. The planner moves P/f aside on
// OneDrive instead, to a free temporary name above the deleted folder, and
// the next pass deletes it once the upload holds the content, or, with the
// upload refused once, moves it back to P, still the item it was. No delete
// the sync sends leaves OneDrive without f's content, and the syncs finish
// with both sides holding f at P.
func TestRunOnce_AFileMovedUpOntoItsDeletedFoldersPathStaysOnOneDriveUntilItsUploadRuns(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		refuse  bool
		deletes []string
	}{
		{refuse: false, deletes: byPlanner(t, []string{"item-P", "item-f"}, []string{"item-P"})},
		{refuse: true, deletes: []string{"item-P"}},
	} {
		refuse := tc.refuse
		t.Run(fmt.Sprintf("upload refused once: %v", refuse), func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-P", "root", "P")
			remote.addFile(t, "item-f", "item-P", "f", "f\n")
			logs := &syncfixture.SyncLockedBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
			eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
			clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			runScenarioPass(t, eng)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Rename(local("P/f"), local("g")))
			require.NoError(t, os.Remove(local("P")))
			require.NoError(t, os.Rename(local("g"), local("P")))
			dropping := countDeletesDropping(remote, "f\n")
			var uploads atomic.Int32
			remote.mu.Lock()
			remote.refuseCreate = func(_, name string) error {
				if !refuse || name != "P" || uploads.Add(1) > 1 {
					return nil
				}
				return &graph.GraphError{StatusCode: http.StatusBadRequest, Code: "invalidRequest", Err: graph.ErrBadRequest}
			}
			remote.mu.Unlock()

			report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assertOneDriveHolds(t, remote, "f\n", "after the first sync")
			for run := 1; report.LeftWork().Any(); run++ {
				require.LessOrEqual(t, run, scenarioRunLimit, "the syncs never finish: %+v", report.LeftWork())
				clock.Advance(time.Hour)
				report = runScenarioPass(t, eng)
				assertOneDriveHolds(t, remote, "f\n", "after sync %d", run)
			}
			assert.Zero(t, dropping(), "no delete leaves OneDrive without f's content")
			want := map[string]string{"P": "f\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.ElementsMatch(t, tc.deletes, remote.deletes)
			if refuse || byItemInTests(t) {
				assert.Equal(t, "P", remote.pathOf("item-f"), "f is moved back, still the item it was")
			}
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.2, R-2.17.6
//
// Here the folder P is renamed Q, its subfolder S is renamed Q/T or moved out
// to R/S, and the file f in S is edited. SQLite plans the upload of the edit
// at f's new path and the delete of P/S/f, which P's move, or S's, waits for,
// as children leave first: the upload waits for the moves, so the delete
// cannot also wait for it. The delete keeps the old order, as the moves would
// carry the old copy to the very path the upload writes: followed through
// both moves, S's renamed below Q after P's, or S's leaving P first, the old
// copy lands at f's new path. Held instead, the upload landed on that copy
// and was superseded, and a second pass wrote it. One sync finishes it with no
// action superseded: both sides hold the tree made here, with the edit on
// OneDrive. That is on a filesystem that records no birth times; where the
// filesystem records one, f is the item (R-2.17.1): it moves with S, its
// edit is uploaded to it, and nothing is deleted.
func TestRunOnce_AFileEditedInASubfolderMovedWithItsRenamedFolderIsUploadedOnce(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, at string
		moves    []string
		want     map[string]string
	}{
		{
			name: "renamed in it", at: "Q/T", moves: []string{"item-P->Q", "item-S->T"},
			want: map[string]string{"Q": "/", "Q/T": "/", "Q/T/f": "edited\n"},
		},
		{
			name: "moved out of it", at: "R/S", moves: []string{"item-S->S", "item-P->Q"},
			want: map[string]string{"Q": "/", "R": "/", "R/S": "/", "R/S/f": "edited\n"},
		},
	} {
		for _, birthTimes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/birth times recorded %t", tc.name, birthTimes), func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFolder("item-P", "root", "P")
				remote.addFolder("item-S", "item-P", "S")
				remote.addFile(t, "item-f", "item-S", "f", "f\n")
				if _, inR := tc.want["R"]; inR {
					remote.addFolder("item-R", "root", "R")
				}
				var (
					eng      *testEngine
					syncRoot string
					logs     *syncfixture.SyncLockedBuffer
				)
				if birthTimes {
					eng, syncRoot, logs = newRecreateScenarioEngine(t, remote)
					skipUnlessBirthTimesRecorded(t, syncRoot, "P/S/f")
				} else {
					eng, syncRoot, logs = newRecreateScenarioEngineWithoutBirthTimes(t, remote)
				}
				local := scenarioLocalPath(syncRoot)
				require.NoError(t, os.Rename(local("P"), local("Q")))
				require.NoError(t, os.Rename(local("Q/S"), local(tc.at)))
				require.NoError(t, os.WriteFile(local(tc.at+"/f"), []byte("edited\n"), 0o600))

				runs, superseded := runScenarioUntilDone(t, eng)
				assert.Equal(t, 1, runs, "one sync finishes it")
				assert.Zero(t, superseded)
				assert.Equal(t, tc.want, remote.tree(), "OneDrive")
				assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
				assert.ElementsMatch(t, tc.moves, remote.moves)
				if birthTimes || byItemInTests(t) {
					// By item, the folder f is in says which item it is.
					assert.Empty(t, remote.deletes, "f is the item, moved with S")
					assert.Equal(t, tc.at+"/f", remote.pathOf("item-f"), "the edit is uploaded to the item")
				} else {
					assert.Equal(t, []string{"item-f"}, remote.deletes, "the old copy is deleted")
				}
				assert.Equal(t, 1, remote.uploads, "the edit is uploaded once")
				assert.NotContains(t, logs.String(), "dependency cycle")
				requireScenarioQuietPlan(t, eng)
			})
		}
	}
}

// Validates: R-2.17.1, R-2.17.6
//
// Here a.txt and b.txt trade names in another case, a.txt becoming B.txt and
// b.txt A.txt. OneDrive takes each new name for the old name the other file
// still has, so a plan of uploads and deletes
// would hold two content edges that close a cycle only together, each upload
// waiting for the delete of the name it takes
// (TestBuildDependencies_OfTwoContentEdgesThatCloseACycleOnlyTogetherTheFirstIsKept).
// The renames are paired instead: each file is moved on OneDrive, one of them
// aside first, and nothing is uploaded or deleted. Two moves onto names that
// fold together have no order (addRemoteCaseVariantDeps), so a move may meet
// its name still taken and be retried by a later sync.
func TestRunOnce_NamesTradedHereInAnotherCaseAreMovedOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", syncdomain.StrRoot, "a.txt", "a\n")
	remote.addFile(t, "item-b", syncdomain.StrRoot, "b.txt", "b\n")
	logs := &syncfixture.SyncLockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
	eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("a.txt"), local("t")))
	require.NoError(t, os.Rename(local("b.txt"), local("A.txt")))
	require.NoError(t, os.Rename(local("t"), local("B.txt")))

	for run := 1; ; run++ {
		require.LessOrEqual(t, run, scenarioRunLimit, "the syncs never finish")
		report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		if !report.LeftWork().Any() && report.Failed == 0 {
			break
		}
		clock.Advance(time.Hour)
	}
	want := map[string]string{"A.txt": "b\n", "B.txt": "a\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "B.txt", remote.pathOf("item-a"), "a.txt is still the item it was")
	assert.Equal(t, "A.txt", remote.pathOf("item-b"), "b.txt is still the item it was")
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.Empty(t, remote.deletes, "nothing is deleted")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// countDeletesDropping watches the deletes the engine sends to remote and
// returns a count of those after which no file there holds content.
func countDeletesDropping(remote *moveScenarioRemote, content string) func() int {
	dropping := 0
	remote.mu.Lock()
	defer remote.mu.Unlock()
	remote.afterDelete = func(live map[string]string) {
		if !slices.Contains(slices.Collect(maps.Values(live)), content) {
			dropping++
		}
	}

	return func() int {
		remote.mu.Lock()
		defer remote.mu.Unlock()

		return dropping
	}
}

// renamedOntoAWaitingMovesPathCase is one path OneDrive keeps for f, which
// the folder P holds, until f's move into a new x runs: z.txt is renamed onto
// it here.
type renamedOntoAWaitingMovesPathCase struct {
	name string
	// steps rename z.txt here, local giving a path in the sync root.
	steps func(t *testing.T, local func(string) string)
	// want is the part of the tree made here that the steps change.
	want map[string]string
	// at is where z.txt ends, and deletes what goes on OneDrive with it, where
	// it stays the item it was.
	at      string
	deletes []string
}

func renamedOntoAWaitingMovesPathCases() []renamedOntoAWaitingMovesPathCase {
	return []renamedOntoAWaitingMovesPathCase{
		{
			name: "onto P, deleted here",
			steps: func(t *testing.T, local func(string) string) {
				t.Helper()
				require.NoError(t, os.Remove(local("P")))
				require.NoError(t, os.Rename(local("z.txt"), local("P")))
			},
			want: map[string]string{"P": "z\n"},
			at:   "P", deletes: []string{"item-P"},
		},
		{
			name: "onto f's old path in P",
			steps: func(t *testing.T, local func(string) string) {
				t.Helper()
				require.NoError(t, os.Rename(local("z.txt"), local("P/f")))
			},
			want: map[string]string{"P": "/", "P/f": "z\n"},
			at:   "P/f",
		},
	}
}

// makeChangesHere moves f out of P into a new x, x itself renamed x2, and
// renames z.txt as the case does.
func (tc *renamedOntoAWaitingMovesPathCase) makeChangesHere(t *testing.T, local func(string) string) {
	t.Helper()

	moveFOutOfPIntoANewX(t, local, "P/f")
	tc.steps(t, local)
}

// wantTree is the tree made here once every move has run.
func (tc *renamedOntoAWaitingMovesPathCase) wantTree() map[string]string {
	want := map[string]string{"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n"}
	maps.Copy(want, tc.want)

	return want
}

// newRenamedOntoAWaitingMovesPathRemote holds x/keep.txt, P/f/c.txt and z.txt.
func newRenamedOntoAWaitingMovesPathRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-P", "root", "P")
	remote.move("item-f", "item-P", "f")
	remote.addFile(t, "item-z", "root", "z.txt", "z\n")

	return remote
}

// assertOneDriveHolds asserts that a file on OneDrive holds content.
func assertOneDriveHolds(t *testing.T, remote *moveScenarioRemote, content string, msgAndArgs ...any) {
	t.Helper()

	assert.Contains(t, slices.Collect(maps.Values(remote.tree())), content, msgAndArgs...)
}

// filterMoves keeps the moves of one item.
func filterMoves(moves []string, itemID string) []string {
	var kept []string
	for _, move := range moves {
		if strings.HasPrefix(move, itemID+"->") {
			kept = append(kept, move)
		}
	}

	return kept
}

// sentOnce is the tree one sync leaves on both sides and what it sends to
// OneDrive.
type sentOnce struct {
	want    map[string]string
	deletes []string
	moves   []string
	creates []string
}

// assertOneSyncSends syncs until a run leaves no work and asserts that one
// sync did it with no action superseded, both sides holding sent.want, exactly
// sent.deletes, sent.moves and sent.creates sent to OneDrive, nothing
// uploaded, no plan dropping an action as a dependency cycle, and a quiet next
// plan.
func assertOneSyncSends(
	t *testing.T, eng *testEngine, remote *moveScenarioRemote, syncRoot string, logs *syncfixture.SyncLockedBuffer,
	sent *sentOnce,
) {
	t.Helper()

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	assert.Equal(t, sent.want, remote.tree(), "OneDrive")
	assert.Equal(t, sent.want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, sent.deletes, remote.deletes)
	assert.ElementsMatch(t, sent.moves, remote.moves, "each move made here is one move on OneDrive")
	assert.Equal(t, sent.creates, remote.folderCreates)
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here y is renamed y2 and made again, x is moved into the new y and made
// again, and f is moved into the new x, while Y2, which OneDrive takes for the
// same name as y2, is made on OneDrive. The rename collides with Y2, so y
// stays where OneDrive has it and waits, x's move into the new y waits with
// it, and so does f's move, which would land in the old x on OneDrive and stay
// there for as long as the collision lasts, although f is decided before x:
// the sync moves and makes nothing on OneDrive. Once Y2 is gone, one sync
// finishes it with no action superseded: both sides hold the tree made here,
// y, x and f are each moved once on OneDrive, f straight into the new x, and
// the new y and x are made there.
func TestRunOnce_MoveIntoAFolderMadeHereWaitsWhileTheOldFolderWaitsInANewFolder(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFolder("item-y", "root", "y")
	remote.addFile(t, "item-yfile", "item-y", "y.txt", "y\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("y"), local("y2")))
	require.NoError(t, os.Mkdir(local("y"), 0o750))
	require.NoError(t, os.Rename(local("x"), local("y/x")))
	require.NoError(t, os.Mkdir(local("x"), 0o750))
	require.NoError(t, os.Rename(local("f"), local("x/f")))
	inTheWay := remote.emptyFolderInTheWay(t, "Y2")

	assertHeldUntilTheCollisionClears(t, eng, remote, syncRoot, logs, &collisionHold{
		inTheWay: inTheWay,
		want: map[string]string{
			"y2": "/", "y2/y.txt": "y\n", "y": "/", "y/x": "/", "y/x/keep.txt": "keep\n",
			"x": "/", "x/f": "/", "x/f/c.txt": "c\n",
		},
		moves:   []string{"item-y->y2", "item-x->x", "item-f->f"},
		creates: []string{"y", "x"},
	})
}

// collisionHold is a scenario whose moves made here wait while OneDrive
// holds inTheWay, a folder a rename made here collides with: want is the
// tree both sides hold once it is gone, moves and creates what OneDrive is
// then sent.
type collisionHold struct {
	inTheWay *folderInTheWay
	want     map[string]string
	moves    []string
	creates  []string
}

// assertHeldUntilTheCollisionClears syncs once while OneDrive holds
// hold.inTheWay and asserts that nothing is moved or made there and that x
// and f stay where OneDrive has them, f out of the old x. It then deletes the
// collision and asserts that one sync finishes it with no action superseded,
// both sides holding hold.want, exactly hold.moves and hold.creates sent to
// OneDrive, nothing uploaded, no plan dropping an action as a dependency
// cycle, and a quiet next plan.
func assertHeldUntilTheCollisionClears(
	t *testing.T, eng *testEngine, remote *moveScenarioRemote, syncRoot string, logs *syncfixture.SyncLockedBuffer,
	hold *collisionHold,
) {
	t.Helper()

	hold.inTheWay.whileItWaits(t, func() {
		runScenarioPass(t, eng)
		assert.Equal(t, "f", remote.pathOf("item-f"), "f is not moved into the old x on OneDrive")
		assert.Equal(t, "x", remote.pathOf("item-x"))
		assert.Empty(t, remote.moves)
		assert.Empty(t, remote.folderCreates)
	})
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves once %s is gone", hold.inTheWay.path)
	assert.Zero(t, superseded)
	assert.Equal(t, hold.want, remote.tree(), "OneDrive")
	assert.Equal(t, hold.want, harnessLocalTree(t, syncRoot), "this computer")
	assert.ElementsMatch(t, hold.moves, remote.moves, "each move made here is one move on OneDrive")
	assert.ElementsMatch(t, hold.creates, remote.folderCreates, "the new folders are made on OneDrive")
	hold.inTheWay.assertDeletesAre(t)
	assert.Zero(t, remote.uploads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here x is moved into a new folder made at f's path and f into a new folder
// made at x's, before one sync. On OneDrive each move lands in a folder made
// at the path the other folder leaves, so planned together they wait for each
// other, a cycle dropped on every pass. x, decided first, moves into the old
// f and f waits; f then moves, carrying x, and x moves into the new f. One sync
// finishes it (assertOneSyncLeavesTree) with no action superseded: both sides
// hold the tree made here, x and f are still the items they were, x is moved
// twice and f once on OneDrive, both new folders are made there, and nothing
// is downloaded again.
func TestRunOnce_TwoFoldersMovedHereIntoNewFoldersAtEachOthersPathsConverge(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	moveEachIntoANewFolderAtTheOthersPath(t, syncRoot, "x", "f")

	superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"f": "/", "f/x": "/", "f/x/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n",
	})
	assert.Zero(t, superseded, "each move is planned by the pass that runs it, never retried")
	assert.ElementsMatch(t, byPlanner(t, []string{"item-x->x", "item-f->f", "item-x->x"},
		[]string{"item-f->" + asideName(t, "f"), "item-x->x", "item-f->f"}), remote.moves,
		"x into the old f, f carrying x into the new x, then x into the new f; by item f moves aside for x")
	assert.Equal(t, "f/x", remote.pathOf("item-x"), "x is still the item it was")
	assert.Equal(t, "x/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.ElementsMatch(t, []string{"x", "f"}, remote.folderCreates, "the two new folders are made on OneDrive")
	assert.Equal(t, downloadsBefore, remote.downloads, "nothing is downloaded again")
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the file a is moved into a new folder made at f's path and f into a new
// folder made at a's, before one sync. On OneDrive f, decided first, waits for
// a, a file still to be decided; a then moves into the old f, which the next
// pass moves into the new a, carrying a, and a moves into the new f. Taken back
// instead, a's move would wait with f, and neither would ever move. One sync
// finishes it with no action superseded: both sides hold the tree made here,
// a is moved twice and f once on OneDrive, and both new folders are made
// there.
func TestRunOnce_FileAndFolderMovedHereIntoNewFoldersAtEachOthersPathsConverge(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFile(t, "item-a", "root", "a", "a\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveEachIntoANewFolderAtTheOthersPath(t, syncRoot, "a", "f")

	superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"a": "/", "a/f": "/", "a/f/c.txt": "c\n", "f": "/", "f/a": "a\n", "x": "/", "x/keep.txt": "keep\n",
	})
	assert.Zero(t, superseded)
	assert.ElementsMatch(t, byPlanner(t, []string{"item-a->a", "item-f->f", "item-a->a"},
		[]string{"item-f->" + asideName(t, "f"), "item-a->a", "item-f->f"}), remote.moves)
	assert.Equal(t, "f/a", remote.pathOf("item-a"), "a is still the item it was")
	assert.ElementsMatch(t, []string{"a", "f"}, remote.folderCreates)
}

// Validates: R-2.17.6, R-2.17.1
//
// Here the file a is moved into a new folder made at b's path and the file b
// into a new folder made at a's, before one sync. On OneDrive neither new
// folder can be made while the file at its path stays, and neither file can
// leave its path before the other's folder is made, so both moves wait, and
// every sync says so. Planned anyway, a move into the file OneDrive still has
// at the other's path was refused on every pass. Each of two syncs supersedes
// nothing and sends nothing to OneDrive, which keeps both files where they
// were, and this computer keeps the tree made here. By item one of them moves
// aside, and one sync finishes both moves.
func TestRunOnce_TwoFilesMovedHereIntoNewFoldersAtEachOthersPathsWait(t *testing.T) {
	t.Parallel()

	remote := newFolderPairScenarioRemote(t)
	remote.addFile(t, "item-a", "root", "a", "a\n")
	remote.addFile(t, "item-b", "root", "b", "b\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveEachIntoANewFolderAtTheOthersPath(t, syncRoot, "a", "b")
	onOneDrive := map[string]string{"a": "a\n", "b": "b\n", "x": "/", "x/keep.txt": "keep\n", "f": "/", "f/c.txt": "c\n"}
	here := map[string]string{"a": "/", "a/b": "b\n", "b": "/", "b/a": "a\n", "x": "/", "x/keep.txt": "keep\n", "f": "/", "f/c.txt": "c\n"}

	if byItemInTests(t) {
		superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, here)
		assert.Zero(t, superseded)
		assert.Equal(t, "b/a", remote.pathOf("item-a"), "a is still the item it was")
		assert.Equal(t, "a/b", remote.pathOf("item-b"), "b is still the item it was")
		assert.ElementsMatch(t, []string{"item-a->" + asideName(t, "a"), "item-a->a", "item-b->b"}, remote.moves)
		assert.ElementsMatch(t, []string{"a", "b"}, remote.folderCreates)

		return
	}
	for sync := 1; sync <= 2; sync++ {
		report := runScenarioPass(t, eng)
		assert.Zero(t, report.Superseded, "sync %d plans no move OneDrive refuses", sync)
		assert.True(t, report.LeftWork().Any(), "sync %d says the moves wait", sync)
	}
	assert.Empty(t, remote.moves)
	assert.Empty(t, remote.folderCreates)
	assert.Empty(t, remote.deletes)
	assert.Zero(t, remote.uploads)
	assert.Equal(t, onOneDrive, remote.tree(), "OneDrive")
	assert.Equal(t, here, harnessLocalTree(t, syncRoot), "this computer")
	assert.NotContains(t, logs.String(), "dependency cycle")
}

// moveEachIntoANewFolderAtTheOthersPath moves first into a new folder made at
// second's path and second into a new folder made at first's, on this
// computer.
func moveEachIntoANewFolderAtTheOthersPath(t *testing.T, syncRoot, first, second string) {
	t.Helper()

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local(first), local(first+"-moving")))
	require.NoError(t, os.Rename(local(second), local(second+"-moving")))
	require.NoError(t, os.Mkdir(local(first), 0o750))
	require.NoError(t, os.Mkdir(local(second), 0o750))
	require.NoError(t, os.Rename(local(first+"-moving"), local(second+"/"+first)))
	require.NoError(t, os.Rename(local(second+"-moving"), local(first+"/"+second)))
}

// Validates: R-2.17.6, R-2.17.1
//
// Here three folders are moved in a ring, each into a new folder made at the
// path the next one leaves: a into a new b, b into a new c and c into a new a,
// before one sync. On OneDrive c moves into the new a and a into the old b,
// while b, decided last, waits: its move lands where the moves of c and a
// leave. b then moves into the new c, carrying a, and a moves into the new b.
// One sync finishes it with no action superseded: both sides hold the tree
// made here, the three new folders are made on OneDrive, and a is moved twice
// there, b and c once.
func TestRunOnce_ThreeFoldersMovedHereInARingOfNewFoldersConverge(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	ring := [][2]string{{"a", "b/a"}, {"b", "c/b"}, {"c", "a/c"}}
	for _, move := range ring {
		remote.addFolder("item-"+move[0], "root", move[0])
		remote.addFile(t, "item-"+move[0]+"-file", "item-"+move[0], move[0]+".txt", move[0]+"\n")
	}
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	for _, move := range ring {
		require.NoError(t, os.Rename(local(move[0]), local(move[0]+"-moving")))
		require.NoError(t, os.Mkdir(local(move[0]), 0o750))
	}
	for _, move := range ring {
		require.NoError(t, os.Rename(local(move[0]+"-moving"), local(move[1])))
	}

	superseded := assertOneSyncLeavesTree(t, eng, remote, syncRoot, logs, map[string]string{
		"a": "/", "a/c": "/", "a/c/c.txt": "c\n", "b": "/", "b/a": "/", "b/a/a.txt": "a\n",
		"c": "/", "c/b": "/", "c/b/b.txt": "b\n",
	})
	assert.Zero(t, superseded)
	assert.ElementsMatch(t, byPlanner(t, []string{"item-c->c", "item-a->a", "item-b->b", "item-a->a"},
		[]string{"item-a->" + asideName(t, "a"), "item-c->c", "item-b->b", "item-a->a"}), remote.moves)
	for _, move := range ring {
		assert.Equal(t, move[1], remote.pathOf("item-"+move[0]), "%s is still the item it was", move[0])
	}
	assert.ElementsMatch(t, []string{"a", "b", "c"}, remote.folderCreates)
}

// newFolderPairScenarioRemote holds x/keep.txt and f/c.txt.
func newFolderPairScenarioRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")

	return remote
}

// movedBackCase is one way to take b.txt back out of folder f after f was
// moved into the path folder x left: x moved to x2, a new x made there or
// folder g moved onto it, f moved into x, a new f made, and x/f/b.txt moved
// into the new f.
type movedBackCase struct {
	name string
	// back is where b.txt goes in the new f.
	back string
	// onto moves g onto x instead of making a new x.
	onto bool
	// onOneDrive makes the steps on OneDrive instead of on this computer.
	onOneDrive bool
}

// Validates: R-2.17.6, R-2.17.1
//
// x is moved to x2 and a new x is made, or folder g is moved onto x, f is
// moved into x, a new f is made, and x/f/b.txt is moved into the new f, under
// a new name or under the one it had, on this computer or on OneDrive, before
// one sync. One sync finishes it: both sides end with the tree the user left,
// b.txt where the user put it and still the item it was, nothing is uploaded
// or downloaded again, and no plan drops an action as a dependency cycle.
// Made here, no action is superseded, and the Graph calls are the moves of
// x, f and b.txt and the two new folders; a g moved onto x reaches OneDrive
// as the new x holding g.txt, and g is deleted there. The cases made here
// hold the wait of b.txt
// (TestComposeMoves_FileMovedBackOutOfAFolderMovedIntoAnotherFoldersPathWaits);
// the cases made on OneDrive hold that the steps converge, with or without
// it.
func TestRunOnce_FileMovedBackOutOfAFolderMovedIntoAnotherFoldersPathConverges(t *testing.T) {
	t.Parallel()

	for _, tc := range []movedBackCase{
		{name: "renamed", back: "f/d.txt"},
		{name: "same name", back: "f/b.txt"},
		{name: "same name, a folder moved onto x", back: "f/b.txt", onto: true},
		{name: "renamed on OneDrive", back: "f/d.txt", onOneDrive: true},
		{name: "same name on OneDrive", back: "f/b.txt", onOneDrive: true},
		{name: "same name, a folder moved onto x on OneDrive", back: "f/b.txt", onto: true, onOneDrive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runFileMovedBackOutOfAMovedFolder(t, &tc)
		})
	}
}

// steps makes the case's changes.
func (tc *movedBackCase) steps(t *testing.T, remote *moveScenarioRemote, syncRoot string) {
	t.Helper()

	if tc.onOneDrive {
		remote.moveAt(t, "x", "x2")
		if tc.onto {
			remote.moveAt(t, "g", "x")
		} else {
			remote.mkdirAt(t, "x")
		}
		remote.moveAt(t, "f", "x/f")
		remote.mkdirAt(t, "f")
		remote.moveAt(t, "x/f/b.txt", tc.back)

		return
	}
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("x"), local("x2")))
	if tc.onto {
		require.NoError(t, os.Rename(local("g"), local("x")))
	} else {
		require.NoError(t, os.Mkdir(local("x"), 0o750))
	}
	require.NoError(t, os.Rename(local("f"), local("x/f")))
	require.NoError(t, os.Mkdir(local("f"), 0o750))
	require.NoError(t, os.Rename(local("x/f/b.txt"), local(tc.back)))
}

func runFileMovedBackOutOfAMovedFolder(t *testing.T, tc *movedBackCase) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
	remote.addFolder("item-f", "root", "f")
	remote.addFile(t, "item-b", "item-f", "b.txt", "b\n")
	remote.addFile(t, "item-c", "item-f", "c.txt", "c\n")
	if tc.onto {
		remote.addFolder("item-g", "root", "g")
		remote.addFile(t, "item-g-file", "item-g", "g.txt", "g\n")
	}
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	tc.steps(t, remote, syncRoot)
	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")

	want := map[string]string{
		"x2": "/", "x2/keep.txt": "keep\n", "x": "/", "x/f": "/", "x/f/c.txt": "c\n", "f": "/", tc.back: "b\n",
	}
	if tc.onto {
		want["x/g.txt"] = "g\n"
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, tc.back, remote.pathOf("item-b"), "b.txt is still the item it was")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads, "b.txt is moved, not downloaded again")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
	if tc.onOneDrive {
		assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
		assert.Empty(t, remote.deletes)
		return
	}

	assert.Zero(t, superseded, "no move names a source a folder's move took away")
	wantGraphMoves := []string{"item-x->x2", "item-f->f", "item-b->" + path.Base(tc.back)}
	wantCreates := []string{"x", "f"}
	var wantDeletes []string
	if tc.onto {
		wantGraphMoves = append(wantGraphMoves, byPlanner(t, "item-g-file->g.txt", "item-g->x"))
		wantDeletes = byPlanner(t, []string{"item-g"}, nil)
		wantCreates = byPlanner(t, wantCreates, []string{"f"})
	}
	assert.ElementsMatch(t, wantGraphMoves, remote.moves, "the Graph moves")
	assert.Equal(t, wantDeletes, remote.deletes)
	assert.ElementsMatch(t, wantCreates, remote.folderCreates, "the new folders are made on OneDrive")
}

// newSubfolderScenarioRemote holds docs/sub/inner.txt, docs/kept.txt and
// photos/photo.jpg.
func newSubfolderScenarioRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFolder("item-sub", "item-docs", "sub")
	remote.addFile(t, "item-inner", "item-sub", "inner.txt", "inner\n")
	remote.addFile(t, "item-kept", "item-docs", "kept.txt", "kept\n")
	remote.addFolder("item-photos", "root", "photos")
	remote.addFile(t, "item-photo", "item-photos", "photo.jpg", "photo\n")

	return remote
}

// assertOneSyncLeavesTree syncs until a run leaves no work and asserts that
// one sync did it, that OneDrive and this computer both hold exactly want,
// that nothing was uploaded or deleted on OneDrive, that no plan dropped an
// action as a dependency cycle, and that the next plan is empty. It returns
// the actions the sync superseded.
func assertOneSyncLeavesTree(
	t *testing.T, eng *testEngine, remote *moveScenarioRemote, syncRoot string, logs *syncfixture.SyncLockedBuffer,
	want map[string]string,
) (superseded int) {
	t.Helper()

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads, "nothing is uploaded again")
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)

	return superseded
}

// scenarioLocalPath returns the local path of a slash-separated path relative
// to syncRoot.
func scenarioLocalPath(syncRoot string) func(rel string) string {
	return func(rel string) string { return filepath.Join(syncRoot, filepath.FromSlash(rel)) }
}

// newRecreateScenarioEngine syncs remote's tree to a new engine once and
// returns the engine, its sync root and the errors it logs.
func newRecreateScenarioEngine(t *testing.T, remote *moveScenarioRemote) (*testEngine, string, *syncfixture.SyncLockedBuffer) {
	t.Helper()

	logs := &syncfixture.SyncLockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		inputs.Logger = logger
		inputs.hooks.interposeSyncTree = registeredScenarioVolume(t)
	})
	requireNamesAVolumeCanHold(t, syncRoot)
	runScenarioPass(t, eng)

	return eng, syncRoot, logs
}

// newRecreateScenarioEngineWithoutBirthTimes is newRecreateScenarioEngine on
// a filesystem that records no birth times (ext2/3, FAT, NFS): identity is
// (device, inode), and a file moved and edited is new content (R-2.17.1).
func newRecreateScenarioEngineWithoutBirthTimes(
	t *testing.T, remote *moveScenarioRemote,
) (*testEngine, string, *syncfixture.SyncLockedBuffer) {
	t.Helper()

	logs := &syncfixture.SyncLockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError}))
	shim := synctest.NewIdentityShimWithoutBirthTimes()
	interpose := shim.Wrap
	if volume := registeredScenarioVolume(t); volume != nil {
		interpose = func(h synctree.Handle) synctree.Handle { return shim.Wrap(volume(h)) }
	}
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		inputs.Logger = logger
		inputs.hooks.interposeSyncTree = interpose
	})
	requireNamesAVolumeCanHold(t, syncRoot)
	runScenarioPass(t, eng)

	return eng, syncRoot, logs
}

// skipUnlessBirthTimesRecorded skips a test that needs the filesystem under
// syncRoot to record birth times, read for rel through the sync tree.
func skipUnlessBirthTimesRecorded(t *testing.T, syncRoot, rel string) {
	t.Helper()

	root, err := synctree.Open(syncRoot)
	require.NoError(t, err)
	info, err := root.Lstat(rel)
	require.NoError(t, err)
	if identity, ok := synctree.IdentityFromFileInfo(info); !ok || identity.BirthTime == 0 {
		t.Skip("the test filesystem records no birth times")
	}
}

// runScenarioUntilDone syncs until a run leaves no work, at most
// scenarioRunLimit runs, and returns the runs it made and the actions their
// passes superseded. It fails the test when every run left some.
func runScenarioUntilDone(t *testing.T, eng *testEngine) (runs, superseded int) {
	t.Helper()

	var left LeftWork
	for run := 1; run <= scenarioRunLimit; run++ {
		report := runScenarioPass(t, eng)
		superseded += report.Superseded
		left = report.LeftWork()
		if !left.Any() {
			return run, superseded
		}
	}
	assert.Fail(t, "sync never finished", "each of %d runs left work, the last %+v", scenarioRunLimit, left)

	return scenarioRunLimit, superseded
}

// savedAtTheFreedName is what another program saves at b.txt while a
// replacing move of a.txt onto it runs.
const savedAtTheFreedName = "saved meanwhile\n"

// Validates: R-2.17.9, R-6.5.2
//
// OneDrive moved a.txt onto b.txt, replacing b. The local replacing move
// deleted the old b.txt, and before it renamed a.txt there another
// program saved a file at b.txt: the rename refuses the taken name, the move
// is superseded, and the run says it left work. The next pass keeps the saved
// file as a conflict copy and finishes the move, instead of downloading the
// moved item beside its old copy. The
// pass after it uploads the conflict copy as a new file and nothing else:
// OneDrive never holds a.txt again, nothing is deleted there, and the moved
// item's content is unchanged.
func TestRunOnce_ReplacingMoveFindingANewFileAtTheFreedNameStillMoves(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "alpha\n")
	remote.addFile(t, "item-b", "root", "b.txt", "bravo\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	moved := syncfixture.EntryIdentity(t, filepath.Join(h.syncRoot, "a.txt"))
	remote.deleteRemotely("item-b")
	remote.move("item-a", "root", "b.txt")

	freed := replacedFileGone(t)
	// The executor reaches the crash point on a worker: the hook reports a
	// failed write as its error rather than failing the test from there.
	var saved atomic.Bool
	h.eng.armExecCrash(func(point string) error {
		if point != freed || saved.Swap(true) {
			return nil
		}

		return os.WriteFile(filepath.Join(h.syncRoot, "b.txt"), []byte(savedAtTheFreedName), 0o600)
	})
	h.eng.hooks.oneShotPassLimit = 1

	first, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.True(t, saved.Load(), "the replacing move reached the point between its two steps")
	assert.Equal(t, 1, first.Superseded, "the move found its destination taken")
	assert.True(t, first.LeftWork().Any(), "the run says it left the move: %+v", first.LeftWork())
	assert.Equal(t, map[string]string{"a.txt": "alpha\n", "b.txt": savedAtTheFreedName, "keep.txt": "keep\n"},
		harnessLocalTree(t, h.syncRoot))

	h.eng.armExecCrash(func(string) error { return nil })
	second := runScenarioPass(t, h.eng)

	assert.Equal(t, 1, second.Moves, "the next pass finishes the move")
	assert.Equal(t, 1, second.ConflictCopies, "the saved file is kept as a conflict copy")
	assert.Zero(t, second.Downloads, "the moved item is not downloaded beside its old copy")
	assert.Equal(t, byPlanner(t, 0, 1), second.Uploads, "by item the sync that makes the conflict copy uploads it")
	assert.Zero(t, second.RemoteDeletes)
	local := harnessLocalTree(t, h.syncRoot)
	assert.NotContains(t, local, "a.txt", "the moved item left its old path")
	assert.Equal(t, "alpha\n", local["b.txt"])
	assert.Equal(t, moved, syncfixture.EntryIdentity(t, filepath.Join(h.syncRoot, "b.txt")), "b.txt is the moved file itself")
	assert.Contains(t, slices.Collect(maps.Values(local)), savedAtTheFreedName, "the saved file's content is kept: %v", local)

	h.eng.hooks.oneShotPassLimit = 0
	third := runScenarioPass(t, h.eng)

	assert.Equal(t, 1, second.Uploads+third.Uploads, "only the conflict copy is uploaded")
	tree := h.remote.tree()
	assert.NotContains(t, tree, "a.txt", "nothing is put back at the moved item's old path on OneDrive")
	assert.Equal(t, "alpha\n", tree["b.txt"], "the moved item's content on OneDrive is unchanged")
	assert.Contains(t, slices.Collect(maps.Values(tree)), savedAtTheFreedName, "the saved file reaches OneDrive as a new file")
	assert.Equal(t, harnessLocalTree(t, h.syncRoot), tree, "both sides hold the same files")
	assert.Empty(t, h.remote.deletes, "nothing is deleted on OneDrive")
	requireScenarioQuietPlan(t, h.eng)
}

// newHeldFolderScenario syncs x (empty), P holding f and z, then renames x
// to x2 here, makes a new x and moves f into it out of P, while OneDrive
// makes X2, which it takes for x2's name, so x's move waits.
func newHeldFolderScenario(
	t *testing.T,
) (*moveScenarioRemote, *testEngine, string, *syncfixture.SyncLockedBuffer, *folderInTheWay) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	remote.addFile(t, "item-z", "root", "z", "z\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	moveFOutOfPIntoANewX(t, scenarioLocalPath(syncRoot), "P/f")
	inTheWay := remote.emptyFolderInTheWay(t, "X2")

	return remote, eng, syncRoot, logs, inTheWay
}

// Validates: R-2.17.6
//
// Here x is renamed x2 while OneDrive makes X2, a new x is made and f moved
// into it out of P; then P is moved into the new x and the old x into P,
// as x/P/x2, or as x/P/f once f has left. OneDrive still holds the old x at
// the new x's path, so the new x is made there only once the old x has left
// it, and P's move lands in the new x: the old x moves first, into P where P
// is on OneDrive, which P's move then carries, or, with P/f still f's,
// aside to a free name, from where the next sync moves it. The syncs finish
// with the tree made here on both sides, every item still the item it was.
func TestRunOnce_AHeldFolderMovedIntoAFolderThatMovesIntoTheNewFolderAtItsPathConverges(t *testing.T) {
	t.Parallel()

	for _, oldX := range []string{"x/P/x2", "x/P/f"} {
		t.Run(oldX, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot, logs, _ := newHeldFolderScenario(t)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Rename(local("P"), local("x/P")))
			require.NoError(t, os.Rename(local("x2"), local(oldX)))

			_, superseded := runScenarioUntilDone(t, eng)
			assert.Zero(t, superseded)
			want := map[string]string{"X2": "/", "x": "/", "x/f": "f\n", "x/P": "/", oldX: "/", "z": "z\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, oldX, remote.pathOf("item-x"), "the old x is still the item it was")
			assert.Equal(t, "x/P", remote.pathOf("item-P"))
			assert.Equal(t, "x/f", remote.pathOf("item-f"))
			wantMoves := []string{"item-x->" + asideName(t, "x"), "item-P->P", "item-f->f", "item-x->f"}
			if oldX == "x/P/x2" {
				wantMoves = []string{"item-x->x2", "item-P->P", "item-f->f"}
			}
			assert.ElementsMatch(t, wantMoves, remote.moves, "the old x moves aside only while its name in P is taken")
			assert.Zero(t, remote.uploads, "nothing is uploaded")
			assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.6
//
// Here x is renamed x2 while OneDrive makes X2, a new x is made and f moved
// into it out of P, while OneDrive moves f into X2 and X2 onto P/f, the path
// f left. OneDrive's place for f wins, and the folder it put at P/f, at a
// path SQLite reads only as the source of f's move here, is made here, so
// f's move into it has its parent: one sync finishes it, with every item
// still the item it was and nothing uploaded.
func TestRunOnce_AFolderOneDriveMovedOntoThePathAFileLeftHereIsMadeHere(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot, logs, _ := newHeldFolderScenario(t)
	folder, ok := remote.itemAt("X2")
	require.True(t, ok)
	remote.moveAt(t, "P/f", "X2/f")
	remote.moveAt(t, "X2", "P/f")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.LessOrEqual(t, runs, 2)
	assert.Zero(t, superseded)
	local := harnessLocalTree(t, syncRoot)
	assert.Equal(t, "f\n", local["P/f/f"], "f is where OneDrive put it")
	assert.Equal(t, "/", local["P/f"])
	assert.NotContains(t, local, "x/f", "f is not left in the new x")
	assert.Equal(t, local, remote.tree(), "both sides hold one tree")
	assert.Equal(t, "P/f", remote.pathOf(folder.ID), "the folder OneDrive moved is still that item")
	assert.Equal(t, "P/f/f", remote.pathOf("item-f"), "f is still the item it was")
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// rotationScenario is one rotation through nesting split across the two
// sides, from the synced tree x, P holding f, and z: here are the renames
// made here in order (an empty source makes a new folder at the
// destination), there the moves made on OneDrive. want is the tree both
// sides end with, and paths where each item ends on OneDrive.
type rotationScenario struct {
	here, there [][2]string
	want        map[string]string
	paths       map[string]string
	// oneSync says one sync finishes it.
	oneSync bool
}

// runRotationScenario syncs the tree, makes the scenario's changes and syncs
// until done, then checks that both sides hold the scenario's tree, every
// item is still the item it was, and nothing was uploaded, made or deleted
// on OneDrive.
func runRotationScenario(t *testing.T, sc *rotationScenario) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	remote.addFile(t, "item-z", "root", "z", "z\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	for _, step := range sc.here {
		if step[0] == "" {
			require.NoError(t, os.Mkdir(local(step[1]), 0o750))
			continue
		}
		require.NoError(t, os.Rename(local(step[0]), local(step[1])))
	}
	for _, step := range sc.there {
		remote.moveAt(t, step[0], step[1])
	}

	runs, superseded := runScenarioUntilDone(t, eng)
	if sc.oneSync {
		assert.Equal(t, 1, runs, "one sync finishes it")
	}
	assert.Zero(t, superseded)
	assert.Equal(t, sc.want, remote.tree(), "OneDrive")
	assert.Equal(t, sc.want, harnessLocalTree(t, syncRoot), "this computer")
	for item, at := range sc.paths {
		assert.Equal(t, at, remote.pathOf(item), "%s is still the item it was", item)
	}
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.Empty(t, remote.folderCreates, "nothing is made on OneDrive")
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.13, R-2.17.6
//
// Here x is moved into P and a new x made, while OneDrive moves P into x: a
// cycle, in which OneDrive's nesting wins and this computer's move is
// undone. x's copy here, empty in P, would move back to x, where the new x
// is: the two are one folder by path, so the new x takes x's item, the copy
// in P is deleted here and P moves into x. One sync finishes it, with every
// item still the item it was and nothing uploaded or made on OneDrive.
func TestRunOnce_AFolderWhoseMoveHereIsUndoneMergesWithANewFolderAtItsPlace(t *testing.T) {
	t.Parallel()

	runRotationScenario(t, &rotationScenario{
		here:    [][2]string{{"x", "P/x"}, {"", "x"}},
		there:   [][2]string{{"P", "x/P"}},
		want:    map[string]string{"x": "/", "x/P": "/", "x/P/f": "f\n", "z": "z\n"},
		paths:   map[string]string{"item-x": "x", "item-P": "x/P"},
		oneSync: true,
	})
}

// Validates: R-2.17.13, R-2.17.6
//
// Here P is moved into x and a new, empty P made, while OneDrive moves x
// into P: a cycle, in which OneDrive's nesting wins and P goes back to its
// path, where the new P is. The new P holds nothing, so it gives way: it is
// deleted here and P lands in its place, then x moves into P. One sync
// finishes it, with every item still the item it was and nothing uploaded
// or made on OneDrive. Without it, P's move would wait for good for the new P to
// leave.
func TestRunOnce_AnEmptyNewFolderGivesWayToTheFolderWhoseMoveHereIsUndone(t *testing.T) {
	t.Parallel()

	runRotationScenario(t, &rotationScenario{
		here:    [][2]string{{"P", "x/P"}, {"", "P"}},
		there:   [][2]string{{"x", "P/x"}},
		want:    map[string]string{"P": "/", "P/f": "f\n", "P/x": "/", "z": "z\n"},
		paths:   map[string]string{"item-x": "P/x", "item-P": "P"},
		oneSync: true,
	})
}

// Validates: R-2.17.13, R-2.17.6
//
// Here P is moved into x and a new P made with a file in it, while OneDrive
// moves x into P: a cycle, in which OneDrive's nesting wins and P goes back
// to its path, where the new P is. Both hold something, so the new P is kept
// as a conflict copy, P lands and x moves into it, and the copy goes up as a
// new folder. One sync finishes it, and P, x and f are still the items they
// were.
func TestRunOnce_ANewFolderWithContentIsKeptAsideOfTheFolderWhoseMoveHereIsUndone(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("P"), local("x/P")))
	require.NoError(t, os.Mkdir(local("P"), 0o750))
	require.NoError(t, os.WriteFile(local("P/new"), []byte("new\n"), 0o600))
	remote.moveAt(t, "x", "P/x")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	tree := harnessLocalTree(t, syncRoot)
	assert.Equal(t, tree, remote.tree(), "both sides hold the same")
	kept := conflictCopyOf(t, tree, "P")
	assert.Equal(t, map[string]string{
		"P": "/", "P/f": "f\n", "P/x": "/", kept: "/", kept + "/new": "new\n",
	}, tree)
	for item, at := range map[string]string{"item-x": "P/x", "item-P": "P", "item-f": "P/f"} {
		assert.Equal(t, at, remote.pathOf(item), "%s is still the item it was", item)
	}
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.2.6, R-2.17.10
//
// OneDrive deletes P and moves x, with keep in it, onto its path, while here P
// is deleted and made again with a new file. The P here is the folder OneDrive
// deleted, whatever its identity, and holds something OneDrive never had: it
// is kept as a conflict copy, x lands at P, and the copy goes up as a new
// folder. One sync finishes it.
func TestRunOnce_AFolderMadeAgainHereWithContentIsKeptWhenOneDriveMovesAnotherOntoItsPath(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep", "keep\n")
	remote.addFolder("item-P", "root", "P")
	remote.addFile(t, "item-f", "item-P", "f", "f\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.RemoveAll(local("P")))
	require.NoError(t, os.Mkdir(local("P"), 0o750))
	require.NoError(t, os.WriteFile(local("P/new"), []byte("new\n"), 0o600))
	remote.deleteAt(t, "P")
	remote.moveAt(t, "x", "P")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	tree := harnessLocalTree(t, syncRoot)
	assert.Equal(t, tree, remote.tree(), "both sides hold the same")
	kept := conflictCopyOf(t, tree, "P")
	assert.Equal(t, map[string]string{"P": "/", "P/keep": "keep\n", kept: "/", kept + "/new": "new\n"}, tree)
	assert.Equal(t, "P", remote.pathOf("item-x"), "x is still the item it was")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// conflictCopyOf is the path in tree of the one conflict copy of name.
func conflictCopyOf(t *testing.T, tree map[string]string, name string) string {
	t.Helper()

	var kept []string
	for p := range tree {
		if strings.HasPrefix(p, name+".conflict-") && !strings.Contains(p, "/") {
			kept = append(kept, p)
		}
	}
	require.Len(t, kept, 1, "the folder %s made here is kept: %v", name, tree)

	return kept[0]
}

// Validates: R-2.17.6
//
// OneDrive moves p into x, makes a file and a folder in it there, and moves x
// onto p. One sync downloads the new file into p, moves p into x and x onto p,
// and uploads nothing.
func TestRunOnce_FoldersOneDriveTurnedInsideOutWithANewFileInsideEndInOneSync(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-p", "root", "p")
	remote.addFile(t, "item-f", "item-p", "f", "f\n")
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep", "keep\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	remote.moveAt(t, "p", "x/p")
	remote.addFile(t, "item-new", "item-p", "new", "new\n")
	remote.addFolder("item-g", "item-p", "g")
	remote.moveAt(t, "x", "p")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{
		"p": "/", "p/keep": "keep\n", "p/p": "/", "p/p/f": "f\n", "p/p/new": "new\n", "p/p/g": "/",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.Equal(t, downloadsBefore+1, remote.downloads, "only the new file is downloaded")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.11
//
// f moved to b here and to a on OneDrive, which then made a folder at f's
// synced path. b takes no change here for a while, so f's move to a fails. The
// folder waits for it, f stays the item it was, and once b takes changes again
// the next sync moves it: f is neither uploaded nor downloaded.
func TestRunOnce_AFileWhoseMoveFailsIsNotCopiedWhenAFolderTakesItsPath(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root ignores the permissions this test takes away")
	}
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-f", "root", "f", "f\n")
	remote.addFolder("item-a", "root", "a")
	remote.addFolder("item-b", "root", "b")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	downloads := remote.downloads
	b := filepath.Join(syncRoot, "b")
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "f"), filepath.Join(b, "f")))
	remote.moveAt(t, "f", "a/f")
	remote.addFolder("item-folder", "root", "f")

	require.NoError(t, os.Chmod(b, 0o500)) //nolint:gosec // the test makes its own folder read-only
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, os.Chmod(b, 0o700)) //nolint:gosec // the test makes its own folder writable again
	require.NoError(t, err)
	assert.Equal(t, "f\n", harnessLocalTree(t, syncRoot)["b/f"], "the move failed")
	clock.Advance(time.Hour)

	runScenarioUntilDone(t, eng)
	want := map[string]string{"a": "/", "a/f": "f\n", "b": "/", "f": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads, "f is not uploaded as a new file")
	assert.Equal(t, downloads, remote.downloads, "f is not downloaded again")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// p moved into x on one side, and a new p got a new folder g with a file in it,
// while the other side made its own g, with its own file, in the p it still
// had. The two g are in two folders and stay two: each sync ends with both
// where they were made, and each file is transferred once.
func TestRunOnce_NewFoldersAtOnePathInTwoFoldersStayTwo(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		"p": "/", "p/g": "/", "p/g/new": "in the new p\n",
		"x": "/", "x/p": "/", "x/p/f": "f\n", "x/p/g": "/", "x/p/g/old": "in the old p\n",
	}
	start := func(t *testing.T) (*moveScenarioRemote, *testEngine, string) {
		t.Helper()

		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		remote.addFolder("item-p", "root", "p")
		remote.addFile(t, "item-f", "item-p", "f", "f\n")
		remote.addFolder("item-x", "root", "x")
		eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)

		return remote, eng, syncRoot
	}
	finish := func(t *testing.T, remote *moveScenarioRemote, eng *testEngine, syncRoot string, downloads int) {
		t.Helper()

		runScenarioUntilDone(t, eng)
		assert.Equal(t, want, remote.tree(), "OneDrive")
		assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
		assert.Equal(t, 1, remote.uploads, "the file made here is uploaded once")
		assert.Equal(t, downloads+1, remote.downloads, "the file made on OneDrive is downloaded once")
		requireScenarioQuietPlan(t, eng)
	}

	t.Run("moved here", func(t *testing.T) {
		t.Parallel()

		remote, eng, syncRoot := start(t)
		downloads := remote.downloads
		require.NoError(t, os.Rename(filepath.Join(syncRoot, "p"), filepath.Join(syncRoot, "x", "p")))
		require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "p", "g"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "p", "g", "new"), []byte("in the new p\n"), 0o600))
		remote.addFolder("item-g", "item-p", "g")
		remote.addFile(t, "item-old", "item-g", "old", "in the old p\n")
		finish(t, remote, eng, syncRoot, downloads)
	})
	t.Run("moved on OneDrive", func(t *testing.T) {
		t.Parallel()

		remote, eng, syncRoot := start(t)
		downloads := remote.downloads
		remote.moveAt(t, "p", "x/p")
		remote.addFolder("item-p2", "root", "p")
		remote.addFolder("item-g", "item-p2", "g")
		remote.addFile(t, "item-new", "item-g", "new", "in the new p\n")
		require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "p", "g"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "p", "g", "old"), []byte("in the old p\n"), 0o600))
		finish(t, remote, eng, syncRoot, downloads)
	})
}

// Validates: R-2.17.6, R-2.17.9
//
// Here the folder x is renamed q, while OneDrive deletes the synced file
// P/f, or the folder P with it, and moves x onto that path. The two moves of
// x compose: OneDrive's place wins, and the folder here moves there, onto
// the synced file or folder OneDrive deleted, which gives way, and nothing
// is made or uploaded on OneDrive. Without it, the path would be reconciled as a type
// change, a folder made here at P/f while q went back to OneDrive as a new
// folder, so x would end twice.
func TestRunOnce_AFolderMovedOnBothSidesOntoAnEntryOneDriveDeletedEndsOnce(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		deleted string
		here    string
		empty   bool
		want    map[string]string
	}{
		{name: "a file", deleted: "P/f", here: "q", want: map[string]string{"P": "/", "P/f": "/", "P/f/keep.txt": "keep\n"}},
		{name: "a folder", deleted: "P", here: "q", want: map[string]string{"P": "/", "P/keep.txt": "keep\n"}},
		{name: "a file, x empty", deleted: "P/f", here: "q", empty: true, want: map[string]string{"P": "/", "P/f": "/"}},
		{name: "a folder, x empty", deleted: "P", here: "q", empty: true, want: map[string]string{"P": "/"}},
		{name: "a file, x moved into P", deleted: "P/f", here: "P/x", empty: true, want: map[string]string{"P": "/", "P/f": "/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-x", "root", "x")
			if !tc.empty {
				remote.addFile(t, "item-keep", "item-x", "keep.txt", "keep\n")
			}
			remote.addFolder("item-P", "root", "P")
			remote.addFile(t, "item-f", "item-P", "f", "f\n")
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Rename(local("x"), local(tc.here)))
			remote.deleteAt(t, tc.deleted)
			remote.moveAt(t, "x", tc.deleted)

			_, superseded := runScenarioUntilDone(t, eng)
			assert.Zero(t, superseded)
			assert.Equal(t, tc.want, remote.tree(), "OneDrive")
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, tc.deleted, remote.pathOf("item-x"), "x is still the item it was")
			assert.Zero(t, remote.uploads, "nothing is uploaded")
			assert.Empty(t, remote.folderCreates, "nothing is made on OneDrive")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.6
//
// A rotation through nesting split across the two sides, with a third move:
//   - x moved into P and f out of P onto x here, while OneDrive moves P into
//     x: OneDrive's nesting wins, x goes back to its path, which f holds,
//     and f's claim on it is undone; f moves first into P where P is here
//     now, then x out of P onto its path, then P into it;
//   - P moved into x and z onto P here, while OneDrive moves x into P: z,
//     found by its identity at P, goes back to z, P back to its path and x
//     into it;
//   - P moved into x here, while OneDrive moves x into P and P/f onto x: P
//     leaves x, x moves into P, and f, which P's move carried, moves onto x
//     the next pass.
//
// The syncs finish with OneDrive's tree on both sides, every item still the
// item it was, and nothing uploaded or made on OneDrive.
func TestRunOnce_ARotationThroughNestingSplitAcrossTheSidesConverges(t *testing.T) {
	t.Parallel()

	for name, sc := range map[string]*rotationScenario{
		"f moved onto x here": {
			here:  [][2]string{{"x", "P/x"}, {"P/f", "x"}},
			there: [][2]string{{"P", "x/P"}},
			want:  map[string]string{"x": "/", "x/P": "/", "x/P/f": "f\n", "z": "z\n"},
			paths: map[string]string{"item-x": "x", "item-P": "x/P", "item-f": "x/P/f", "item-z": "z"},
		},
		"z moved onto P here": {
			here:  [][2]string{{"P", "x/P"}, {"z", "P"}},
			there: [][2]string{{"x", "P/x"}},
			want:  map[string]string{"P": "/", "P/f": "f\n", "P/x": "/", "z": "z\n"},
			paths: map[string]string{"item-x": "P/x", "item-P": "P", "item-f": "P/f", "item-z": "z"},
		},
		"f moved onto x on OneDrive": {
			here:  [][2]string{{"P", "x/P"}},
			there: [][2]string{{"x", "P/x"}, {"P/f", "x"}},
			want:  map[string]string{"P": "/", "P/x": "/", "x": "f\n", "z": "z\n"},
			paths: map[string]string{"item-x": "P/x", "item-P": "P", "item-f": "x", "item-z": "z"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runRotationScenario(t, sc)
		})
	}
}

// Validates: R-2.17.7, R-2.17.6
//
// Here x is renamed x2 while OneDrive makes X2, a new x is made and f moved
// into it out of P and edited, while OneDrive moves f into the old x, so
// both sides hold f at x/f, in different folders. The local file there has
// f's identity, and OneDrive's move of f to the same path corroborates it: f
// is the same item, not a file made on both sides. While X2 holds the old x's
// move, nothing is downloaded or uploaded. Once X2 is renamed away, OneDrive's
// place wins: f moves here into the old x, now x2, carrying the edit, which
// is uploaded as the same item. Without it, OneDrive's version would be downloaded into
// x2 and the edit go up as a new file, splitting f into two items.
func TestRunOnce_AFileEditedHereThatBothSidesMovedStaysOneItem(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot, logs, inTheWay := newHeldFolderScenario(t)
	syncfixture.WriteLocalFile(t, syncRoot, "x/f", "edited\n")
	remote.moveAt(t, "P/f", "x/f")

	want := map[string]string{"P": "/", "x": "/", "x2": "/", "x2/f": "edited\n", "z": "z\n"}
	if !inTheWay.givesWay {
		runScenarioPass(t, eng)
		assert.Zero(t, remote.uploads, "nothing is uploaded while the old x's move waits")
		assert.NotContains(t, harnessLocalTree(t, syncRoot), "x2/f", "OneDrive's f is not downloaded beside the edit")

		remote.moveAt(t, "X2", "r1")
		want["r1"] = "/"
	}
	_, superseded := runScenarioUntilDone(t, eng)
	assert.Zero(t, superseded)
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x2/f", remote.pathOf("item-f"), "the edit is uploaded as the same item")
	assert.Equal(t, 1, remote.uploads, "the edit is uploaded once")
	inTheWay.assertDeletesAre(t)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.7, R-2.17.6
//
// Here f is renamed g and edited, while OneDrive renames it g too. The file
// here has f's identity at the path OneDrive moved f to, so it is f: the
// baseline is re-keyed to g, keeping the synced content, and the edit is
// uploaded as the same item, never downloaded over nor kept as a conflict
// copy beside OneDrive's version.
//
// The path OneDrive moved it to is proof enough where the filesystem records
// no birth times.
func TestRunOnce_AFileMovedAndEditedHereThatOneDriveMovedAlikeStaysOneItem(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		engine func(*testing.T, *moveScenarioRemote) (*testEngine, string, *syncfixture.SyncLockedBuffer)
	}{
		{"birth times", newRecreateScenarioEngine},
		{"no birth times", newRecreateScenarioEngineWithoutBirthTimes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-f", "root", "f", "f\n")
			eng, syncRoot, logs := tt.engine(t, remote)
			local := scenarioLocalPath(syncRoot)
			require.NoError(t, os.Rename(local("f"), local("g")))
			syncfixture.WriteLocalFile(t, syncRoot, "g", "edited\n")
			remote.moveAt(t, "f", "g")

			_, superseded := runScenarioUntilDone(t, eng)
			assert.Zero(t, superseded)
			want := map[string]string{"g": "edited\n"}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, "g", remote.pathOf("item-f"), "the edit is uploaded as the same item")
			assert.Equal(t, 1, remote.uploads, "the edit is uploaded once")
			assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.1, R-2.17.6
//
// The user made the folder d again here with its files, its folder x now
// spelled X, so X is a new folder on disk. OneDrive takes X for x's name: X is
// x renamed, so OneDrive's folder is renamed and what is in it on OneDrive
// comes along. Read as x deleted and X made, the plan asked OneDrive to delete
// x, which is refused once OneDrive moved a synced file into it (the swap),
// and X, which cannot be made beside x, waited for that delete for good
// (model test seed 360174).
func TestRunOnce_FolderMadeAgainHereInAnotherCaseIsRenamedOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		oneDrive func(t *testing.T, remote *moveScenarioRemote)
		want     map[string]string
		// xAt is where both sides hold x in the end, and inX the item
		// OneDrive holds at in.txt in it.
		xAt string
		inX string
	}{
		{
			name:     "OneDrive changed nothing",
			oneDrive: func(*testing.T, *moveScenarioRemote) {},
			want:     map[string]string{"d": "/", "d/X": "/", "d/X/in.txt": "in\n", "d/docs": "/", "d/docs/b.txt": "b\n"},
			xAt:      "d/X",
			inX:      "item-in",
		},
		{
			name: "OneDrive made a file in it",
			oneDrive: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.putFileAt(t, "d/x/new.txt", "new\n")
			},
			want: map[string]string{
				"d": "/", "d/X": "/", "d/X/in.txt": "in\n", "d/X/new.txt": "new\n", "d/docs": "/", "d/docs/b.txt": "b\n",
			},
			xAt: "d/X",
			inX: "item-in",
		},
		{
			name: "OneDrive moved a file into it",
			oneDrive: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "d/docs/b.txt", "d/x/b.txt")
			},
			want: map[string]string{"d": "/", "d/X": "/", "d/X/in.txt": "in\n", "d/X/b.txt": "b\n", "d/docs": "/"},
			xAt:  "d/X",
			inX:  "item-in",
		},
		{
			name: "OneDrive swapped its file with another",
			oneDrive: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "d/x/in.txt", "swap.txt")
				remote.moveAt(t, "d/docs/b.txt", "d/x/in.txt")
				remote.moveAt(t, "swap.txt", "d/docs/b.txt")
			},
			want: map[string]string{"d": "/", "d/X": "/", "d/X/in.txt": "b\n", "d/docs": "/", "d/docs/b.txt": "in\n"},
			xAt:  "d/X",
			inX:  "item-b",
		},
		{
			name: "OneDrive renamed it too",
			oneDrive: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "d/x", "d/y")
			},
			want: map[string]string{"d": "/", "d/y": "/", "d/y/in.txt": "in\n", "d/docs": "/", "d/docs/b.txt": "b\n"},
			xAt:  "d/y",
			inX:  "item-in",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-d", "root", "d")
			remote.addFolder("item-x", "item-d", "x")
			remote.addFile(t, "item-in", "item-x", "in.txt", "in\n")
			remote.addFolder("item-docs", "item-d", "docs")
			remote.addFile(t, "item-b", "item-docs", "b.txt", "b\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			tt.oneDrive(t, remote)
			require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "d"), filepath.Join(h.syncRoot, "old")))
			syncfixture.WriteLocalFile(t, h.syncRoot, "d/X/in.txt", "in\n")
			syncfixture.WriteLocalFile(t, h.syncRoot, "d/docs/b.txt", "b\n")
			require.NoError(t, os.RemoveAll(filepath.Join(h.syncRoot, "old")))
			syncHarnessUntilQuiet(t, h)

			assert.Equal(t, tt.want, remote.tree(), "OneDrive")
			assert.Equal(t, tt.want, harnessLocalTree(t, h.syncRoot), "this computer")
			assert.Equal(t, tt.xAt, remote.pathOf("item-x"), "x is still the item it was")
			assert.Equal(t, tt.xAt+"/in.txt", remote.pathOf(tt.inX))
			assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
			assert.Zero(t, remote.uploads, "nothing is uploaded")
			assertSyncInvariants(t, h)
		})
	}
}

// Validates: R-2.2.6, R-2.17.1
//
// The folder x was made again here at its own path, with the synced files put
// back into it, as after a restore from a copy, while OneDrive renamed x to X.
// The folder at the path is the item whatever its identity, so OneDrive's
// rename applies to it. Read as a new X to make and an x to delete, the plan
// had no way to run on a disk that takes the two names for one: x held the
// name X, and every pass ended superseded.
func TestRunOnce_AFolderMadeAgainHereFollowsOneDrivesRespelling(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-p", "root", "p")
	remote.addFolder("item-x", "item-p", "x")
	remote.addFolder("item-sub", "item-x", "sub")
	remote.addFile(t, "item-a", "item-x", "a.txt", "alpha\n")
	remote.addFile(t, "item-b", "item-sub", "b.txt", "beta\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	uploads, downloads := remote.uploads, remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("p/x"), local("p/old")))
	require.NoError(t, os.MkdirAll(local("p/x/sub"), 0o750))
	require.NoError(t, os.Rename(local("p/old/a.txt"), local("p/x/a.txt")))
	require.NoError(t, os.Rename(local("p/old/sub/b.txt"), local("p/x/sub/b.txt")))
	require.NoError(t, os.RemoveAll(local("p/old")))
	remote.moveAt(t, "p/x", "p/X")

	report := runScenarioPass(t, eng)
	assert.Equal(t, 1, report.Moves, "x is renamed, and what is in it goes with it")
	assert.Zero(t, report.Superseded)
	assert.Zero(t, report.LocalDeletes+report.RemoteDeletes+report.FolderCreates)
	want := map[string]string{"p": "/", "p/X": "/", "p/X/a.txt": "alpha\n", "p/X/sub": "/", "p/X/sub/b.txt": "beta\n"}
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, uploads, remote.uploads, "nothing is uploaded again")
	assert.Equal(t, downloads, remote.downloads, "nothing is downloaded again")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// OneDrive moves p/f into x, deletes p and renames x to p, while a folder is
// made in x here. One sync moves f into x, deletes the emptied p, renames x and
// takes the new folder up, and transfers no file.
func TestRunOnce_AFileMovedIntoTheFolderThatReplacesItsOwnEndsInOneSync(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-p", "root", "p")
	remote.addFile(t, "item-f", "item-p", "f", "f\n")
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-keep", "item-x", "keep", "keep\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads
	remote.moveAt(t, "p/f", "x/f")
	remote.deleteAt(t, "p")
	remote.moveAt(t, "x", "p")
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "x", "g"), 0o750))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes it")
	assert.Zero(t, superseded)
	want := map[string]string{"p": "/", "p/keep": "keep\n", "p/f": "f\n", "p/g": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads, "nothing is uploaded")
	assert.Equal(t, downloadsBefore, remote.downloads, "nothing is downloaded")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here photos moved out of archive and archive into photos, while OneDrive
// renamed archive to docs. The divergent rename keeps OneDrive's name, so
// archive moves here to docs, out of photos, and photos moves on OneDrive out
// of docs: each folder leaves the other on its own side, and neither move
// needs the other. The local move's source, below photos's path here, was read
// as below the path photos's OneDrive move lands on, and that move's source,
// below docs on OneDrive, as below the local move's destination: each waited
// for the other, a cycle dropped on every pass. One sync converges.
func TestRunOnce_FoldersNestedTheOtherWayOnEachSideConverge(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFolder("item-photos", "item-archive", "photos")
	remote.addFile(t, "item-c", "item-photos", "c.txt", "c\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("archive/photos"), local("photos")))
	require.NoError(t, os.Rename(local("archive"), local("photos/archive")))
	remote.moveAt(t, "archive", "docs")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	want := map[string]string{"docs": "/", "photos": "/", "photos/c.txt": "c\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here archive moved into docs as docs/docs, docs's a.txt into it and docs
// to archive: a rotation through nesting made on this computer, replayed on
// OneDrive. a.txt's move there runs after docs's, from the path docs's move
// carries it to, archive/a.txt, which also reads as below archive's old path,
// work that leaves archive before archive moves: archive's move waited for
// a.txt's, a.txt's for docs's, and docs's for archive to leave its path, a
// cycle dropped on every pass. a.txt now waits for the pass that sees the
// folders moved, and one sync converges with nothing downloaded or uploaded.
func TestRunOnce_ARotationThroughNestingHereWithAFileMovedInsideConverges(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-archive", "root", "archive")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("archive"), local("docs/docs")))
	require.NoError(t, os.Rename(local("docs/a.txt"), local("docs/docs/a.txt")))
	require.NoError(t, os.Rename(local("docs"), local("archive")))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	want := map[string]string{"archive": "/", "archive/docs": "/", "archive/docs/a.txt": "a\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.3.1, R-2.17.6
//
// Here e/c.txt is renamed to a.txt and e is deleted, while OneDrive moves the
// file to d/moved-c.txt and makes a new e/c.txt. The file ends at OneDrive's
// name on both sides, and the new e/c.txt is downloaded: e stays, on both
// sides, because it holds a file this computer never saw, and nothing on
// OneDrive is deleted. Nothing is refused on the way: the delete of e is
// never planned, where before only its eTag check on OneDrive refused it and
// the next pass downloaded the file.
func TestRunOnce_AFileOneDriveMadeWhereOneMovedAwayHereIsKept(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFolder("item-e", "root", "e")
	remote.addFile(t, "item-c", "item-e", "c.txt", "c\n")
	eng, syncRoot, _ := newRecreateScenarioEngineWithoutBirthTimes(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("e/c.txt"), local("a.txt")))
	require.NoError(t, os.Remove(local("e")))
	remote.move("item-c", "item-d", "moved-c.txt")
	remote.addFile(t, "item-new", "item-e", "c.txt", "made on OneDrive\n")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs)
	assert.Zero(t, superseded, "the delete of e is never planned, so nothing is refused")
	want := map[string]string{
		"d": "/", "d/moved-c.txt": "c\n", "e": "/", "e/c.txt": "made on OneDrive\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "d/moved-c.txt", remote.pathOf("item-c"), "c.txt is still the item it was")
	assert.Empty(t, remote.deletes, "nothing on OneDrive is deleted")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// OneDrive renamed q to r inside photos, moved d into r/x as docs, moved
// photos/c.md into docs and photos/q/x/f to photos/c.md. Here f's move left q
// before q's (children leave first), but it lands where c.md stands, which
// waits for q's move to make r/x: a cycle dropped on every pass (model test
// seed 4110213). f now waits a pass and moves from r/x.
func TestRunOnce_AFileLeavingForThePathOfAFileFollowingItsFolderWaitsAPass(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-photos", "root", "photos")
	remote.addFolder("item-q", "item-photos", "q")
	remote.addFolder("item-x", "item-q", "x")
	remote.addFile(t, "item-f", "item-x", "f", "f\n")
	remote.addFile(t, "item-c", "item-photos", "c.md", "c\n")
	remote.addFolder("item-d", "root", "d")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	remote.move("item-q", "item-photos", "r")
	remote.move("item-d", "item-x", "docs")
	remote.move("item-c", "item-d", "c.md")
	remote.move("item-f", "item-photos", "c.md")

	runScenarioUntilDone(t, eng)
	want := map[string]string{
		"photos": "/", "photos/c.md": "f\n", "photos/r": "/", "photos/r/x": "/",
		"photos/r/x/docs": "/", "photos/r/x/docs/c.md": "c\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
}

// Validates: R-2.17.6
//
// Here a.txt left d for c.txt, d moved into e and e was renamed d, while
// OneDrive deleted b.txt and made a folder in d (planner model seed 4601849).
// a.txt's move on OneDrive, from where OneDrive has it now, waited for e's
// move onto d, as if its source were in what that move brings, while d's move
// waited for a.txt to leave and e's for d to leave: the three were dropped as
// a cycle on every pass.
func TestRunOnce_AMoveOutOfAFolderLeavingRunsBeforeTheFolderLandingThere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	remote.addFolder("item-e", "root", "e")
	remote.addFile(t, "item-c", "item-e", "c.txt", "c\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("d/a.txt"), local("c.txt")))
	require.NoError(t, os.Rename(local("d"), local("e/d")))
	require.NoError(t, os.Rename(local("e"), local("d")))
	remote.deleteRemotely("item-b")
	remote.addFolder("item-new-e", "item-d", "e")

	runs, _ := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs)
	want := map[string]string{
		"c.txt": "a\n", "d": "/", "d/c.txt": "c\n", "d/d": "/", "d/d/e": "/",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "d/d", remote.pathOf("item-d"), "d is still the item it was")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here a.txt was renamed and edited in d and e deleted; OneDrive moved d into
// e, made a new d and moved b.txt into it as d/a.txt (planner model seed
// 4644119). b.txt's move lands in the old d here, but waits for a.txt, whose
// synced row is at d/a.txt and which follows d. Held in place for that move,
// d never moved, and the delete of e waited for d on every pass.
func TestRunOnce_AMoveIntoAFolderLeavingWaitsForTheRowThatFollowsIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-d", "root", "d")
	remote.addFile(t, "item-a", "item-d", "a.txt", "a\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	remote.addFolder("item-e", "root", "e")
	remote.addFile(t, "item-c", "item-e", "c.txt", "c\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("d/a.txt"), local("d/moved-a.txt")))
	require.NoError(t, os.WriteFile(local("d/moved-a.txt"), []byte("edited here\n"), 0o600))
	require.NoError(t, os.RemoveAll(local("e")))
	remote.move("item-d", "item-e", "d")
	remote.addFolder("item-new-d", "root", "d")
	remote.move("item-b", "item-new-d", "a.txt")

	runScenarioUntilDone(t, eng)
	want := map[string]string{
		"d": "/", "d/a.txt": "b\n", "e": "/", "e/d": "/", "e/d/moved-a.txt": "edited here\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "e/d", remote.pathOf("item-d"), "d is still the item it was")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6
//
// Here notes.txt is deleted and draft.txt renamed onto its name, while
// OneDrive changed only the case of draft.txt's name. The rename here wins,
// so draft.txt moves onto notes.txt on OneDrive, where notes.txt, deleted
// here, is deleted first. The move waited for notes.txt to leave OneDrive
// while nothing deleted it, on every sync (crash model seed 4300014).
func TestRunOnce_AFileRenamedHereOntoAFileDeletedHereWhileOneDriveRespelledIt(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-notes", "root", "notes.txt", "notes\n")
	remote.addFile(t, "item-draft", "root", "draft.txt", "draft\n")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Remove(local("notes.txt")))
	require.NoError(t, os.Rename(local("draft.txt"), local("notes.txt")))
	remote.moveAt(t, "draft.txt", "Draft.txt")

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the move")
	assert.Zero(t, superseded)
	want := map[string]string{"notes.txt": "draft\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.1, R-2.17.6
//
// OneDrive moved a.txt into docs, made a folder at a.txt's path and moved docs
// into it. Here a.txt holds the path of the new folder that docs lands in, and
// lands in docs itself. Each waited for the other on every pass (model test
// seed 5340185).
func TestRunOnce_AFileWhosePathTakesTheFolderItMovedIntoMovesAsideFirst(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, parent, at string
	}{
		{name: "straight into the folder", parent: "item-docs", at: "a.txt/docs/moved.txt"},
		{name: "into a folder below it", parent: "item-sub", at: "a.txt/docs/sub/moved.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "a\n")
			remote.addFolder("item-docs", "root", "docs")
			remote.addFolder("item-sub", "item-docs", "sub")
			eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
			downloadsBefore := remote.downloads

			syncfixture.WriteLocalFile(t, syncRoot, "docs/new-here.txt", "new here\n")
			remote.move("item-a", tc.parent, "moved.txt")
			remote.addFolder("item-new", "root", "a.txt")
			remote.addFile(t, "item-inside", "item-new", "inside.txt", "inside\n")
			remote.move("item-docs", "item-new", "docs")

			runScenarioUntilDone(t, eng)
			want := map[string]string{
				"a.txt": "/", "a.txt/inside.txt": "inside\n", "a.txt/docs": "/", "a.txt/docs/sub": "/",
				"a.txt/docs/new-here.txt": "new here\n", tc.at: "a\n",
			}
			assert.Equal(t, want, remote.tree(), "OneDrive")
			assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
			assert.Equal(t, tc.at, remote.pathOf("item-a"), "a.txt is still the item it was")
			assert.Empty(t, remote.deletes)
			assert.Equal(t, downloadsBefore+1, remote.downloads, "only the new file is downloaded")
			assert.NotContains(t, logs.String(), "dependency cycle")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.17.1, R-2.17.6
//
// Here x, which holds a folder photos, moved into a new x/photos, and
// docs/a.txt beside it. On OneDrive x and its photos still hold the paths
// of the two new folders x lands in, and x carries its photos along, so x
// moves aside first. Only the photos below x was seen to hold the path, which
// follows x, so x waited for it and everything below x waited for x, on every
// pass (model test seed 3540037).
func TestRunOnce_AFolderMovedBelowNewFoldersAtItsOwnAndItsChildsPathMovesOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-x", "root", "x")
	remote.addFile(t, "item-b", "item-x", "b.txt", "b\n")
	remote.addFolder("item-photos", "item-x", "photos")
	remote.addFile(t, "item-c", "item-photos", "c.txt", "c\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("x"), local("docs/old-x")))
	require.NoError(t, os.Mkdir(local("x"), 0o700))
	require.NoError(t, os.Mkdir(local("x/photos"), 0o700))
	require.NoError(t, os.Rename(local("docs/old-x"), local("x/photos/old-x")))
	require.NoError(t, os.Rename(local("docs/a.txt"), local("x/photos/a.txt")))

	runScenarioUntilDone(t, eng)
	want := map[string]string{
		"docs": "/", "x": "/", "x/photos": "/", "x/photos/a.txt": "a\n", "x/photos/old-x": "/", "x/photos/old-x/b.txt": "b\n",
		"x/photos/old-x/photos": "/", "x/photos/old-x/photos/c.txt": "c\n",
	}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "x/photos/old-x", remote.pathOf("item-x"))
	assert.Equal(t, "x/photos/old-x/photos", remote.pathOf("item-photos"))
	assert.Equal(t, "x/photos/a.txt", remote.pathOf("item-a"))
	assert.Empty(t, remote.deletes)
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.1, R-2.17.6
//
// Here docs/notes.txt moved out of docs/q to docs/kept.txt, and q was made
// again with a new notes.txt in it, while OneDrive renamed docs to papers. q
// is at its path under the folder it was in on both sides, so it follows
// docs. Read as a q to delete and another to make at papers/q, the delete
// was refused on every pass for the new notes.txt, whose upload waited for
// the move of docs, which waited for the delete (model test seeds 3830025 and
// 4210213).
func TestRunOnce_AFolderMadeAgainHereFollowsTheFolderOneDriveMoved(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFolder("item-q", "item-docs", "q")
	remote.addFile(t, "item-notes", "item-q", "notes.txt", "notes\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs/q/notes.txt"), local("docs/kept.txt")))
	require.NoError(t, os.Rename(local("docs/q"), local("old-q")))
	require.NoError(t, os.Mkdir(local("docs/q"), 0o700))
	require.NoError(t, os.Remove(local("old-q")))
	syncfixture.WriteLocalFile(t, syncRoot, "docs/q/notes.txt", "written anew\n")
	remote.moveAt(t, "docs", "papers")

	runScenarioUntilDone(t, eng)
	want := map[string]string{"papers": "/", "papers/q": "/", "papers/q/notes.txt": "written anew\n", "papers/kept.txt": "notes\n"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "papers/q", remote.pathOf("item-q"))
	assert.Equal(t, "papers/kept.txt", remote.pathOf("item-notes"))
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "folder still contains files")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.6, R-2.17.2
//
// Here archive moved into docs and a file was saved under its name, while
// OneDrive moved docs into archive. OneDrive's move wins, so archive goes
// back to its place, which the new file holds: the file is renamed to a
// conflict copy and kept. Without it archive, docs and the file's own upload
// waited for each other on every pass (model test seed 4800014).
func TestRunOnce_AFolderMovedBackOntoANewFileKeepsTheFileAsAConflictCopy(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-archive", "root", "archive")
	remote.addFile(t, "item-old", "item-archive", "old.txt", "old\n")
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("archive"), local("docs/archive")))
	syncfixture.WriteLocalFile(t, syncRoot, "archive", "saved here\n")
	remote.moveAt(t, "docs", "archive/docs")

	runs, _ := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes")

	tree := remote.tree()
	assert.Equal(t, tree, harnessLocalTree(t, syncRoot), "both sides end equal")
	var copies []string
	for p, content := range tree {
		if strings.HasPrefix(p, "archive.conflict-") {
			copies = append(copies, content)
			delete(tree, p)
		}
	}
	assert.Equal(t, []string{"saved here\n"}, copies, "the new file is kept as one conflict copy")
	want := map[string]string{"archive": "/", "archive/old.txt": "old\n", "archive/docs": "/", "archive/docs/a.txt": "a\n"}
	assert.Equal(t, want, tree, "every file once, at OneDrive's place")
	assert.Equal(t, "archive", remote.pathOf("item-archive"))
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.1, R-2.17.6
//
// Here docs moves into x/photos, a new docs is made and photos moves into it,
// while OneDrive respells photos as Photos. docs makes way for the new docs by
// landing in photos where OneDrive has it, x/Photos, but the synced row that
// names the folder is still at x/photos: the move was refused on every pass,
// "parent folder x/Photos has not been synced yet", and the new docs and
// photos waited for it (model test seed 4730074).
func TestRunOnce_AFolderMakesWayBesideTheFolderOneDriveRespelled(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-x", "root", "x")
	remote.addFolder("item-photos", "item-x", "photos")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("x/photos/docs")))
	require.NoError(t, os.Mkdir(local("docs"), 0o700))
	require.NoError(t, os.Rename(local("x/photos"), local("docs/photos")))
	remote.moveAt(t, "x/photos", "x/Photos")

	_, superseded := runScenarioUntilDone(t, eng)
	assert.Zero(t, superseded)
	want := map[string]string{"docs": "/", "docs/photos": "/", "docs/photos/docs": "/", "docs/photos/docs/a.txt": "a\n", "x": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "docs/photos", remote.pathOf("item-photos"))
	assert.Equal(t, "docs/photos/docs", remote.pathOf("item-docs"))
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "has not been synced yet")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.1, R-2.17.6
//
// Here docs moves into photos as photos/docs, a new docs is made and photos
// moves into it as docs/x, and a new photos is made. On OneDrive docs moves
// into photos before photos leaves, as it did here. Its parent was found by
// path, the new photos, which waits for photos to leave, photos for the new
// docs, and the new docs for docs to leave: a cycle dropped on every pass
// (model test seed 4820004).
func TestRunOnce_FoldersMovedIntoEachOtherAndMadeAgainHereMoveOnOneDrive(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "a\n")
	remote.addFolder("item-photos", "root", "photos")
	eng, syncRoot, logs := newRecreateScenarioEngine(t, remote)
	downloadsBefore := remote.downloads

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("docs"), local("photos/docs")))
	require.NoError(t, os.Mkdir(local("docs"), 0o700))
	require.NoError(t, os.Rename(local("photos"), local("docs/x")))
	require.NoError(t, os.Mkdir(local("photos"), 0o700))

	runs, superseded := runScenarioUntilDone(t, eng)
	assert.Equal(t, 1, runs, "one sync finishes the moves")
	assert.Zero(t, superseded)
	want := map[string]string{"docs": "/", "docs/x": "/", "docs/x/docs": "/", "docs/x/docs/a.txt": "a\n", "photos": "/"}
	assert.Equal(t, want, remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, syncRoot), "this computer")
	assert.Equal(t, "docs/x", remote.pathOf("item-photos"))
	assert.Equal(t, "docs/x/docs", remote.pathOf("item-docs"))
	assert.Zero(t, remote.uploads)
	assert.Equal(t, downloadsBefore, remote.downloads)
	assert.NotContains(t, logs.String(), "dependency cycle")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.1, R-2.17.6
//
// Here folder c is respelled C, a file c is saved beside it and d is deleted,
// while OneDrive moves c's in.txt into d and puts the same file at c. The two names are one to OneDrive, so
// the clash is reported and in.txt moves nowhere until the user renames one of
// them. The delete of d on OneDrive waits for it: planned, it was refused on
// every pass for the in.txt that d holds (model test seed 5850149).
func TestRunOnce_ADeleteWaitsForAFileANameClashHoldsInTheFolder(t *testing.T) {
	t.Parallel()
	skipUnlessNamesCoexist(t, "C", "c")

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-c", "root", "c")
	remote.addFile(t, "item-in", "item-c", "in.txt", "in\n")
	remote.addFolder("item-d", "root", "d")
	eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)

	local := scenarioLocalPath(syncRoot)
	require.NoError(t, os.Rename(local("c"), local("C")))
	require.NoError(t, os.WriteFile(local("c"), []byte("file c\n"), 0o600))
	require.NoError(t, os.Remove(local("d")))
	remote.moveAt(t, "c/in.txt", "d/in.txt")
	remote.deleteAt(t, "c")
	remote.putFileAt(t, "c", "file c\n")

	// The first sync reports the clash; the later ones meet it as known.
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	for range 2 {
		report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		assert.Zero(t, report.Superseded, "the delete is not planned while the file waits in the folder")
	}
	assert.Equal(t, "in\n", remote.tree()["d/in.txt"], "the file stays on OneDrive")
	assert.FileExists(t, local("C/in.txt"))
	assert.Empty(t, remote.deletes)
}

// A folder above the new file's own was renamed on OneDrive, and OneDrive
// reports only the renamed folder and the new file: the file belongs below the
// folder's new name, whether the rename came in the same change list or in an
// earlier one that this computer has not carried out yet. Placed by where its
// folder was last synced, the file never appeared here.
//
// Validates: R-2.4.20
func TestRunOnce_ANewFileBelowAFolderRenamedOnOneDriveLandsUnderItsNewName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// seenBefore is a sync between the rename and the new file that sees
		// the rename and leaves it for later.
		seenBefore bool
		at         string
		want       map[string]string
	}{
		{
			name: "renamed in the same change list", at: "new/sub/b.txt",
			want: map[string]string{"new": "/", "new/sub": "/", "new/sub/a.txt": "a\n", "new/sub/b.txt": "b\n"},
		},
		{
			name: "renamed in an earlier change list", seenBefore: true, at: "new/sub/b.txt",
			want: map[string]string{"new": "/", "new/sub": "/", "new/sub/a.txt": "a\n", "new/sub/b.txt": "b\n"},
		},
		{
			name: "directly in the folder renamed earlier", seenBefore: true, at: "new/b.txt",
			want: map[string]string{"new": "/", "new/b.txt": "b\n", "new/sub": "/", "new/sub/a.txt": "a\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.ancestorsUnreported = true
			remote.addFolder("item-old", "root", "old")
			remote.addFolder("item-sub", "item-old", "sub")
			remote.addFile(t, "item-a", "item-sub", "a.txt", "a\n")
			eng, syncRoot, _ := newRecreateScenarioEngine(t, remote)
			remote.moveAt(t, "old", "new")
			if tc.seenBefore {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
				require.NoError(t, err)
			}
			remote.putFileAt(t, tc.at, "b\n")

			_, superseded := runScenarioUntilDone(t, eng)
			assert.Zero(t, superseded)
			assert.Equal(t, tc.want, remote.tree(), "OneDrive")
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot), "this computer")
			requireScenarioQuietPlan(t, eng)
		})
	}
}
