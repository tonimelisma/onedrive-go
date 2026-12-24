package syncstore

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// One delta window is one set of facts, not a sequence of steps: the final
// remote_state must not depend on the order its items arrive in, and items
// that only change places must never look like OneDrive name twins.

func orderTestStore(t *testing.T) (*SyncStore, *syncfixture.SyncLockedBuffer) {
	t.Helper()

	mgr := newTestStore(t)
	logs := &syncfixture.SyncLockedBuffer{}
	mgr.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	return mgr, logs
}

func remoteStatePathsByID(t *testing.T, mgr *SyncStore) map[string]string {
	t.Helper()

	rows, err := mgr.ListRemoteState(t.Context())
	require.NoError(t, err)
	paths := make(map[string]string, len(rows))
	for i := range rows {
		paths[rows[i].ItemID] = rows[i].Path
	}

	return paths
}

func obsFile(id, p string) syncdomain.ObservedItem {
	return syncdomain.ObservedItem{
		DriveID: driveid.New(syncfixture.TestDriveID), ItemID: id, Path: p,
		ItemType: syncdomain.ItemTypeFile, Hash: "h-" + id, Size: 1,
	}
}

func obsFolder(id, p string) syncdomain.ObservedItem {
	return syncdomain.ObservedItem{DriveID: driveid.New(syncfixture.TestDriveID), ItemID: id, Path: p, ItemType: syncdomain.ItemTypeFolder}
}

func obsDeleted(id string) syncdomain.ObservedItem {
	return syncdomain.ObservedItem{DriveID: driveid.New(syncfixture.TestDriveID), ItemID: id, IsDeleted: true}
}

func requireNoTransientTwins(t *testing.T, mgr *SyncStore, logs *syncfixture.SyncLockedBuffer) {
	t.Helper()

	assert.Empty(t, twinIssuePaths(t, mgr), "items that only changed places are not name twins")
	assert.NotContains(t, logs.String(), "two items", "no twin warning for a window that converges")
}

// Validates: R-2.12.7
func TestCommitObservation_PathSwapInOneWindow(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, logs := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("a", "a.txt"), obsFile("b", "b.txt"),
		obsFolder("x", "x"), obsFile("x1", "x/one.txt"),
		obsFolder("y", "y"), obsFile("y1", "y/two.txt"),
	}, "t1", driveID))

	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("a", "b.txt"), obsFile("b", "a.txt"),
		obsFolder("x", "y"), obsFolder("y", "x"),
	}, "t2", driveID))

	assert.Equal(t, map[string]string{
		"a": "b.txt", "b": "a.txt",
		"x": "y", "x1": "y/one.txt",
		"y": "x", "y1": "x/two.txt",
	}, remoteStatePathsByID(t, mgr))
	requireNoTransientTwins(t, mgr, logs)
}

// Validates: R-2.12.7
func TestCommitObservation_CreateAtPathBeforeOccupantRenamedAway(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, logs := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("old", "doc.txt"),
	}, "t1", driveID))

	// A save-as-new-then-rename: the new item is reported at the path first,
	// the old one's move away comes later in the window (another page).
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("new", "doc.txt"),
		obsFile("old", "doc (old).txt"),
	}, "t2", driveID))

	assert.Equal(t, map[string]string{"new": "doc.txt", "old": "doc (old).txt"}, remoteStatePathsByID(t, mgr))
	requireNoTransientTwins(t, mgr, logs)
}

// Validates: R-2.12.7
func TestCommitObservation_DeleteAndRecreateSamePathAcrossPages(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, logs := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("photos-1", "Photos"), obsFile("p1", "Photos/a.jpg"),
	}, "t1", driveID))

	// The recreated folder and its child arrive before the old folder's
	// tombstone, which only comes on a later page.
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("photos-2", "Photos"),
		{DriveID: driveID, ItemID: "p2", ParentID: "photos-2", Path: "Photos/a.jpg", ItemType: syncdomain.ItemTypeFile, Hash: "h-p2", Size: 1},
		obsDeleted("p1"),
		obsDeleted("photos-1"),
	}, "t2", driveID))

	assert.Equal(t, map[string]string{"photos-2": "Photos", "p2": "Photos/a.jpg"}, remoteStatePathsByID(t, mgr))
	requireNoTransientTwins(t, mgr, logs)
}

