package multisync

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.19, R-2.4.26, R-6.2.5
//
// The user's own folder docs was deleted on one side with so much in it that the
// delete waits for a confirmation, and the shared folder Red got its name there. Docs
// is not on its way out of the other side, so Red keeps both its names, none of them a
// temporary one, and says what the user has to do. Once they do, docs goes and Red gets
// the name in the same sync.
func TestRunOnce_ANameWaitsForTheConfirmationOfADelete(t *testing.T) {
	for name, tc := range map[string]struct {
		edit         func(s *sharedFolders)
		online, here string // the place of Red while it waits
	}{
		"deleted here": {
			edit: func(s *sharedFolders) {
				require.NoError(s.t, os.RemoveAll(s.at("docs")))
				s.move("Red", "docs")
			},
			online: "Red", here: "docs",
		},
		"deleted on OneDrive": {
			edit: func(s *sharedFolders) {
				s.cloud.edit(func() {
					s.cloud.remove(ownFolder)
					s.cloud.move(redLink, ownRoot, "docs")
				})
			},
			online: "docs", here: "Red",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				for i := range 130 {
					s.cloud.put(&friendsItem{drive: ownDrive, parent: ownFolder, name: fmt.Sprintf("n%d", i), content: "own"})
				}
			})
			s.sync()
			tc.edit(s)

			for range 3 {
				s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

				assert.Equal(t, "/"+tc.online, s.placeOf(redLink))
				assert.Contains(t, s.here(), tc.here+"/red.txt=of-red")
				assert.Contains(t, s.told(tc.online), "Its delete waits until you run 'onedrive-go sync --confirm-deletes'")
			}
			assert.Contains(t, s.cloud.tree(ownRoot)+s.here(), "docs/n1=own", "the delete is held")

			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{ConfirmDeletes: true})

			assert.Equal(t, "Blue-> docs->", s.cloud.tree(ownRoot))
			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/red.txt=of-red", s.here())
			assert.Empty(t, s.told("docs"))
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"), "the friend loses nothing")
		})
	}
}

// Validates: R-2.4.19, R-2.4.21
//
// Red and an item of the user's own change names here. That item stands at the name kept
// for Red's shortcut, and it and all that is in it is known to be there: nothing of it is
// taken for a delete, however much it is.
func TestRunOnce_ASharedFolderSwapsNamesWithAnItemOfTheUsers(t *testing.T) {
	for _, item := range []string{"note.txt", "docs"} {
		t.Run(item, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "note.txt", content: "note"})
				for i := range 130 {
					s.cloud.put(&friendsItem{drive: ownDrive, parent: ownFolder, name: fmt.Sprintf("n%d", i), content: "own"})
				}
			})
			s.sync()
			s.move("Red", "aside")
			s.move(item, "Red")
			s.move("aside", item)
			s.sync()

			assert.Equal(t, "/"+item, s.placeOf(redLink))
			assert.Empty(t, s.told(item))
			assert.Contains(t, s.here(), item+"/red.txt=of-red")
			for _, tree := range []string{s.here(), s.cloud.tree(ownRoot)} {
				assert.Contains(t, tree, map[string]string{"note.txt": "Red=note", "docs": "Red/n1=own"}[item])
			}
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"), "nothing of the user's goes to the friend")
		})
	}
}
