package syncdomain

import (
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// SkippedItem records a local filesystem entry that was rejected at
// observation time. The scanner collects these alongside events so the
// engine can persist them as durable observation issues.
type SkippedItem struct {
	Path               string    // NFC-normalized, relative to sync root
	Reason             IssueType // the observation issue type it is stored under
	Detail             string    // human-readable explanation
	WaitsFor           string    // what a change is and waits for, of one that waits for another item
	BlocksReadBoundary bool      // nothing is known of what is synced below the path
}

// SyncedEntry is what both sides last agreed on for one item, by its path. Of an item that only
// this computer has (SyncStore.OnlyHere) it says where that was here, and has no ItemID.
type SyncedEntry struct {
	Path           string
	Item           int64 // the number that the store has for the item
	DriveID        driveid.ID
	ItemID         string
	ItemType       ItemType
	LocalHash      string // per-side: handles SharePoint enrichment natively
	RemoteHash     string // for normal files, LocalHash == RemoteHash
	LocalSize      int64
	LocalSizeKnown bool
	LocalMtime     int64 // local mtime at sync time (Unix nanoseconds)
	// LocalCtime is the local inode change time at sync time (Unix
	// nanoseconds); zero means unknown. The hash fast path requires it
	// unchanged, because an in-place edit can restore the old mtime but
	// never the old ctime (R-2.2.4).
	LocalCtime       int64
	LocalDevice      uint64
	LocalInode       uint64
	LocalBirthTime   int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity bool
	LocalMountTop    bool // synctree.FileIdentity.MountTop
	LocalLink        synctree.Link
	// LocalAway is where the item was last seen, when it cannot go up from there.
	LocalAway Sighting
}

// Sighting is where a scan saw an entry, empty when it saw none. The path is only right as long as no
// folder in it has moved: In are these folders, from the one that the entry is in up to the topmost,
// by which a later scan finds the place again. One that the disk has no number for is a zero.
// Is says which entry it was, a zero when the disk does not.
type Sighting struct {
	Path string                  `json:"path"`
	In   []synctree.FileIdentity `json:"in,omitempty"`
	Is   synctree.FileIdentity   `json:"-"` // the store has it with what is known of the item
}

// StoredPathOf turns a path relative to the sync tree, as spelled on disk
// with the host's separator, into the form sync stores paths in:
// slash-separated, in stored form (namekey.StoredPath, R-2.13.1). It is the
// one place that conversion is written.
func StoredPathOf(rel string) string {
	return namekey.StoredPath(filepath.ToSlash(rel))
}

// PathTruthStatus says which side of a path cannot be known now: Local and
// Remote are the observation issues that hide the side, none when its truth
// is known, so a missing entry stays distinct from an unknown one.
type PathTruthStatus struct {
	Local  []IssueType
	Remote []IssueType
}

// UnreadFolder is a folder here that a scan did not look into, and why: what is missing
// elsewhere can have been moved into it. Is tells which folder it is, zero when nothing does.
type UnreadFolder struct {
	Path   string
	Reason IssueType
	Is     synctree.FileIdentity
}

// AnyDevice is the folder without the number of its disk, which can be another after each start of
// the computer.
func (f UnreadFolder) AnyDevice() UnreadFolder {
	f.Is.Device = 0

	return f
}
