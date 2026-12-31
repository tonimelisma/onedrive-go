package synctree

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// Folder is a folder of the sync tree as a reader comes to it: the sync folder, one in
// it, or one that a followed link leads to. Whoever reads what sync has observed goes
// down by it, a scan as well as a step that reads one path, so that they find the same.
// Nothing is changed through it.
type Folder struct {
	// resolved is the folder's own path, with no link on the way.
	resolved string
	// tree is what the folder is read through and rel where it is there, so that no folder
	// exchanged for a link meanwhile leads the reader elsewhere: the sync folder, or what
	// the last followed link on the way led to.
	tree  *Root
	rel   string
	above *Folder
	// behindLink reports that the reader came through a link.
	behindLink bool
}

// ErrLeadsBack means that a folder is one the reader is in already, which only a followed
// link can make: going on would find the same files again at a longer path.
var ErrLeadsBack = errors.New("leads back to a folder it is in")

// ErrTargetUnread means that what a followed link leads to cannot be read, as while its
// disk is not mounted. Nothing is known of what is there, so it never matches
// os.ErrNotExist.
var ErrTargetUnread = errors.New("the target of the symbolic link cannot be read")

// Folder is the sync folder itself, where every way down begins.
func (r *Root) Folder() (*Folder, error) {
	resolved, err := localpath.EvalSymlinks(r.dir)
	if err != nil {
		return nil, fmt.Errorf("resolve folder: %w", err)
	}

	return &Folder{resolved: resolved, tree: r, rel: "."}, nil
}

// Path is the folder's own path, with no link on the way.
func (f *Folder) Path() string { return f.resolved }

// IsBehindLink reports whether a followed link is on the way to the folder.
func (f *Folder) IsBehindLink() bool { return f.behindLink }

// ReadDir lists the folder.
func (f *Folder) ReadDir() ([]fs.DirEntry, error) { return f.tree.ReadDir(f.rel) }

// Read reads the folder and describes it as it was then (Root.ReadFolder).
func (f *Folder) Read() (is fs.FileInfo, entries []fs.DirEntry, err error) {
	return f.tree.ReadFolder(f.rel)
}

// Stat describes the folder that is there now.
func (f *Folder) Stat() (fs.FileInfo, error) { return f.tree.Lstat(f.rel) }

// Spelling is the name on disk of the entry that has name as its stored form.
func (f *Folder) Spelling(name string) string {
	return filepath.Base(f.tree.Spelling(filepath.Join(f.rel, name)))
}

// Entry is the entry name of the folder, a followed link as what it leads to, and
// whether it is a link. os.ErrNotExist says that the folder is there and has no such
// name, or that it is no longer in the folder it was in.
func (f *Folder) Entry(name string, follows bool) (info fs.FileInfo, isLink bool, err error) {
	info, err = f.tree.Lstat(filepath.Join(f.rel, name))
	if errors.Is(err, os.ErrNotExist) && f.behindLink {
		if _, goneErr := localpath.Stat(f.tree.Path()); goneErr != nil {
			return nil, false, fmt.Errorf("%w: %v", ErrTargetUnread, goneErr) //nolint:errorlint // it must not match os.ErrNotExist
		}
	}
	if err != nil {
		return nil, false, err
	}
	if isLink = info.Mode()&os.ModeSymlink != 0; !isLink || !follows {
		return info, isLink, nil
	}
	if info, err = targetOf(filepath.Join(f.resolved, name)); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrTargetUnread, err) //nolint:errorlint // it must not match os.ErrNotExist
	}

	return info, true, nil
}

// LinkAt is the link that the entry name of the folder is (Root.LinkAt).
func (f *Folder) LinkAt(name string) (Link, error) {
	return f.tree.LinkAt(filepath.Join(f.rel, name))
}

// Enter goes into the folder name, a followed link when isLink is set. Where a link leads
// is asked once, here. The folder comes with ErrLeadsBack too, for one who has to know
// which it is (Hold).
func (f *Folder) Enter(name string, isLink bool) (*Folder, error) {
	into := &Folder{
		resolved: filepath.Join(f.resolved, name),
		tree:     f.tree, rel: filepath.Join(f.rel, name), above: f, behindLink: f.behindLink || isLink,
	}
	if isLink {
		var err error
		if into.resolved, err = localpath.EvalSymlinks(into.resolved); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrTargetUnread, err) //nolint:errorlint // it must not match os.ErrNotExist
		}
		ops := f.tree.ops
		ops.openRoot = ops.openTarget
		into.tree, into.rel = &Root{dir: into.resolved, ops: ops}, "."
	}
	for in := f; in != nil; in = in.above {
		if in.resolved == into.resolved {
			return into, fmt.Errorf("%w: %s", ErrLeadsBack, into.resolved)
		}
	}

	return into, nil
}

// Hold opens the folder and says what it is. Until release, it and the folders entered
// from it are read in what was opened, whatever has its path by then: an unmount leaves
// an empty folder there.
func (f *Folder) Hold() (is fs.FileInfo, release func(), err error) {
	handle, err := f.tree.ops.openRoot(f.tree.dir)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrTargetUnread, err) //nolint:errorlint // it must not match os.ErrNotExist
	}
	release = func() {
		// Read-only use of the handle: a close failure loses nothing.
		_ = handle.Close() //nolint:errcheck // see above
	}
	if is, err = handle.Stat(f.rel); err != nil {
		release()

		return nil, nil, fmt.Errorf("%w: %v", ErrTargetUnread, err) //nolint:errorlint // it must not match os.ErrNotExist
	}
	held := *f.tree
	held.ops.openRoot = func(string) (Handle, error) { return heldHandle{handle}, nil }
	f.tree = &held

	return is, release, nil
}

// heldHandle is a handle that is closed by whoever holds it, and not after each use.
type heldHandle struct{ Handle }

func (heldHandle) Close() error { return nil }

// StatFollowed is what is at a path, a link as what it leads to, and whether it is one.
// It carries the birth time, so that a watch event records the identity a scan reads.
func StatFollowed(absPath string) (info fs.FileInfo, isLink bool, err error) {
	if info, err = localpath.Lstat(absPath); err != nil {
		return nil, false, fmt.Errorf("lstat observed path: %w", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return AttachBirthTime(info, absPath), false, nil
	}
	info, err = targetOf(absPath)

	return info, true, err
}

// targetOf is what the link at absPath leads to.
func targetOf(absPath string) (fs.FileInfo, error) {
	info, err := localpath.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("stat observed symlink target: %w", err)
	}

	return AttachBirthTime(info, absPath), nil
}
