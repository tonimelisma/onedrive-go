package syncobserve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// seenFolder is where a shared folder's folder was met.
type seenFolder struct {
	syncshortcut.FolderSighting

	behindLink bool
}

// isBetterThan reports whether s says more than had of where the folder is. One path is
// its own, and those behind a followed link only lead to it: the client puts nothing
// there and the shortcut cannot follow. Of two alike, as a second mount of a folder
// makes them, it is at the one it was last seen at.
func (s *seenFolder) isBetterThan(had *seenFolder) bool {
	if s.behindLink != had.behindLink {
		return had.behindLink
	}

	return s.Path == s.Was
}

// sawSharedFolder notes where the walk met a shared folder's own folder and
// sets it aside.
func (o *LocalObserver) sawSharedFolder(scan *fullScan, at *walkedFolder, seen *admission) {
	dbRelPath := at.dbRelPath
	o.observeSetAside(scan, at)
	o.reportLeftOut(dbRelPath, seen, nil)
	root := &seen.shared.Root
	if root.BindingID == "" || !seen.shared.Proven {
		scan.sharedFoldersAt = append(scan.sharedFoldersAt, dbRelPath)
	}
	if !seen.shared.Proven {
		return
	}
	found := seenFolder{behindLink: at.folder.IsBehindLink(), FolderSighting: syncshortcut.FolderSighting{
		ID: root.ID(), Was: root.LocalPath,
		Folder: syncshortcut.FolderThere, Path: dbRelPath, Identity: seen.shared.Identity,
	}}
	if had, known := scan.sharedFoldersSeen[root.ID()]; known && !found.isBetterThan(&had) {
		return
	}
	if scan.sharedFoldersSeen == nil {
		scan.sharedFoldersSeen = make(map[string]seenFolder)
	}
	scan.sharedFoldersSeen[root.ID()] = found
}

// sharedFolderSightings is what the scan says of each shared folder's folder.
// The walk goes only where sync looks and takes its time, so one it did not
// meet is looked for once more, everywhere.
func (o *LocalObserver) sharedFolderSightings(ctx context.Context, scan *fullScan) ([]syncshortcut.FolderSighting, error) {
	var sightings []syncshortcut.FolderSighting
	look := folderLook{o: o, scan: scan, readings: newTreeReadings(o.disk)}
	for i := range scan.sharedFolders {
		root := &scan.sharedFolders[i]
		// One without a binding is another drive's engine's to follow.
		if root.Identity == nil || root.BindingID == "" {
			continue
		}
		if seen, ok := scan.sharedFoldersSeen[root.ID()]; ok {
			sightings = append(sightings, seen.FolderSighting)
			continue
		}
		look.roots = append(look.roots, *root)
	}
	if len(look.roots) == 0 {
		return sightings, nil
	}
	if err := look.everywhere(ctx); err != nil {
		return nil, err
	}
	for i := range look.answers {
		seen := &look.answers[i]
		o.logger.Debug("looked everywhere for a shared folder's folder the scan did not meet",
			slog.String("shared_folder", seen.ID), slog.String("last_path", seen.Was),
			slog.Int("folders", len(look.readings.at)), slog.Int("rounds", look.readings.rounds),
			slog.Bool("gone", seen.Folder == syncshortcut.FolderGone),
			slog.String("path", seen.Path), slog.Int("unsure", int(seen.Unsure)),
			slog.Bool("disk_changed", seen.DiskChanged), slog.String("disk_came", look.diskCame))
	}

	return append(sightings, look.answers...), nil
}

// folderLook is one look through every folder of the sync folder, those sync
// leaves out too, for the shared folders' folders roots. One is gone only when
// nothing the look left out could hold it, and when there was a moment at which it was
// in none of the folders (treeReadings.prove).
type folderLook struct {
	o     *LocalObserver
	scan  *fullScan
	roots []syncshortcut.ProtectedRoot
	// places are what the look met at the paths of roots and of the folders above them, nil
	// where it met nothing.
	places map[namekey.PathKey]*metAtPlace
	// missing is what was found of each of roots, by record ID.
	missing map[string]*seenFolder
	// unread is the first folder it could not look into.
	unread string
	// diskCame is the first folder with a disk on it that was not there when the folder was
	// synced: what was moved into that folder meanwhile is out of sight.
	diskCame string
	// readings are the folders as this look read them.
	readings *treeReadings
	// answers are what the look says of each of roots, by what it met the last time it went
	// through the folders.
	answers []syncshortcut.FolderSighting
}

// metAtPlace is what the look met at one path: a folder or, as an end, what has nothing below it.
type metAtPlace struct {
	path  string
	isEnd bool
	// isAnother is whether it is a shared folder's folder, which was moved there.
	isAnother bool
	// top is the folder when it is the top of a mount, and else zero.
	top synctree.FileIdentity
}

