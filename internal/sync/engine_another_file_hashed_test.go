package sync

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// savedByARename puts another file with content at path, as an app does that saves by a rename.
func (d *hashedDrive) savedByARename(path, content string) {
	syncfixture.WriteTestFile(d.t, d.root, "z/saving", content)
	d.rename("z/saving", path)
}

// anotherFolderAtHash has another folder with an f of its own stand at d just while f is hashed.
func (d *hashedDrive) anotherFolderAtHash(content string) {
	away := d.t.TempDir()
	d.atHash = func(string) {
		require.NoError(d.t, os.Rename(d.at("d"), away+"/d"))
		syncfixture.WriteTestFile(d.t, d.root, "d/f", content)
	}
	d.afterHash = func() {
		require.NoError(d.t, os.RemoveAll(d.at("d")))
		require.NoError(d.t, os.Rename(away+"/d", d.at("d")))
	}
}

// Validates: R-2.4.12, R-2.1.7
//
// A file that is another one when it is opened to be hashed is not taken for the one that the
// scan met. The next look follows without an event, and reads what is there then.
func TestAFileThatIsAnotherOneWhenItIsHashedIsReadByTheNextLook(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		does  func(d *hashedDrive)
		wants string
	}{
		{"the edit is there again right after", func(d *hashedDrive) {
			syncfixture.WriteTestFile(d.t, d.root, "d/f", "the edit")
			d.anotherFolderAtHash("f\n")
		}, "the edit"},
		{"what was synced is there again right after", func(d *hashedDrive) {
			d.touch("d/f")
			d.anotherFolderAtHash("another")
		}, "f\n"},
		{"saved by a rename just then", func(d *hashedDrive) {
			syncfixture.WriteTestFile(d.t, d.root, "d/f", "the edit")
			d.atHash = func(string) { d.savedByARename("d/f", "the last edit") }
		}, "the last edit"},
	} {
		for _, watches := range []bool{false, true} {
			for _, isNew := range []bool{false, true} {
				name := c.name + map[bool]string{false: ", once", true: ", in a quiet watch"}[watches] +
					map[bool]string{false: "", true: ", a new file"}[isNew]
				t.Run(name, func(t *testing.T) {
					t.Parallel()

					syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
						d := newHashedDrive(t)
						if isNew { // OneDrive and the store know nothing of f
							require.NoError(t, os.Remove(d.at("d/f")))
							runScenarioPass(t, d.eng)
							syncfixture.WriteTestFile(t, d.root, "d/f", "f\n")
							syncfixture.VirtualWait(time.Minute)
						}
						c.does(d)
						if watches {
							cancel, done := runWatchInBackground(t, d.eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
							syncfixture.VirtualWait(5 * time.Minute)
							cancel()
							require.NoError(t, <-done)
						} else {
							d.sync()
						}
						require.Nil(t, d.atHash)

						assert.Equal(t, c.wants, d.remote.tree()["d/f"])
						if !isNew {
							d.requireItem("item-f", "d/f", c.wants)
						}
						d.requireItem("item-g", "d/g", "g\n")
						runScenarioPass(t, d.eng)
						assert.Equal(t, c.wants, d.remote.tree()["d/f"])
						d.requireConflicts(0)
					})
				})
			}
		}
	}
}

// Validates: R-2.4.12, R-2.1.7
//
// A file that is another one each time it is hashed holds nothing else up: a sync that runs
// once ends and says that something is left, and a watch does not look without end.
func TestAFileThatIsAnotherOneAtEveryHashHoldsNothingUp(t *testing.T) {
	t.Parallel()

	for _, watches := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "in a watch"}[watches], func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				d := newHashedDrive(t)
				saves := 0
				var again func(path string)
				again = func(path string) {
					if path == d.at("d/f") {
						saves++
						d.savedByARename("d/f", "save")
					}
					d.atHash = again
				}
				d.savedByARename("d/f", "save")
				syncfixture.WriteTestFile(t, d.root, "keep", "edited")
				d.atHash = again
				if watches {
					cancel, done := runWatchInBackground(t, d.eng, syncdomain.SyncBidirectional, WatchOptions{PollInterval: time.Hour})
					syncfixture.VirtualWait(2 * time.Hour)
					cancel()
					require.NoError(t, <-done)
					assert.Less(t, saves, 200, "a safety scan finds the file changed every five minutes, and starts four looks")
				} else {
					report, err := d.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
					assert.NotZero(t, report.LeftWork())
					assert.Less(t, saves, 10)
				}

				d.requireItem("item-keep", "keep", "edited")
				d.requireItem("item-f", "d/f", "f\n")
				d.atHash = nil
				runScenarioPass(t, d.eng)
				d.requireItem("item-f", "d/f", "save")
			})
		})
	}
}
