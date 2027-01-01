package syncobserve

import (
	"io/fs"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// RacilyCleanWindow is how recent a file's last change may be before a scan
// distrusts what is recorded for it: a write in the same clock tick as the
// recorded hash moves neither size nor time (Git's "racily clean" problem).
const RacilyCleanWindow = time.Second

// modifiedInRacilyCleanWindow reports whether a file was modified, or its
// inode changed, within RacilyCleanWindow before the scan that began at
// scanStartNano (a clock reading), or after it began: either way a recorded
// hash may predate the file's content. The modification time is taken as a
// time, never as its stored integer, so a file dated outside 1678 to 2262 is
// not misread: one from 1601 is long settled, one from 2300 is after the
// scan began, like any file dated in the future. The change time is set by
// the kernel from its own clock, so it lies inside that range and the
// integer subtraction cannot overflow.
func modifiedInRacilyCleanWindow(modTime time.Time, ctime, scanStartNano int64) bool {
	if time.Unix(0, scanStartNano).Sub(modTime) < RacilyCleanWindow {
		return true
	}

	return scanStartNano-ctime < int64(RacilyCleanWindow)
}

// CanReuseSyncedHash reports whether the synced hash of an item is still the
// hash of the file info describes, so that a scan need not read it
// (recordedHashIsGood). A synced row without ctime or identity cannot prove it
// and its file is read; the outcome of that read records both.
func CanReuseSyncedHash(info fs.FileInfo, base *syncdomain.SyncedEntry, scanStartNano int64) bool {
	return base.ItemType == syncdomain.ItemTypeFile && base.LocalSizeKnown && base.LocalHasIdentity &&
		recordedHashIsGood(info, &syncdomain.LocalHashCacheEntry{
			Hash: base.LocalHash, Size: base.LocalSize, Mtime: base.LocalMtime, Ctime: base.LocalCtime,
			Device: base.LocalDevice, Inode: base.LocalInode, BirthTime: base.LocalBirthTime,
		}, scanStartNano)
}

// recordedHashIsGood is the one rule by which a hash recorded earlier, with
// the synced state or by a scan, is trusted instead of reading the file again
// (R-2.2.4, R-2.2.8).
//
// Every fact compared here is a local observation recorded by this host, so
// each compares exactly. Whole-second truncation (R-6.7.15) belongs
// only where a local time meets OneDrive's whole-second wire value; applying
// it here hid sub-second edits.
//
//   - size and the full-precision mtime must still match the record
//   - the inode change time (ctime) must still match: `cp -p`, `touch -r`
//     and `rsync -t --inplace` rewrite bytes and restore the old mtime, but
//     no unprivileged call can restore ctime
//   - the filesystem identity must still match (synctree.SameIdentity): a
//     different file renamed over the recorded one with the same size and
//     mtime is new content the recorded hash says nothing about
//   - files inside the 1-second racily-clean window are never trusted
func recordedHashIsGood(info fs.FileInfo, recorded *syncdomain.LocalHashCacheEntry, scanStartNano int64) bool {
	ctime, hasCtime := synctree.ChangeTimeFromFileInfo(info)
	identity, hasIdentity := synctree.IdentityFromFileInfo(info)
	was := synctree.FileIdentity{Device: recorded.Device, Inode: recorded.Inode, BirthTime: recorded.BirthTime}

	return recorded.Hash != "" &&
		info.Size() == recorded.Size && info.ModTime().UnixNano() == recorded.Mtime &&
		hasCtime && ctime != 0 && ctime == recorded.Ctime &&
		hasIdentity && synctree.SameIdentity(identity, was) &&
		!modifiedInRacilyCleanWindow(info.ModTime(), ctime, scanStartNano)
}

// sameSyncedIdentity reports whether info is the inode the synced state
// recorded. A synced row without identity proves nothing.
func sameSyncedIdentity(info fs.FileInfo, base *syncdomain.SyncedEntry) bool {
	identity, hasIdentity := synctree.IdentityFromFileInfo(info)
	baseIdentity, baseHasIdentity := base.FileIdentity()
	if !hasIdentity || !baseHasIdentity {
		return false
	}

	return synctree.SameIdentity(identity, baseIdentity)
}
