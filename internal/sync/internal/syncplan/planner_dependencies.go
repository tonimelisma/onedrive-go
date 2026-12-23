package syncplan

import (
	"iter"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// buildDependencies computes dependency edges for a flat action list.
// Returns deps where deps[i] contains the indices that action i depends on.
// Rules: (1) folder create before any action in that subtree,
// (2) child delete/cleanup before parent folder delete,
// (3) moves order against each other and against the work around them
// (addMoveDeps), (4) a folder delete waits for same-side moves that carry
// descendants out of it, (5) the create half of a type-change replacement
// waits for the delete at the same path, (6) a remote create waits for the
// remote delete or move-away of a sibling whose name differs only in case,
// (7) a delete waits for the create on its side that writes the deleted
// file's content at another path, unless that closes a cycle
// (addContentCarrierDeps), (8) a baseline update below the path a baseline
// rekey moves a subtree to waits for the rekey (addRekeyDestinationDep),
// (9) what records another item at the baseline path of a moved item waits
// for its move, unless that closes a cycle (addRowTakenDeps).
//
// Every rule relates an action to actions at its own path, at the folders
// above it, at the OneDrive name keys of its path and of those folders, or
// with the content it writes or removes, so the partners are found through
// indexes built once (dependencyIndex) and each rule costs the path's depth,
// not the plan's size (docs/design/performance-benchmarking.md).
func buildDependencies(actions []syncdomain.Action) [][]int {
	deps, _ := buildDependencyGraph(actions)

	return deps
}

// buildDependencyGraph is buildDependencies, and it also returns the content
// edges rule 7 leaves out as they would close a cycle (addContentCarrierDeps).
func buildDependencyGraph(actions []syncdomain.Action) (deps [][]int, leftOut []softEdge) {
	deps = make([][]int, len(actions))
	index := newDependencyIndex(actions)

	for i := range actions {
		deps[i] = addParentFolderDep(deps[i], i, &actions[i], actions, index)
		deps[i] = addConflictCopyDep(deps[i], i, &actions[i], index.conflictCopyIdx)
		deps[i] = addChildDeleteDeps(deps[i], i, &actions[i], index)
		deps[i] = addSamePathReplacementDep(deps[i], i, &actions[i], index.deleteIdx)
		deps[i] = addMoveDeps(deps[i], i, &actions[i], actions, index)
		deps[i] = addMoveOutOfDeletedFolderDeps(deps[i], i, &actions[i], actions, index)
		deps[i] = addRemoteCaseVariantDeps(deps[i], i, &actions[i], actions, index)
		deps[i] = addRekeyDestinationDep(deps[i], i, &actions[i], index.rekeysByPath)
		// Sort dependency indices for reproducible ordering.
		sort.Ints(deps[i])
	}
	leftOut = addContentCarrierDeps(deps, actions, index)
	addRowTakenDeps(deps, actions, index)

	return deps, leftOut
}

// dependencyIndex locates the actions a dependency rule relates an action
// to. The maps keyed by path hold the last action at a path, as the rules
// always did; the others hold every action. The per-action candidate lists
// are filled from the other end of the edge: an action is listed under each
// folder delete or move whose path lies above it, found by walking the
// folders above the action (pathAncestors), so the lists cost the depth of
// each path to build and hold each pair once.
type dependencyIndex struct {
	// rekeysByPath holds the baseline updates that move a baseline subtree
	// (an OldPath) by the path they move it to.
	rekeysByPath map[string][]int

	folderCreateIdx map[string]int
	conflictCopyIdx map[string]int
	deleteIdx       map[string]int

	movesByPath    map[string][]int // moves by destination
	movesByOldPath map[string][]int // moves by source
	// movesByOldNameKey lists the moves by the name key of their source: a
	// move into a folder below the path another move vacates finds that move
	// under OneDrive's name folding (movesIntoVacatedPath).
	movesByOldNameKey map[namekey.PathKey][]int
	actionsByPath     map[string][]int

	// childDeletes lists, per folder delete, the deletes below its path.
	childDeletes map[int][]int
	// movesBelowFolderDelete lists, per folder delete, the moves whose source
	// lies below its path.
	movesBelowFolderDelete map[int][]int
	// workBelowMoveSource lists, per move, the actions whose path or move
	// source lies below the move's source.
	workBelowMoveSource map[int][]int
	// vacatedByNameKey lists remote deletes by the name key of their path and
	// remote moves by the name key of their source: the actions that free a
	// OneDrive name (addRemoteCaseVariantDeps).
	vacatedByNameKey map[namekey.PathKey][]int
	// contentCarriers lists the uploads and downloads by the content they
	// write, and contentDeletes the deletes of a synced file, the two ends
	// of addContentCarrierDeps.
	contentCarriers map[contentKey][]int
	contentDeletes  []int
}

func newDependencyIndex(actions []syncdomain.Action) *dependencyIndex {
	index := &dependencyIndex{
		folderCreateIdx:        make(map[string]int),
		conflictCopyIdx:        make(map[string]int),
		deleteIdx:              make(map[string]int),
		movesByPath:            make(map[string][]int),
		movesByOldPath:         make(map[string][]int),
		movesByOldNameKey:      make(map[namekey.PathKey][]int),
		actionsByPath:          make(map[string][]int),
		childDeletes:           make(map[int][]int),
		movesBelowFolderDelete: make(map[int][]int),
		workBelowMoveSource:    make(map[int][]int),
		vacatedByNameKey:       make(map[namekey.PathKey][]int),
		contentCarriers:        make(map[contentKey][]int),
	}
	folderDeletesByPath := make(map[string][]int)
	for i := range actions {
		index.indexByPath(i, &actions[i], folderDeletesByPath)
	}
	index.linkWorkBelowFolders(actions, folderDeletesByPath)
	index.indexVacatedNames(actions)

	return index
}

func (index *dependencyIndex) indexByPath(i int, a *syncdomain.Action, folderDeletesByPath map[string][]int) {
	index.actionsByPath[a.Path] = append(index.actionsByPath[a.Path], i)
	switch a.Type {
	case syncdomain.ActionFolderCreate:
		index.folderCreateIdx[a.Path] = i
	case syncdomain.ActionConflictCopy:
		index.conflictCopyIdx[a.Path] = i
	case syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove:
		index.movesByPath[a.Path] = append(index.movesByPath[a.Path], i)
		index.movesByOldPath[a.OldPath] = append(index.movesByOldPath[a.OldPath], i)
		oldKey := namekey.OfPath(a.OldPath)
		index.movesByOldNameKey[oldKey] = append(index.movesByOldNameKey[oldKey], i)
	case syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete, syncdomain.ActionCleanup:
		index.deleteIdx[a.Path] = i
		if isSubtreeDelete(a) {
			folderDeletesByPath[a.Path] = append(folderDeletesByPath[a.Path], i)
		}
		if _, removes := deletedContentKey(a); removes {
			index.contentDeletes = append(index.contentDeletes, i)
		}
	case syncdomain.ActionDownload, syncdomain.ActionUpload:
		if key, writes := carriedContentKey(a); writes {
			index.contentCarriers[key] = append(index.contentCarriers[key], i)
		}
		if _, removes := deletedContentKey(a); removes {
			index.contentDeletes = append(index.contentDeletes, i)
		}
	case syncdomain.ActionBaselineUpdate:
		if a.OldPath != "" && a.OldPath != a.Path {
			if index.rekeysByPath == nil {
				index.rekeysByPath = map[string][]int{}
			}
			index.rekeysByPath[a.Path] = append(index.rekeysByPath[a.Path], i)
		}
	default:
		panic(syncdomain.OutsideTheEnum(a.Type))
	}
}

// addRowTakenDeps makes an action that records an item at a path wait for the
// move of another item whose baseline row is at that path. The store keys rows
// by path too, so the record drops that row, and if the item's own move then
// failed, the next pass read its two copies as two new files and copied each to
// the other side: f moved to b here and to a on OneDrive, which made a folder at
// f, and b took no change here for a while. Run in this order, the action is
// skipped with the failed move and planned again with it. Where the edge would
// close a cycle the two run unordered, as an item moved into the folder made at
// its own path must.
func addRowTakenDeps(deps [][]int, actions []syncdomain.Action, index *dependencyIndex) {
	var edges []softEdge
	for i := range actions {
		move := &actions[i]
		if !isMoveAction(move) || move.View == nil || move.View.Baseline == nil {
			continue
		}
		for _, taker := range index.actionsByPath[move.View.Baseline.Path] {
			if recordsAnItem(&actions[taker]) && actions[taker].ItemID != move.ItemID {
				edges = append(edges, softEdge{waiter: taker, waitsFor: i})
			}
		}
	}
	addSoftEdges(deps, edges)
}

// recordsAnItem reports an action whose outcome is a baseline row at its path.
func recordsAnItem(a *syncdomain.Action) bool {
	_, creates := createSide(a)

	return creates || isMoveAction(a) || a.Type == syncdomain.ActionBaselineUpdate
}

// addRekeyDestinationDep makes a baseline update below the path a rekey
// moves a baseline subtree to wait for it. Both items moved here and on
// OneDrive (a folder renamed alike on both sides) are rekeyed as one subtree
// move of their baseline rows, and a row written below the destination first
// (the rebind of a folder OneDrive deleted and made again at its path,
// R-2.10.49) took the path a row of the subtree moves to: the rekey failed on
// the store's unique path every pass and sync never converged (chaos seed
// 324). Once the rekey has run, the update below rewrites the moved row.
func addRekeyDestinationDep(deps []int, idx int, a *syncdomain.Action, rekeysByPath map[string][]int) []int {
	if a.Type != syncdomain.ActionBaselineUpdate || len(rekeysByPath) == 0 {
		return deps
	}
	for parent := range pathAncestors(a.Path) {
		for _, rekey := range rekeysByPath[parent] {
			if rekey != idx {
				deps = append(deps, rekey)
			}
		}
	}

	return deps
}

// linkWorkBelowFolders fills the per-action candidate lists by walking the
// folders above each action's path and move source.
func (index *dependencyIndex) linkWorkBelowFolders(actions []syncdomain.Action, folderDeletesByPath map[string][]int) {
	for childPath, childIdx := range index.deleteIdx {
		for parent := range pathAncestors(childPath) {
			for _, folderDeleteIdx := range folderDeletesByPath[parent] {
				index.childDeletes[folderDeleteIdx] = append(index.childDeletes[folderDeleteIdx], childIdx)
			}
		}
	}
	if len(index.movesByOldPath) == 0 && len(folderDeletesByPath) == 0 {
		return
	}

	for i := range actions {
		a := &actions[i]
		for parent := range pathAncestors(a.Path) {
			for _, moveIdx := range index.movesByOldPath[parent] {
				index.workBelowMoveSource[moveIdx] = append(index.workBelowMoveSource[moveIdx], i)
			}
		}
		if !isMoveAction(a) {
			continue
		}
		for parent := range pathAncestors(a.OldPath) {
			for _, moveIdx := range index.movesByOldPath[parent] {
				index.workBelowMoveSource[moveIdx] = append(index.workBelowMoveSource[moveIdx], i)
			}
			for _, folderDeleteIdx := range folderDeletesByPath[parent] {
				index.movesBelowFolderDelete[folderDeleteIdx] = append(index.movesBelowFolderDelete[folderDeleteIdx], i)
			}
		}
	}
}

// indexVacatedNames lists the remote deletes and remote moves by the name
// key of the path they free; a plan without either (a first upload) computes
// no keys, and addRemoteCaseVariantDeps computes none against an empty index.
func (index *dependencyIndex) indexVacatedNames(actions []syncdomain.Action) {
	for i := range actions {
		a := &actions[i]
		switch a.Type {
		case syncdomain.ActionRemoteDelete:
			key := namekey.OfPath(a.Path)
			index.vacatedByNameKey[key] = append(index.vacatedByNameKey[key], i)
		case syncdomain.ActionRemoteMove:
			key := namekey.OfPath(a.OldPath)
			index.vacatedByNameKey[key] = append(index.vacatedByNameKey[key], i)
		case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionLocalMove,
			syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		default:
			panic(syncdomain.OutsideTheEnum(a.Type))
		}
	}
}

// pathAncestors yields every prefix p of path such that path lies below p,
// that is path has the prefix p + "/": the folders above the path, nearest
// last. It is the exact inverse of strings.HasPrefix(path, p+"/").
func pathAncestors[P ~string](path P) iter.Seq[P] {
	return func(yield func(P) bool) {
		for i := range len(path) {
			if path[i] == '/' && !yield(path[:i]) {
				return
			}
		}
	}
}

// isSubtreeDelete reports a local or remote delete of a folder: the deletes
// that wait for the work below their path (addChildDeleteDeps,
// addMoveOutOfDeletedFolderDeps). A cleanup removes only a baseline row.
func isSubtreeDelete(a *syncdomain.Action) bool {
	if a.Type != syncdomain.ActionLocalDelete && a.Type != syncdomain.ActionRemoteDelete {
		return false
	}

	return syncdomain.DeletedItemType(a) == syncdomain.ItemTypeFolder
}

// addParentFolderDep adds a dependency on a parent folder create if present.
// A delete or cleanup removes an entry of the old item at that path and
// never needs the parent created; waiting on a re-created parent closed a
// cycle with the move that vacates it (a folder moved and re-created).
func addParentFolderDep(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action, index *dependencyIndex) []int {
	if isDeleteAction(a) {
		return deps
	}
	parentDir := filepath.Dir(a.Path)
	if parentDir == "." || parentDir == "" {
		return deps
	}

	parentDir = filepath.ToSlash(parentDir)

	if fcIdx, ok := index.folderCreateIdx[parentDir]; ok && fcIdx != idx &&
		!landsInAFolderMovingAway(a, parentDir, actions, index) && !landsInAFolderAMoveCarries(a, actions, index) {
		deps = append(deps, fcIdx)
	}

	return deps
}

// landsInAFolderMovingAway reports a create rebased to where its folder sits
// here now (createsInTheLocalSnapshot) whose parent path a local move of the
// plan vacates: the folder there now is that move's, and the create lands in
// it before it leaves, not in the folder a create makes at the path once it
// has. Here p moved into x, while OneDrive made x/p, moved x into p and made
// p/a: a lands in p at x/p, the new folder of x waits for p to leave x/p, and
// p's move back waits for a. Read as a child of the new folder, a waited for
// it too, a cycle that dropped all three on every pass.
func landsInAFolderMovingAway(a *syncdomain.Action, parentDir string, actions []syncdomain.Action, index *dependencyIndex) bool {
	if !createsInTheLocalSnapshot(a) {
		return false
	}

	return slices.ContainsFunc(index.movesByOldPath[parentDir], func(moveIdx int) bool {
		return actions[moveIdx].Type == syncdomain.ActionLocalMove
	})
}

// landsInAFolderAMoveCarries reports a move that runs inside a folder before
// that folder's own move of the plan carries both on
// (landsInTheFolderMoveCarries): the folder there now is its parent, not a
// folder a create makes at the path once it has left. Here docs moved into
// photos, a new docs was made, photos moved into it as docs/x, and a new photos
// was made: docs's move onto photos/docs waited for the new photos, the new
// photos for photos to leave, photos for the new docs, and that one for docs to
// leave, a cycle that dropped all four on every pass.
func landsInAFolderAMoveCarries(a *syncdomain.Action, actions []syncdomain.Action, index *dependencyIndex) bool {
	if !isMoveAction(a) {
		return false
	}
	for parent := range pathAncestors(a.Path) {
		if slices.ContainsFunc(index.movesByOldPath[parent], func(moveIdx int) bool {
			return landsInTheFolderMoveCarries(a, &actions[moveIdx])
		}) {
			return true
		}
	}

	return false
}

// addConflictCopyDep makes a local create at a path wait for the conflict copy
// that moves the local entry there away.
func addConflictCopyDep(deps []int, idx int, a *syncdomain.Action, conflictCopyIdx map[string]int) []int {
	if !createsOnSide(a, moveCoordLocal) {
		return deps
	}

	if copyIdx, ok := conflictCopyIdx[a.Path]; ok && copyIdx != idx {
		deps = append(deps, copyIdx)
	}

	return deps
}

// addSamePathReplacementDep makes the create half of a type-change
// replacement wait for the delete of the old item at the same path.
func addSamePathReplacementDep(deps []int, idx int, a *syncdomain.Action, deleteIdx map[string]int) []int {
	if _, isCreate := createSide(a); !isCreate {
		return deps
	}
	if delIdx, ok := deleteIdx[a.Path]; ok && delIdx != idx {
		deps = append(deps, delIdx)
	}

	return deps
}

// addChildDeleteDeps makes folder deletes depend on child deletes at deeper
// paths. The delete of an empty unsynced folder that gives way to a move
// (DeletesUnsyncedEntry) waits for none: it holds nothing, so a delete below
// its path is in the folder that lands there. OneDrive's delete of a file in
// that folder waits for its move here, and the move for this delete, a cycle.
func addChildDeleteDeps(deps []int, idx int, a *syncdomain.Action, index *dependencyIndex) []int {
	if !isSubtreeDelete(a) || a.DeletesUnsyncedEntry {
		return deps
	}

	for _, childIdx := range index.childDeletes[idx] {
		if childIdx != idx {
			deps = append(deps, childIdx)
		}
	}

	return deps
}

// addMoveOutOfDeletedFolderDeps makes a folder delete wait for moves that
// carry descendants out of it on the same side. Deleting a folder deletes its
// subtree, so a remote folder delete that ran before a remote move of one of
// its children would take the child with it (and a local folder delete would
// do the same to a child a remote move is relocating locally).
func addMoveOutOfDeletedFolderDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action, index *dependencyIndex) []int {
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
		panic(syncdomain.OutsideTheEnum(a.Type))
	}
	if !isSubtreeDelete(a) {
		return deps
	}

	prefix := a.Path + "/"
	for _, moveIdx := range index.movesBelowFolderDelete[idx] {
		move := &actions[moveIdx]
		if moveIdx != idx && move.Type == sameSideMove && strings.HasPrefix(move.OldPath, prefix) {
			deps = append(deps, moveIdx)
		}
	}

	return deps
}

