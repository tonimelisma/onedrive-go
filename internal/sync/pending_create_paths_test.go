package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The tests here follow a pending-create record when its item or its path
// changes place: a rename online, a move the client commits, a path another
// placeholder takes, a path the scan stops visiting. The record is keyed by
// path and must stay with its item, or end, never stay behind at a path the
// item left.

// Validates: R-5.6.15
//
// The content filter starts hiding the path of a create whose content step
// failed after its placeholder was recorded. Observation still adopts the
// placeholder, the plan removes the hidden baseline row, and that outcome
// ends the record of the item it removes from the baseline.
func TestRunOnce_PlaceholderAtAPathTheFilterHidesLosesItsRecord(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	// A file both sides keep, so no pass sees one side emptied.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("my words\n"), 0o600))

	remote.mu.Lock()
	remote.interruptCreates = true
	remote.mu.Unlock()
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	pending, found, err := pendingCreateAt(t.Context(), eng.baseline, "doc.txt")
	require.NoError(t, err)
	require.True(t, found)
	require.NotEmpty(t, pending.ItemID, "the placeholder is recorded")

	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	eng.contentFilter = syncdomain.ContentFilterConfig{IgnoredPaths: []string{"doc.txt"}}
	expireRetryWork(t, eng)
	runScenarioPass(t, eng)

	requireNoPendingCreateAt(t, eng.baseline, "doc.txt", "the record ends with the hidden baseline row")
	_, _, inBaseline := syncstoretest.ReadBaselineRow(t, eng.baseline, pending.ItemID)
	assert.False(t, inBaseline)
}

// Validates: R-5.6.15, R-2.4.4
//
// An adopted placeholder on a drive that gives empty files no hash, renamed
// online while still empty while the user's content waits to go into it: the
// rename moves the item's eTag and modification time, which are all the
// comparison of a hashless empty file has. The plan follows the rename and
// uploads the user's file into the item by ID; it never reads the moved
// eTag as an edit on both sides, which made a conflict copy.
func TestRunOnce_AdoptedHashlessPlaceholderRenamedOnlineIsFinishedWithoutAConflict(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.hashlessEmptyFiles = true
	// A file both sides keep, so no pass sees one side emptied.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	require.NoError(t, os.WriteFile(filepath.Join(h.syncRoot, "doc.txt"), []byte("my words\n"), 0o600))

	// The create stops after its empty item; a pass that uploads nothing
	// adopts it.
	remote.mu.Lock()
	remote.interruptCreates = true
	remote.mu.Unlock()
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	placeholder, ok := remote.itemAt("doc.txt")
	require.True(t, ok)
	_, err = h.eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	_, _, adopted := syncstoretest.ReadBaselineRow(t, h.eng.baseline, placeholder.ID)
	require.True(t, adopted, "the placeholder is adopted")

	// Someone renames the empty item online.
	remote.mu.Lock()
	remote.moveLocked(placeholder.ID, "root", renamedPath)
	renamed := remote.items[placeholder.ID]
	renamed.ETag = remote.nextETag()
	renamed.ModifiedAt = renamed.ModifiedAt.Add(time.Hour)
	remote.touch(placeholder.ID)
	remote.mu.Unlock()
	expireRetryWork(t, h.eng)
	h.beginRound(t)
	report := runScenarioPass(t, h.eng)

	assert.Zero(t, report.ConflictCopies, "no conflict copy: %+v", report)
	finished, ok := remote.itemAt(renamedPath)
	require.True(t, ok, "the user's file follows the rename: %v", remote.tree())
	assert.Equal(t, placeholder.ID, finished.ID, "the content went into the placeholder by ID")
	assert.Equal(t, map[string]string{"keep.txt": "keep\n", renamedPath: "my words\n"}, remote.tree())
	assertSyncInvariants(t, h)
}

// Validates: R-5.6.15
//
// The scenario fake creates a new file the way graph.UploadCreating does: a
// zero-byte file is complete as created, and the create hook never runs for
// it. Running it there made every scenario and chaos test record a zero-byte
// create's item, a path production never takes.
func TestMoveScenarioRemote_ZeroByteCreateRunsNoCreateHook(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	hooked := 0
	hook := func(*graph.Item) error {
		hooked++
		return nil
	}

	empty, err := remote.uploadCreating(t, "root", "empty.txt", strings.NewReader(""), 0, hook)
	require.NoError(t, err)
	assert.Zero(t, hooked, "a zero-byte create runs no hook")
	assert.Zero(t, empty.Size)

	_, err = remote.uploadCreating(t, "root", "full.txt", strings.NewReader("words\n"), int64(len("words\n")), hook)
	require.NoError(t, err)
	assert.Equal(t, 1, hooked, "a create with content runs it once")
}
