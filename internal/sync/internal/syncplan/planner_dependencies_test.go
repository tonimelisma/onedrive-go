package syncplan

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The index-based buildDependencies must find every pair of actions a rule
// accepts. The oracle here scans for them: every rule compares each action
// with every other action, which is unambiguous and quadratic. For moves both
// apply the same pair predicates (movePrecedes, underMoveSource, ...), so
// there the comparison proves the indexes complete, not what a predicate
// accepts; the rows of each rule hold that.

// Validates: R-2.17.6, R-2.12.1, R-2.17.1
//
// Random action sets of the shapes the planner emits (moves of folders and
// files with work under their sources and destinations, moves onto vacated
// paths, folder deletes with child deletes and moves out of them, creates at
// vacated paths, case-, Unicode- and emoji-variant names, type-change
// replacements, conflict copies, deletes and creates of the same content)
// build the same dependency lists under the indexed builder as under the
// scanning oracle, duplicates included.
func TestBuildDependencies_MatchesScanningOracle(t *testing.T) {
	t.Parallel()

	// The generator must reach every rule family, or the comparison proves
	// nothing about it; the counters say which edges the seeds produced.
	var edges, edgesOnMoves, edgesOnDeletes, edgesOnCaseVariants, edgesBelowFolderDeletes, edgesOnContent int

	const seeds = 400
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed), 0x6465_7073)) //nolint:gosec // deterministic test RNG
		actionCount := 1 + rng.IntN(80)
		if seed%100 == 0 {
			actionCount = 300 + rng.IntN(200)
		}
		actions := randomDependencyActions(rng, actionCount)

		want := oracleBuildDependencies(actions)
		got := buildDependencies(actions)

		if !assert.Equal(t, want, got, "seed %d", seed) {
			t.Logf("actions:\n%s", describeDependencyActions(actions))
			t.FailNow()
		}

		for i := range got {
			for _, depIdx := range got[i] {
				edges++
				dep := &actions[depIdx]
				switch {
				case isMoveAction(dep):
					edgesOnMoves++
				case isDeleteAction(dep) && isSubtreeDelete(&actions[i]):
					edgesBelowFolderDeletes++
				case isDeleteAction(dep):
					edgesOnDeletes++
				case isDeleteAction(&actions[i]):
					// Only the content rule makes a delete wait for a create.
					edgesOnContent++
				}
				if dep.Path != actions[i].Path && namekey.EqualPath(dep.Path, actions[i].Path) {
					edgesOnCaseVariants++
				}
			}
		}
	}

	t.Logf("edges %d: on moves %d, below folder deletes %d, on other deletes %d, on case variants %d, on content %d",
		edges, edgesOnMoves, edgesBelowFolderDeletes, edgesOnDeletes, edgesOnCaseVariants, edgesOnContent)
	assert.Positive(t, edgesOnMoves)
	assert.Positive(t, edgesBelowFolderDeletes)
	assert.Positive(t, edgesOnDeletes)
	assert.Positive(t, edgesOnCaseVariants)
	assert.Positive(t, edgesOnContent)
}

// oracleAddRekeyDestinationDep is addRekeyDestinationDep by scanning every
// other action.
func oracleAddRekeyDestinationDep(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action) []int {
	if a.Type != syncdomain.ActionBaselineUpdate {
		return deps
	}
	for parent := range pathAncestors(a.Path) {
		for other := range actions {
			rekey := &actions[other]
			if other != idx && rekey.Type == syncdomain.ActionBaselineUpdate && rekey.OldPath != "" &&
				rekey.OldPath != rekey.Path && rekey.Path == parent {
				deps = append(deps, other)
			}
		}
	}

	return deps
}

// Validates: R-2.17.1
//
// Both sides moved a folder alike, so its baseline subtree is rekeyed in one
// update, and OneDrive deleted a folder below it and made one again at its
// path, whose rebind is a baseline update at the moved folder's new path.
// The rebind waits for the rekey: run first, it took the path a row of the
// subtree moves to, the rekey failed on the store's unique path every pass,
// and sync never converged (chaos seed 324). An update that is not below the
// rekey's destination, and the rekey itself, wait for nothing.
func TestBuildDependencies_AnUpdateBelowARekeyedFolderWaitsForTheRekey(t *testing.T) {
	t.Parallel()

	actions := []syncdomain.Action{
		{Type: syncdomain.ActionBaselineUpdate, Path: "photos/x/q", ItemID: "new-q"},
		{Type: syncdomain.ActionBaselineUpdate, Path: "photos/x", OldPath: "q", ItemID: "x"},
		{Type: syncdomain.ActionBaselineUpdate, Path: "photos/y", ItemID: "y"},
	}

	deps := buildDependencies(actions)

	assert.Equal(t, []int{1}, deps[0], "the rebind below the destination waits for the rekey")
	assert.Empty(t, deps[1])
	assert.Empty(t, deps[2])
	assert.Equal(t, oracleBuildDependencies(actions), deps)
}