// Validates: R-2.12.7
func TestCommitObservation_SubtreeRepathOntoAHeldPathKeepsBothApart(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, _ := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("src", "src"), obsFile("s1", "src/same.txt"),
		obsFolder("dst", "dst"), obsFile("d1", "dst/same.txt"),
	}, "t1", driveID))

	// src is renamed onto dst's path while dst is not reported at all in this
	// window: two live folders now claim one path. That is a real twin, held
	// for the user, and it must not fail the commit.
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("src", "dst"),
	}, "t2", driveID))

	paths := remoteStatePathsByID(t, mgr)
	// Neither was ever synced, so either may stand for the name: the one that
	// had it, or by item the one OneDrive told of first.
	holder, held, twin, twins := "dst", "d1", "src", "s1"
	if mgr.ByItem() {
		holder, held, twin, twins = twin, twins, holder, held
	}
	assert.Equal(t, map[string]string{
		holder: "dst", held: "dst/same.txt",
		twin: remoteTwinShadowPath("dst", twin), twins: remoteTwinShadowPath("dst", twin) + "/same.txt",
	}, paths)
	assert.Equal(t, []string{"dst"}, twinIssuePaths(t, mgr))
}

// Validates: R-2.12.7
func TestCommitObservation_WindowResultIsOrderIndependent(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	const fileCount = 8
	rng := rand.New(rand.NewPCG(20261028, 1)) //nolint:gosec // deterministic test permutations, not security

	for round := range 40 {
		// Start: files f0..f7 at n0..n7 plus a folder with one child.
		initial := []syncdomain.ObservedItem{obsFolder("dir", "dir"), obsFile("kid", "dir/kid.txt")}
		for i := range fileCount {
			initial = append(initial, obsFile(fmt.Sprintf("f%d", i), fmt.Sprintf("n%d", i)))
		}

		// The window: a random permutation of names among the surviving
		// files, one deleted file whose name a new item takes, and the
		// folder renamed onto a name a file gives up.
		names := rng.Perm(fileCount)
		deleted := rng.IntN(fileCount)
		var window []syncdomain.ObservedItem
		want := map[string]string{}
		for i := range fileCount {
			id := fmt.Sprintf("f%d", i)
			if i == deleted {
				window = append(window, obsDeleted(id))
				continue
			}
			target := fmt.Sprintf("n%d", names[i])
			if names[i] == names[deleted] {
				target = "dir"
			}
			window = append(window, obsFile(id, target))
			want[id] = target
		}
		window = append(window, obsFile("newcomer", fmt.Sprintf("n%d", names[deleted])))
		want["newcomer"] = fmt.Sprintf("n%d", names[deleted])
		freed := fmt.Sprintf("folder-%d", round)
		window = append(window, obsFolder("dir", freed))
		want["dir"] = freed
		want["kid"] = freed + "/kid.txt"
		rng.Shuffle(len(window), func(i, j int) { window[i], window[j] = window[j], window[i] })

		mgr, logs := orderTestStore(t)
		require.NoError(t, mgr.CommitObservation(t.Context(), initial, "t1", driveID))
		require.NoError(t, mgr.CommitObservation(t.Context(), window, "t2", driveID), "round %d: %s", round, describeWindow(window))

		assert.Equal(t, want, remoteStatePathsByID(t, mgr), "round %d: %s", round, describeWindow(window))
		requireNoTransientTwins(t, mgr, logs)
	}
}