// addRemoteCaseVariantDeps orders a case-only rename on OneDrive, whose
// namespace treats case, Unicode form and emoji-only differences as one name
// (namekey). When the rename cannot be paired as a move
// (the content changed too), it plans a delete of "edit.txt" and an upload of
// "EDIT.txt". A create never replaces (R-5.6.14), so a create that ran first
// would fail with 409 against the old item and only succeed on a later pass.
// The create therefore waits for the old name to be deleted or moved away.
func addRemoteCaseVariantDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action, index *dependencyIndex) []int {
	switch a.Type {
	case syncdomain.ActionUpload, syncdomain.ActionRemoteMove:
	case syncdomain.ActionFolderCreate:
		if a.CreateSide != syncdomain.CreateRemote {
			return deps
		}
	case syncdomain.ActionDownload, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete, syncdomain.ActionLocalMove,
		syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return deps
	default:
		panic(syncdomain.OutsideTheEnum(a.Type))
	}
	if len(index.vacatedByNameKey) == 0 {
		return deps
	}

	for _, otherIdx := range index.vacatedByNameKey[namekey.OfPath(a.Path)] {
		if otherIdx != idx && vacatesCaseVariantOf(&actions[otherIdx], a) {
			deps = append(deps, otherIdx)
		}
	}

	return deps
}