func (l *folderLook) everywhere(ctx context.Context) error {
	isGone := func(answer syncshortcut.FolderSighting) bool { return answer.Folder == syncshortcut.FolderGone }
	settled, err := l.readings.prove(ctx, func() error {
		l.places = map[namekey.PathKey]*metAtPlace{}
		for i := range l.roots {
			for at := l.roots[i].LocalPath; at != "."; at = path.Dir(at) {
				l.places[namekey.OfPath(at)] = nil
			}
		}
		l.missing, l.unread, l.diskCame, l.answers = map[string]*seenFolder{}, "", "", nil
		if err := l.into(ctx, &walkedFolder{fsPath: l.scan.root, dbRelPath: ".", folder: l.scan.folder}, false); err != nil {
			return err
		}
		for i := range l.roots {
			l.answers = append(l.answers, l.answer(&l.roots[i]))
		}

		return nil
	}, func() bool { return !slices.ContainsFunc(l.answers, isGone) })
	for i := range l.answers {
		if !settled && isGone(l.answers[i]) {
			l.answers[i].Folder, l.answers[i].Unsure = syncshortcut.FolderUnknown, syncshortcut.FolderKeptMoving
		}
	}

	return err
}

// into looks through the folder in. leftOut is whether every sync leaves out what is in it.
func (l *folderLook) into(ctx context.Context, in *walkedFolder, leftOut bool) error {
	if ctx.Err() != nil {
		return fmt.Errorf("syncobserve: look for a shared folder's folder: %w", ctx.Err())
	}
	entries, err := l.readings.read(in)
	if err != nil {
		l.couldNotRead(in.dbRelPath, err)
		return nil
	}
	for _, entry := range entries {
		isLink := entry.Type()&fs.ModeSymlink != 0
		at := walkedFolder{
			fsPath: filepath.Join(in.fsPath, entry.Name()), dbRelPath: joinObservedPath(in.dbRelPath, namekey.Stored(entry.Name())),
			folder: in.folder,
		}
		if !entry.IsDir() && (!isLink || !l.o.followsSymlinks()) {
			l.place(&metAtPlace{path: at.dbRelPath, isEnd: true})
			continue
		}
		info, err := l.met(&at, entry, isLink)
		if isLink && err != nil || err == nil && !info.IsDir() {
			l.place(&metAtPlace{path: at.dbRelPath, isEnd: true})
		}
		if err != nil {
			l.couldNotRead(at.dbRelPath, err)
			continue
		}
		if !info.IsDir() {
			continue
		}
		if err := l.folder(ctx, &at, info, isLink, leftOut); err != nil {
			return err
		}
	}

	return nil
}

// met describes entry, which the look met at at, a followed link as what it leads to. It is as it
// was read, with the folder it is in or by itself: by now it can be elsewhere.
func (l *folderLook) met(at *walkedFolder, entry fs.DirEntry, isLink bool) (info fs.FileInfo, err error) {
	if r := l.readings.at[at.fsPath]; r != nil && r.err == nil {
		return r.info, nil
	}
	if isLink {
		info, _, err = at.folder.Entry(entry.Name(), true)
	} else {
		info, err = entry.Info()
	}

	return info, err //nolint:wrapcheck // couldNotRead says what for
}

// folder looks at the folder the look met at at, and then into it.
func (l *folderLook) folder(ctx context.Context, at *walkedFolder, info fs.FileInfo, isLink, leftOut bool) error {
	named := l.o.admitName(at.fsPath, at.dbRelPath, isLink, syncdomain.ObservedKindDir, knownInfo(info))
	if found, ok := syncshortcut.ProtectedRootOfDirectory(at.dbRelPath, at.fsPath, info, l.roots); ok && !isLink {
		l.found(&found, at.dbRelPath, leftOut, at.folder.IsBehindLink())
	}
	isTop := l.o.isMountTop(info, at.fsPath)
	met := &metAtPlace{path: at.dbRelPath}
	if isTop {
		met.top, _ = synctree.IdentityFromFileInfo(info)
		met.top.MountTop = true
	}
	other, isShared := syncshortcut.ProtectedRootOfDirectory(at.dbRelPath, at.fsPath, info, l.scan.sharedFolders)
	met.isAnother = isShared && other.Proven && !isLink
	l.place(met)
	if !l.o.entersMount(at.dbRelPath, isTop) {
		l.unread = cmp.Or(l.unread, at.dbRelPath)
		return nil
	}

	// What is in another shared folder's folder is where that one is, which is known.
	leftOut = leftOut || named.verdict != entryIsProtectedRoot && !l.o.entersFolder(at.dbRelPath, &named)
	if isTop {
		if err := l.noteDisk(ctx, at.dbRelPath, info); err != nil {
			return err
		}
	}

	folder, enters, err := l.o.enterFolder(at.folder, filepath.Base(at.fsPath), at.dbRelPath, isLink)
	if err != nil || !enters {
		l.couldNotRead(at.dbRelPath, err)
		return nil
	}
	at.folder = folder

	return l.into(ctx, at, leftOut)
}