// Validates: R-2.17.6
//
// A rotation through nesting made here (x moved into p, p renamed x) is
// replayed on OneDrive: x moves into p at the path p has there, and p's move
// onto x then carries it. x's move lands in the folder p's move carries,
// where this computer already holds x (MovedLocalPath x/x), so it runs
// first; read as a move into a new folder taking the path p vacates, it
// waited for p's move, which waits for it to vacate x, a cycle. A remote
// move into p's old path that lands elsewhere here still waits for p's move.
func TestBuildDependencies_ARemoteMoveIntoTheFolderARotationCarriesRunsFirst(t *testing.T) {
	t.Parallel()

	actions := []syncdomain.Action{
		{Type: syncdomain.ActionRemoteMove, OldPath: "x", Path: "p/x", MovedLocalPath: "x/x", ItemID: "x"},
		{Type: syncdomain.ActionRemoteMove, OldPath: "p", Path: "x", ItemID: "p"},
		{Type: syncdomain.ActionRemoteMove, OldPath: "z", Path: "p/z", MovedLocalPath: "q/z", ItemID: "z"},
	}

	deps := buildDependencies(actions)

	assert.Empty(t, deps[0], "x moves into p before p moves")
	assert.Equal(t, []int{0}, deps[1], "p's move waits for x to leave its destination")
	assert.Equal(t, []int{1}, deps[2], "a move into a new folder at p's old path waits for p's move")
	assert.Equal(t, oracleBuildDependencies(actions), deps)
}

// Validates: R-2.17.2, R-2.17.6
//
// A delete waits for the create on its side that writes the deleted file's
// content at another path: OneDrive's delete of z for the upload of the file
// here that has z's local identity (z renamed onto P/f, a rename SQLite could
// not pair), and the delete here of y for the download of y's item at q/y.
// So a create that fails, or fails to get what it waits for, keeps the delete
// from running and the content on its side. A delete waits for no create of
// other content, nor for one on the other side, nor for the create at its own
// path, which the same-path rule orders after it: that create is no content
// edge at all, not even one left out as closing a cycle.
func TestBuildDependencies_ADeleteWaitsForTheCreateThatWritesItsContent(t *testing.T) {
	t.Parallel()

	downloadOf := func(p, itemID string) syncdomain.Action {
		return syncdomain.Action{Type: syncdomain.ActionDownload, Path: p, ItemID: itemID, View: &syncdomain.PathView{}}
	}
	actions := []syncdomain.Action{
		{Type: syncdomain.ActionRemoteDelete, Path: "z", View: syncedFileView(7, "item-z")},
		uploadOfIdentity("P/f", 7),
		{Type: syncdomain.ActionLocalDelete, Path: "y", View: syncedFileView(8, "item-y")},
		downloadOf("q/y", "item-y"),
		{Type: syncdomain.ActionRemoteDelete, Path: "w", View: syncedFileView(9, "item-w")},
		uploadOfIdentity("v", 10),
		downloadOf("w2", "item-w"),
		uploadOfIdentity("y2", 8),
		{Type: syncdomain.ActionRemoteDelete, Path: "e", View: syncedFileView(11, "item-e")},
		uploadOfIdentity("e", 11),
	}

	deps, leftOut := buildDependencyGraph(actions)

	assert.Equal(t, []int{1}, deps[0], "OneDrive's delete of z waits for the upload at P/f of z's file")
	assert.Equal(t, []int{3}, deps[2],
		"the delete of y here waits for the download of y's item, not for the upload of y's file at y2")
	assert.Empty(t, deps[4], "the upload of v carries other content, the download at w2 is on the other side")
	assert.Empty(t, deps[8])
	assert.Equal(t, []int{8}, deps[9], "the same-path rule orders the upload at e after e's delete")
	assert.Empty(t, leftOut, "no content edge closes a cycle")
	require.NoError(t, detectDependencyCycle(deps))
}

// Validates: R-2.17.2, R-2.17.6
//
// Where the create that writes a deleted file's content waits for the delete
// through the other rules, the delete does not wait for it: the edge would
// close a cycle, and both would be dropped on every pass. The upload of
// a1.txt, left unpaired in a folder A renamed B here, waits for A's move, which
// waits for the delete of A/a1.txt below its source; the upload of x, moved
// here up onto the path of its folder P, which is deleted, waits for P's
// delete, which waits for the delete of P/x. In the same plan the delete of
// z, renamed here into B, still waits for its upload.
func TestBuildDependencies_ADeleteDoesNotWaitForACreateThatWaitsForIt(t *testing.T) {
	t.Parallel()

	folder := &syncdomain.PathView{Baseline: &syncdomain.BaselineEntry{ItemType: syncdomain.ItemTypeFolder}, Remote: &syncdomain.RemoteState{ItemType: syncdomain.ItemTypeFolder}}
	actions := []syncdomain.Action{
		{Type: syncdomain.ActionRemoteMove, OldPath: "A", Path: "B", View: folder},
		{Type: syncdomain.ActionRemoteDelete, Path: "A/a1.txt", View: syncedFileView(7, "item-a1")},
		uploadOfIdentity("B/a1.txt", 7),
		{Type: syncdomain.ActionRemoteDelete, Path: "P", View: folder},
		{Type: syncdomain.ActionRemoteDelete, Path: "P/x", View: syncedFileView(8, "item-x")},
		uploadOfIdentity("P", 8),
		{Type: syncdomain.ActionRemoteDelete, Path: "z", View: syncedFileView(9, "item-z")},
		uploadOfIdentity("B/z", 9),
	}

	deps := buildDependencies(actions)

	assert.Equal(t, []int{1}, deps[0], "A's move waits for the delete below its source")
	assert.Empty(t, deps[1], "a1.txt's old copy does not wait for the upload after A's move")
	assert.Equal(t, []int{0}, deps[2])
	assert.Equal(t, []int{4}, deps[3])
	assert.Empty(t, deps[4], "P/x does not wait for the upload after P's delete")
	assert.Equal(t, []int{3}, deps[5])
	assert.Equal(t, []int{7}, deps[6], "z's delete waits for its upload")
	assert.Equal(t, []int{0}, deps[7])
	require.NoError(t, detectDependencyCycle(deps))
}

