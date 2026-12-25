package syncobserve

import (
	"io/fs"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// LocalObservation is one unit of local observation the watch runtime applies
// to local truth. Local observers build it from re-observed filesystem facts;
// the watch loop owns its durable application and dirty scheduling. Its kind
// says which of three it is, and the runtime's apply switches over every kind
// (the exhaustive linter holds it to that).
type LocalObservation struct {
	Kind localObservationKind

	// Rows are the patch's upserts, or every row of the snapshot's scan.
	Rows []syncdomain.LocalStateRow
	// DeletedPrefixes are the patch's deletes. Every local delete removes the
	// path's whole subtree (a path is its own prefix), so there is no
	// separate list of exact deletes.
	DeletedPrefixes []string
	// Dirty asks the patch's apply to mark the runtime dirty.
	Dirty bool

	// Findings, CrossedMounts and SharedFolders are the snapshot's scan findings
	// (the whole set, the empty one included), the mount points it crossed and
	// where it saw the shared folders' folders.
	Findings      []syncdomain.SkippedItem
	CrossedMounts []string
	SharedFolders []syncshortcut.FolderSighting

	// RecoveryReason is why local truth is suspect.
	RecoveryReason string
}

// localObservationKind says what a LocalObservation carries.
type localObservationKind int

const (
	// LocalPatch writes rows and removes paths and subtrees of local truth.
	LocalPatch localObservationKind = iota
	// LocalSnapshot is every row of one full scan with that scan's findings
	// and crossed mounts: the three commit together, in one transaction.
	LocalSnapshot
	// LocalTruthSuspect states that local truth may have missed a change.
	LocalTruthSuspect
)

func (k localObservationKind) String() string {
	switch k {
	case LocalPatch:
		return "patch"
	case LocalSnapshot:
		return "snapshot"
	case LocalTruthSuspect:
		return "suspect"
	default:
		return unknownLocalObservationKind
	}
}

// unknownLocalObservationKind names a kind outside the constants above.
const unknownLocalObservationKind = "unknown"

// observedRow is the local row of an entry as info describes it, without a
// hash. A folder's change time is left out: it changes with every entry the
// folder gains or loses and says nothing of the folder itself.
func observedRow(dbRelPath string, itemType syncdomain.ItemType, info fs.FileInfo) syncdomain.LocalStateRow {
	row := syncdomain.LocalStateRow{
		Path:     dbRelPath,
		ItemType: itemType,
		Size:     info.Size(),
		Mtime:    info.ModTime().UnixNano(),
	}
	row.RecordIdentity(info)
	if itemType == syncdomain.ItemTypeFile {
		row.Ctime = syncdomain.FileChangeTime(info)
	}

	return row
}
