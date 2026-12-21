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

// Validates: R-2.17.6
//
// The user moved a file away and made a folder at its name, while OneDrive
// respelled the name in case only. The file's move to the new spelling
// waited for the folder to leave and the folder for the file, on every sync
// (model test seeds 810114, 700933 and 810515). OneDrive's respelling is of
// the name the file leaves, so the user's move is kept.
func TestRunOnce_AMoveHereWinsOverACaseOnlyRenameOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		atOld func(t *testing.T, root string)
		want  map[string]string
	}{
		{
			name:  "nothing at the old name",
			atOld: func(*testing.T, string) {},
			want:  map[string]string{"docs": "/", "docs/moved.txt": "synced\n"},
		},
		{
			name: "a folder at the old name",
			atOld: func(t *testing.T, root string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, root, "docs/a.txt/inside.txt", "inside\n")
			},
			want: map[string]string{"docs": "/", "docs/moved.txt": "synced\n", "docs/a.txt": "/", "docs/a.txt/inside.txt": "inside\n"},
		},
		{
			name: "a new file at the old name",
			atOld: func(t *testing.T, root string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, root, "docs/a.txt", "new\n")
			},
			want: map[string]string{"docs": "/", "docs/moved.txt": "synced\n", "docs/a.txt": "new\n"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("docs-id", "root", "docs")
			remote.addFile(t, "item-a", "docs-id", "a.txt", "synced\n")
			h := newSyncHarness(t, remote)
			runScenarioPass(t, h.eng)

			h.beginRound(t)
			remote.moveAt(t, "docs/a.txt", "docs/A.txt")
			require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "docs/a.txt"), filepath.Join(h.syncRoot, "docs/moved.txt")))
			tt.atOld(t, h.syncRoot)
			syncHarnessUntilQuiet(t, h)

			assert.Equal(t, tt.want, remote.tree())
			assert.Equal(t, "docs/moved.txt", remote.pathOf("item-a"), "the item itself moved")
			assertSyncInvariants(t, h)
		})
	}
}