// vacatesCaseVariantOf reports whether other frees a OneDrive name that a's
// path differs from only under name folding, so a must wait for it.
func vacatesCaseVariantOf(other, a *syncdomain.Action) bool {
	var vacated string
	switch other.Type {
	case syncdomain.ActionRemoteDelete:
		vacated = other.Path
	case syncdomain.ActionRemoteMove:
		if a.Type == syncdomain.ActionRemoteMove {
			// Move-to-move edges are skipped: two moves that trade
			// case-variant names would wait on each other. A blocked
			// rename fails on its name conflict and is retried instead.
			return false
		}
		vacated = other.OldPath
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionLocalMove,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return false
	default:
		panic(syncdomain.OutsideTheEnum(other.Type))
	}
	if vacated == a.Path || vacated == a.OldPath || !namekey.EqualPath(vacated, a.Path) {
		return false
	}
	if a.Type == syncdomain.ActionRemoteMove && syncdomain.IsAncestorPath(vacated, a.OldPath) {
		// The folder delete already waits for this move out of it.
		return false
	}

	return true
}

// addContentCarrierDeps makes a delete wait for each create on its side that
// writes the content of the synced file it deletes at another path
// (carriesContentOf): on OneDrive the upload of the file here that has the
// file's local identity and content hash, which SQLite plans when it cannot
// pair a rename because OneDrive keeps another item at the new path, and here
// the download of the file's item. Run before the create, the delete left
// that side without the content until a later pass whenever the create, or
// what it waits for, failed; run after it, the delete is skipped with the
// failed chain and planned again with it. An edge that would close a
// dependency cycle is left out (addSoftEdges) and returned: there the
// create waits for the delete through the other rules, as the upload of a
// file unpaired in a folder renamed here waits for the folder's move, which waits for the delete
// of the file's old copy, and no order of this plan keeps the content
// (deletesAheadOfTheirContent holds some such deletes for the next pass).
func addContentCarrierDeps(deps [][]int, actions []syncdomain.Action, index *dependencyIndex) []softEdge {
	if len(index.contentDeletes) == 0 || len(index.contentCarriers) == 0 {
		return nil
	}

	var edges []softEdge
	for _, deleteIdx := range index.contentDeletes {
		key, _ := deletedContentKey(&actions[deleteIdx])
		for _, createIdx := range index.contentCarriers[key] {
			if carriesContentOf(&actions[createIdx], &actions[deleteIdx]) {
				edges = append(edges, softEdge{waiter: deleteIdx, waitsFor: createIdx})
			}
		}
	}

	return addSoftEdges(deps, edges)
}

