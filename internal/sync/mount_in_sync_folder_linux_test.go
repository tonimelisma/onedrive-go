//go:build linux

package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// boundFolder is a folder outside the sync folder, mounted in it at photos,
// whose file OneDrive has no other copy of.
type boundFolder struct {
	remote  *moveScenarioRemote
	eng     *testEngine
	dir     string
	mounted string
	source  string
	unmount func()
}

const onlyCopy = "the only copy on OneDrive"

func newBoundFolder(t *testing.T, crosses bool) *boundFolder {
	t.Helper()

	b := &boundFolder{
		remote: newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)), dir: t.TempDir(), source: t.TempDir(),
	}
	b.open(t, crosses)
	syncfixture.WriteLocalFile(t, b.source, "only.txt", onlyCopy)
	require.NoError(t, os.Mkdir(b.mounted, 0o700))
	b.mount(t)

	return b
}

// open opens the engine on the store it had, if any.
func (b *boundFolder) open(t *testing.T, crosses bool) {
	t.Helper()

	var root string
	b.eng, root = newTestEngineInDirWith(t, t.Context(), b.remote.client(t), b.dir, func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{CrossFilesystems: crosses}
	})
	b.mounted = filepath.Join(root, "photos")
}

func (b *boundFolder) mount(t *testing.T) {
	t.Helper()
	b.unmount = synctest.BindMount(t, b.source, b.mounted)
}

func (b *boundFolder) requireKept(t *testing.T, when string) {
	t.Helper()
	require.Equal(t, onlyCopy, b.remote.tree()["photos/only.txt"], when)
	require.Empty(t, b.remote.deletes, when)
	content, err := os.ReadFile(filepath.Join(b.source, "only.txt"))
	require.NoError(t, err, when)
	require.Equal(t, onlyCopy, string(content), when)
}

// Validates: R-6.2.15
//
// A folder of the same disk mounted in the sync folder is a mount point like a
// disk: what sync took from it stays on OneDrive when it is not mounted, and the
// folder syncs on when it is again.
func TestRunOnce_ABindMountThatIsNotMountedIsNotDeleted(t *testing.T) {
	if !synctest.RunWithMounts(t) {
		return
	}
	b := newBoundFolder(t, true)
	runScenarioPass(t, b.eng)
	b.requireKept(t, "uploaded")

	b.unmount()
	runScenarioPass(t, b.eng)
	runScenarioPass(t, b.eng)
	b.requireKept(t, "not mounted")
	requireIssueOfType(t, b.eng, "photos", syncdomain.IssueLocalMountMissing)

	b.mount(t)
	syncfixture.WriteLocalFile(t, b.source, "only.txt", "edited")
	runScenarioPass(t, b.eng)
	assert.Equal(t, "edited", b.remote.tree()["photos/only.txt"])
	requireNoIssueOfType(t, b.eng, "photos", syncdomain.IssueLocalMountMissing)
}

// Validates: R-6.2.15
//
// A folder that is mounted when a scan gets to it, and no more when the scan reads
// it, is not read as emptied.
func TestRunOnce_AMountThatGoesWhileTheScanReadsItIsNotDeleted(t *testing.T) {
	if !synctest.RunWithMounts(t) {
		return
	}
	b := newBoundFolder(t, true)
	runScenarioPass(t, b.eng)
	b.requireKept(t, "uploaded")
	goes := true
	b.eng.hooks.observe.MountAt = func(fsPath string) (synctree.Mount, error) {
		mount, err := synctree.MountAt(fsPath)
		if goes && fsPath == b.mounted {
			goes = false
			b.unmount()
		}

		return mount, err //nolint:wrapcheck // the seam answers as MountAt does
	}

	runScenarioPass(t, b.eng)

	require.False(t, goes)
	b.requireKept(t, "went during the scan")
}

// Validates: R-6.2.15, R-2.5.9
//
// A store of a version that knew a mount by its device number alone has the files
// of a bind mount as synced, and no record of the mount point. Whatever
// cross_filesystems is, and whether the folder is mounted at the update or not,
// they stay on both sides, also once it is unmounted.
func TestRunOnce_FilesOfABindMountOutliveTheUpdate(t *testing.T) {
	if !synctest.RunWithMounts(t) {
		return
	}
	const generationBeforeMountIDs = 53
	for name, tc := range map[string]struct{ crosses, mounted bool }{
		"mounted, gone into":         {crosses: true, mounted: true},
		"mounted, not gone into":     {mounted: true},
		"not mounted, gone into":     {crosses: true},
		"not mounted, not gone into": {},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBoundFolder(t, tc.crosses)
			b.eng.hooks.observe.MountAt = func(fsPath string) (synctree.Mount, error) {
				mount, err := synctree.MountAt(fsPath)

				return synctree.Mount{Device: mount.Device}, err //nolint:wrapcheck // the seam answers as MountAt does
			}
			runScenarioPass(t, b.eng)
			b.requireKept(t, "uploaded by the version before")
			require.NoError(t, b.eng.Close(t.Context()))
			stampStoreGeneration(t, filepath.Join(b.dir, "test.db"), generationBeforeMountIDs)
			if !tc.mounted {
				b.unmount()
			}

			b.open(t, tc.crosses)
			runScenarioPass(t, b.eng)
			b.requireKept(t, "updated")
			if tc.mounted {
				b.unmount()
			}
			runScenarioPass(t, b.eng)
			runScenarioPass(t, b.eng)
			b.requireKept(t, "not mounted after the update")
		})
	}
}
