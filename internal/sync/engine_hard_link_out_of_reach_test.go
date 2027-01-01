package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A synced file with a second hard link, which a program that backs up by hard links gives every file, is
// renamed to a name that cannot go up. It is the item like any other file there: OneDrive keeps its copy,
// also when an app saves the file anew, which the other name then has no part in, until nothing is there.
//
// Validates: R-6.2.14
func TestRunOnce_AHardLinkedFileOutOfReachIsNotDeleted(t *testing.T) {
	t.Parallel()
	synctest.SkipWithoutHardLinks(t)

	for why, name := range namesOutOfReach() {
		for where, link := range map[string]func(d *savedByApp) string{
			"outside":          func(d *savedByApp) string { return filepath.Join(d.t.TempDir(), "link") },
			"synced too":       func(d *savedByApp) string { return filepath.Join(d.root, "link") },
			"out of reach too": func(d *savedByApp) string { return filepath.Join(d.root, ".link") },
		} {
			t.Run(why+", a link "+where, func(t *testing.T) {
				t.Parallel()
				d := newSavedByApp(t, false, map[string]string{"k": "k", "p/k": "pk", "p/y": "of y"})
				second := link(d)
				require.NoError(t, os.Link(filepath.Join(d.root, "p", "y"), second))
				runScenarioPassTwice(t, d.eng)
				there := d.remote.tree()

				d.rename("p/y", "p/"+name)
				runScenarioPassTwice(t, d.eng)
				assert.Equal(t, there, d.remote.tree())
				requireUnavailableIssue(t, d.eng, "p/y")

				d.write("new", savedAnew)
				d.rename("new", "p/"+name)
				runScenarioPassTwice(t, d.eng)
				assert.Equal(t, there, d.remote.tree())

				require.NoError(t, os.Remove(filepath.Join(d.root, "p", name)))
				if there["link"] == "" {
					require.NoError(t, os.Remove(second)) // which may be the item as long as it is there
				}
				runScenarioPassTwice(t, d.eng)
				delete(there, "p/y")
				assert.Equal(t, there, d.remote.tree())
			})
		}
	}
}

// A synced file goes to another folder, where it gets a second hard link whose name OneDrive takes for the
// first, so that neither can go up. Neither is the new name of the item then: it is at both, and OneDrive
// keeps its copy, also when a new file has a name like the one that the item had.
//
// Validates: R-6.2.14
func TestRunOnce_TwoHardLinksThatCollideAreNoNewName(t *testing.T) {
	t.Parallel()
	synctest.SkipWithoutHardLinks(t)

	for _, name := range []string{"x", "z"} { // before and behind the other synced names
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, map[string]string{"k": "k", name: "of it", "e/k": "ek", "y": "y"})
			d.rename(name, "e/"+name)
			require.NoError(t, os.Link(filepath.Join(d.root, "e", name), filepath.Join(d.root, "e", name+synctest.Emoji)))
			d.write(name+synctest.Emoji, "another")
			runScenarioPassTwice(t, d.eng)

			assert.Equal(t, "of it", d.remote.tree()[name])
			assert.Empty(t, d.remote.deletes)
			requireUnavailableIssue(t, d.eng, name)

			require.NoError(t, os.Remove(filepath.Join(d.root, "e", name+synctest.Emoji)))
			runScenarioPassTwice(t, d.eng)
			assert.Equal(t, "of it", d.remote.tree()["e/"+name], "the one name that is left is the new one")
			assert.Empty(t, d.remote.deletes)
		})
	}
}
