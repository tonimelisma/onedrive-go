package syncplan

import (
	"path"
	"sort"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// moveInputs are the comparison rows as move composition reads them
// (moveCompositionInputs builds them). Positions come only from the store's
// pairing (sqlQueryPlannerState), so composition never moves an item that
// was not proved to be the same item:
//   - local: the unique identity-paired destination of a local move, or the
//     baseline path while it still holds an entry of the same type;
//   - remote: the item's remote path when it is the baseline path, the paired
//     remote-move destination, or a destination shadowed by (or equal to) the
//     local move.
//
// A node whose paths touch unavailable truth is frozen: it keeps its baseline
// position and nothing below it moves this pass.
type moveInputs struct {
	nodes     []moveNode
	occupancy moveOccupancy
	frozen    map[string]bool
	// recreated maps an item's key to the baseline path it moved away from
	// while a new local entry took that path (rename and recreate).
	recreated map[string]string
	// identified maps a local path to the key of the synced item found there
	// that SQLite left unpaired (identifiedLocalPosition).
	identified map[string]string
	// filesByContent locates each file of the snapshots by the key a delete
	// of its synced content carries (contentKey): a file here by its local
	// identity, an item on OneDrive by its ID (deletesOfUncarriedContent).
	filesByContent map[contentKey]string
}

// moveCompositionInputs adapts the comparison rows to composition nodes.
func moveCompositionInputs(
	comparisons []DecidedComparison,
	views map[string]*syncdomain.PathView,
	remoteRows []syncdomain.RemoteStateRow,
	localRows []syncdomain.LocalStateRow,
) moveInputs {
	cmpByPath := make(map[string]*DecidedComparison, len(comparisons))
	for i := range comparisons {
		cmpByPath[comparisons[i].Path] = &comparisons[i]
	}
	remoteByID, occupancy := indexMoveSnapshot(remoteRows, localRows)

	var nodes []moveNode
	frozen := map[string]bool{}
	recreated := map[string]string{}
	identified := map[string]string{}
	newHere := newEntriesHere{localRows: localRows, cmpByPath: cmpByPath}
	for i := range comparisons {
		cmp := &comparisons[i]
		view := views[cmp.Path]
		if !cmp.BaselineType.Present() || view == nil || view.Baseline == nil || view.Baseline.ItemID == "" {
			continue
		}
		entry := view.Baseline
		node := moveNode{key: entry.ItemID, itemType: entry.ItemType}
		node.paths[moveCoordBaseline] = cmp.Path
		node.paths[moveCoordLocal] = composedLocalPosition(cmp, view)
		if at, ok := writtenWhereOneDriveMovedIt(entry, remoteByID, cmpByPath, views); ok {
			node.paths[moveCoordLocal] = at
		}
		if node.paths[moveCoordLocal] == "" {
			if at, ok := identifiedLocalPosition(cmp, entry, localRows, remoteByID, cmpByPath, views, &newHere); ok {
				node.paths[moveCoordLocal] = at
				identified[at] = node.key
			}
		}
		node.paths[moveCoordRemote] = composedRemotePosition(cmp, entry, remoteByID, cmpByPath, node.paths[moveCoordLocal])
		node.displace = composedDisplacement(&node, entry, view, remoteByID)
		if moveNodeTouchesUnavailableTruth(&node, views) {
			frozen[node.key] = true
		}
		if cmp.ComparisonKind == ComparisonLocalMoveSource && cmp.LocalType.Present() && cmp.LocalMoveTarget != "" {
			recreated[node.key] = cmp.Path
		}
		nodes = append(nodes, node)
	}
	markReplacedHere(nodes, identified, views)

	return moveInputs{
		nodes: nodes, occupancy: occupancy, frozen: frozen, recreated: recreated, identified: identified,
		filesByContent: filesByContent(remoteRows, localRows),
	}
}

// markReplacedHere marks each synced file deleted here whose baseline path
// another synced item was found at here (identified), while OneDrive still
// holds the file there unchanged: rm z then mv f z here. SQLite reads z as
// the file edited, which the move of f leaves out, so nothing deleted z on
// OneDrive and f's move there waited for it on every pass.
func markReplacedHere(nodes []moveNode, identified map[string]string, views map[string]*syncdomain.PathView) {
	for i := range nodes {
		n := &nodes[i]
		at := n.paths[moveCoordBaseline]
		holder := identified[at]
		view := views[at]
		n.replacedHere = n.itemType == syncdomain.ItemTypeFile && n.paths[moveCoordLocal] == "" &&
			n.paths[moveCoordRemote] == at && holder != "" && holder != n.key && view != nil && view.Remote != nil &&
			view.Remote.ItemID == n.key && !syncdomain.RemoteContentDiffersFromBaseline(view.Remote, view.Baseline)
	}
}

// identifiedLocalPosition finds the synced entry gone from its baseline path
// here (cmp, the row of that path) that SQLite left unpaired: by its
// identity, a file or a folder at a path another item had, or an edited file
// where OneDrive moved it too; by its name, an entry made again here at the
// path OneDrive takes for the item's. One more is not gone but has another
// identity: a folder made again at its path, which OneDrive respelled or
// carried elsewhere with the folder above it.
func identifiedLocalPosition(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	localRows []syncdomain.LocalStateRow, remoteByID map[string]*syncdomain.RemoteStateRow,
	cmpByPath map[string]*DecidedComparison, views map[string]*syncdomain.PathView, newHere *newEntriesHere,
) (string, bool) {
	if at, ok := movedOntoAnotherItemsPath(cmp, entry, localRows, cmpByPath, views); ok {
		return at, true
	}
	if at, ok := folderMovedOntoAPathItsItemLeft(cmp, entry, localRows, cmpByPath); ok {
		return at, true
	}

	if at, ok := editedWhereOneDriveMovedIt(cmp, entry, localRows, remoteByID); ok {
		return at, true
	}
	if madeAgainWhereOneDriveKeptIt(cmp, entry, remoteByID, cmpByPath) {
		return cmp.Path, true
	}

	return madeAgainUnderItsOneDriveName(cmp, entry, remoteByID, newHere)
}

// madeAgainUnderItsOneDriveName finds the entry made here at a path that
// OneDrive takes for the synced path of an item gone from it here
// (namekey.EqualPath: the names differ in case or Unicode form only): x
// deleted, and X made. An entry made again at the very path is the item
// whatever its identity (R-2.2.6), a folder always and a file when it holds
// the synced content, and OneDrive has one name for the two paths, so X is
// the item renamed. Read as a delete of x and a create of X, the create had
// to wait for the delete, as OneDrive holds only one of them, and the delete
// was refused for good once OneDrive had put anything new in x (model test
// seed 360174). Only an entry nothing else claims: no synced item's path, no
// move SQLite paired onto it, nothing OneDrive holds there, and the only one
// here under that name.
func madeAgainUnderItsOneDriveName(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	remoteByID map[string]*syncdomain.RemoteStateRow, newHere *newEntriesHere,
) (string, bool) {
	if online := remoteByID[entry.ItemID]; cmp.LocalType.Present() || online == nil || online.ItemType != entry.ItemType {
		return "", false
	}
	found := newHere.under(namekey.OfPath(cmp.Path))
	if len(found) != 1 || found[0].ItemType != entry.ItemType ||
		(entry.ItemType == syncdomain.ItemTypeFile && (found[0].Hash == "" || found[0].Hash != entry.LocalHash)) {
		return "", false
	}

	return found[0].Path, true
}

// madeAgainWhereOneDriveKeptIt reports a folder made again here at its synced
// path (another identity, which a crash's restored copy has too) that OneDrive
// holds at another path that is still the same place: spelled differently,
// itself or above it (x here, X there), or carried there by a folder above it
// (carriedWithItsParent). It is not one made at the path of a synced folder
// that moved away here. The folder at the path is the item whatever its
// identity (R-2.2.6), so OneDrive's rename is this folder's, and a move above
// it takes it along. Read as x to delete and X to make, the plan could not run
// on a disk that takes the two for one name (model test seed 360159); below a
// moved folder the delete was refused for good once the folder made again held
// a new file (model test seeds 3830025 and 4210213). Moved itself to a path
// that is another name to OneDrive, the folder is made there and its entries
// move into it, on any disk.
func madeAgainWhereOneDriveKeptIt(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	remoteByID map[string]*syncdomain.RemoteStateRow, cmpByPath map[string]*DecidedComparison,
) bool {
	online := remoteByID[entry.ItemID]
	if entry.ItemType != syncdomain.ItemTypeFolder || cmp.LocalType != syncdomain.SideFolder ||
		cmp.ComparisonKind == ComparisonLocalMoveSource || online == nil || online.ItemType != syncdomain.ItemTypeFolder ||
		online.Path == cmp.Path {
		return false
	}

	return namekey.EqualPath(online.Path, cmp.Path) || carriedWithItsParent(cmp.Path, online.Path, remoteByID, cmpByPath)
}

// carriedWithItsParent reports whether OneDrive holds at online the item synced
// at p only because it moved a folder above it: the item keeps its name, and
// OneDrive holds the synced folder p was in as the folder online is in.
func carriedWithItsParent(
	p, online string, remoteByID map[string]*syncdomain.RemoteStateRow, cmpByPath map[string]*DecidedComparison,
) bool {
	parent := cmpByPath[path.Dir(p)]
	if parent == nil || !parent.BaselineType.Present() || path.Base(p) != path.Base(online) {
		return false
	}
	moved := remoteByID[parent.BaselineItemID]

	return moved != nil && moved.Path == path.Dir(online)
}

// newEntriesHere finds the entries SQLite reads as new here, at a path no
// synced item and nothing on OneDrive has and no local move ends at, by the
// name OneDrive has for their path. The index is built at the first lookup:
// a pass without a synced entry gone here makes none.
type newEntriesHere struct {
	localRows []syncdomain.LocalStateRow
	cmpByPath map[string]*DecidedComparison
	byName    map[namekey.PathKey][]*syncdomain.LocalStateRow
}

func (n *newEntriesHere) under(name namekey.PathKey) []*syncdomain.LocalStateRow {
	if n.byName == nil {
		n.byName = map[namekey.PathKey][]*syncdomain.LocalStateRow{}
		for i := range n.localRows {
			row := &n.localRows[i]
			at := n.cmpByPath[row.Path]
			if at == nil || at.ComparisonKind == ComparisonLocalMoveDest || at.BaselineType.Present() || at.RemoteType.Present() {
				continue
			}
			key := namekey.OfPath(row.Path)
			n.byName[key] = append(n.byName[key], row)
		}
	}

	return n.byName[name]
}

// movedOntoAnotherItemsPath finds where this computer moved a synced file
// that SQLite left unpaired: gone from its baseline path on both sides (cmp,
// the row of that path), and here at a path whose baseline names another
// item, freed by that item's move or delete (`mv p q, mv z p`,
// `rm p, mv z p`). SQLite pairs a local move only onto a path no synced item
// had, so it reconciled the path as that item replaced and the file as new
// content there, while OneDrive's own move of the file elsewhere was a new
// file too: the file was downloaded at OneDrive's path and uploaded at this
// computer's. The file's filesystem identity and its synced content, or a
// birth time both sides know (synctree.IdentityProvesSameEntry, R-2.17.1),
// prove it is the item, so its moves compose. Only a file whose identity
// both sides know and whose hash is the synced one or whose birth time
// proves it: an edited file without that proof, or a new one on a reused
// inode, stays new content. A path whose own synced file is still the entry
// there is not freed: a hard link synced as a file of its own shares the
// inode of the other name, which stays in place when the link's name goes
// (heldByItsOwnSyncedFile).
func movedOntoAnotherItemsPath(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	localRows []syncdomain.LocalStateRow, cmpByPath map[string]*DecidedComparison,
	views map[string]*syncdomain.PathView,
) (string, bool) {
	if entry.ItemType != syncdomain.ItemTypeFile || cmp.LocalType.Present() {
		return "", false
	}
	// OneDrive still holding the file where it was synced, the file pairs
	// only onto the path of a synced item this computer moved away
	// (pathOfAnItemMovedAwayHere).
	keptOnOneDrive := cmp.RemoteType.Present()
	if keptOnOneDrive && cmp.RemoteItemID != entry.ItemID {
		return "", false
	}
	want, known := entry.FileIdentity()
	if !known {
		return "", false
	}
	for i := range localRows {
		row := &localRows[i]
		if row.ItemType != syncdomain.ItemTypeFile {
			continue
		}
		have, ok := row.FileIdentity()
		if !ok || !synctree.SameIdentity(have, want) || heldByItsOwnSyncedFile(views[row.Path], have) {
			continue
		}
		if (row.Hash == "" || row.Hash != entry.LocalHash) && !synctree.IdentityProvesSameEntry(have, want) {
			// A reused inode, or the file edited too where no birth time
			// both sides know proves the entry: not proven the item, so it
			// stays new content and nothing of OneDrive's is overwritten
			// by it.
			return "", false
		}
		return row.Path, takesAnotherItemsPath(cmpByPath[row.Path], entry, keptOnOneDrive)
	}

	return "", false
}

// heldByItsOwnSyncedFile reports whether the entry with identity have at the
// path of view is that path's own synced file, its baseline identity: the
// path's item never left it, so no other item moved onto it. Two synced
// files share one identity only as two names of one inode, a hard link
// uploaded as a new file (R-2.17.8); with the link's name gone here and
// OneDrive's item of it moved, the inode at the other name read as the link
// moved there, the divergent rename carried the other file to OneDrive's
// name of the link, and the next pass deleted the other file on OneDrive
// (model test seed 328009).
func heldByItsOwnSyncedFile(view *syncdomain.PathView, have synctree.FileIdentity) bool {
	if view == nil || view.Baseline == nil || view.Baseline.ItemType != syncdomain.ItemTypeFile {
		return false
	}
	own, known := view.Baseline.FileIdentity()

	return known && synctree.SameIdentity(own, have)
}

// takesAnotherItemsPath reports whether at, the comparison row of the path
// where this computer holds the synced file of entry, is another synced
// item's path the file may pair onto: any while OneDrive no longer holds the
// file where it was synced, otherwise only one whose item this computer
// moved away (pathOfAnItemMovedAwayHere).
func takesAnotherItemsPath(at *DecidedComparison, entry *syncdomain.BaselineEntry, keptOnOneDrive bool) bool {
	return at != nil && at.BaselineType.Present() && at.BaselineItemID != entry.ItemID &&
		(!keptOnOneDrive || pathOfAnItemMovedAwayHere(at))
}

// pathOfAnItemMovedAwayHere reports whether at, the comparison row of the
// path a synced file was moved onto here, is that of another synced item
// this computer moved away, which OneDrive keeps there: here p moved into x
// and z onto p, while OneDrive moved x into p. The file pairs as a move onto
// p, so its claim on p meets p's, whose move here a cycle undoes, and the
// collision undoes the file's move; read as new content at p, the file was
// uploaded beside OneDrive's z while p waited for good to come back to its
// path.
func pathOfAnItemMovedAwayHere(at *DecidedComparison) bool {
	return at.ComparisonKind == ComparisonLocalMoveSource && at.LocalItemReplaced &&
		at.RemoteItemID == at.BaselineItemID
}

// editedWhereOneDriveMovedIt finds a synced file this computer moved and
// edited, gone from its baseline path here (cmp, the row of that path), at
// the path where OneDrive moved the item too: the local file there has the
// item's filesystem identity and OneDrive's item is at that very path. An
// edit leaves only the identity to prove a move here (R-2.17.1), which alone
// never pairs one; OneDrive's own move of the item to the same path
// corroborates it. Unpaired, the path read as two files made on both sides:
// OneDrive's version was downloaded beside the edited file, which went up
// as a new file, so the item was split in two (from the held start, f moved
// here into the new x and edited, while OneDrive moved it into the old x).
// Paired, the moves compose and the edit is carried as a remote move of an
// edited file is (R-2.17.7): the next pass uploads it as the same item, and
// OneDrive keeps the version it replaces.
func editedWhereOneDriveMovedIt(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	localRows []syncdomain.LocalStateRow, remoteByID map[string]*syncdomain.RemoteStateRow,
) (string, bool) {
	if entry.ItemType != syncdomain.ItemTypeFile || cmp.LocalType.Present() {
		return "", false
	}
	moved, online := remoteByID[entry.ItemID]
	if !online || moved.ItemType != syncdomain.ItemTypeFile || moved.Path == cmp.Path {
		return "", false
	}
	want, known := entry.FileIdentity()
	if !known {
		return "", false
	}
	for i := range localRows {
		row := &localRows[i]
		if row.Path != moved.Path || row.ItemType != syncdomain.ItemTypeFile {
			continue
		}
		have, ok := row.FileIdentity()

		return row.Path, ok && synctree.SameIdentity(have, want)
	}

	return "", false
}

// folderMovedOntoAPathItsItemLeft finds where this computer moved a synced
// folder that SQLite left unpaired: gone from its baseline path here (cmp,
// the row of that path), and here at a path whose own synced item this
// computer moved away (`mv x p/x, mv p x`). SQLite pairs a local move only
// onto a path no synced item had, so it read the folder as gone, deleted it
// on OneDrive, and the entries the user kept in it went up again as new
// content beside OneDrive's copies. Folders pair on identity alone
// (R-2.17.1), so the identity proves it is the item and its moves compose.
func folderMovedOntoAPathItsItemLeft(
	cmp *DecidedComparison, entry *syncdomain.BaselineEntry,
	localRows []syncdomain.LocalStateRow, cmpByPath map[string]*DecidedComparison,
) (string, bool) {
	if entry.ItemType != syncdomain.ItemTypeFolder || cmp.LocalType.Present() {
		return "", false
	}
	want, known := entry.FileIdentity()
	if !known {
		return "", false
	}
	for i := range localRows {
		row := &localRows[i]
		if row.ItemType != syncdomain.ItemTypeFolder {
			continue
		}
		have, ok := row.FileIdentity()
		if !ok || !synctree.SameIdentity(have, want) {
			continue
		}
		if displacedIntoIt(cmpByPath[row.Path], entry, row.Path) &&
			!losesAnEntryHere(cmp.Path, cmpByPath) && !losesAnEntryHere(row.Path, cmpByPath) {
			return row.Path, true
		}
		return "", false
	}

	return "", false
}

// displacedIntoIt reports whether at, the row of the path p where this
// computer holds the folder of entry, is another synced folder's that this
// computer moved below p, into the folder that took its path.
func displacedIntoIt(at *DecidedComparison, entry *syncdomain.BaselineEntry, p string) bool {
	return at != nil && at.BaselineType == syncdomain.SideFolder && at.BaselineItemID != entry.ItemID && at.LocalItemReplaced &&
		at.ComparisonKind == ComparisonLocalMoveSource && strings.HasPrefix(at.LocalMoveTarget, p+"/")
}

// losesAnEntryHere reports whether a synced entry below folder (the moved
// folder's baseline path, or that of the folder it displaced) is gone here
// without a move SQLite paired (an entry edited as it moved with the folder,
// or deleted): composed as the folder's move, the delete SQLite plans for it
// on OneDrive, addressed below the folder's old path, would wait for the
// folder's move while the move waited for it. Such a folder is left as
// SQLite reads it, and the rotation is then taken apart by parking.
func losesAnEntryHere(folder string, cmpByPath map[string]*DecidedComparison) bool {
	for p, row := range cmpByPath {
		if strings.HasPrefix(p, folder+"/") && row.BaselineType.Present() && !row.LocalType.Present() &&
			row.ComparisonKind != ComparisonLocalMoveSource {
			return true
		}
	}

	return false
}

func indexMoveSnapshot(
	remoteRows []syncdomain.RemoteStateRow, localRows []syncdomain.LocalStateRow,
) (map[string]*syncdomain.RemoteStateRow, moveOccupancy) {
	remoteByID := make(map[string]*syncdomain.RemoteStateRow, len(remoteRows))
	occupancy := moveOccupancy{
		local:        make(map[string]bool, len(localRows)),
		remote:       make(map[string]bool, len(remoteRows)),
		remoteFiles:  make(map[string]bool, len(remoteRows)),
		localFiles:   make(map[string]bool, len(localRows)),
		localFolders: make(map[string]bool, len(localRows)),
	}
	for i := range remoteRows {
		remoteByID[remoteRows[i].ItemID] = &remoteRows[i]
		occupancy.remote[remoteRows[i].Path] = true
		if remoteRows[i].ItemType != syncdomain.ItemTypeFolder {
			occupancy.remoteFiles[remoteRows[i].Path] = true
		}
	}
	for i := range localRows {
		occupancy.local[localRows[i].Path] = true
		if localRows[i].ItemType == syncdomain.ItemTypeFile {
			occupancy.localFiles[localRows[i].Path] = true
		}
		if localRows[i].ItemType == syncdomain.ItemTypeFolder {
			occupancy.localFolders[localRows[i].Path] = true
		}
	}

	return remoteByID, occupancy
}

func moveNodeTouchesUnavailableTruth(node *moveNode, views map[string]*syncdomain.PathView) bool {
	for coord := range moveCoordCount {
		if p := node.paths[coord]; p != "" && views[p] != nil && views[p].TruthStatus.SuppressesStructuralActions() {
			return true
		}
	}

	return false
}

// composedDisplacement decides whether the entry at the baseline path of a
// synced file may give way to another item moved onto that path. The file's
// own local copy is replaced when it is provably the synced version and
// renamed to a conflict copy when it was edited, both only once OneDrive no
// longer has the item. A new file that took the path (the entry there is not
// the baseline item: the node has no local position, or the synced copy moved
// elsewhere here) is renamed to a conflict copy too, whatever OneDrive holds:
// it is kept and uploaded later as a new file, and the move still lands, so
// the moved item is neither downloaded beside its old copy nor uploaded
// again. Never otherwise: a folder at either end, unknown content, or the
// item's own copy while it still exists online somewhere. When the synced
// copy moved elsewhere here, the displacement is the new entry's only: the
// node's own copy, at its new path, never gives way (localDisplacementAt).
func composedDisplacement(
	node *moveNode, entry *syncdomain.BaselineEntry, view *syncdomain.PathView, remoteByID map[string]*syncdomain.RemoteStateRow,
) moveDisplacement {
	if entry.ItemType != syncdomain.ItemTypeFile || view.Local == nil {
		return moveDisplaceNever
	}
	if movedAwayHere(node) {
		// The synced copy left the path here and a new file took it: that
		// file is not the item, whatever OneDrive holds, so it is kept as a
		// conflict copy. Waiting for it to leave left two moves waiting on
		// each other's destinations for good (chaos seeds 162 and 385).
		if view.Local.ItemType == syncdomain.ItemTypeFile {
			return moveDisplaceConflictCopy
		}
		return moveDisplaceNever
	}
	if _, stillOnline := remoteByID[entry.ItemID]; stillOnline {
		return moveDisplaceNever
	}
	if !node.present(moveCoordLocal) {
		if view.Local.ItemType == syncdomain.ItemTypeFile {
			return moveDisplaceConflictCopy
		}
		return moveDisplaceNever
	}
	if view.Local.Hash == "" || entry.LocalHash == "" {
		return moveDisplaceNever
	}
	if view.Local.Hash != entry.LocalHash {
		return moveDisplaceConflictCopy
	}

	return moveDisplaceReplace
}

func composedLocalPosition(cmp *DecidedComparison, view *syncdomain.PathView) string {
	if cmp.ComparisonKind == ComparisonLocalMoveSource && cmp.LocalMoveTarget != "" {
		return cmp.LocalMoveTarget
	}
	if view.Local != nil && localEntryIsBaselineItem(view.Local, view.Baseline) {
		return cmp.Path
	}

	return ""
}

// writtenWhereOneDriveMovedIt finds a synced file OneDrive moved that is
// already written here: a crash lost the store's record of the pass that
// wrote it, so the baseline still names the item where it was. It follows the
// items OneDrive moved, each onto the path the next one had, until the way
// closes (a swap, or a longer rotation) or ends at a path no synced item had.
// Every path on it must hold a file with the content of the item OneDrive has
// there now: one still holding its old content is a copy the moves have to
// carry. Content alone decides where such an item is here:
//
//   - When a ring gave a path the content its old item had, that item read as
//     unmoved and its move waited for its destination, which a file no item
//     claims held for good, so the baseline stayed wrong while every pass
//     reported no changes (model test seed 350007).
//   - What the user has of the old file, renamed or a hard link of it, has the
//     item's identity and read as the item's own move, so the user's file was
//     given up for OneDrive's. It is a new file of theirs.
//
// No item on the way whose path was taken may have moved here, since its copy
// is at the path SQLite paired it with.
func writtenWhereOneDriveMovedIt(
	entry *syncdomain.BaselineEntry, remoteByID map[string]*syncdomain.RemoteStateRow,
	cmpByPath map[string]*DecidedComparison, views map[string]*syncdomain.PathView,
) (string, bool) {
	moved, online := remoteByID[entry.ItemID]
	if !online || moved.Path == entry.Path {
		return "", false
	}
	for at, seen := moved.Path, map[string]bool{}; !seen[at]; {
		seen[at] = true
		cmp, view := cmpByPath[at], views[at]
		if cmp == nil || view == nil || !holdsWhatOneDriveHas(view) {
			return "", false
		}
		if at == entry.Path || view.Baseline == nil {
			return moved.Path, cmp.ComparisonKind != ComparisonLocalMoveSource
		}
		if cmp.ComparisonKind == ComparisonLocalMoveSource {
			return "", false
		}
		next, online := remoteByID[view.Baseline.ItemID]
		if !online {
			return "", false
		}
		at = next.Path
	}

	return "", false
}

// holdsWhatOneDriveHas reports whether both sides hold a file at the path of
// view with one known content.
func holdsWhatOneDriveHas(view *syncdomain.PathView) bool {
	return view.Local != nil && view.Remote != nil &&
		view.Local.ItemType == syncdomain.ItemTypeFile && view.Remote.ItemType == syncdomain.ItemTypeFile &&
		view.Local.Hash != "" && view.Local.Hash == view.Remote.Hash
}

// localEntryIsBaselineItem applies the source check a local move's freshness
// and executor make (LocalRowIsBaselineItem) to a planner view, so
// composition never plans a move of an entry they would refuse: a file
// replaced at the path by a different one (new identity, other content) is a
// new local entry, and its move was superseded on every pass.
func localEntryIsBaselineItem(local *syncdomain.LocalState, baseline *syncdomain.BaselineEntry) bool {
	return syncdomain.LocalRowIsBaselineItem(&syncdomain.LocalStateRow{
		ItemType:         local.ItemType,
		Hash:             local.Hash,
		Size:             local.Size,
		LocalDevice:      local.LocalDevice,
		LocalInode:       local.LocalInode,
		LocalBirthTime:   local.LocalBirthTime,
		LocalHasIdentity: local.LocalHasIdentity,
	}, baseline)
}

func composedRemotePosition(
	cmp *DecidedComparison,
	entry *syncdomain.BaselineEntry,
	remoteByID map[string]*syncdomain.RemoteStateRow,
	cmpByPath map[string]*DecidedComparison,
	localPosition string,
) string {
	row, ok := remoteByID[entry.ItemID]
	if !ok || row.ItemType != entry.ItemType {
		return ""
	}
	if row.Path == cmp.Path || row.Path == cmp.RemoteMoveTarget {
		return row.Path
	}
	at := cmpByPath[row.Path]
	if at == nil {
		return ""
	}
	switch {
	case at.ComparisonKind == ComparisonRemoteMoveShadowed:
		return row.Path
	// The move OneDrive made is shadowed by this item's local move, and a
	// new local file took its destination here (z moved into p here and to
	// g on OneDrive, a new g made here): the path is a create conflict, but
	// the item ID proves the item sits there, so the moves compose and the
	// new file is kept as a conflict copy (localDisplacementAt). Without it
	// the item was downloaded at the path beside its moved copy here. Only
	// a file meeting a new file: two folders at one path merge as a create
	// conflict of folders, and a folder composed so would undo that merge.
	// Only a shadowed move: one OneDrive made alone, SQLite reconciles as a
	// delete here at the item's path and a create conflict at the new one,
	// which no composed move takes back.
	case at.RemoteMoveShadowed && !at.BaselineType.Present() &&
		entry.ItemType == syncdomain.ItemTypeFile && at.LocalType == syncdomain.SideFile:
		return row.Path
	case sitsAtAnotherSyncedItemsPath(at, entry):
		return row.Path
	case row.Path == localPosition && heldHereWhereOneDriveHasIt(at, entry):
		return row.Path
	case unpairedRemoteMoveOf(cmp, at, entry, remoteByID, cmpByPath):
		return row.Path
	default:
		return ""
	}
}

// heldHereWhereOneDriveHasIt reports whether at, the comparison row of the
// path where OneDrive holds the item of entry and this computer holds it
// too, places the item there: SQLite paired the local move onto the path,
// or the local position was found there by the item's identity
// (editedWhereOneDriveMovedIt).
func heldHereWhereOneDriveHasIt(at *DecidedComparison, entry *syncdomain.BaselineEntry) bool {
	return at.ComparisonKind == ComparisonLocalMoveDest ||
		(at.RemoteItemID == entry.ItemID && !at.BaselineType.Present())
}

// sitsAtAnotherSyncedItemsPath reports whether OneDrive holds the item of
// entry at the path of the comparison row at, a path that is another synced
// item's: the item ID proves this item now sits there. It does when
// OneDrive moved the path's own item away (a swap or a chain), which is
// composed too; without that a local rename of an item OneDrive swapped had
// no remote position and was copied, not moved. It does when the path's own
// item is gone here (deleted here, or moved away from a swap with this one)
// and no entry here holds the path; without that the item was downloaded at
// the path and its renamed copy here uploaded as a new file, one content at
// two paths, or, where OneDrive still held the path's own item elsewhere,
// the download waited as a removal of that item's content and sync never
// converged (chaos seed 55).
func sitsAtAnotherSyncedItemsPath(at *DecidedComparison, entry *syncdomain.BaselineEntry) bool {
	if at.RemoteItemID != entry.ItemID {
		return false
	}

	return at.ComparisonKind == ComparisonRemoteMoveSource ||
		(at.BaselineType.Present() && !at.LocalType.Present())
}

// movedOntoAPathItsItemLeftOnOneDrive reports whether OneDrive holds the
// item of entry at the path of the comparison row at, a path another synced
// item had that OneDrive moved elsewhere, which SQLite did not pair: x moved
// to q and p/f onto x on OneDrive, while here p was renamed q, so the two q
// folders merged as one created on both sides and x's move was never read
// as one. The item ID proves the item sits there, so its moves compose.
func movedOntoAPathItsItemLeftOnOneDrive(
	at *DecidedComparison, entry *syncdomain.BaselineEntry, remoteByID map[string]*syncdomain.RemoteStateRow,
) bool {
	if at.RemoteItemID != entry.ItemID || !at.BaselineType.Present() || at.BaselineItemID == entry.ItemID {
		return false
	}
	moved, online := remoteByID[at.BaselineItemID]

	return online && moved.Path != at.Path
}

// unpairedRemoteMoveOf reports OneDrive's move of entry onto the path whose
// comparison row is at, which SQLite did not pair with the entry's own row
// (cmp), while the item ID proves the item sits there:
//   - the path is another synced item's, which OneDrive deleted (a
//     replacing move), while this item also moved here, so its own
//     row is a local move and names no remote target: p renamed q here,
//     while OneDrive deleted x and moved p/f onto it, and x still stands
//     here (sitsAtAnotherSyncedItemsPath answers the path freed here);
//   - the item left its path on both sides and SQLite paired neither move
//     (movedOntoAnotherItemsPath): OneDrive's destination reads as a new
//     file;
//   - the path is another synced item's, which OneDrive moved elsewhere
//     without SQLite pairing that move (movedOntoAPathItsItemLeftOnOneDrive);
//   - the folder here is another one than the synced one, which SQLite pairs
//     by identity (madeAgainWhereOneDriveKeptIt).
//
// Without it the item had no remote position and was downloaded at
// OneDrive's path while its copy here went back up as a new file.
func unpairedRemoteMoveOf(
	cmp, at *DecidedComparison, entry *syncdomain.BaselineEntry,
	remoteByID map[string]*syncdomain.RemoteStateRow, cmpByPath map[string]*DecidedComparison,
) bool {
	if at.RemoteItemID != entry.ItemID {
		return false
	}
	if at.BaselineType.Present() && remoteByID[at.BaselineItemID] == nil {
		return true
	}
	if movedOntoAPathItsItemLeftOnOneDrive(at, entry, remoteByID) || madeAgainWhereOneDriveKeptIt(cmp, entry, remoteByID, cmpByPath) {
		return true
	}

	return at.ComparisonKind == ComparisonRemoteOnlyCreate && !cmp.LocalType.Present() && !cmp.RemoteType.Present()
}

// remoteToLocalFolderPrefixes maps each composed folder's remote path to where
// the same folder sits locally now, deepest first. Remote-origin local writes
// carry remote paths; rebased through this map they address the local tree as
// it is, and moves wait for writes under their source (buildDependencies). A
// merged folder is the one made here at its place on OneDrive: its old copy is
// deleted by the same plan, so nothing is written there.
func remoteToLocalFolderPrefixes(nodes []moveNode, merges []composedMerge) []graphFolderMoveBoundary {
	mergedInto := make(map[string]string, len(merges))
	for i := range merges {
		mergedInto[merges[i].key] = merges[i].newPath
	}
	var prefixes []graphFolderMoveBoundary
	for i := range nodes {
		n := &nodes[i]
		if n.itemType != syncdomain.ItemTypeFolder || !n.present(moveCoordLocal) || !n.present(moveCoordRemote) {
			continue
		}
		if n.paths[moveCoordLocal] == n.paths[moveCoordRemote] {
			continue
		}
		here, merged := mergedInto[n.key]
		if !merged {
			here = n.paths[moveCoordLocal]
		}
		prefixes = append(prefixes, graphFolderMoveBoundary{
			oldPrefix: n.paths[moveCoordRemote] + "/",
			newPrefix: here + "/",
		})
	}
	sort.Slice(prefixes, func(i, j int) bool {
		return len(prefixes[i].oldPrefix) > len(prefixes[j].oldPrefix)
	})

	return prefixes
}