// softEdge is an action that waits for another unless that closes a cycle: a
// delete for a create carrying its content (addContentCarrierDeps), or what
// takes the baseline row of an item for that item's move (addRowTakenDeps).
type softEdge struct {
	waiter, waitsFor int
}

// addSoftEdges adds each edge to deps, except one the waiter already has and
// one whose other end already waits for the waiter, which would close a
// cycle, and returns the edges it leaves out. Edges are decided one at a time,
// each against the plan's other edges and the soft edges kept before it: of
// two edges that close a cycle only together, the first is kept, so one of
// the two still waits. Only an edge whose ends share a strongly connected
// component (dependencyComponents) once every edge is in can close a cycle, so
// the others are kept without a walk, and none at all is walked in a plan
// whose soft edges lie on no cycle.
func addSoftEdges(deps [][]int, edges []softEdge) (leftOut []softEdge) {
	added := edges[:0:0]
	for _, edge := range edges {
		if !slices.Contains(deps[edge.waiter], edge.waitsFor) {
			deps[edge.waiter] = append(deps[edge.waiter], edge.waitsFor)
			added = append(added, edge)
		}
	}
	if len(added) == 0 {
		return nil
	}
	for _, edge := range added {
		sort.Ints(deps[edge.waiter])
	}

	component, _ := dependencyComponents(deps)
	var onCycles []softEdge
	for _, edge := range added {
		if component[edge.waiter] == component[edge.waitsFor] {
			deps[edge.waiter] = withoutDep(deps[edge.waiter], edge.waitsFor)
			onCycles = append(onCycles, edge)
		}
	}
	for _, edge := range onCycles {
		if waitsFor(deps, edge.waitsFor, edge.waiter) {
			leftOut = append(leftOut, edge)
			continue
		}
		at, _ := slices.BinarySearch(deps[edge.waiter], edge.waitsFor)
		deps[edge.waiter] = slices.Insert(deps[edge.waiter], at, edge.waitsFor)
	}

	return leftOut
}

