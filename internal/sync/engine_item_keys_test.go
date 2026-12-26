package sync

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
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
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.10.33, R-6.8.10
//
// A retry belongs to the item, not to its path: the folder above it gets another
// name between two attempts, and the second one counts as the second.
func TestSteps_ARetryFollowsItsItem(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFolder("item-d", "root", "d")
	client := remote.client(t)
	client.CreateFolderFn = func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
		return nil, &graph.GraphError{
			StatusCode: http.StatusBadRequest, Message: "The specified file or folder name is too long.", Err: graph.ErrBadRequest,
		}
	}
	eng, root := newTestEngine(t, client)
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	require.NoError(t, os.Mkdir(filepath.Join(root, "d", "new"), 0o750))

	attempt := func() syncstore.RetryWorkRow {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		rows, err := eng.store.ListRetryWork(t.Context())
		require.NoError(t, err)
		require.Len(t, rows, 1)

		return rows[0]
	}
	first := attempt()
	assert.Equal(t, "d/new", first.Path)
	assert.Equal(t, 1, first.AttemptCount)
	assert.NotZero(t, first.Item)

	moveHere(t, root, "d", "e")
	clock.Advance(time.Hour)
	second := attempt()
	assert.Equal(t, "e/new", second.Path)
	assert.Equal(t, 2, second.AttemptCount)
	assert.Equal(t, first.Item, second.Item)
}

// Validates: R-2.17.2
//
// A folder that OneDrive deleted stays here for what sync ignores in it. When
// the folder above it gets another name it is still that folder, and nothing
// tries to delete it again.
func TestSteps_AFolderKeptHereIsKeptWhereItsParentGoes(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-p", "root", "P")
	remote.addFolder("item-x", "item-p", "X")
	var logs bytes.Buffer
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
	})
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(root, "P", "X", ".env"), []byte("local only\n"), 0o600))
	remote.deleteRemotely("item-x")
	runScenarioPass(t, eng)

	moveHere(t, root, "P", "Q")
	runScenarioPass(t, eng)
	assert.Equal(t, 1, strings.Count(logs.String(), "folder kept here for what sync ignores in it"), "nothing tried to delete it again")
	assert.FileExists(t, filepath.Join(root, "Q", "X", ".env"))
	assert.NotContains(t, remote.tree(), "Q/X")
	requireScenarioQuietPlan(t, eng)

	// OneDrive gets it once it holds something sync sees, and then it is no
	// longer a folder that was kept.
	syncfixture.WriteLocalFile(t, root, "Q/X/new.txt", "new\n")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)
	assert.Equal(t, "new\n", remote.tree()["Q/X/new.txt"])
	var kept int
	require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM kept_local_folders`).Scan(&kept))
	assert.Zero(t, kept)
}

// Validates: R-2.17.2
//
// Such a folder goes once what sync ignored in it is gone.
func TestSteps_AFolderKeptHereGoesOnceNothingIsLeftInIt(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	remote.addFolder("item-x", "root", "X")
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
	})
	runScenarioPass(t, eng)
	for _, name := range []string{".a", ".b"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "X", name), []byte("local only\n"), 0o600))
	}
	remote.deleteRemotely("item-x")
	for _, name := range []string{".a", ".b"} {
		runScenarioPass(t, eng)
		requireScenarioQuietPlan(t, eng)
		require.NoError(t, os.Remove(filepath.Join(root, "X", name)))
	}
	runScenarioPass(t, eng)
	assert.NoDirExists(t, filepath.Join(root, "X"))
	assert.NotContains(t, remote.tree(), "X")
}

// Validates: R-6.6.42
//
// What becomes of an item moved on both sides, or here onto a name that
// something else got on OneDrive, is a choice the user may wonder about.
func TestSteps_AMoveHereThatGivesWayIsSaid(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, from, to string
		there          func(remote *moveScenarioRemote)
		want           []string
	}{
		{
			"moved differently", "a", "mine",
			func(remote *moveScenarioRemote) { remote.moveAt(t, "a", "theirs") },
			[]string{"Renamed differently on both sides; keeping the OneDrive name", "path=a local_path=mine remote_path=theirs"},
		},
		{
			"folders into each other", "d", "e/d",
			func(remote *moveScenarioRemote) { remote.moveAt(t, "e", "d/e") },
			[]string{"Moves on both sides would nest the folders inside each other; keeping the OneDrive move", "path=d local_path=e/d remote_path=d"},
		},
		{
			"onto another's name", "a", "c",
			func(remote *moveScenarioRemote) { remote.addFile(t, "item-c", "root", "c", "other\n") },
			[]string{"A local move collides with another item's place; giving it a conflict name", "path=a local_path=c remote_path=a"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newEvidenceRemote()
			remote.addFile(t, "item-a", "root", "a", "a\n")
			remote.addFolder("item-d", "root", "d")
			remote.addFolder("item-e", "root", "e")
			var logs bytes.Buffer
			eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
				in.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			})
			runScenarioPass(t, eng)
			logs.Reset()
			moveHere(t, root, tc.from, tc.to)
			tc.there(remote)
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)
			for _, want := range tc.want {
				assert.Equal(t, 1, strings.Count(logs.String(), want), "%s in\n%s", want, logs.String())
			}
			assert.Equal(t, remote.tree(), harnessLocalTree(t, root))
		})
	}
}
