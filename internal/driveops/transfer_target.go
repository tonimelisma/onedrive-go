package driveops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// TargetFS is the filesystem capability a download writes through: its
// partial file and the rename over the target. Names are whatever the implementation resolves (absolute paths
// for the CLI, sync-root-relative paths for sync).
//
// Sync implements it over its rooted sync tree and never creates parents
// (syncexec's syncDownloadTarget).
type TargetFS interface {
	// PrepareParent makes sure dir can hold the download. The CLI creates
	// it; sync requires that it already exists as the plan observed it.
	PrepareParent(dir string) error
	OpenFile(name string, flag int, perm os.FileMode) (*os.File, error)
	Open(name string) (*os.File, error)
	Stat(name string) (os.FileInfo, error)
	Remove(name string) error
	// Rename returns once the new name is on the disk, where the filesystem can
	// tell: a power loss could otherwise take it back after the synced state
	// recorded the download.
	Rename(oldName, newName string) error
	Chtimes(name string, atime, mtime time.Time) error
	// Abs is the absolute path of name, for free-space checks and messages.
	Abs(name string) (string, error)
}

// localTarget is the CLI's TargetFS: arbitrary local paths through
// localpath, creating missing parents.
type localTarget struct {
	// syncDir flushes a folder to the disk; a field because nothing else tells
	// that it was done.
	syncDir func(dir string) error
}

// newLocalTarget returns the TargetFS for arbitrary local paths (CLI get). It
// creates a missing parent directory as a folder in the user's tree:
// localpath.UserTreeDirPerm, 0777 minus the umask (R-5.10.2).
func newLocalTarget() TargetFS { return localTarget{syncDir: localpath.SyncDir} }

func (localTarget) PrepareParent(dir string) error {
	return localpath.MkdirAll(dir, localpath.UserTreeDirPerm) //nolint:wrapcheck // localpath already names the path
}

func (localTarget) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	return localpath.OpenFile(name, flag, perm) //nolint:wrapcheck // localpath already names the path
}

func (localTarget) Open(name string) (*os.File, error) {
	return localpath.Open(name) //nolint:wrapcheck // localpath already names the path
}

func (localTarget) Stat(name string) (os.FileInfo, error) {
	return localpath.Stat(name) //nolint:wrapcheck // localpath already names the path
}

func (localTarget) Remove(name string) error {
	return localpath.Remove(name) //nolint:wrapcheck // localpath already names the path
}

func (t localTarget) Rename(oldName, newName string) error {
	if err := localpath.Rename(oldName, newName); err != nil {
		return err //nolint:wrapcheck // localpath already names the paths
	}
	if err := t.syncDir(filepath.Dir(newName)); err != nil && !localpath.IsDirSyncUnsupported(err) {
		return err
	}

	return nil
}

func (localTarget) Chtimes(name string, atime, mtime time.Time) error {
	return localpath.Chtimes(name, atime, mtime) //nolint:wrapcheck // localpath already names the path
}

func (localTarget) Abs(name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", fmt.Errorf("resolving %s: %w", name, err)
	}

	return abs, nil
}

// newFileMode is the mode for a downloaded file that replaces nothing:
// 0666 minus the process umask, what any other program would create (R-5.10.2).
// Partials stay 0600 while they are written, because they may hold personal
// data before the rename publishes them. The umask is probed once per
// TransferManager.
func (tm *TransferManager) newFileMode() os.FileMode {
	tm.umaskOnce.Do(func() { tm.umask = probeUmask() })

	return newFilePerms &^ tm.umask
}

// newFilePerms is the mode requested for a new file before the umask.
const newFilePerms = 0o666

// defaultUmask is assumed when the umask cannot be read.
const defaultUmask = 0o022

// procSelfStatus is where Linux reports the process umask without changing
// it ("Umask:\t0022", Linux 4.7+).
const procSelfStatus = "/proc/self/status"

// probeUmask reads the umask without changing it: syscall.Umask can only be
// read by setting it, which races every other goroutine creating files. On
// Linux /proc/self/status reports it; elsewhere a file created with mode
// 0666 carries exactly 0666 minus the umask.
func probeUmask() os.FileMode {
	if status, err := localpath.ReadFile(procSelfStatus); err == nil {
		if umask, ok := parseProcUmask(string(status)); ok {
			return umask
		}
	}

	return probeUmaskWithFile()
}

// parseProcUmask finds the "Umask:" line of /proc/self/status.
func parseProcUmask(status string) (os.FileMode, bool) {
	for _, line := range strings.Split(status, "\n") {
		value, found := strings.CutPrefix(line, "Umask:")
		if !found {
			continue
		}

		umask, err := strconv.ParseUint(strings.TrimSpace(value), 8, 32)
		if err != nil || umask > uint64(os.ModePerm) {
			return 0, false
		}

		return os.FileMode(umask), true
	}

	return 0, false
}

func probeUmaskWithFile() os.FileMode {
	name := filepath.Join(os.TempDir(), fmt.Sprintf(".onedrive-go-umask-%d-%d", os.Getpid(), time.Now().UnixNano()))

	f, err := localpath.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, newFilePerms)
	if err != nil {
		return defaultUmask
	}

	info, statErr := f.Stat()
	// The probe is an empty temp file: failing to close or remove it is
	// harmless, and the mode it was created with is the answer either way.
	f.Close()              //nolint:errcheck // see above
	localpath.Remove(name) //nolint:errcheck // see above

	if statErr != nil {
		return defaultUmask
	}

	return newFilePerms &^ info.Mode().Perm()
}

// downloadedFileMode is the mode the finished download gets: the replaced
// target's permission bits (Perm drops setuid, setgid and sticky, which new
// bytes must not inherit), so +x and group access survive every remote edit,
// or the umask default for a new file (R-5.10.2).
func (tm *TransferManager) downloadedFileMode(target TargetFS, targetName string) (os.FileMode, error) {
	info, err := target.Stat(targetName)
	switch {
	case err == nil && info.Mode().IsRegular():
		return info.Mode().Perm(), nil
	case err == nil || errors.Is(err, os.ErrNotExist):
		return tm.newFileMode(), nil
	default:
		return 0, fmt.Errorf("checking the file being replaced: %w", err)
	}
}

// hashTargetFile hashes a file through the target, for a resumed partial.
// The target names the file in a failure to open it, and a read's os error
// the file it read.
func hashTargetFile(ctx context.Context, target TargetFS, name string) (string, error) {
	f, err := target.Open(name)
	if err != nil {
		return "", err //nolint:wrapcheck // the target names the open and the path
	}
	defer f.Close() //nolint:errcheck // read-only; nothing buffered to flush

	return ComputeQuickXorHashFromReaderContext(ctx, f)
}
