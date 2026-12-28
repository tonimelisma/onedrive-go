package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// linkedFolder is a synced drive with follow_symlinks on, whose folder l is a
// symbolic link to a folder that holds f, g and sub/h.
type linkedFolder struct {
	remote *moveScenarioRemote
	eng    *testEngine
	root   string
	// target is what the link leads to: c/x, or a folder outside the sync folder.
	target string
}

func newLinkedFolder(t *testing.T, isOutside bool) linkedFolder {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, root := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true}
	})
	target, names := filepath.Join(root, "c", "x"), filepath.Join("c", "x")
	if isOutside {
		target = filepath.Join(t.TempDir(), "x")
		names = target
	}
	require.NoError(t, os.MkdirAll(filepath.Join(target, "sub"), 0o700))
	for _, name := range []string{"f", "g", "sub/h"} {
		require.NoError(t, os.WriteFile(filepath.Join(target, name), []byte("content of "+name), 0o600))
	}
	require.NoError(t, os.Symlink(names, filepath.Join(root, "l")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "beside"), []byte("the link"), 0o600))
	runScenarioPass(t, eng)
	require.Equal(t, "content of f", remote.tree()["l/f"])

	return linkedFolder{remote: remote, eng: eng, root: root, target: target}
}

// Validates: R-2.4.6
//
// What the user deletes or renames in a folder that a followed link leads to is
// deleted and renamed on OneDrive under the link's name too, in the sync that
// sees it. Nothing behind the link is touched for that.
func TestRunOnce_AChangeBehindALinkReachesOneDrive(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]struct {
		does       func(target string) error
		goes, come []string
	}{
		"a file deleted": {
			does: func(target string) error { return os.Remove(filepath.Join(target, "f")) },
			goes: []string{"f"},
		},
		"a folder deleted": {
			does: func(target string) error { return os.RemoveAll(filepath.Join(target, "sub")) },
			goes: []string{"sub/h", "sub"},
		},
		"a file renamed": {
			does: func(target string) error {
				return os.Rename(filepath.Join(target, "f"), filepath.Join(target, "f2"))
			},
			goes: []string{"f"}, come: []string{"f2"},
		},
		"a folder renamed": {
			does: func(target string) error {
				return os.Rename(filepath.Join(target, "sub"), filepath.Join(target, "sub2"))
			},
			goes: []string{"sub/h", "sub"}, come: []string{"sub2/h", "sub2"},
		},
		"a file replaced by a folder": {
			does: func(target string) error {
				if err := os.Remove(filepath.Join(target, "f")); err != nil {
					return err //nolint:wrapcheck // the test's own
				}

				return os.MkdirAll(filepath.Join(target, "f", "in"), 0o700)
			},
			come: []string{"f/in"},
		},
	} {
		for where, isOutside := range map[string]bool{"inside the sync folder": false, "outside it": true} {
			t.Run(name+", "+where, func(t *testing.T) {
				t.Parallel()

				l := newLinkedFolder(t, isOutside)
				require.NoError(t, change.does(l.target))
				was := readTreeContents(t, l.target, true)

				runScenarioPass(t, l.eng)

				tops := []string{"l/"}
				if !isOutside {
					tops = append(tops, "c/x/")
				}
				tree := l.remote.tree()
				for _, top := range tops {
					for _, gone := range change.goes {
						assert.NotContains(t, tree, top+gone)
					}
					for _, there := range change.come {
						assert.Contains(t, tree, top+there)
					}
					assert.Equal(t, "content of g", tree[top+"g"])
				}
				assert.Equal(t, was, readTreeContents(t, l.target, true))
				requireScenarioQuietPlan(t, l.eng)
			})
		}
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// A link that leads nowhere tells nothing of what it led to: nothing under its
// name is deleted on OneDrive.
func TestRunOnce_ALinkThatLeadsNowhereDeletesNothingOnOneDrive(t *testing.T) {
	t.Parallel()

	for name, breaks := range map[string]func(l *linkedFolder) error{
		"its target is gone":     func(l *linkedFolder) error { return os.Rename(l.target, l.target+"-away") },
		"it leads to itself":     func(l *linkedFolder) error { return l.leadTo("l") },
		"nothing was ever there": func(l *linkedFolder) error { return l.leadTo("/nowhere/at/all") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLinkedFolder(t, true)
			was := l.remote.tree()
			require.NoError(t, os.Remove(filepath.Join(l.target, "f")))
			require.NoError(t, breaks(&l))

			for range 3 {
				runScenarioPass(t, l.eng)
			}

			assert.Equal(t, was, l.remote.tree())
			assert.Empty(t, l.remote.deletes)
		})
	}
}

