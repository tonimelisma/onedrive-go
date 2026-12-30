package sync

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// leaveMoveBehind has a sync see the item at e/g while OneDrive keeps it at its old place: the sync
// changes nothing there, or OneDrive refuses the move.
func (u *upTree) leaveMoveBehind(downloadsOnly bool) {
	u.t.Helper()

	u.put("item", "e/g")
	mode := syncdomain.SyncDownloadOnly
	if !downloadsOnly {
		mode = syncdomain.SyncBidirectional
		u.remote.refuseMove = func(string, string) error {
			return &graph.GraphError{StatusCode: 503, Code: "serviceNotAvailable", Message: "try later", Err: graph.ErrServerError}
		}
	}
	_, err := u.eng.RunOnce(u.t.Context(), mode, RunOptions{})
	require.NoError(u.t, err)
	u.remote.refuseMove = nil
	require.Contains(u.t, u.remote.tree(), "item", "OneDrive has not got the move")
}

// Validates: R-6.2.14
//
// The user moves an item, and gives it a name that cannot go up before OneDrive has the move. It
// is known where the item is, so OneDrive keeps it where it is there, and status names it in every
// sync, until it has a name again that can go up, or is gone.
func TestRunOnce_WhatWasMovedBeforeItsNameCannotGoUpIsNotDeleted(t *testing.T) {
	t.Parallel()

	const saved = "saved there"
	ends := map[string]struct {
		do func(u *upTree, to, in string)
		// at is where OneDrive has the item then, with content, "" for nowhere.
		at, content string
	}{
		"renamed back": {do: func(u *upTree, to, _ string) { u.put(to, "e/g") }, at: "e/g", content: "synced"},
		"saved and renamed back": {at: "e/g", content: saved, do: func(u *upTree, to, in string) {
			u.saveOver(to, in, saved)
			runScenarioPassTwice(u.t, u.eng)
			requireUnavailableIssue(u.t, u.eng, "item")
			u.put(to, "e/g")
		}},
		"saved beside it": {at: "e/g", content: saved, do: func(u *upTree, _, in string) { u.saveOver("e/g", in, saved) }},
		"deleted":         {do: func(u *upTree, to, _ string) { require.NoError(u.t, os.RemoveAll(u.at(to))) }},
	}
	for _, in := range []string{"", "/f"} {
		for _, to := range []string{"e/.g", "e/a:b", ".g"} {
			for how, downloadsOnly := range map[string]bool{"download only": true, "refused": false} {
				for end, then := range ends {
					t.Run("item"+in+" to "+to+", "+how+", "+end, func(t *testing.T) {
						t.Parallel()

						u := newUpTree(t, map[string]string{"item" + in: "synced", "e/x": "x", "k": "of k"})
						want := u.remote.tree()
						u.leaveMoveBehind(downloadsOnly)
						u.put("e/g", to)
						for range 3 {
							runScenarioPass(t, u.eng)
							requireUnavailableIssue(t, u.eng, "item")
							require.Equal(t, want, u.remote.tree())
						}
						assert.NoFileExists(t, u.at("item"+in), "it is not brought here a second time")

						then.do(u, to, in)
						runScenarioPassTwice(t, u.eng)
						delete(want, "item")
						delete(want, "item"+in)
						if then.at != "" {
							want[then.at] = syncfixture.ModelFolderSentinel
							want[then.at+in] = then.content
						}
						assert.Equal(t, want, u.remote.tree())
						requireNoIssueAt(t, u.eng, "item")
					})
				}
			}
		}
	}
}

// Validates: R-6.2.14
//
// The folder that the item had its last place in here is gone as well.
func TestRunOnce_WhatLeftAFolderBeforeItsNameCannotGoUpOutlivesTheFolder(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "e/x": "x", "d/f": "of d", "k": "of k"})
	u.leaveMoveBehind(true)
	u.put("e/g", ".g")
	u.put("d/f", ".f")
	require.NoError(t, os.RemoveAll(u.at("e")))
	require.NoError(t, os.RemoveAll(u.at("d")))
	for range 3 {
		runScenarioPass(t, u.eng)
		requireUnavailableIssue(t, u.eng, "item")
		requireUnavailableIssue(t, u.eng, "d/f")
		online := u.remote.tree()
		require.Equal(t, "synced", online["item"])
		require.Equal(t, "of d", online["d/f"])
		require.NotContains(t, online, "e/x")
	}
}

// Validates: R-6.2.14
//
// OneDrive moves the item as well. Then it comes here where OneDrive has it, as one does that
// only got the name.
func TestRunOnce_WhatOneDriveMovedOnceItsNameCannotGoUpComesWhereItIsThere(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "e/x": "x"})
	u.leaveMoveBehind(true)
	u.put("e/g", "e/.g")
	runScenarioPass(t, u.eng)
	u.remote.moveAt(t, "item", "there")
	runScenarioPassTwice(t, u.eng)

	assert.Empty(t, u.remote.deletes)
	online := u.remote.tree()
	assert.Equal(t, "synced", online["there"])
	online["e/.g"] = "synced"
	assert.Equal(t, online, readTreeContents(t, u.root, true))
}