// Validates: R-2.17.2, R-2.17.6
//
// Two content edges can close a cycle only together: OneDrive deletes a.txt
// and b.txt while each one's content is uploaded at the other's name in
// another case (B.txt, A.txt), and each upload waits for the delete of the
// name it takes. The edges are decided one at a time, so the first, which
// closes no cycle alone, is kept: a.txt's delete waits for the upload of its
// content, and only b.txt's edge, whose upload then waits for b.txt's delete
// through it, is left out. Left out together, neither upload reached its
// delete, so both deletes waited for the next pass, and with them the
// uploads: the plan withheld all four actions on every pass. Now the plan
// keeps all four.
func TestBuildDependencies_OfTwoContentEdgesThatCloseACycleOnlyTogetherTheFirstIsKept(t *testing.T) {
	t.Parallel()

	actions := []syncdomain.Action{
		{Type: syncdomain.ActionRemoteDelete, Path: "a.txt", View: syncedFileView(1, "item-a")},
		uploadOfIdentity("B.txt", 1),
		{Type: syncdomain.ActionRemoteDelete, Path: "b.txt", View: syncedFileView(2, "item-b")},
		uploadOfIdentity("A.txt", 2),
	}

	deps, leftOut := buildDependencyGraph(actions)

	assert.Equal(t, []int{1}, deps[0], "a.txt's delete waits for the upload of its content")
	assert.Equal(t, []int{2}, deps[1], "B.txt's upload waits for b.txt's delete")
	assert.Empty(t, deps[2], "b.txt's delete waits for nothing")
	assert.Equal(t, []int{0}, deps[3], "A.txt's upload waits for a.txt's delete")
	assert.Equal(t, []softEdge{{waiter: 2, waitsFor: 3}}, leftOut)
	require.NoError(t, detectDependencyCycle(deps))

	kept, withheld, _ := withholdDeletesOfHeldWork(slog.New(slog.DiscardHandler), slices.Clone(actions), nil, &moveInputs{}, &moveComposition{}, syncdomain.SyncBidirectional)
	assert.Len(t, kept, len(actions), "the plan keeps every action")
	assert.Zero(t, withheld)
}

// Validates: R-2.17.2, R-2.17.6
//
// carriedPath follows the plan's moves on the delete's side from the deleted
// entry's path: the move of the nearest folder above it, then the nearest
// move above where that one puts it that runs after it. On OneDrive a
// subfolder's move is rebased below its folder's new path and runs after the
// folder's; here a subfolder moves first, from below the folder's old path. A
// subfolder leaving its folder first is the nearest move; a folder whose path
// another move takes moved first and carries the entry nowhere; a move on the
// other side carries nothing.
func TestCarriedPath_FollowsTheMovesThatCarryTheDeletedEntry(t *testing.T) {
	t.Parallel()

	folder := &syncdomain.PathView{Baseline: &syncdomain.BaselineEntry{ItemType: syncdomain.ItemTypeFolder}, Remote: &syncdomain.RemoteState{ItemType: syncdomain.ItemTypeFolder}}
	remoteMove := func(from, to string) syncdomain.Action {
		return syncdomain.Action{Type: syncdomain.ActionRemoteMove, OldPath: from, Path: to, View: folder}
	}
	localMove := func(from, to string) syncdomain.Action {
		return syncdomain.Action{Type: syncdomain.ActionLocalMove, OldPath: from, Path: to, View: folder}
	}
	for _, tc := range []struct {
		name    string
		moves   []syncdomain.Action
		deleted syncdomain.Action
		want    string
	}{
		{
			name:    "no move above it",
			moves:   []syncdomain.Action{remoteMove("x", "y")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "P/f"},
			want:    "P/f",
		},
		{
			name:    "its folder renamed on OneDrive",
			moves:   []syncdomain.Action{remoteMove("P", "Q")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "P/f"},
			want:    "Q/f",
		},
		{
			name:    "a renamed subfolder of a renamed folder on OneDrive",
			moves:   []syncdomain.Action{remoteMove("P", "Q"), remoteMove("Q/S", "Q/T")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "P/S/f"},
			want:    "Q/T/f",
		},
		{
			name:    "a renamed subfolder of a renamed folder here",
			moves:   []syncdomain.Action{localMove("P", "Q"), localMove("P/S", "P/T")},
			deleted: syncdomain.Action{Type: syncdomain.ActionLocalDelete, Path: "P/S/f"},
			want:    "Q/T/f",
		},
		{
			name:    "a subfolder leaving its renamed folder first",
			moves:   []syncdomain.Action{remoteMove("P", "Q"), remoteMove("P/S", "R/S")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "P/S/f"},
			want:    "R/S/f",
		},
		{
			name:    "a folder moved to the path a renamed folder leaves",
			moves:   []syncdomain.Action{remoteMove("P", "Q"), remoteMove("X", "P")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "X/f"},
			want:    "P/f",
		},
		{
			name:    "a subfolder moved on the other side",
			moves:   []syncdomain.Action{remoteMove("P", "Q"), localMove("P/S", "P/U")},
			deleted: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "P/S/f"},
			want:    "Q/S/f",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			actions := append(slices.Clone(tc.moves), tc.deleted)
			deps := buildDependencies(actions)
			got := carriedPath(actions, deps, movesBySource(actions), &actions[len(actions)-1])
			assert.Equal(t, tc.want, got)
		})
	}
}

