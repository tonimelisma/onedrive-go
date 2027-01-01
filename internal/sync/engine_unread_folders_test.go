package sync

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// makeUnreadable makes a file or a folder one that the user may not read, until the test ends.
func makeUnreadable(t *testing.T, path string, readable os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}
	require.NoError(t, os.Chmod(path, 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(path, readable)) })
}

// Several things can be found of one path, and none takes away that a folder was not looked
// into: what was moved into it is still on this disk.
//
// Validates: R-2.4.12, R-6.2.14
func TestRunOnce_AnotherFindingAtItsPathLeavesAFolderUnread(t *testing.T) {
	t.Parallel()

	d := newSavedByApp(t, false, map[string]string{"x/in": "1", "moved": "2"})
	there := d.remote.tree()
	d.rename("x", "private")
	d.rename("moved", "private/moved")
	d.write("x", "a file that cannot be read")
	makeUnreadable(t, filepath.Join(d.root, "x"), 0o600)

	for range 3 {
		runScenarioPass(t, d.eng)
		assert.Equal(t, there, d.remote.tree())
	}

	requireUnavailableIssue(t, d.eng, "x")
	issues, err := d.eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(issues, func(issue syncdomain.ObservationIssueRow) bool {
		return issue.Path == "x" && issue.IssueType == syncdomain.IssueLocalReadDenied
	}), "both are told: %+v", issues)
}

// Since when a folder was not looked into is said of that folder, and not of its path: one that
// comes to the path later can have what went missing at that time.
//
// Validates: R-2.4.12
func TestRunOnce_AFolderThatCannotBeReadIsNotTheOneThatWasThereBefore(t *testing.T) {
	t.Parallel()

	for how, isSeenThere := range map[string]bool{"as it is hidden": false, "before": true} {
		t.Run("moved "+how, func(t *testing.T) {
			t.Parallel()
			d := newSavedByApp(t, false, map[string]string{"x/in": "1", "moved": "2"})
			there := d.remote.tree()
			d.rename("x", "old: folder")
			require.NoError(t, os.Mkdir(filepath.Join(d.root, "x"), 0o700))
			if isSeenThere {
				d.rename("moved", "x/moved: here")
			}
			runScenarioPassTwice(t, d.eng)
			require.Equal(t, there, d.remote.tree())
			if !isSeenThere {
				d.rename("moved", "x/moved")
			}

			makeUnreadable(t, filepath.Join(d.root, "x"), 0o700)

			for range 3 {
				runScenarioPass(t, d.eng)
				assert.Equal(t, there, d.remote.tree())
			}
		})
	}
}

// twinTest is a test of two names that have one stored form, on a disk that keeps the two apart.
func twinTest(t *testing.T) {
	t.Helper()
	syncfixture.SkipUnlessByteExactNames(t)
	if !synctest.NamesCoexist(t, "k", "K") {
		t.Skip("the volume takes two names that differ in case for one")
	}
}

// Validates: R-2.4.12, R-2.13.2
//
// What else is found of the path of two such names leaves it known that one of them is a folder that
// was not looked into.
func TestRunOnce_AnotherFindingAtThePathOfTwinsLeavesAFolderUnread(t *testing.T) {
	t.Parallel()

	for name, find := range map[string]func(t *testing.T, d *savedByApp){
		"a third name that differs in case": func(_ *testing.T, d *savedByApp) { d.write("CAF\u00c9", "third") },
		"a file that cannot be read": func(t *testing.T, d *savedByApp) {
			t.Helper()
			makeUnreadable(t, filepath.Join(d.root, syncfixture.NfcCafe), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			twinTest(t)
			d := newSavedByApp(t, false, map[string]string{syncfixture.NfcCafe: "1", "moved": "2"})
			require.NoError(t, os.Mkdir(filepath.Join(d.root, syncfixture.NfdCafe), 0o700))
			d.rename("moved", syncfixture.NfdCafe+"/moved")
			d.write(syncfixture.NfcCafe, "edited")
			find(t, d)

			for range 3 {
				runScenarioPass(t, d.eng)
				assert.Contains(t, d.remote.tree(), "moved")
			}

			assert.Empty(t, d.remote.deletes)
			issues, err := d.eng.store.ListObservationIssues(t.Context())
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(issues, func(issue syncdomain.ObservationIssueRow) bool {
				return issue.Path == syncfixture.NfcCafe && issue.IssueType == syncdomain.IssueCaseCollision
			}), "that the names collide is told whatever else is: %+v", issues)
		})
	}
}

// Validates: R-2.4.12, R-2.13.2
//
// A folder that is not looked into any more because another has its name can have what went missing
// at that time, also when its path was one of a folder that could not be looked into before.
func TestRunOnce_ATwinHidesWhatIsInAFolderFromThenOn(t *testing.T) {
	t.Parallel()

	for how, isSeenThere := range map[string]bool{"as it is hidden": false, "before": true} {
		t.Run("moved "+how, func(t *testing.T) {
			t.Parallel()
			twinTest(t)
			d := newSavedByApp(t, false, map[string]string{syncfixture.NfcCafe + "/in": "1", "moved": "2"})
			there := d.remote.tree()
			d.rename(syncfixture.NfcCafe, "old: folder")
			require.NoError(t, os.Mkdir(filepath.Join(d.root, syncfixture.NfcCafe), 0o700))
			if isSeenThere {
				d.rename("moved", syncfixture.NfcCafe+"/moved: here")
			}
			runScenarioPassTwice(t, d.eng)
			require.Equal(t, there, d.remote.tree())
			if !isSeenThere {
				d.rename("moved", syncfixture.NfcCafe+"/moved")
			}

			require.NoError(t, os.Mkdir(filepath.Join(d.root, syncfixture.NfdCafe), 0o700))

			for range 3 {
				runScenarioPass(t, d.eng)
				assert.Equal(t, there, d.remote.tree())
			}
		})
	}
}
