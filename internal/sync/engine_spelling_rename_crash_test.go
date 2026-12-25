package sync

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// cutSpellingRename is a sync folder whose Report.txt and Photos OneDrive
// respelled, as a process that died while it respelled one of them here left
// it: the one it was at has a temporary name.
func cutSpellingRename(t *testing.T) *crashCapture {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-report", "root", "Report.txt", "report\n")
	remote.addFolder("item-photos", "root", "Photos")
	remote.addFile(t, "item-one", "item-photos", "one.jpg", "one\n")
	var capture *crashCapture
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
		inputs.hooks.interposeSyncTree = synctest.CaseInsensitive
		inputs.hooks.adaptSyncTree = func(tree *synctree.Root) *synctree.Root {
			return tree.WithRespellingIgnoredForTest(func(from string) {
				if strings.Contains(from, ".swap-1") {
					assert.NoError(t, capture.hook(capture.point))
				}
			})
		}
	})
	eng.hooks.serializeWorkers = true
	runScenarioPass(t, eng)
	remote.moveAt(t, "Report.txt", "report.txt")
	remote.moveAt(t, "Photos", "photos")

	capture = &crashCapture{
		point: "between the two renames", srcDir: filepath.Dir(syncRoot), dstDir: t.TempDir(), remote: remote,
	}
	runScenarioPass(t, eng)
	require.True(t, capture.captured)

	assert.Equal(t, respelledTree(), harnessLocalTree(t, syncRoot), "the process that lived on respelled both")

	return capture
}

func respelledTree() map[string]string {
	return map[string]string{"report.txt": "report\n", "photos": syncfixture.ModelFolderSentinel, "photos/one.jpg": "one\n"}
}

// The process dies between the two renames that respell an entry where the
// volume takes a rename onto another spelling as done. The step's note says
// under which temporary name the entry is, so the next sync moves it on: it is
// deleted nowhere, uploaded under no temporary name and not downloaded again.
//
// Validates: R-2.12.8
func TestSpellingRename_ACrashHalfWayIsFinishedByTheNextSync(t *testing.T) {
	t.Parallel()

	capture := cutSpellingRename(t)
	recovered := capture.reopen(t)
	cut := harnessLocalTree(t, recovered.syncRoot)
	require.NotEqual(t, respelledTree(), cut)
	name := temporaryName(t, recovered.syncRoot)
	was := syncfixture.EntryIdentity(t, filepath.Join(recovered.syncRoot, name))

	syncHarnessUntilQuiet(t, recovered)

	assert.Equal(t, respelledTree(), harnessLocalTree(t, recovered.syncRoot))
	assert.Equal(t, respelledTree(), recovered.remote.tree())
	respelled := strings.ToLower(strings.Replace(name, ".swap-1", "", 1))
	assert.Equal(t, was, syncfixture.EntryIdentity(t, filepath.Join(recovered.syncRoot, respelled)), "it was moved, not downloaded again")
}

// A dry run changes nothing on disk, an entry under a temporary name included.
//
// Validates: R-2.12.8
func TestSpellingRename_ADryRunLeavesTheTemporaryName(t *testing.T) {
	t.Parallel()

	recovered := cutSpellingRename(t).reopen(t)
	before := harnessLocalTree(t, recovered.syncRoot)

	_, err := recovered.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})

	require.NoError(t, err)
	assert.Equal(t, before, harnessLocalTree(t, recovered.syncRoot))
	assert.Equal(t, respelledTree(), recovered.remote.tree())
}

// Another entry took the name meanwhile. Neither replaces the other, and
// nothing is lost.
//
// Validates: R-2.12.8
func TestSpellingRename_ANameTakenMeanwhileKeepsBoth(t *testing.T) {
	t.Parallel()

	recovered := cutSpellingRename(t).reopen(t)
	respelled := strings.ToLower(strings.Replace(temporaryName(t, recovered.syncRoot), ".swap-1", "", 1))
	syncfixture.WriteLocalFile(t, recovered.syncRoot, respelled, "other\n")

	syncHarnessUntilQuiet(t, recovered)

	local := harnessLocalTree(t, recovered.syncRoot)
	assert.Equal(t, local, recovered.remote.tree())
	contents := strings.Join(slices.Collect(maps.Values(local)), "")
	for _, content := range []string{"other\n", "report\n", "one\n"} {
		assert.Contains(t, contents, content)
	}
}

// The state database was reset, or lost, before the next sync. Nothing says
// then that the name was a temporary one, so the entry is an ordinary one of
// the user's: it goes up under the name it has, where the user sees it, and
// OneDrive's own comes down again. Nothing is deleted.
//
// Validates: R-2.12.8, R-2.5.9
func TestSpellingRename_AfterAResetTheTemporaryNameIsAnOrdinaryOne(t *testing.T) {
	t.Parallel()

	capture := cutSpellingRename(t)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(filepath.Join(capture.dstDir, crashTestDBName+suffix)); suffix == "" {
			require.NoError(t, err)
		}
	}
	eng, syncRoot := newTestEngineInDir(t, t.Context(), capture.remoteCopy.client(t), capture.dstDir)
	h := &syncHarness{eng: eng, remote: capture.remoteCopy, syncRoot: syncRoot}
	require.NotEmpty(t, temporaryName(t, syncRoot))
	want := respelledTree()
	for name, content := range harnessLocalTree(t, syncRoot) {
		if strings.Contains(name, ".swap-1") {
			want[name] = content
		}
	}

	syncHarnessUntilQuiet(t, h)

	assert.Equal(t, want, h.remote.tree())
	assert.Len(t, harnessLocalTree(t, syncRoot), len(want), "OneDrive's own came down again")
}

// temporaryName is the entry of the sync folder a cut rename left under a
// temporary name.
func temporaryName(t *testing.T, syncRoot string) string {
	t.Helper()

	names := syncfixture.LocalNames(t, syncRoot)
	at := slices.IndexFunc(names, func(name string) bool { return strings.Contains(name, ".swap-1") })
	require.NotEqual(t, -1, at, "%v", names)

	return names[at]
}
