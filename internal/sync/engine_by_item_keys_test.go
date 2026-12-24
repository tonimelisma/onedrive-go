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
)

// Validates: R-2.10.33, R-6.8.10
//
// A retry belongs to the item, not to its path: the folder above it gets another
// name between two attempts, and the second one counts as the second.
func TestByItem_ARetryFollowsItsItem(t *testing.T) {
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

	attempt := func() syncdomain.RetryWorkRow {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		rows, err := eng.baseline.ListRetryWork(t.Context())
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
func TestByItem_AFolderKeptHereIsKeptWhereItsParentGoes(t *testing.T) {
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
	require.NoError(t, syncstoretest.RawDB(t, eng.baseline).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM kept_local_folders`).Scan(&kept))
	assert.Zero(t, kept)
}
