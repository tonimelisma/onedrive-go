package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-6.2.15
//
// A folder of the same disk mounted in the sync folder has the disk's device
// number and a mount of its own. It is a mount point like a disk: gone into only
// with cross_filesystems, and then what sync took from it stays on OneDrive while
// it is not mounted. The mount is the seam's, so that every system runs this;
// TestRunOnce_ABindMountThatIsNotMountedIsNotDeleted has a real one.
func TestRunOnce_AMountOfTheSameDiskIsAMountPoint(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		crosses  bool
		uploaded string
		mounted  syncdomain.IssueType
	}{
		"gone into":     {crosses: true, uploaded: "photo"},
		"not gone into": {mounted: syncdomain.IssueLocalMountBoundary},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
				in.ContentFilter = syncdomain.ContentFilterConfig{CrossFilesystems: tc.crosses}
			})
			isMounted := true
			eng.hooks.observe.MountAt = func(fsPath string) (synctree.Mount, error) {
				if isMounted && strings.Contains(fsPath+"/", "/photos/") { // however the system spells the root
					return synctree.Mount{Device: 1, ID: 2}, nil
				}

				return synctree.Mount{Device: 1, ID: 1}, nil
			}
			syncfixture.WriteLocalFile(t, root, "photos/a.jpg", "photo")
			runScenarioPass(t, eng)
			require.Equal(t, tc.uploaded, remote.tree()["photos/a.jpg"])
			if tc.mounted != "" {
				requireIssueOfType(t, eng, "photos", tc.mounted)
			}

			isMounted = false
			require.NoError(t, os.Remove(filepath.Join(root, "photos", "a.jpg")))
			runScenarioPass(t, eng)

			assert.Equal(t, tc.uploaded, remote.tree()["photos/a.jpg"])
			assert.Empty(t, remote.deletes)
			if tc.crosses {
				requireIssueOfType(t, eng, "photos", syncdomain.IssueLocalMountMissing)
			} else {
				requireNoIssueOfType(t, eng, "photos", tc.mounted)
			}
		})
	}
}