// syncedFileView is the view of a synced file with a local identity on
// device 1.
func syncedFileView(inode uint64, itemID string) *syncdomain.PathView {
	return &syncdomain.PathView{Baseline: &syncdomain.BaselineEntry{
		ItemType: syncdomain.ItemTypeFile, ItemID: itemID, LocalHash: contentOfInode(inode), LocalDevice: 1, LocalInode: inode, LocalHasIdentity: true,
	}}
}

// uploadOfIdentity uploads the file here at p that has inode on device 1.
func uploadOfIdentity(p string, inode uint64) syncdomain.Action {
	return syncdomain.Action{Type: syncdomain.ActionUpload, Path: p, View: &syncdomain.PathView{Local: &syncdomain.LocalState{
		ItemType: syncdomain.ItemTypeFile, Hash: contentOfInode(inode), LocalDevice: 1, LocalInode: inode, LocalHasIdentity: true,
	}}}
}

// contentOfInode is the content hash the fixtures give the file with inode,
// so a synced file and an upload of the same identity hold the same content.
func contentOfInode(inode uint64) string {
	return fmt.Sprintf("content-of-%d", inode)
}

// Validates: R-2.17.2, R-2.17.11
//
// The kernel hands a deleted file's inode to the next file made, so an upload
// carries a deleted file's content only when it holds that content: the same
// local identity with the same hash. A new file that took the inode of a file
// OneDrive deletes, with other content or with no hash known, carries none,
// so the delete waits for no upload of it, and the snapshot does not locate
// the deleted file's content at the new file's path.
func TestBuildDependencies_AReusedInodeWithOtherContentCarriesNothing(t *testing.T) {
	t.Parallel()

	withHash := func(p string, inode uint64, hash string) syncdomain.Action {
		upload := uploadOfIdentity(p, inode)
		upload.View.Local.Hash = hash

		return upload
	}
	for _, tc := range []struct {
		name     string
		upload   syncdomain.Action
		wantDeps []int
	}{
		{name: "the same identity and content", upload: uploadOfIdentity("P/f", 7), wantDeps: []int{1}},
		{name: "the inode reused for other content", upload: withHash("P/f", 7, "other-content")},
		{name: "the inode reused with no hash known", upload: withHash("P/f", 7, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			actions := []syncdomain.Action{
				{Type: syncdomain.ActionRemoteDelete, Path: "z", View: syncedFileView(7, "item-z")},
				tc.upload,
			}
			deps, leftOut := buildDependencyGraph(actions)
			assert.Equal(t, tc.wantDeps, deps[0])
			assert.Empty(t, deps[1])
			assert.Empty(t, leftOut)
			assert.Equal(t, tc.wantDeps != nil, carriesContentOf(&actions[1], &actions[0]))
		})
	}

	located := filesByContent(nil, []syncdomain.LocalStateRow{
		{Path: "new", ItemType: syncdomain.ItemTypeFile, Hash: "other-content", LocalDevice: 1, LocalInode: 7, LocalHasIdentity: true},
		{Path: "unhashed", ItemType: syncdomain.ItemTypeFile, LocalDevice: 1, LocalInode: 8, LocalHasIdentity: true},
	})
	deletedKey, removes := deletedContentKey(&syncdomain.Action{
		Type: syncdomain.ActionRemoteDelete, Path: "z", View: syncedFileView(7, "item-z"),
	})
	require.True(t, removes)
	assert.NotContains(t, located, deletedKey, "a file with another hash does not hold the deleted content")
	assert.Len(t, located, 1, "a file with no hash known is located under no key")
}