// noteDisk notes that a disk is mounted at dbRelPath, info being its top, unless it was
// there when that was synced.
func (l *folderLook) noteDisk(ctx context.Context, dbRelPath string, info fs.FileInfo) error {
	synced, err := l.o.synced.SyncedAt(ctx, dbRelPath)
	if err != nil {
		return fmt.Errorf("syncobserve: read what was synced at a disk's folder: %w", err)
	}
	was := synctree.FileIdentity{}
	if synced != nil {
		was, _ = synced.FileIdentity()
	}
	now, _ := synctree.IdentityFromFileInfo(info)
	now.MountTop = true
	if was.MayHide(now) {
		l.diskCame = cmp.Or(l.diskCame, dbRelPath)
	}

	return nil
}

// found notes that a shared folder's folder, or what may be it, is at dbRelPath.
func (l *folderLook) found(found *syncshortcut.FoundRoot, dbRelPath string, leftOut, behindLink bool) {
	seen := &seenFolder{
		behindLink: behindLink, FolderSighting: syncshortcut.FolderSighting{Path: dbRelPath, Was: found.Root.LocalPath},
	}
	switch {
	case !found.Proven:
		seen.Unsure = syncshortcut.FolderMaybeAt
	case leftOut && dbRelPath != found.Root.LocalPath:
		seen.Unsure = syncshortcut.FolderOutOfReach
	default:
		seen.Folder, seen.Identity = syncshortcut.FolderThere, found.Identity
	}
	had := l.missing[found.Root.ID()]
	if had == nil || seen.Folder == syncshortcut.FolderThere && (had.Folder != syncshortcut.FolderThere || seen.isBetterThan(had)) {
		l.missing[found.Root.ID()] = seen
	}
}

func (l *folderLook) couldNotRead(dbRelPath string, err error) {
	// A folder that vanished changed the one it was in.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		l.o.logSkip("could not look for a shared folder's folder", dbRelPath, slog.Any("error", err))
		l.unread = cmp.Or(l.unread, dbRelPath)
	}
}

// answer is what the look says of root, by what it met and with no look at the disk.
func (l *folderLook) answer(root *syncshortcut.ProtectedRoot) syncshortcut.FolderSighting {
	answer := syncshortcut.FolderSighting{Folder: syncshortcut.FolderUnknown, DiskChanged: l.diskCame != "" || l.lostItsDisk(root)}
	if found := l.missing[root.ID()]; found != nil {
		answer = found.FolderSighting
	} else if at := l.standingAt(root.LocalPath); at != "" {
		answer.Path, answer.Unsure = at, syncshortcut.FolderReplaced
	} else if answer.DiskChanged {
		answer.Path, answer.Unsure = root.LocalPath, syncshortcut.FolderOutOfSight
	} else if l.unread != "" {
		answer.Path, answer.Unsure = l.unread, syncshortcut.FolderPathUnread
	} else {
		answer.Folder = syncshortcut.FolderGone
	}
	answer.ID, answer.Was = root.ID(), root.LocalPath

	return answer
}

// lostItsDisk reports whether the look met another disk where the folder of root was, or none:
// the rule for the folders of the drive's own, asked of the disk it was on.
func (l *folderLook) lostItsDisk(root *syncshortcut.ProtectedRoot) bool {
	for at := root.LocalPath; at != "."; at = path.Dir(at) {
		if met := l.places[namekey.OfPath(at)]; met != nil && met.top.MountTop {
			return root.Identity.Mount.MayHide(met.top)
		}
	}

	return root.Identity.Mount.MayHide(synctree.FileIdentity{})
}

// place notes what the look met when its path is one of places. Of two names here that are one on
// OneDrive either stands there.
func (l *folderLook) place(met *metAtPlace) {
	key := namekey.OfPath(met.path)
	if had, isPlace := l.places[key]; isPlace && (had == nil || had.isAnother) {
		l.places[key] = met
	}
}

// standingAt is the path of what stands where a folder at dbRelPath would be,
// empty when nothing does: an entry there, or one above it that is no folder of
// the sync folder's. Another shared folder's folder was moved there and is no
// replacement.
func (l *folderLook) standingAt(dbRelPath string) string {
	stands := ""
	for at := dbRelPath; at != "."; at = path.Dir(at) {
		met := l.places[namekey.OfPath(at)]
		switch {
		case met != nil && met.isAnother:
			stands = ""
		case met != nil && (met.isEnd || at == dbRelPath):
			stands = met.path
		}
	}

	return stands
}
