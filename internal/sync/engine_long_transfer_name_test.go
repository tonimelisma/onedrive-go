package sync

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// longName is the name that a shared folder waits for.
const longName = "big"

// Validates: R-2.4.19, R-2.4.23, R-2.8.6
//
// While a long transfer of the user's own file big runs, big gets another name or goes,
// and the shared folder Team gets the name big, on either side. Until the transfer has
// ended Team keeps the names it has, none of them a temporary one, and says why. Then it
// is at big on both sides. A download is not cut short for it.
//
//stress:repeat
func TestRunWatch_ASharedFolderWaitsForTheNameOfAFileThatIsBeingTransferred(t *testing.T) {
	t.Parallel()

	hereRenamed := func(w *longWatch) {
		require.NoError(w.t, os.Rename(filepath.Join(w.here, longName), filepath.Join(w.here, "renamed")))
		require.NoError(w.t, os.Rename(filepath.Join(w.here, "Team"), filepath.Join(w.here, longName)))
	}
	thereRenamed := func(w *longWatch) {
		w.remote.moveAt(w.t, longName, "renamed")
		w.remote.moveAt(w.t, "Team", longName)
	}
	for name, c := range map[string]struct {
		up, old bool // whether big goes up, and whether it was synced before with another content
		change  func(*longWatch)
		deleted bool
		// goesOn: the transfer is made once. An upload of what got another name on
		// OneDrive is refused there, and a transfer whose file here gave its name to a
		// folder is begun anew.
		goesOn bool
	}{
		"a new one comes down, renamed there":     {change: thereRenamed, goesOn: true},
		"a changed one comes down, renamed there": {old: true, change: thereRenamed, goesOn: true},
		"a changed one comes down, renamed here":  {old: true, change: hereRenamed},
		"a new one goes up, renamed here":         {up: true, change: hereRenamed},
		"a new one goes up, renamed there":        {up: true, change: thereRenamed},
		"a changed one goes up, renamed here":     {up: true, old: true, change: hereRenamed},
		"a changed one goes up, renamed there":    {up: true, old: true, change: thereRenamed},
		"a new one comes down, deleted there": {deleted: true, change: func(w *longWatch) {
			w.remote.deleteAt(w.t, longName)
			w.remote.moveAt(w.t, "Team", longName)
		}},
		"a new one goes up, deleted here": {up: true, deleted: true, change: func(w *longWatch) {
			require.NoError(w.t, os.Remove(filepath.Join(w.here, longName)))
			require.NoError(w.t, os.Rename(filepath.Join(w.here, "Team"), filepath.Join(w.here, longName)))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := longWatchOf(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)))
			w.remote.putFileAt(t, "kept", "kept\n")
			if c.old {
				w.remote.putFileAt(t, longName, "before\n")
			}
			shareOnline(w.remote, "root")
			w.eng, w.here = newTestEngineInDirWith(t, t.Context(), w.client, t.TempDir(), withTestShortcutNamespace)
			w.hearOfEveryChange()
			w.start()
			if c.up {
				w.save(longName, longContent)
			} else {
				w.remote.putFileAt(t, longName, longContent)
			}
			w.awaitLong()

			c.change(w)
			want := map[string]string{"kept": "kept\n", longName: "/"}
			for _, file := range []string{"first", "second"} { // each is synced by a look after the change
				w.save(file, savedMeanwhile)
				w.awaitThere(file)
				w.remote.putFileAt(t, file+"-theirs", savedMeanwhile)
				require.Eventually(t, func() bool {
					_, err := os.Stat(filepath.Join(w.here, file+"-theirs"))
					return err == nil
				}, synctest.EventWait, 10*time.Millisecond)
				want[file], want[file+"-theirs"] = savedMeanwhile, savedMeanwhile
			}
			if !c.deleted {
				record := onlyShortcutRoot(t, w.eng)
				assert.ElementsMatch(t, []string{longName, "Team"}, []string{record.LocalPath, record.Online.Name})
				assert.Equal(t, syncshortcut.WaitsForTransfer, record.StateDetail)
				want["renamed"] = longContent
				close(w.end)
			}
			w.awaitBoth(want, "Team has the name")
			require.Eventually(t, func() bool {
				roots, err := w.eng.store.ListShortcutRoots(t.Context())
				return err == nil && len(roots) == 1 && roots[0].LocalPath == longName && roots[0].Online.Name == longName && roots[0].StateDetail == ""
			}, synctest.EventWait, 10*time.Millisecond, "Team waits for nothing any more")
			w.stop()

			if c.goesOn {
				assert.Equal(t, int64(1), w.transfers.Load())
			}
		})
	}
}