// leadTo makes the link lead to another place.
func (l *linkedFolder) leadTo(target string) error {
	if err := os.Remove(filepath.Join(l.root, "l")); err != nil {
		return err //nolint:wrapcheck // the test's own
	}

	return os.Symlink(target, filepath.Join(l.root, "l")) //nolint:wrapcheck // the test's own
}

// Validates: R-2.4.6
//
// The link itself deleted here is deleted on OneDrive with what it led to, and
// what it led to stays here.
func TestRunOnce_ALinkDeletedHereLeavesWhatItLedTo(t *testing.T) {
	t.Parallel()

	l := newLinkedFolder(t, true)
	was := readTreeContents(t, l.target, true)
	require.NoError(t, os.Remove(filepath.Join(l.root, "l")))

	runScenarioPass(t, l.eng)

	assert.Equal(t, map[string]string{"beside": "the link"}, l.remote.tree())
	assert.Equal(t, was, readTreeContents(t, l.target, true))
}

// Validates: R-2.4.6
//
// The link leads to another folder than before: to the sync folder itself, which
// sync does not go into again, or to one with a file of the same name.
func TestRunOnce_ALinkThatLeadsElsewhere(t *testing.T) {
	t.Parallel()

	l := newLinkedFolder(t, true)
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "f"), []byte("the root's own"), 0o600))
	require.NoError(t, l.leadTo("."))

	runScenarioPass(t, l.eng)
	runScenarioPass(t, l.eng)

	assert.Equal(t, map[string]string{"beside": "the link", "f": "the root's own", "l": syncfixture.ModelFolderSentinel}, l.remote.tree())
	requireScenarioQuietPlan(t, l.eng)
}

// Validates: R-2.4.6, R-2.10.71
//
// What was changed on OneDrive under the link's name is not done behind the link.
// It is a file that waits for the user, under its own condition, and no failure.
func TestRunOnce_AChangeOnOneDriveIsNotMadeBehindALink(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		does func(t *testing.T, remote *moveScenarioRemote)
		at   string
	}{
		"an edit": {at: "l/f", does: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			item, ok := remote.itemAt("l/f")
			require.True(t, ok)
			remote.setContent(t, item.ID, "edited there")
		}},
		"a delete": {at: "l/f", does: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.deleteAt(t, "l/f")
		}},
		"a rename": {at: "l/f2", does: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.moveAt(t, "l/f", "l/f2")
		}},
		"a new file": {at: "l/new", does: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.putFileAt(t, "l/new", "new there")
		}},
		"a new folder": {at: "l/made", does: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.mkdirAt(t, "l/made")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			l := newLinkedFolder(t, true)
			was := readTreeContents(t, l.target, true)
			tc.does(t, l.remote)
			tree := l.remote.tree()

			for _, left := range []LeftWork{{StillOpen: 1}, {WillRetry: 1}} {
				report, err := l.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)

				assert.Equal(t, left, report.LeftWork(), "errors: %v", report.Errors)
				rows, err := l.eng.store.ListRetryWork(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				assert.Equal(t, tc.at, rows[0].Path)
				assert.Equal(t, syncdomain.IssueLocalBehindLink, rows[0].ConditionType)
			}
			assert.Equal(t, was, readTreeContents(t, l.target, true))
			assert.Equal(t, tree, l.remote.tree())
		})
	}
}