// Validates: R-2.17.6
func TestPathAncestors_InvertsHasPrefix(t *testing.T) {
	t.Parallel()

	paths := []string{"", "a", "a/b", "a/b/c.txt", "/lead", "trail/", "a//b", "a/b/", "trail", "a/", "b"}
	for _, path := range paths {
		var ancestors []string
		for parent := range pathAncestors(path) {
			ancestors = append(ancestors, parent)
			assert.True(t, strings.HasPrefix(path, parent+"/"), "%q is not above %q", parent, path)
		}
		for _, candidate := range paths {
			assert.Equal(t, strings.HasPrefix(path, candidate+"/"), slices.Contains(ancestors, candidate),
				"path %q, candidate %q", path, candidate)
		}
	}
}

// dependencyPathPool is a small, deeply related set of paths: children of
// earlier paths and name-folded twins of them are frequent, so the move,
// delete and case-variant rules all fire.
type dependencyPathPool struct {
	rng   *rand.Rand
	paths []string
}

// dependencyNameTwins pairs names OneDrive folds together: case, Unicode
// form (precomposed and decomposed é) and an emoji-only difference.
func dependencyNameTwins() [][2]string {
	return [][2]string{
		{"a", "A"}, {"b", "B"}, {"dir", "DIR"}, {"x.txt", "X.TXT"}, {"é.txt", "e\u0301.txt"}, {"f😀.txt", "f.txt"},
	}
}

func newDependencyPathPool(rng *rand.Rand, size int) *dependencyPathPool {
	var segments []string
	twins := make(map[string]string)
	for _, pair := range dependencyNameTwins() {
		segments = append(segments, pair[0], pair[1])
		twins[pair[0]], twins[pair[1]] = pair[1], pair[0]
	}
	segments = append(segments, "ab")

	pool := &dependencyPathPool{rng: rng, paths: []string{segments[rng.IntN(len(segments))]}}
	for len(pool.paths) < size {
		base := pool.pick()
		switch rng.IntN(4) {
		case 0:
			pool.paths = append(pool.paths, segments[rng.IntN(len(segments))])
		case 1:
			parts := strings.Split(base, "/")
			if twin, ok := twins[parts[len(parts)-1]]; ok {
				parts[len(parts)-1] = twin
				pool.paths = append(pool.paths, strings.Join(parts, "/"))
			}
		default:
			pool.paths = append(pool.paths, base+"/"+segments[rng.IntN(len(segments))])
		}
	}

	return pool
}

func (pool *dependencyPathPool) pick() string {
	return pool.paths[pool.rng.IntN(len(pool.paths))]
}

func (pool *dependencyPathPool) pickItemType() syncdomain.ItemType {
	if pool.rng.IntN(2) == 0 {
		return syncdomain.ItemTypeFolder
	}

	return syncdomain.ItemTypeFile
}

// dependencyContentPool is how many local identities and item IDs the
// generator shares out, so deletes and creates of the same content are
// frequent.
const dependencyContentPool = 4

// pickView draws a view with any combination of sides present, each of
// either type, so DeletedItemType and movedItemIsFolder see every case. The
// baseline and the local side may carry an identity, and the baseline an
// item ID, drawn from a small pool (addContentCarrierDeps).
func (pool *dependencyPathPool) pickView(path string) *syncdomain.PathView {
	if pool.rng.IntN(4) == 0 {
		return nil
	}
	view := &syncdomain.PathView{Path: path}
	if pool.rng.IntN(3) > 0 {
		inode, hasIdentity := pool.pickIdentity()
		view.Baseline = &syncdomain.BaselineEntry{
			Path: path, ItemType: pool.pickItemType(), ItemID: pool.pickItemID(),
			LocalInode: inode, LocalHasIdentity: hasIdentity,
		}
	}
	if pool.rng.IntN(3) > 0 {
		inode, hasIdentity := pool.pickIdentity()
		view.Local = &syncdomain.LocalState{ItemType: pool.pickItemType(), LocalInode: inode, LocalHasIdentity: hasIdentity}
	}
	if pool.rng.IntN(3) > 0 {
		view.Remote = &syncdomain.RemoteState{ItemType: pool.pickItemType()}
	}

	return view
}

// pickIdentity draws a local inode from the pool, or none.
func (pool *dependencyPathPool) pickIdentity() (uint64, bool) {
	if pool.rng.IntN(2) == 0 {
		return 0, false
	}

	return 1 + pool.rng.Uint64N(dependencyContentPool), true
}

// pickItemID draws an item ID from the pool, or none.
func (pool *dependencyPathPool) pickItemID() string {
	if pool.rng.IntN(2) == 0 {
		return ""
	}

	return fmt.Sprintf("item-%d", pool.rng.IntN(dependencyContentPool))
}

// pickOldPath draws a move source: usually another pool path, sometimes the
// destination itself or empty.
func (pool *dependencyPathPool) pickOldPath(path string) string {
	switch pool.rng.IntN(12) {
	case 0:
		return ""
	case 1:
		return path
	default:
		return pool.pick()
	}
}

