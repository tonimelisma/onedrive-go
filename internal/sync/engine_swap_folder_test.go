package sync

import (
	"context"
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
)

// replacedFolder is a folder m that was replaced by one from further down in it, with an
// entry m/in in both, whose first one OneDrive does not delete yet.
type replacedFolder struct {
	*testEngine
	root, away string // away has the old m
	remote     *moveScenarioRemote
	clock      *syncfixture.ManualClock
	answers    bool // whether OneDrive answers a delete
}

// newReplacedFolder replaces m by the folder from that is in it, in which in is a file or a folder.
func newReplacedFolder(t *testing.T, from string, isFile bool) *replacedFolder {
	t.Helper()
	r := &replacedFolder{
		remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), away: filepath.Join(t.TempDir(), "old"),
		clock: syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC)), answers: true,
	}
	client := r.remote.client(t)
	deleteItem := client.DeleteItemIfMatchFn
	client.DeleteItemIfMatchFn = func(ctx context.Context, driveID driveid.ID, itemID, ifMatch string) error {
		if !r.answers {
			return &graph.GraphError{StatusCode: 503, Err: graph.ErrServerError}
		}

		return deleteItem(ctx, driveID, itemID, ifMatch)
	}
	r.testEngine, r.root = newTestEngine(t, client)
	installManualClockForTestEngine(r.testEngine, r.clock)
	require.NoError(t, os.MkdirAll(filepath.Join(r.root, "m", from), 0o700))
	if isFile {
		syncfixture.WriteLocalFile(t, r.root, "m/"+from+"/in", "new")
	} else {
		require.NoError(t, os.Mkdir(filepath.Join(r.root, "m", from, "in"), 0o700))
	}
	syncfixture.WriteLocalFile(t, r.root, "keep", "keep")
	runScenarioPass(t, r.testEngine)

	require.NoError(t, os.Rename(filepath.Join(r.root, "m"), r.away))
	require.NoError(t, os.Rename(filepath.Join(r.away, from), filepath.Join(r.root, "m")))
	r.answers = false
	r.sync(t)

	return r
}

func (r *replacedFolder) sync(t *testing.T) *Report {
	t.Helper()
	r.clock.Advance(48 * time.Hour) // a step that failed is due again
	report, err := r.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	return report
}

// Validates: R-2.8.10, R-2.17.1
//
// By the next sync the new entry has settled, and the plan has it no more, but it is no sign
// of the one that was deleted. That one is, when it comes back.
func TestRunOnce_AFolderReplacedByOneInItGoesOnceOneDriveAnswers(t *testing.T) {
	t.Parallel()

	replaced := map[string]string{"m": "/", "m/in": "/", "keep": "keep"}
	for name, c := range map[string]struct {
		isFile, comesBack bool
		want              map[string]string
	}{
		"a folder of that name": {want: replaced},
		"a file of that name":   {isFile: true, want: map[string]string{"m": "/", "m/in": "new", "keep": "keep"}},
		"the folder comes back": {comesBack: true, want: replaced},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newReplacedFolder(t, "in/rn", c.isFile)
			r.answers = true
			if c.comesBack {
				require.NoError(t, os.Remove(filepath.Join(r.root, "m", "in")))
				require.NoError(t, os.Rename(filepath.Join(r.away, "in"), filepath.Join(r.root, "m", "in")))
			}
			for range 2 {
				assert.Zero(t, r.sync(t).Superseded)
			}

			assert.Equal(t, c.want, r.remote.tree())
		})
	}
}

// Validates: R-2.8.10
//
// The new m/in is a file, and what was in the old one goes too: nothing can be below a file.
func TestRunOnce_AFolderReplacedByOneWithAFileInItGoesOnceOneDriveAnswers(t *testing.T) {
	t.Parallel()

	r := newReplacedFolder(t, "in/x/rn", true)
	r.answers = true
	for range 2 {
		assert.Zero(t, r.sync(t).Superseded)
	}

	assert.Equal(t, map[string]string{"m": "/", "m/in": "new", "keep": "keep"}, r.remote.tree())
}

// Validates: R-2.4.19
//
// The folder on OneDrive that a shared folder's shortcut goes to is the one of the folder
// that is here now.
func TestPlacement_TheFolderThatTookAPathIsTheOneAtIt(t *testing.T) {
	t.Parallel()

	r := newReplacedFolder(t, "in/rn", false)
	r.sync(t)
	p, err := r.flow.shortcuts.newPlacement(t.Context(), placementScan{decide: r.flow.decideAsLookedAt(localLook{})})
	require.NoError(t, err)
	itemID, err := p.syncedFolderAt(t.Context(), "m/in")
	require.NoError(t, err)

	require.NotEmpty(t, itemID)
	assert.Equal(t, "m/in", r.remote.pathOf(itemID))
}
