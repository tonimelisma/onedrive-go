package multisync

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	composedName   = "\u00e9t\u00e9"
	decomposedName = "e\u0301te\u0301"
)

// Validates: R-2.13.2, R-2.4.8
//
// A shared folder whose name here is written decomposed, or that is in such a folder,
// syncs both ways from where it is, as an ordinary folder does. Written the other way
// again it goes on.
func TestRunOnce_ASharedFolderSyncsUnderTheNameTheDiskHas(t *testing.T) {
	for name, place := range map[string]string{"its own name": decomposedName, "the folder it is in": decomposedName + "/Red"} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.move("Red", place)
			s.sync()
			s.write(place+"/new", "red-new")
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "there", content: "of-red-new"})
			})
			s.sync()

			assert.Equal(t, "new=red-new red.txt=of-red there=of-red-new", s.cloud.tree("red"))
			assert.Contains(t, s.here(), place+"/new=red-new "+place+"/red.txt=of-red "+place+"/there=of-red-new")

			require.NoError(t, os.Rename(s.at(decomposedName), s.at(composedName)))
			s.write(composedName+place[len(decomposedName):]+"/last", "red-last")
			s.sync()
			assert.Equal(t, "last=red-last new=red-new red.txt=of-red there=of-red-new", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.12.3, R-2.13.2
//
// Beside another folder whose name differs from the shared folder's only in form, neither
// is taken for the other: the shared folder waits, and nothing is lost on either side.
func TestRunOnce_ASharedFolderBesideItsNamesOtherFormLosesNothing(t *testing.T) {
	for name, names := range map[string][2]string{"decomposed": {decomposedName, composedName}, "composed": {composedName, decomposedName}} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.move("Red", names[0])
			if _, err := os.Lstat(s.at(names[1])); err == nil {
				t.Skip("the filesystem folds Unicode forms into one name; the two folders cannot both exist")
			}
			s.write(names[1]+"/mine", "own-other")
			s.syncIgnoring()

			assert.Contains(t, s.here(), names[0]+"/red.txt=of-red")
			assert.Contains(t, s.here(), names[1]+"/mine=own-other")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))

			require.NoError(t, os.Rename(s.at(names[1]), s.at("other")))
			s.write(names[0]+"/new", "red-new")
			s.sync()
			assert.Equal(t, "new=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Contains(t, s.cloud.tree(ownRoot), "other/mine=own-other")
		})
	}
}