// withoutDep removes dep from the sorted list deps.
func withoutDep(deps []int, dep int) []int {
	if at, found := slices.BinarySearch(deps, dep); found {
		return slices.Delete(deps, at, at+1)
	}

	return deps
}

// waitsFor reports whether action from waits for action to in deps, directly
// or through others. Each list of deps is sorted, so an action is asked for
// to before what it waits for is walked: through a folder's move, which waits
// for every delete below its source, the answer costs the depth of the walk,
// not the size of the folder.
func waitsFor(deps [][]int, from, to int) bool {
	seen := map[int]bool{from: true}
	stack := []int{from}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, found := slices.BinarySearch(deps[v], to); found {
			return true
		}
		for _, w := range deps[v] {
			if !seen[w] {
				seen[w] = true
				stack = append(stack, w)
			}
		}
	}

	return false
}

// contentKey names the synced content a create writes and a delete removes:
// a local identity and its content hash on OneDrive's side, an item ID on
// this computer's. The kernel hands a deleted file's inode to the next file
// made, so a local identity alone does not name content: a new file that took
// a deleted file's inode read as carrying the deleted file's content, an
// ordering edge between unrelated actions that came and went with the
// kernel's choice of inode. With the hash, a match means the same content,
// and a file whose hash is unknown carries none. An item ID names one item
// for good, so it needs no hash.
type contentKey struct {
	itemID        string
	device, inode uint64
	localHash     string
}

// localContentKey is the key of the content a local file holds: its identity
// and its hash, reported only when both are known.
func localContentKey(hasIdentity bool, device, inode uint64, hash string) (contentKey, bool) {
	if !hasIdentity || hash == "" {
		return contentKey{}, false
	}

	return contentKey{device: device, inode: inode, localHash: hash}, true
}

// carriedContentKey reports the content an upload or a download writes: the
// local identity and hash of the file an upload reads, the item a download
// fetches.
func carriedContentKey(create *syncdomain.Action) (contentKey, bool) {
	switch create.Type {
	case syncdomain.ActionUpload:
		if create.View == nil || create.View.Local == nil {
			return contentKey{}, false
		}
		local := create.View.Local

		return localContentKey(local.LocalHasIdentity, local.LocalDevice, local.LocalInode, local.Hash)
	case syncdomain.ActionDownload:
		return contentKey{itemID: create.ItemID}, create.ItemID != ""
	case syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete,
		syncdomain.ActionFolderCreate,
		syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return contentKey{}, false
	default:
		panic(syncdomain.OutsideTheEnum(create.Type))
	}
}

// deletedContentKey reports the synced file a delete removes from its side,
// under the key a create of that content on the same side carries: its
// synced local identity and hash on OneDrive, its item ID here. A download of another
// item over the synced file here removes the file's content from this side
// as a delete does (OneDrive moved the synced item away and put another at
// its path), so it waits for the download that writes that content where
// the item went, and is skipped with it when that download fails.
func deletedContentKey(deleted *syncdomain.Action) (contentKey, bool) {
	if deleted.View == nil || deleted.View.Baseline == nil || deleted.View.Baseline.ItemType != syncdomain.ItemTypeFile {
		return contentKey{}, false
	}
	synced := deleted.View.Baseline
	switch deleted.Type {
	case syncdomain.ActionRemoteDelete:
		return localContentKey(synced.LocalHasIdentity, synced.LocalDevice, synced.LocalInode, synced.LocalHash)
	case syncdomain.ActionLocalDelete:
		return contentKey{itemID: synced.ItemID}, synced.ItemID != ""
	case syncdomain.ActionDownload:
		replaces := synced.ItemID != "" && deleted.ItemID != "" && synced.ItemID != deleted.ItemID &&
			deleted.Path == syncdomain.ActionViewPath(deleted)

		return contentKey{itemID: synced.ItemID}, replaces
	case syncdomain.ActionUpload, syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove,
		syncdomain.ActionFolderCreate,
		syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return contentKey{}, false
	default:
		panic(syncdomain.OutsideTheEnum(deleted.Type))
	}
}

