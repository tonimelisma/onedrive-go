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
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// replacedFolder is a folder m that was replaced by one from further down in it, with an
// entry m/in in both, whose first one OneDrive does not delete yet.
type replacedFolder struct {
	*testEngine
	root, away string // away has the old m
	in         string // the folder that has m
	remote     *moveScenarioRemote
	clock      *syncfixture.ManualClock
	answers    bool // whether OneDrive answers a delete
}

// newReplacedFolder replaces m by the folder at from in it, in which makeIn makes the entry in.
func newReplacedFolder(t *testing.T, from string, makeIn func(at string) error, configure ...func(*engineInputs)) *replacedFolder {
	t.Helper()

	return newReplacedFolderIn(t, "", from, makeIn, configure...)
}

// newReplacedFolderIn has m behind a followed link, unless link is empty.
func newReplacedFolderIn(
	t *testing.T, link, from string, makeIn func(at string) error, configure ...func(*engineInputs),
) *replacedFolder {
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
	r.testEngine, r.root = newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) {
		for _, set := range configure {
			set(in)
		}
	})
	installManualClockForTestEngine(r.testEngine, r.clock)
	r.in = r.root
	if link != "" {
		r.in = t.TempDir()
		require.NoError(t, os.Symlink(r.in, filepath.Join(r.root, link)))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(r.in, "m", from), 0o700))
	require.NoError(t, makeIn(filepath.Join(r.in, "m", from, "in")))
	syncfixture.WriteLocalFile(t, r.root, "keep", "keep")
	runScenarioPass(t, r.testEngine)

	require.NoError(t, os.Rename(filepath.Join(r.in, "m"), r.away))
	require.NoError(t, os.Rename(filepath.Join(r.away, from), filepath.Join(r.in, "m")))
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

func makeFolder(at string) error {
	return os.Mkdir(at, 0o700) //nolint:wrapcheck // the test's own
}

// Validates: R-2.8.10, R-2.17.1
//
// By the next sync the new entry has settled, and the plan has it no more, but it is no sign
// of the one that was deleted. That one is, when it comes back.
func TestRunOnce_AFolderReplacedByOneInItGoesOnceOneDriveAnswers(t *testing.T) {
	t.Parallel()

	replaced := map[string]string{"m": "/", "m/in": "/", "keep": "keep"}
	for name, c := range map[string]struct {
		makeIn    func(at string) error
		comesBack bool
		want      map[string]string
	}{
		"a folder of that name": {makeIn: makeFolder, want: replaced},
		"a file of that name": {
			makeIn: makeFile,
			want:   map[string]string{"m": "/", "m/in": "new", "keep": "keep"},
		},
		"the folder comes back": {makeIn: makeFolder, comesBack: true, want: replaced},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newReplacedFolder(t, "in/rn", c.makeIn)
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

func followSymlinks(in *engineInputs) {
	in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true}
}

func makeFile(at string) error {
	return os.WriteFile(at, []byte("new"), 0o600) //nolint:wrapcheck // the test's own
}

// Validates: R-2.8.10
//
// The new m/in is a file, and what was in the old one goes too: nothing can be below a file.
func TestRunOnce_AFolderReplacedByOneWithAFileInItGoesOnceOneDriveAnswers(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		link string
		want map[string]string
	}{
		"in the sync folder": {want: map[string]string{"m": "/", "m/in": "new", "keep": "keep"}},
		"behind a link":      {link: "l", want: map[string]string{"l": "/", "l/m": "/", "l/m/in": "new", "keep": "keep"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newReplacedFolderIn(t, c.link, "in/x/rn", makeFile, followSymlinks)
			r.answers = true
			for range 2 {
				assert.Zero(t, r.sync(t).Superseded)
			}

			assert.Equal(t, c.want, r.remote.tree())
		})
	}
}

// Validates: R-2.4.6, R-2.8.10, R-2.17.1
//
// The new m/in is a followed link, which has settled by the next sync, and what was in the
// old one is gone all the same, though the plan does not have the link any more.
func TestRunOnce_AFolderReplacedByALinkInItGoesOnceOneDriveAnswers(t *testing.T) {
	t.Parallel()

	target := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "g"), []byte("g"), 0o600))
	r := newReplacedFolder(t, "in/x/rn", func(at string) error {
		return os.Symlink(target, at)
	}, followSymlinks)
	r.answers = true
	for range 2 {
		assert.Zero(t, r.sync(t).Superseded)
	}

	assert.Equal(t, map[string]string{"m": "/", "m/in": "/", "m/in/g": "g", "keep": "keep"}, r.remote.tree())
}

// Validates: R-2.8.10
//
// The empty folder a/x gives way to b/y, which got its name here, while b became a on
// OneDrive and got the first a/x there. A run that changes nothing here leaves that where it is, at the very path
// of its delete on OneDrive, and it is no sign that anybody brought it back.
func TestRunOnce_AnUploadOnlyRunDeletesAnEmptyFolderThatGivesWay(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(*engineInputs) {})
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "x"), 0o700))
	syncfixture.WriteLocalFile(t, root, "b/y/f", "f")
	runScenarioPass(t, eng)

	remote.moveAt(t, "a", "old")
	remote.moveAt(t, "b", "a")
	remote.moveAt(t, "old/x", "a/x")
	require.NoError(t, os.Rename(filepath.Join(root, "b", "y"), filepath.Join(root, "b", "x")))
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)

	assert.Zero(t, report.Superseded)
	assert.Equal(t, map[string]string{"old": "/", "a": "/", "a/x": "/", "a/x/f": "f"}, remote.tree())
	assert.DirExists(t, filepath.Join(root, "a", "x"))
}

// Validates: R-2.8.10
//
// On a disk that takes In and in for one name, the new entry In is what is found at m/in: it
// stays on both sides, and is no sign of the old m/in, which goes.
func TestCaseInsensitiveShim_AFolderReplacedByOneInItKeepsItsCaseVariant(t *testing.T) {
	t.Parallel()

	r := newReplacedFolder(t, "in/rn", func(at string) error {
		return makeFolder(filepath.Join(filepath.Dir(at), "In"))
	}, func(in *engineInputs) { in.hooks.interposeSyncTree = synctest.CaseInsensitive })
	r.answers = true
	for range 2 {
		assert.Zero(t, r.sync(t).Superseded)
	}

	want := map[string]string{"m": "/", "m/In": "/", "keep": "keep"}
	assert.Equal(t, want, harnessLocalTree(t, r.root))
	assert.Equal(t, want, r.remote.tree())
}

// Validates: R-2.4.19
//
// The folder on OneDrive that a shared folder's shortcut goes to is the one of the folder
// that is here now.
func TestPlacement_TheFolderThatTookAPathIsTheOneAtIt(t *testing.T) {
	t.Parallel()

	r := newReplacedFolder(t, "in/rn", makeFolder)
	r.sync(t)
	p, err := r.flow.shortcuts.newPlacement(t.Context(), placementScan{decide: r.flow.decideAsLookedAt(&localLook{})})
	require.NoError(t, err)
	itemID, err := p.syncedFolderAt(t.Context(), "m/in")
	require.NoError(t, err)

	require.NotEmpty(t, itemID)
	assert.Equal(t, "m/in", r.remote.pathOf(itemID))
}
