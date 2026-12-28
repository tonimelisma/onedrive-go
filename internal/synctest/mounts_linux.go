//go:build linux

package synctest

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// RunWithMounts runs the calling test where it may make mounts (BindMount) and
// reports whether the caller is that run. The first call runs the test again in
// a child test binary (RunInChild) with a user and a mount namespace of its own,
// so that it needs no superuser and no mount outlives it, fails the test when
// that run fails or ran no test, and returns false: the caller returns at once.
// Where only the superuser can make such a namespace, the test is skipped. A
// test or a subtest calls it before anything else, and what is around a subtest runs in both.
func RunWithMounts(t *testing.T) bool {
	t.Helper()

	if InChild(t) {
		return true
	}
	namespaces := &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	//nolint:gosec // The test binary runs itself, and no test of it.
	probe := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	probe.SysProcAttr = namespaces
	if refusesMounts(probe.Run()) {
		t.Skip(noMounts)
	}
	result := runInChildWithin(t, childTestTimeout, namespaces)
	if result.ExitCode == 0 && strings.Contains(result.Output, noMounts) {
		t.Skip(noMounts)
	}
	RequireChildPassed(t, result)

	return false
}

const noMounts = "only the superuser may mount on this system"

// BindMount mounts the folder at source at target too, until unmount or the end
// of the test.
func BindMount(t *testing.T, source, target string) (unmount func()) {
	t.Helper()

	err := unix.Mount(source, target, "", unix.MS_BIND, "")
	if refusesMounts(err) {
		t.Skip(noMounts)
	}
	require.NoError(t, err)

	unmount = sync.OnceFunc(func() { require.NoError(t, unix.Unmount(target, 0)) })
	t.Cleanup(unmount)

	return unmount
}

// NewDisk mounts an empty file system of its own in a new folder, until the end of the
// test, and returns the folder.
func NewDisk(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	err := unix.Mount("tmpfs", dir, "tmpfs", 0, "")
	if refusesMounts(err) {
		t.Skip(noMounts)
	}
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, unix.Unmount(dir, 0)) })

	return dir
}

// refusesMounts reports the errors of a kernel or a sandbox that does not let
// this user make a namespace or a mount.
func refusesMounts(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EINVAL)
}