// carriesContentOf reports whether create writes, at another path on the
// delete's side, the content of the synced file the delete deleted removes:
// an upload of the file here that has the file's local identity for a delete
// on OneDrive, a download of the file's item for a delete here.
func carriesContentOf(create, deleted *syncdomain.Action) bool {
	if create.Path == deleted.Path {
		return false
	}
	carried, writes := carriedContentKey(create)
	removed, removes := deletedContentKey(deleted)

	return writes && removes && carried == removed
}

// addMoveDeps orders moves. Move composition emits a move only when
// these rules give it a consistent place in the plan
// (planner_move_emit.go), and every rule is expressed in the paths the
// actions carry:
//   - work at or under a move's destination runs after the move: the target
//     parent must exist, and a move composed into a folder an earlier move
//     places waits for it;
//   - a move onto the path another move of the same side vacates waits for it,
//     and so does a move into a folder below that path, compared as OneDrive
//     compares names, from a source outside it (movesIntoVacatedPath): that
//     folder is a new one, which takes the path only after the move, so the
//     order holds whether or not the plan creates it;
//   - a move waits for the work under its source that does not follow it to
//     its destination (children leave first, and writes addressed at the old
//     path land before the folder moves away), except a same-side move from
//     its source into or below a folder the plan creates at the path it
//     vacates (movesIntoRecreatedSource): that move waits for the create
//     through its parent folders (addParentFolderDep), and the create for
//     this move (createsAtVacatedSource), so it runs after this move, from a
//     source this move took away, and the next pass moves it. Move
//     composition names such a source only for a move it neither rebases
//     through the folder's move nor holds for the next pass (vacatingFolder).
//
// The partners of these rules are the moves at or above a's path and source,
// the moves vacating a's path, and, for a move, the moves whose source's name
// key lies above its path's, the work below its source and the old occupant
// of its destination; moveDepCandidates gathers them and moveOrderDependency
// decides each pair.
func addMoveDeps(deps []int, idx int, a *syncdomain.Action, actions []syncdomain.Action, index *dependencyIndex) []int {
	candidates := moveDepCandidates(idx, a, index)
	slices.Sort(candidates)
	candidates = slices.Compact(candidates)

	sourceRecreated := isMoveAction(a) && slices.ContainsFunc(index.actionsByPath[a.OldPath], func(otherIdx int) bool {
		return recreatesMoveSource(&actions[otherIdx], a)
	})
	for _, otherIdx := range candidates {
		if otherIdx != idx && moveOrderDependency(a, &actions[otherIdx], sourceRecreated) {
			deps = append(deps, otherIdx)
		}
	}

	return deps
}

// recreatesMoveSource reports whether create is a folder create at the path
// move vacates, on the side move vacates it: a create that waits for the move
// (createsAtVacatedSource).
func recreatesMoveSource(create, move *syncdomain.Action) bool {
	return create.Type == syncdomain.ActionFolderCreate && move.OldPath != "" && create.Path == move.OldPath &&
		createsAtVacatedSource(create, move)
}

// movesIntoRecreatedSource reports whether other is a move to a path in or
// below the folder created at the path move vacates, whose creation
// sourceRecreated reports (recreatesMoveSource).
func movesIntoRecreatedSource(other, move *syncdomain.Action, sourceRecreated bool) bool {
	return sourceRecreated && isMoveAction(other) && syncdomain.IsAncestorPath(move.OldPath, other.Path)
}

// moveDepCandidates lists every action that can satisfy moveOrderDependency
// with a, possibly more than once.
func moveDepCandidates(idx int, a *syncdomain.Action, index *dependencyIndex) []int {
	if len(index.movesByPath) == 0 {
		return nil
	}

	var candidates []int
	candidates = append(candidates, index.movesByPath[a.Path]...)
	candidates = append(candidates, index.movesByOldPath[a.Path]...)
	for parent := range pathAncestors(a.Path) {
		candidates = append(candidates, index.movesByPath[parent]...)
		candidates = append(candidates, index.movesByOldPath[parent]...)
	}
	if !isMoveAction(a) {
		return candidates
	}

	for parent := range pathAncestors(a.OldPath) {
		candidates = append(candidates, index.movesByPath[parent]...)
	}
	// A name key's segments are its path's, so the keys above it are the
	// keys of the folders above the path.
	for parentKey := range pathAncestors(namekey.OfPath(a.Path)) {
		candidates = append(candidates, index.movesByOldNameKey[parentKey]...)
	}
	candidates = append(candidates, index.workBelowMoveSource[idx]...)
	candidates = append(candidates, index.actionsByPath[a.Path]...)

	return candidates
}

// moveOrderDependency reports whether a must wait for other under the move
// rules: other is a move that precedes a; a is a move and other is work
// under its source that does not follow it to the destination, unless other
// moves into or below a folder the plan creates at a's vacated source
// (sourceRecreated, movesIntoRecreatedSource); or a is a move and other
// removes the old occupant of its destination.
func moveOrderDependency(a, other *syncdomain.Action, sourceRecreated bool) bool {
	if isMoveAction(other) && movePrecedes(other, a) {
		return true
	}
	if !isMoveAction(a) {
		return false
	}
	if underMoveSource(other, a) && !underMoveDestination(other, a) &&
		!movesIntoRecreatedSource(other, a, sourceRecreated) {
		return true
	}
	if landsInTheFolderMoveCarries(other, a) {
		// It lands inside the folder before the folder moves.
		return true
	}

	return (isDeleteAction(other) || other.Type == syncdomain.ActionConflictCopy) && other.Path == a.Path
}

