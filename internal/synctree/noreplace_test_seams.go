//go:build unix

package synctree

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Sync trees that model another system, for the tests of the packages above.

// WithoutNoReplaceFlagOrHardLinksForTest returns a Root over the same
// folder whose no-replace renames find neither the system's flag nor hard links, as on a
// filesystem that offers neither, so they take their last step: the check
// and plain rename inside the root, the exclusive copy into it.
func (r *Root) WithoutNoReplaceFlagOrHardLinksForTest() *Root {
	ops := r.ops
	ops.renameExclusive = refuseNoReplaceFlag
	ops.link = func(*os.File, string, *os.File, string) error { return unix.EPERM }

	return &Root{dir: r.dir, ops: ops}
}

// WithoutNoReplaceFlagAndUnremovableNameForTest returns a Root over the
// same folder whose no-replace renames find no system flag but find hard links, so they
// link the entry and unlink its source, and whose unlink of an entry called
// name, in any folder, fails with EBUSY: a rename from that name places the
// entry and reports the source it could not remove (ErrSourceNotRemoved).
func (r *Root) WithoutNoReplaceFlagAndUnremovableNameForTest(name string) *Root {
	ops := r.ops
	ops.renameExclusive = refuseNoReplaceFlag
	unlink := ops.unlink
	ops.unlink = func(dir *os.File, base string) error {
		if base == name {
			return unix.EBUSY
		}

		return unlink(dir, base)
	}

	return &Root{dir: r.dir, ops: ops}
}

// WithRespellingIgnoredForTest returns a Root over the same folder whose
// no-replace rename of an entry onto another case of its own name succeeds and
// changes nothing, as on a volume that folds case and keeps the first spelling.
// It calls beforeRename with the name each other no-replace rename starts from.
func (r *Root) WithRespellingIgnoredForTest(beforeRename func(from string)) *Root {
	ops := r.ops
	rename := ops.renameExclusive
	ops.renameExclusive = func(fromDir *os.File, from string, toDir *os.File, to string) (bool, error) {
		if strings.EqualFold(from, to) {
			return false, nil
		}
		beforeRename(from)

		return rename(fromDir, from, toDir, to)
	}

	return &Root{dir: r.dir, ops: ops}
}

// WithImmutableFileForTest returns a Root over the same folder in which the
// file called name, in any folder, cannot be set aside or removed: EPERM, as
// for a file the system marks immutable.
func (r *Root) WithImmutableFileForTest(name string) *Root {
	ops := r.ops
	renameAt := ops.renameAt
	ops.renameAt = func(fromDir *os.File, from string, toDir *os.File, to string) error {
		if from == name {
			return unix.EPERM
		}

		return renameAt(fromDir, from, toDir, to)
	}

	return &Root{dir: r.dir, ops: ops}
}

// refuseNoReplaceFlag is renameExclusive on a system that refuses the flag.
func refuseNoReplaceFlag(*os.File, string, *os.File, string) (bool, error) {
	return true, unix.EINVAL
}

// WithDirSyncForTest returns a Root over the same folder that calls sync, with the
// folder's absolute path, in the place of every flush of a folder.
func (r *Root) WithDirSyncForTest(sync func(dir string) error) *Root {
	ops := r.ops
	ops.syncDir = func(dir *os.File) error { return sync(dir.Name()) }

	return &Root{dir: r.dir, ops: ops}
}