func describeWindow(window []syncdomain.ObservedItem) string {
	parts := make([]string, 0, len(window))
	for i := range window {
		if window[i].IsDeleted {
			parts = append(parts, window[i].ItemID+"=deleted")
			continue
		}
		parts = append(parts, window[i].ItemID+"->"+window[i].Path)
	}
	sort.Strings(parts)

	return strings.Join(parts, " ")
}

// Validates: R-2.12.7
func TestCommitObservation_FolderMovedOutOfADeletedFolderKeepsItsSubtree(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	for _, tombstoneFirst := range []bool{true, false} {
		mgr, logs := orderTestStore(t)
		require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
			obsFolder("old", "old"), obsFolder("keep", "old/keep"), obsFile("g", "old/keep/g.txt"),
		}, "t1", driveID))

		// Delta repeats neither the moved folder's children nor, here, any
		// order: when the tombstone was applied first, its subtree delete took
		// the moved folder's unreported children with it, and those files then
		// read as deleted on OneDrive.
		window := []syncdomain.ObservedItem{obsDeleted("old"), obsFolder("keep", "keep")}
		if !tombstoneFirst {
			window[0], window[1] = window[1], window[0]
		}
		require.NoError(t, mgr.CommitObservation(t.Context(), window, "t2", driveID))

		assert.Equal(t, map[string]string{"keep": "keep", "g": "keep/g.txt"}, remoteStatePathsByID(t, mgr),
			"tombstone first: %v", tombstoneFirst)
		requireNoTransientTwins(t, mgr, logs)
	}
}

// Validates: R-2.12.7
func TestCommitObservation_RepeatedItemInOneWindowUsesItsLastObservation(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, logs := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("a", "a.txt"), obsFile("b", "b.txt"),
	}, "t1", driveID))

	// a is renamed twice within the window; b takes a's first name between
	// the two reports.
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFile("a", "b.txt"), obsFile("b", "a.txt"), obsFile("a", "c.txt"),
	}, "t2", driveID))

	assert.Equal(t, map[string]string{"a": "c.txt", "b": "a.txt"}, remoteStatePathsByID(t, mgr))
	requireNoTransientTwins(t, mgr, logs)
}

// A child inside a parked folder that the window reports too, but then does
// not place (a stale echo of our own placeholder), must not be "restored" to
// its parked path :park:<folder>/<child> and stay there for good. It goes
// back under its folder's current path, and no parked path ever survives a
// window.
//
// Validates: R-2.12.7
func TestCommitObservation_UnplacedChildOfAParkedFolderFollowsTheFolder(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	mgr, _ := orderTestStore(t)
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("p", "P"), obsFile("c", "P/c.txt"),
	}, "t1", driveID))
	// c is our own upload: the baseline holds its content, and the pending
	// create remembers the empty placeholder's eTag.
	_, err := mgr.db.ExecContext(t.Context(), `
		INSERT INTO baseline (item_id, path, parent_id, item_type, remote_size) VALUES ('c', 'P/c.txt', 'p', 'file', 5);
		INSERT INTO pending_creates (item_id, path, parent_id) VALUES ('c', 'P/c.txt', 'p')`)
	require.NoError(t, err)

	stalePlaceholder := obsFile("c", "Q/c.txt")
	stalePlaceholder.Size = 0
	stalePlaceholder.ETag = "placeholder-etag"
	require.NoError(t, mgr.CommitObservation(t.Context(), []syncdomain.ObservedItem{
		obsFolder("p", "Q"), stalePlaceholder,
	}, "t2", driveID))

	assert.Equal(t, map[string]string{"p": "Q", "c": "Q/c.txt"}, remoteStatePathsByID(t, mgr))
}

// Validates: R-2.12.7
func TestRequireNoParkedRemoteRows_FailsTheWindow(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	_, err := mgr.db.ExecContext(t.Context(),
		`INSERT INTO remote_state (drive_id, item_id, path, item_type) VALUES ('', 'x', ':park:x', 'file')`)
	require.NoError(t, err)

	require.Error(t, requireNoParkedRemoteRowsTx(t.Context(), mgr.db))
}