// isDeleteAction reports an action that removes an entry: a local or remote
// delete, or a cleanup of a baseline row both sides lost.
func isDeleteAction(a *syncdomain.Action) bool {
	switch a.Type {
	case syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete, syncdomain.ActionCleanup:
		return true
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate:
		return false
	default:
		panic(syncdomain.OutsideTheEnum(a.Type))
	}
}

// isMoveAction reports a move on either side.
func isMoveAction(a *syncdomain.Action) bool {
	switch a.Type {
	case syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove:
		return true
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return false
	default:
		panic(syncdomain.OutsideTheEnum(a.Type))
	}
}

// movePrecedes reports whether move must run before a.
func movePrecedes(move, a *syncdomain.Action) bool {
	if underMoveDestination(a, move) || createsAtVacatedSource(a, move) {
		return true
	}
	return isMoveAction(a) && a.Type == move.Type && (a.Path == move.OldPath || movesIntoVacatedPath(a, move))
}

// movesIntoVacatedPath reports whether a, a move of move's side, lands
// strictly below the path move vacates from a source outside it. What a lands
// in there is a new folder that takes the path once move has left it, so a
// runs after move, whether or not the plan also creates that folder.
// Unordered, a would land, run first, in the item move carries away, and find
// no folder, run second. A move from below the path is work that leaves first
// (underMoveSource). Both paths are compared as OneDrive compares names
// (namekey.OfPath): a new folder X takes the path x leaves there and on a volume
// that folds case.
func movesIntoVacatedPath(a, move *syncdomain.Action) bool {
	if move.OldPath == "" || landsInTheFolderMoveCarries(a, move) || runsInTheLocalSnapshot(a) {
		return false
	}
	vacated := namekey.OfPath(move.OldPath)

	return belowPathKey(namekey.OfPath(a.Path), vacated) && !belowPathKey(namekey.OfPath(a.OldPath), vacated)
}

// runsInTheLocalSnapshot reports a local move composition planned at the
// paths the folders here have now, before a move of a folder above it
// (MovedRemotePath names where OneDrive holds the item): what it lands in
// below a path another local move vacates is in what that move carries
// away, never a new folder taking the path, and the folder's move waits for
// it as work below its source. Read as landing in a new folder, it waited
// for that move too, a cycle: here p moved into x and f out of it onto p,
// while OneDrive moved x into p, so f goes back into p at x/p/f, then p to
// its path and x into it.
func runsInTheLocalSnapshot(a *syncdomain.Action) bool {
	return a.Type == syncdomain.ActionLocalMove && a.MovedRemotePath != ""
}

// landsInTheFolderMoveCarries reports whether a, a move below the path a
// folder move of its side vacates, lands in that folder itself rather than
// in a new folder that takes its path: composition planned it to run inside
// the folder before the folder moves, and the other side already holds the
// item where the folder's move carries a's destination (MovedRemotePath for
// a local move, MovedLocalPath for a remote one). Such a move runs first, as
// a write below the folder's source does; ordered after the folder's move it
// would wait for it while the folder's move waits for it to vacate the
// folder's destination (a rotation through nesting made on one side: p
// moved into x, x moved to p).
func landsInTheFolderMoveCarries(a, move *syncdomain.Action) bool {
	if a.Type != move.Type || !syncdomain.IsAncestorPath(move.OldPath, a.Path) {
		return false
	}
	var otherSide string
	switch a.Type {
	case syncdomain.ActionLocalMove:
		otherSide = a.MovedRemotePath
	case syncdomain.ActionRemoteMove:
		otherSide = a.MovedLocalPath
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return false
	default:
		panic(syncdomain.OutsideTheEnum(a.Type))
	}

	return otherSide != "" && otherSide == move.Path+strings.TrimPrefix(a.Path, move.OldPath)
}

// belowPathKey reports whether the path of k lies below the path of root,
// not at it.
func belowPathKey(k, root namekey.PathKey) bool {
	return k != root && k.HasPrefix(root)
}

// underMoveDestination reports whether a works at or below move's
// destination. A move whose source lies below the destination moves
// something the destination will hold once move has run: on OneDrive a move
// is rebased through the moves before it, so its source can name such a
// path. A local move is not rebased (local_state is observation-owned), so
// a local move's source below another local move's destination is in
// what holds that destination now, which leaves it, children first, before
// move can land there, whether the move lands outside it or inside it again:
// here p moved into x while OneDrive moved x into p
// and z onto x, so p leaves x first, then x moves into p, then z onto x.
// Ordered after move, a waited for it while move waited for the path a's
// folder leaves, a cycle dropped on every pass.
func underMoveDestination(a, move *syncdomain.Action) bool {
	if a.Path == move.Path && !isMoveAction(a) && !isDeleteAction(a) && a.Type != syncdomain.ActionConflictCopy {
		return true
	}
	if move.Type == syncdomain.ActionLocalMove && worksInTheLocalSnapshot(a) {
		return false
	}
	bothLocal := a.Type == syncdomain.ActionLocalMove && move.Type == syncdomain.ActionLocalMove
	if bothLocal && syncdomain.IsAncestorPath(move.Path, a.OldPath) {
		// It moves inside what holds the destination now, wherever it
		// lands there: a rename of docs/sub to docs/sub2 before docs moves
		// to archive, while photos moves onto docs. Ordered after photos's
		// move, it waited for it, photos's for docs's, and docs's for it.
		return false
	}
	if syncdomain.IsAncestorPath(move.Path, a.Path) {
		return true
	}
	if bothLocal {
		return false
	}

	// A file holds nothing, so a source below the path a file's move lands
	// on lies in what holds the path now, which it leaves first: from the
	// held start, here p moved into the new x and z onto p, while f, in p
	// on OneDrive, leaves for the new x; waiting for z's move, f's closed
	// a cycle through p's move, which waits for f to leave. Only a move on
	// move's own side reads its source in the same tree as move's
	// destination: a local move's source names this computer's tree, a
	// remote move's OneDrive's, and the two hold different folders at the
	// same path when the sides nested folders the other way. An OneDrive
	// source no earlier move rebased (SourceRebased) does not wait either: it
	// is where OneDrive has the item now, in the item that holds the path and
	// leaves it, children first, before move lands (here d moved into e, e
	// was renamed d and a.txt left d; waiting for e's move onto d, a.txt's
	// closed a cycle through d's move, which waits for a.txt to leave).
	return a.Type == move.Type && syncdomain.IsAncestorPath(move.Path, a.OldPath) && !movesAFile(move) && sourceMayBeBrought(a)
}