// randomDependencyActions draws actionCount actions of every type over a
// dependencyPathPool.
func randomDependencyActions(rng *rand.Rand, actionCount int) []syncdomain.Action {
	pool := newDependencyPathPool(rng, max(2, actionCount/2))
	types := []syncdomain.ActionType{
		syncdomain.ActionUpload, syncdomain.ActionDownload, syncdomain.ActionFolderCreate, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete, syncdomain.ActionCleanup,
		syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove, syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate,
	}
	sides := []syncdomain.FolderCreateSide{syncdomain.CreateRemote, syncdomain.CreateLocal}

	actions := make([]syncdomain.Action, 0, actionCount)
	for range actionCount {
		path := pool.pick()
		action := syncdomain.Action{Type: types[rng.IntN(len(types))], Path: path, View: pool.pickView(path)}
		switch action.Type {
		case syncdomain.ActionFolderCreate:
			action.CreateSide = sides[rng.IntN(len(sides))]
		case syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove:
			action.OldPath = pool.pickOldPath(path)
		case syncdomain.ActionDownload:
			action.ItemID = pool.pickItemID()
		case syncdomain.ActionLocalDelete:
			action.DeletesUnsyncedEntry = rng.IntN(4) == 0
		case syncdomain.ActionUpload, syncdomain.ActionRemoteDelete,
			syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		}
		actions = append(actions, action)
	}

	return actions
}

func describeDependencyActions(actions []syncdomain.Action) string {
	var out strings.Builder
	for i := range actions {
		a := &actions[i]
		fmt.Fprintf(&out, "%3d %-14s %q", i, a.Type.String(), a.Path)
		if isMoveAction(a) {
			fmt.Fprintf(&out, " from %q", a.OldPath)
		}
		if a.Type == syncdomain.ActionFolderCreate {
			fmt.Fprintf(&out, " side=%v", a.CreateSide)
		}
		if a.View != nil {
			fmt.Fprintf(&out, " view{baseline=%v local=%v remote=%v}",
				viewItemType(a.View.Baseline != nil, func() syncdomain.ItemType { return a.View.Baseline.ItemType }),
				viewItemType(a.View.Local != nil, func() syncdomain.ItemType { return a.View.Local.ItemType }),
				viewItemType(a.View.Remote != nil, func() syncdomain.ItemType { return a.View.Remote.ItemType }))
		}
		out.WriteString("\n")
	}

	return out.String()
}

func viewItemType(present bool, itemType func() syncdomain.ItemType) string {
	if !present {
		return "-"
	}

	return itemType().String()
}

// Validates: R-2.17.11
//
// A folder made at the synced path of a file that moved elsewhere waits for the
// file's move, so a failed move keeps the file's row. A file that moves into the
// folder made at its own path waits for the folder instead.
func TestBuildDependencies_WhatTakesARowWaitsForTheItemsMove(t *testing.T) {
	t.Parallel()

	made := syncdomain.Action{Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateLocal, Path: "f", ItemID: "folder"}
	moved := func(to string) syncdomain.Action {
		return syncdomain.Action{
			Type: syncdomain.ActionLocalMove, Path: to, OldPath: "b/f", ItemID: "file",
			View: &syncdomain.PathView{Path: to, Baseline: &syncdomain.BaselineEntry{
				Path: "f", ItemID: "file", ItemType: syncdomain.ItemTypeFile,
			}},
		}
	}

	assert.Equal(t, [][]int{{1}, nil}, buildDependencies([]syncdomain.Action{made, moved("a/f")}))
	assert.Equal(t, [][]int{{}, {0}}, buildDependencies([]syncdomain.Action{made, moved("f/f")}))
}

// oracleBuildDependencies is buildDependencies as it was before the index:
// every rule that relates two actions scans the whole list for each action.
func oracleBuildDependencies(actions []syncdomain.Action) [][]int {
	deps := make([][]int, len(actions))

	folderCreateIdx := make(map[string]int)
	conflictCopyIdx := make(map[string]int)
	deleteIdx := make(map[string]int)

	for i := range actions {
		if actions[i].Type == syncdomain.ActionFolderCreate {
			folderCreateIdx[actions[i].Path] = i
		}
		if actions[i].Type == syncdomain.ActionConflictCopy {
			conflictCopyIdx[actions[i].Path] = i
		}

		isDelete := actions[i].Type == syncdomain.ActionLocalDelete ||
			actions[i].Type == syncdomain.ActionRemoteDelete ||
			actions[i].Type == syncdomain.ActionCleanup
		if isDelete {
			deleteIdx[actions[i].Path] = i
		}
	}

	for i := range actions {
		deps[i] = oracleAddParentFolderDep(deps[i], i, &actions[i], actions, folderCreateIdx)
		deps[i] = addConflictCopyDep(deps[i], i, &actions[i], conflictCopyIdx)
		deps[i] = oracleAddChildDeleteDeps(deps[i], i, &actions[i], deleteIdx)
		deps[i] = addSamePathReplacementDep(deps[i], i, &actions[i], deleteIdx)
		deps[i] = oracleAddMoveDeps(deps[i], i, &actions[i], actions)
		deps[i] = oracleAddMoveOutOfDeletedFolderDeps(deps[i], i, &actions[i], actions)
		deps[i] = oracleAddRemoteCaseVariantDeps(deps[i], i, &actions[i], actions)
		deps[i] = oracleAddRekeyDestinationDep(deps[i], i, &actions[i], actions)
		sort.Ints(deps[i])
	}

	var contentEdges []softEdge
	for deleteIdx := range actions {
		for createIdx := range actions {
			if carriesContentOf(&actions[createIdx], &actions[deleteIdx]) {
				contentEdges = append(contentEdges, softEdge{waiter: deleteIdx, waitsFor: createIdx})
			}
		}
	}
	addSoftEdges(deps, contentEdges)

	addSoftEdges(deps, oracleRowTakenEdges(actions))

	return deps
}

