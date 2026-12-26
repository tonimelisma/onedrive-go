package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-2.17.1, R-2.17.6
//
// A pass wrote OneDrive's version of a file here, and a crash lost the
// store's record of it, while the user kept the old file under a name of
// their own, renamed or hard-linked: that name has the synced file's
// identity, but it is a new file of theirs (model test seed 360159): read as the
// item's move, it would get OneDrive's content written over it.
func TestRunOnce_TheUsersNameForAFileALostRecordReplacedIsKept(t *testing.T) {
	t.Parallel()

	const oldContent, editedContent = "old\n", "edited\n"
	for _, tt := range []struct {
		name    string
		change  func(t *testing.T, remote *moveScenarioRemote)
		written map[string]string
	}{
		{
			name: "edited in place",
			change: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.setContent(t, "item-b", editedContent)
			},
			written: map[string]string{"b.txt": editedContent},
		},
		{
			name: "moved",
			change: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "b.txt", "moved.txt")
			},
			written: map[string]string{"moved.txt": oldContent},
		},
		{
			name: "moved and edited",
			change: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.moveAt(t, "b.txt", "moved.txt")
				remote.setContent(t, "item-b", editedContent)
			},
			written: map[string]string{"moved.txt": editedContent},
		},
	} {
		for _, names := range [][]string{{"mine.txt"}, {"mine.txt", "mine2.txt"}} {
			name := tt.name + ", renamed"
			if len(names) > 1 {
				name = tt.name + ", hard-linked"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFile(t, "item-b", "root", "b.txt", oldContent)
				h := newSyncHarness(t, remote)
				runScenarioPass(t, h.eng)

				h.beginRound(t)
				tt.change(t, remote)
				want := map[string]string{}
				for _, own := range names {
					require.NoError(t, os.Link(filepath.Join(h.syncRoot, "b.txt"), filepath.Join(h.syncRoot, own)))
					want[own] = oldContent
				}
				require.NoError(t, os.Remove(filepath.Join(h.syncRoot, "b.txt")))
				for p, content := range tt.written {
					syncfixture.WriteLocalFile(t, h.syncRoot, p, content)
					want[p] = content
				}
				syncHarnessUntilQuiet(t, h)

				assert.Equal(t, want, remote.tree())
				assertSyncInvariants(t, h)
			})
		}
	}
}