// sourceMayBeBrought reports whether the move a's source can name what
// another move brings: a local move's, or an OneDrive move's rebased through
// an earlier move (SourceRebased).
func sourceMayBeBrought(a *syncdomain.Action) bool {
	return a.Type != syncdomain.ActionRemoteMove || a.SourceRebased
}

// worksInTheLocalSnapshot reports an action whose path names an entry as this
// computer has it now, before any local move of the plan lands: a rebased
// create (createsInTheLocalSnapshot), a local delete, and a cleanup, whose path
// is the baseline's, which a move re-paths only once it commits. Below a local
// move's destination, a delete or a cleanup removes what holds the destination
// now, the folder the move waits to see deleted, whose delete waits for them.
func worksInTheLocalSnapshot(a *syncdomain.Action) bool {
	return a.Type == syncdomain.ActionLocalDelete || a.Type == syncdomain.ActionCleanup || createsInTheLocalSnapshot(a)
}

// createsInTheLocalSnapshot reports a create here that was rebased from the
// path OneDrive has it at to where its folder sits here now. Below a local
// move's destination it lands in what holds that destination now, which leaves
// it with the create inside: OneDrive moved p into x and x onto p and made g
// in the inner folder, so g lands in p here, then p moves into x, then x onto
// p. Read as landing in what x's move brings, it waited for that move, x's for
// p's, and p's for it as work below its source, a cycle dropped on every pass.
func createsInTheLocalSnapshot(a *syncdomain.Action) bool {
	return createsOnSide(a, moveCoordLocal) && a.Path != syncdomain.ActionViewPath(a)
}

// movesAFile reports a move of a synced file.
func movesAFile(move *syncdomain.Action) bool {
	return move.View != nil && move.View.Baseline != nil && move.View.Baseline.ItemType == syncdomain.ItemTypeFile
}

// underMoveSource reports whether a works strictly below move's source in
// the coordinates the move vacates: a move on the same side by its source; for
// a local move, local writes (rebased to where the folder sits locally now);
// for a remote move, remote deletes addressed at the item's old remote path.
// Local creates under a remote move's old path belong to a new local entry
// there (rename and recreate), not to the moved item, so they do not hold it.
//
// A moved file has nothing below it: work under its old path belongs to the
// folder that takes the path, and waits for the move (createsAtVacatedSource).
func underMoveSource(a, move *syncdomain.Action) bool {
	if move.OldPath == "" || !movedItemIsFolder(move) ||
		!syncdomain.IsAncestorPath(move.OldPath, movedSourcePath(a, move)) {
		return false
	}
	switch move.Type {
	case syncdomain.ActionLocalMove:
		// Local moves by their source and local writes: writesLocally is
		// true for a local move and false for a remote one.
		return writesLocally(a)
	case syncdomain.ActionRemoteMove:
		return a.Type == syncdomain.ActionRemoteMove || a.Type == syncdomain.ActionRemoteDelete || a.Type == syncdomain.ActionCleanup
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		// Not a move: it vacates no source for anything to lie below.
		return false
	default:
		panic(syncdomain.OutsideTheEnum(move.Type))
	}
}

func movedSourcePath(a, move *syncdomain.Action) string {
	if a.Type == move.Type {
		return a.OldPath
	}

	return a.Path
}

// createsAtVacatedSource reports a create of a new item at the path a move
// vacates on the create's side, or below it when the moved item is a file and
// a new folder takes its path: it must wait for the move (a new local entry
// at a remotely moved item's old path).
func createsAtVacatedSource(a, move *syncdomain.Action) bool {
	if move.OldPath == "" {
		return false
	}
	if a.Path != move.OldPath && (movedItemIsFolder(move) || !syncdomain.IsAncestorPath(move.OldPath, a.Path)) {
		return false
	}
	switch move.Type {
	case syncdomain.ActionRemoteMove:
		return createsOnSide(a, moveCoordRemote)
	case syncdomain.ActionLocalMove:
		return createsOnSide(a, moveCoordLocal)
	case syncdomain.ActionDownload, syncdomain.ActionUpload, syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete,
		syncdomain.ActionFolderCreate, syncdomain.ActionConflictCopy, syncdomain.ActionBaselineUpdate, syncdomain.ActionCleanup:
		return false
	default:
		panic(syncdomain.OutsideTheEnum(move.Type))
	}
}

// movedItemIsFolder reports whether a move carries a folder, by the synced
// item it moves, or, for a move with no baseline, by its observed side.
func movedItemIsFolder(move *syncdomain.Action) bool {
	if move.View != nil && move.View.Baseline != nil {
		return move.View.Baseline.ItemType == syncdomain.ItemTypeFolder
	}

	return syncdomain.ResolveItemType(move.View) == syncdomain.ItemTypeFolder
}