// oracleRowTakenEdges finds rule 9's edges by comparing every pair of actions.
func oracleRowTakenEdges(actions []syncdomain.Action) []softEdge {
	var edges []softEdge
	for i := range actions {
		move := &actions[i]
		if !isMoveAction(move) || move.View == nil || move.View.Baseline == nil {
			continue
		}
		for taker := range actions {
			if recordsAnItem(&actions[taker]) && actions[taker].ItemID != move.ItemID &&
				actions[taker].Path == move.View.Baseline.Path {
				edges = append(edges, softEdge{waiter: taker, waitsFor: i})
			}
		}
	}

	return edges
}

// oracleAddParentFolderDep is addParentFolderDep by a scan of the plan: an
// action waits for the folder create at its parent path, unless it is a
// create rebased here that lands in the folder a local move of the plan takes
// away from that path.
func oracleAddParentFolderDep(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action, folderCreateIdx map[string]int) []int {
	if isDeleteAction(a) {
		return deps
	}
	parent := path.Dir(a.Path)
	fcIdx, ok := folderCreateIdx[parent]
	if parent == "." || !ok || fcIdx == idx {
		return deps
	}
	if createsInTheLocalSnapshot(a) {
		for k := range actions {
			if actions[k].Type == syncdomain.ActionLocalMove && actions[k].OldPath == parent {
				return deps
			}
		}
	}

	return append(deps, fcIdx)
}

func oracleAddChildDeleteDeps(deps []int, idx int, a *syncdomain.Action, deleteIdx map[string]int) []int {
	if a.Type != syncdomain.ActionLocalDelete && a.Type != syncdomain.ActionRemoteDelete {
		return deps
	}
	if syncdomain.DeletedItemType(a) != syncdomain.ItemTypeFolder || a.DeletesUnsyncedEntry {
		return deps
	}

	prefix := a.Path + "/"
	for childPath, childIdx := range deleteIdx {
		if childIdx != idx && strings.HasPrefix(childPath, prefix) {
			deps = append(deps, childIdx)
		}
	}

	return deps
}

func oracleAddMoveOutOfDeletedFolderDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action) []int {
	var sameSideMove syncdomain.ActionType
	switch a.Type {
	case syncdomain.ActionRemoteDelete:
		sameSideMove = syncdomain.ActionRemoteMove
	case syncdomain.ActionLocalDelete:
		sameSideMove = syncdomain.ActionLocalMove
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return deps
	default:
		return deps
	}
	if syncdomain.DeletedItemType(a) != syncdomain.ItemTypeFolder {
		return deps
	}

	prefix := a.Path + "/"
	for moveIdx := range actions {
		move := &actions[moveIdx]
		if moveIdx != idx && move.Type == sameSideMove && strings.HasPrefix(move.OldPath, prefix) {
			deps = append(deps, moveIdx)
		}
	}

	return deps
}

func oracleAddRemoteCaseVariantDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action) []int {
	switch {
	case a.Type == syncdomain.ActionUpload, a.Type == syncdomain.ActionRemoteMove:
	case a.Type == syncdomain.ActionFolderCreate && a.CreateSide == syncdomain.CreateRemote:
	default:
		return deps
	}

	for otherIdx := range actions {
		other := &actions[otherIdx]
		if otherIdx == idx {
			continue
		}
		var vacated string
		switch {
		case other.Type == syncdomain.ActionRemoteDelete:
			vacated = other.Path
		case other.Type == syncdomain.ActionRemoteMove && a.Type != syncdomain.ActionRemoteMove:
			vacated = other.OldPath
		default:
			continue
		}
		if vacated == a.Path || vacated == a.OldPath || !namekey.EqualPath(vacated, a.Path) {
			continue
		}
		if a.Type == syncdomain.ActionRemoteMove && strings.HasPrefix(a.OldPath, vacated+"/") {
			continue
		}
		deps = append(deps, otherIdx)
	}

	return deps
}

func oracleAddMoveDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action) []int {
	sourceRecreated := oracleRecreatesMoveSource(a, actions)
	for otherIdx := range actions {
		if otherIdx == idx {
			continue
		}
		other := &actions[otherIdx]
		if isMoveAction(other) && movePrecedes(other, a) {
			deps = append(deps, otherIdx)
			continue
		}
		if isMoveAction(a) && underMoveSource(other, a) && !underMoveDestination(other, a) &&
			!movesIntoRecreatedSource(other, a, sourceRecreated) {
			deps = append(deps, otherIdx)
			continue
		}
		if isMoveAction(a) && (isDeleteAction(other) || other.Type == syncdomain.ActionConflictCopy) && other.Path == a.Path {
			deps = append(deps, otherIdx)
		}
	}

	return deps
}

