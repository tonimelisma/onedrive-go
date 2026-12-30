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
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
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
	found := seenFolder{behindLink: at.chain.behindLink, FolderSighting: syncshortcut.FolderSighting{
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
	look := folderLook{o: o, scan: scan, missing: map[string]*seenFolder{}}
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
	for i := range look.roots {
		seen := look.answer(&look.roots[i])
		o.logger.Debug("looked everywhere for a shared folder's folder the scan did not meet",
			slog.String("shared_folder", seen.ID), slog.String("last_path", seen.Was),
			slog.Int("folders", len(look.read)), slog.Bool("gone", seen.Folder == syncshortcut.FolderGone),
			slog.String("path", seen.Path), slog.Int("unsure", int(seen.Unsure)),
			slog.Bool("disk_changed", seen.DiskChanged), slog.String("disk_came", look.diskCame))
		sightings = append(sightings, seen)
	}

	return sightings, nil
}

// folderLook is one look through every folder of the sync folder, those sync
// leaves out too, for the shared folders' folders roots. Only when nothing it
// left out, or that changed meanwhile, could hold one is that one gone.
type folderLook struct {
	o     *LocalObserver
	scan  *fullScan
	roots []syncshortcut.ProtectedRoot
	// missing is what was found of each of roots, by record ID.
	missing map[string]*seenFolder
	// unread is the first folder it could not look into.
	unread string
	// diskCame is the first folder with a disk on it that was not there when the folder was
	// synced: what was moved into that folder meanwhile is out of sight.
	diskCame string
	// read is each folder it read, with its change time before that.
	read []lookedFolder
}

type lookedFolder struct {
	fsPath, dbRelPath string
	mtime             time.Time
}

func (l *folderLook) everywhere(ctx context.Context) error {
	return l.into(ctx, l.scan.root, ".", false, l.scan.chain)
}

// into looks through the folder at fsPath. leftOut is whether every sync leaves
// out what is in it.
func (l *folderLook) into(ctx context.Context, fsPath, dbRelPath string, leftOut bool, chain *folderChain) error {
	if ctx.Err() != nil {
		return fmt.Errorf("syncobserve: look for a shared folder's folder: %w", ctx.Err())
	}
	before, err := localpath.Stat(fsPath)
	if err != nil {
		l.couldNotRead(dbRelPath, err)
		return nil
	}
	l.read = append(l.read, lookedFolder{fsPath: fsPath, dbRelPath: dbRelPath, mtime: before.ModTime()})
	entries, err := localpath.ReadDir(fsPath)
	if err != nil {
		l.couldNotRead(dbRelPath, err)
		return nil
	}
	for _, entry := range entries {
		isLink := entry.Type()&fs.ModeSymlink != 0
		if !entry.IsDir() && (!isLink || !l.o.followsSymlinks()) {
			continue
		}
		entryFsPath := filepath.Join(fsPath, entry.Name())
		entryRelPath := joinObservedPath(dbRelPath, namekey.Stored(entry.Name()))
		info, _, err := statObservedPath(entryFsPath)
		if err != nil {
			if isLink && errors.Is(err, os.ErrNotExist) {
				// What it leads to is not there now: a disk that is not mounted.
				l.unread = cmp.Or(l.unread, entryRelPath)
			}
			l.couldNotRead(entryRelPath, err)
			continue
		}
		if !info.IsDir() {
			continue
		}
		if err := l.folder(ctx, entryFsPath, entryRelPath, info, isLink, leftOut, chain); err != nil {
			return err
		}
	}

	return nil
}

// folder looks at the folder the look met at fsPath, and then into it.
func (l *folderLook) folder(
	ctx context.Context, fsPath, dbRelPath string, info fs.FileInfo, isLink, leftOut bool, above *folderChain,
) error {
	named := l.o.admitName(fsPath, dbRelPath, isLink, syncdomain.ObservedKindDir, knownInfo(info))
	if found, ok := syncshortcut.ProtectedRootOfDirectory(dbRelPath, fsPath, info, l.roots); ok && !isLink {
		l.found(&found, dbRelPath, leftOut, above.behindLink)
	}
	isTop := l.o.isMountTop(info, fsPath)
	if !l.o.entersMount(dbRelPath, isTop) {
		l.unread = cmp.Or(l.unread, dbRelPath)
		return nil
	}

	// What is in another shared folder's folder is where that one is, which is known.
	leftOut = leftOut || named.verdict != entryIsProtectedRoot && !l.o.entersFolder(dbRelPath, &named)
	if isTop && !leftOut {
		if err := l.noteDisk(ctx, dbRelPath, info); err != nil {
			return err
		}
	}

	chain, enters, err := l.o.enterFolder(above, fsPath, dbRelPath, isLink)
	if err != nil || !enters {
		l.couldNotRead(dbRelPath, err)
		return nil
	}

	return l.into(ctx, fsPath, dbRelPath, leftOut, chain)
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

// answer is what the look says of root.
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
	} else if at := l.changing(); at != "" {
		answer.Path, answer.Unsure = at, syncshortcut.FolderPathChanging
	} else {
		answer.Folder = syncshortcut.FolderGone
	}
	answer.ID, answer.Was = root.ID(), root.LocalPath

	return answer
}

// lostItsDisk reports whether another disk is where the folder of root was, or none: the
// rule for the folders of the drive's own, asked of the
// disk it was on.
func (l *folderLook) lostItsDisk(root *syncshortcut.ProtectedRoot) bool {
	fsPath := filepath.Join(l.scan.root, filepath.FromSlash(root.LocalPath))

	return root.Identity.Mount.MayHide(synctree.InMount(fsPath, root.LocalPath))
}

// standingAt is the path of what stands where a folder at dbRelPath would be,
// empty when nothing does: an entry there, or one above it that is no folder of
// the sync folder's. Another shared folder's folder was moved there and is no
// replacement.
func (l *folderLook) standingAt(dbRelPath string) string {
	parts := strings.Split(dbRelPath, "/")
	for i := range parts {
		at := path.Join(parts[:i+1]...)
		fsPath := filepath.Join(l.scan.root, filepath.FromSlash(at))
		info, isLink, err := statObservedPath(fsPath)
		if err == nil && !isLink {
			if other, ok := syncshortcut.ProtectedRootOfDirectory(at, fsPath, info, l.scan.sharedFolders); ok && other.Proven {
				return ""
			}
		}
		switch {
		case !isLink && errors.Is(err, os.ErrNotExist):
			return ""
		case err != nil && !isLink:
			// Nobody can say what is there.
			l.couldNotRead(at, err)
			return ""
		case err != nil, i == len(parts)-1, !info.IsDir(), isLink && !l.o.followsSymlinks():
			return at
		}
	}

	return ""
}

// changing is a folder whose entries changed after it was read, or empty.
func (l *folderLook) changing() string {
	for i := range l.read {
		now, err := localpath.Stat(l.read[i].fsPath)
		if err != nil || !now.ModTime().Equal(l.read[i].mtime) {
			return l.read[i].dbRelPath
		}
	}

	return ""
}
