package syncobserve

import (
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// twin is one of several entries of a folder whose names have one stored form, and so one
// stored path (R-2.13.1).
type twin struct {
	disk string
	info fs.FileInfo
}

// withoutTwins is what the walk goes over of the entries of in: of those with one stored
// path, only the synced item there, and none when nothing says which of them that is. They
// are a local name collision in which neither is chosen (R-2.13.2): the finding blocks the
// path until all but one are gone. When nothing says which is the synced item, the path's row
// keeps the synced state's facts, but for which file or folder that is. A folder the walk does
// not go into makes the finding a read boundary, as does a synced folder that none of them is:
// what is missing below the path or elsewhere may be in there, and unknown is not absent.
//
// It is asked before the walk goes into any of them, so nothing of a twin is ever recorded
// but its name, which OneDrive takes for that of a variant beside it. What the rules
// for names leave out or a shared folder is, is no twin, and neither is what cannot be read:
// the walk says what it says of each.
func (o *LocalObserver) withoutTwins(scan *fullScan, in *walkedFolder, entries []fs.DirEntry) []fs.DirEntry {
	if !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return namekey.Stored(e.Name()) != e.Name() }) {
		return entries // two names with one stored form are not both that form
	}
	byStored := make(map[string][]string, len(entries))
	for _, entry := range entries {
		stored := namekey.Stored(entry.Name())
		byStored[stored] = append(byStored[stored], entry.Name())
	}
	maps.DeleteFunc(byStored, func(_ string, names []string) bool { return len(names) == 1 })

	left := map[string]bool{}
	for _, stored := range slices.Sorted(maps.Keys(byStored)) {
		dbRelPath := joinObservedPath(in.dbRelPath, stored)
		twins := o.twinsAmong(scan, in, byStored[stored], dbRelPath)
		if len(twins) < 2 {
			continue
		}
		was := in.syncedAt(dbRelPath)
		synced := syncedTwin(twins, was)
		hides := synced < 0 && was != nil && was.ItemType == syncdomain.ItemTypeFolder
		if hides {
			scan.doNotRead(dbRelPath, syncdomain.IssueCaseCollision, synctree.FileIdentity{})
		}
		for i, t := range twins {
			scan.names.Add(dbRelPath, t.disk)
			if i != synced {
				if t.info.IsDir() {
					is, _ := synctree.IdentityFromFileInfo(t.info)
					scan.doNotRead(dbRelPath, syncdomain.IssueCaseCollision, is)
					hides = true
				}
				left[t.disk] = true
				scan.leaveOut(dbRelPath, t.info)
			}
		}
		scan.markPresent(dbRelPath)
		if was != nil && synced < 0 {
			row := syncedLocalStateRow(was)
			row.LocalHasIdentity = false
			scan.setRow(&row)
		}
		scan.skipped = append(scan.skipped, syncdomain.SkippedItem{
			Path:               dbRelPath,
			Reason:             syncdomain.IssueCaseCollision,
			Detail:             sameUnicodeFormCollisionDetail,
			BlocksReadBoundary: hides,
		})
		o.logSkip("entries have one name in several Unicode forms", dbRelPath,
			slog.Int("entries", len(twins)), slog.Bool("synced_item_is_known", synced >= 0))
	}

	return slices.DeleteFunc(slices.Clone(entries), func(e fs.DirEntry) bool { return left[e.Name()] })
}

// twinsAmong are those of the entries of in with the names that are files or folders and
// that the rules for names let in, a followed link as what it leads to.
func (o *LocalObserver) twinsAmong(scan *fullScan, in *walkedFolder, names []string, dbRelPath string) (twins []twin) {
	for _, name := range names {
		fsPath := filepath.Join(in.fsPath, name)
		info, isLink, err := in.folder.Entry(name, o.followsSymlinks())
		if r := scan.readings.at[fsPath]; r != nil && r.err == nil {
			info = r.info // as walkEntry takes it
		}
		if err != nil || !info.Mode().IsRegular() && !info.IsDir() {
			continue
		}
		if o.admitName(fsPath, dbRelPath, isLink, observedKindFromInfo(info), knownInfo(info)).verdict == entryAdmitted {
			twins = append(twins, twin{disk: name, info: info})
		}
	}

	return twins
}

// syncedTwin is the index of the twin that is the synced item was, -1 when nothing says which
// one is: the inode the synced state recorded, or the only folder where a folder is synced.
func syncedTwin(twins []twin, was *syncdomain.SyncedEntry) int {
	if was == nil {
		return -1
	}
	isFolder := was.ItemType == syncdomain.ItemTypeFolder
	synced, folders := -1, 0
	for i, t := range twins {
		if t.info.IsDir() != isFolder {
			continue
		}
		if sameSyncedIdentity(t.info, was) {
			return i
		}
		if isFolder {
			synced = i
			folders++
		}
	}
	if folders != 1 {
		return -1
	}

	return synced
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

// syncedLocalStateRow is the local row the last sync recorded for an item.
func syncedLocalStateRow(base *syncdomain.SyncedEntry) syncdomain.LocalStateRow {
	return syncdomain.LocalStateRow{
		Path:             base.Path,
		ItemType:         base.ItemType,
		Hash:             base.LocalHash,
		Size:             base.LocalSize,
		Mtime:            base.LocalMtime,
		Ctime:            base.LocalCtime,
		LocalDevice:      base.LocalDevice,
		LocalInode:       base.LocalInode,
		LocalBirthTime:   base.LocalBirthTime,
		LocalHasIdentity: base.LocalHasIdentity,
		LocalMountTop:    base.LocalMountTop,
		LocalLink:        base.LocalLink,
	}
}