// oracleRecreatesMoveSource scans the whole plan for a folder create at the
// path move vacates (recreatesMoveSource).
func oracleRecreatesMoveSource(move *syncdomain.Action, actions []syncdomain.Action) bool {
	if !isMoveAction(move) {
		return false
	}
	for i := range actions {
		if recreatesMoveSource(&actions[i], move) {
			return true
		}
	}

	return false
}

// Validates: R-2.17.6
//
// The oracle itself must still be the quadratic scan the benchmark's
// "before" numbers were taken from, so a deliberate difference in a rule
// (a folder delete not waiting for a child delete) is visible to the
// equivalence test rather than silently shared by both implementations.
func TestBuildDependencies_OracleDetectsAMissingEdge(t *testing.T) {
	t.Parallel()

	folder := &syncdomain.PathView{Local: &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFolder}}
	actions := []syncdomain.Action{
		{Type: syncdomain.ActionLocalDelete, Path: "d", View: folder},
		{Type: syncdomain.ActionLocalDelete, Path: "d/f.txt"},
	}

	want := oracleBuildDependencies(actions)
	require.Equal(t, [][]int{{1}, nil}, want)
	assert.Equal(t, want, buildDependencies(actions))
}

// Validates: R-2.17.6
//
// Two move orders that read as landing in what a destination will hold, but
// do not:
//   - a file holds nothing, so a remote move whose source lies below the
//     path a file's move lands on (f in p, while z moves onto p after p
//     leaves) does not wait for the file's move, which waits for the
//     folder's;
//   - a local move composition planned at the paths folders have here now
//     (f into x/p/f, inside p before p leaves x, with MovedRemotePath set)
//     lands in what x carries, never in a new folder taking x's path, so it
//     does not wait for x's move, which waits for it as work below its
//     source.
func TestBuildDependencies_AMoveLandingInNothingADestinationHoldsRunsFirst(t *testing.T) {
	t.Parallel()

	fileView := &syncdomain.PathView{Baseline: &syncdomain.BaselineEntry{ItemID: "z", ItemType: syncdomain.ItemTypeFile}}
	remote := []syncdomain.Action{
		{Type: syncdomain.ActionRemoteMove, OldPath: "p/f", Path: "x/f", ItemID: "f"},
		{Type: syncdomain.ActionRemoteMove, OldPath: "p", Path: "x/p", ItemID: "p"},
		{Type: syncdomain.ActionRemoteMove, OldPath: "z", Path: "p", ItemID: "z", View: fileView},
	}
	deps := buildDependencies(remote)
	assert.Empty(t, deps[0], "f leaves p, whatever lands on p")
	assert.Equal(t, []int{1}, deps[2], "z lands on p once p has left")
	assert.Equal(t, oracleBuildDependencies(remote), deps)

	local := []syncdomain.Action{
		{Type: syncdomain.ActionLocalMove, OldPath: "p", Path: "x/p/f", MovedRemotePath: "p/f", ItemID: "f"},
		{Type: syncdomain.ActionLocalMove, OldPath: "x/p", Path: "p", ItemID: "p"},
		{Type: syncdomain.ActionLocalMove, OldPath: "x", Path: "p/x", ItemID: "x"},
	}
	deps = buildDependencies(local)
	assert.Empty(t, deps[0], "f moves into p inside x first")
	assert.Equal(t, []int{0}, deps[1], "p leaves x once f has left its path and landed in it")
	assert.ElementsMatch(t, []int{0, 1}, deps[2], "x moves into p after p left it")
	assert.Equal(t, oracleBuildDependencies(local), deps)
}

// Validates: R-2.17.6
//
// A local move's source names this computer's tree and a remote move's
// destination OneDrive's: when the sides nested two folders the other way,
// the same path names a different folder on each, so the local move does not
// work below the remote move's destination.
func TestUnderMoveDestination_AMoveOnTheOtherSideIsNotBelowIt(t *testing.T) {
	t.Parallel()

	remoteMove := &syncdomain.Action{Type: syncdomain.ActionRemoteMove, Path: "photos", OldPath: "docs/photos"}
	localMove := &syncdomain.Action{Type: syncdomain.ActionLocalMove, Path: "docs", OldPath: "photos/archive"}
	assert.False(t, underMoveDestination(localMove, remoteMove), "a local move against a remote destination")

	sameSide := &syncdomain.Action{Type: syncdomain.ActionRemoteMove, Path: "docs", OldPath: "photos/archive", SourceRebased: true}
	assert.True(t, underMoveDestination(sameSide, remoteMove), "a rebased remote move against a remote destination")

	// Not rebased, it is in what holds photos now, which leaves first.
	stillThere := &syncdomain.Action{Type: syncdomain.ActionRemoteMove, Path: "docs", OldPath: "photos/archive"}
	assert.False(t, underMoveDestination(stillThere, remoteMove), "a remote move whose source OneDrive has there now")
}