// Validates: R-6.2.14
//
// Another item has the old place of the one that is out of reach, which says nothing of that one:
// it is deleted when the user deletes it.
func TestRunOnce_WhatTookThePlaceOfOneWhoseNameCannotGoUpIsDeleted(t *testing.T) {
	t.Parallel()

	u := newUpTree(t, map[string]string{"item": "synced", "e/x": "x", "k": "of k", "l": "of l"})
	u.put("item", "e/g")
	u.put("k", "item")
	_, err := u.eng.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, RunOptions{})
	require.NoError(t, err)
	u.put("e/g", "e/.g")
	require.NoError(t, os.Remove(u.at("item")))
	runScenarioPassTwice(t, u.eng)

	requireUnavailableIssue(t, u.eng, "item")
	assert.Equal(t, map[string]string{"item": "synced", "e": syncfixture.ModelFolderSentinel, "e/x": "x", "l": "of l"}, u.remote.tree())
}

// Validates: R-6.2.14, R-2.17.8
//
// OneDrive moves the item into a folder that cannot be read here, and moves that folder too. The
// folder says nothing of where the item is here: that is known, and what is saved there is the item.
func TestRunOnce_WhatOneDriveMovedIntoAnUnreadableFolderIsStillKnownHere(t *testing.T) {
	t.Parallel()

	for _, to := range []string{".g", "a:b"} {
		for name, movesFolder := range map[string]bool{"the folder stays": false, "the folder moves": true} {
			t.Run(to+", "+name, func(t *testing.T) {
				t.Parallel()

				u := newUpTree(t, map[string]string{"item": "synced", "shut/s": "s", "k": "of k"})
				in := "shut"
				require.NoError(t, os.Chmod(u.at("shut"), 0))
				t.Cleanup(func() { _ = os.Chmod(u.at("shut"), 0o700) }) //nolint:errcheck,gosec // a folder of the test's own, moved by then
				if movesFolder {
					in = "moved"
					u.remote.moveAt(t, "shut", in)
				}
				u.remote.moveAt(t, "item", in+"/item")
				runScenarioPass(t, u.eng)
				u.put("item", to)
				runScenarioPassTwice(t, u.eng)
				requireUnavailableIssue(t, u.eng, "item")
				u.saveOver("item", "", "saved")
				require.NoError(t, os.Remove(u.at(to)))
				runScenarioPassTwice(t, u.eng)

				require.NoError(t, os.Chmod(u.at("shut"), 0o700)) //nolint:gosec // a folder of the test's own
				runScenarioPassTwice(t, u.eng)
				want := map[string]string{in: syncfixture.ModelFolderSentinel, in + "/s": "s", in + "/item": "saved", "k": "of k"}
				assert.Equal(t, want, u.remote.tree())
				assert.Equal(t, want, readTreeContents(t, u.root, true))
			})
		}
	}
}

// Validates: R-6.2.14, R-2.3.1
//
// Something else comes to where the user had moved the item before its name could not go up. The
// item is known to be elsewhere, here and on OneDrive, so nothing competes for that name: what
// came keeps it on both sides. The item goes up where it has a name again that can.
func TestRunOnce_WhatComesToThePlaceOfOneThatIsKnownToBeElsewhereKeepsItsName(t *testing.T) {
	t.Parallel()

	const content = "of the item"
	comes := map[string]func(u *upTree, in string){
		"another item, moved here":        func(u *upTree, _ string) { u.put("k", "e/g") },
		"another item, moved on OneDrive": func(u *upTree, _ string) { u.remote.moveAt(u.t, "k", "e/g") },
		"a new one of the other type": func(u *upTree, in string) {
			at := map[string]string{"": "e/g/new", "/f": "e/g"}[in]
			syncfixture.WriteTestFile(u.t, u.root, at, "new")
		},
	}
	for _, in := range []string{"", "/f"} {
		for name, come := range comes {
			for _, isDeleted := range []bool{false, true} {
				t.Run(fmt.Sprintf("item%s, %s, then deleted %v", in, name, isDeleted), func(t *testing.T) {
					t.Parallel()

					u := newUpTree(t, map[string]string{"item" + in: content, "e/x": "x", "k": "of k"})
					u.leaveMoveBehind(true)
					u.put("e/g", "e/.g")
					runScenarioPass(t, u.eng)
					come(u, in)
					runScenarioPassTwice(t, u.eng)

					requireUnavailableIssue(t, u.eng, "item")
					want := readTreeContents(t, u.root, true)
					require.Contains(t, want, "e/g")
					for at := range want {
						require.NotContains(t, at, "conflict")
						if strings.HasPrefix(at, "e/.g") {
							delete(want, at)
						}
					}
					there := maps.Clone(want)
					there["item"], there["item"+in] = syncfixture.ModelFolderSentinel, content
					require.Equal(t, there, u.remote.tree())

					if isDeleted {
						require.NoError(t, os.RemoveAll(u.at("e/.g")))
					} else {
						u.put("e/.g", "h")
						want["h"], want["h"+in] = syncfixture.ModelFolderSentinel, content
					}
					runScenarioPassTwice(t, u.eng)
					assert.Equal(t, want, u.remote.tree())
					assert.Equal(t, want, readTreeContents(t, u.root, true))
					requireNoIssueAt(t, u.eng, "item")
				})
			}
		}
	}
}
