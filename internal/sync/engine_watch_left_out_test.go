package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// refusingWatcher is the system's watcher, which cannot watch the folder named
// refused while refuses says so.
type refusingWatcher struct {
	*fsnotify.Watcher

	refused string
	refuses *atomic.Bool
}

func (w refusingWatcher) Add(name string) error {
	if w.refuses.Load() && filepath.Base(name) == w.refused {
		return fmt.Errorf("add %s: %w", name, syscall.EPERM)
	}
	if err := w.Watcher.Add(name); err != nil {
		return fmt.Errorf("add %s: %w", name, err)
	}

	return nil
}

func (w refusingWatcher) Events() <-chan fsnotify.Event { return w.Watcher.Events }
func (w refusingWatcher) Errors() <-chan error          { return w.Watcher.Errors }

// leftOutFolder is a folder that the scan a watch starts with leaves out, or
// cannot watch.
type leftOutFolder struct {
	name string
	// leaveOut makes the folder, with two.txt in it, and what keeps sync or the
	// watch out of it, and endIt ends that.
	folder   string
	leaveOut func(t *testing.T, w *longWatch)
	endIt    func(t *testing.T, w *longWatch)
	// beside is what else is synced in the end.
	beside map[string]string
}

func leftOutFolders() []leftOutFolder {
	var refuses atomic.Bool // of the last one alone
	composed, decomposed := syncfixture.NfcCafe, syncfixture.NfdCafe

	return []leftOutFolder{
		{
			name: "it has the name of a synced folder, which is renamed", folder: composed,
			leaveOut: func(t *testing.T, w *longWatch) {
				t.Helper()
				syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)
				require.NoError(t, os.Mkdir(filepath.Join(w.here, decomposed), 0o700))
				w.save(decomposed+"/one.txt", "one\n")
				runScenarioPass(t, w.eng)
				require.NoError(t, os.Mkdir(filepath.Join(w.here, composed), 0o700))
				w.save(composed+"/two.txt", "two\n")
			},
			endIt: func(t *testing.T, w *longWatch) {
				t.Helper()
				require.NoError(t, os.Rename(filepath.Join(w.here, decomposed), filepath.Join(w.here, "away")))
			},
			beside: map[string]string{"away": "/", "away/one.txt": "one\n"},
		},
		{
			name: "it has the name of a synced folder, which is deleted", folder: composed,
			leaveOut: func(t *testing.T, w *longWatch) {
				t.Helper()
				syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)
				require.NoError(t, os.Mkdir(filepath.Join(w.here, decomposed), 0o700))
				runScenarioPass(t, w.eng)
				require.NoError(t, os.Mkdir(filepath.Join(w.here, composed), 0o700))
				w.save(composed+"/two.txt", "two\n")
			},
			endIt: func(t *testing.T, w *longWatch) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.here, decomposed)))
			},
		},
		{
			name: "it cannot be read", folder: "locked",
			leaveOut: func(t *testing.T, w *longWatch) {
				t.Helper()
				if os.Geteuid() == 0 {
					t.Skip("root reads every folder")
				}
				require.NoError(t, os.Mkdir(filepath.Join(w.here, "locked"), 0o700))
				w.save("locked/two.txt", "two\n")
				require.NoError(t, os.Chmod(filepath.Join(w.here, "locked"), 0))
			},
			endIt: func(t *testing.T, w *longWatch) {
				t.Helper()
				require.NoError(t, os.Chmod(filepath.Join(w.here, "locked"), 0o700)) //nolint:gosec // a folder
				require.NoError(t, os.Mkdir(filepath.Join(w.here, "other"), 0o700))  // a change of mode starts no plan
			},
			beside: map[string]string{"other": "/"},
		},
		{
			name: "it could not be watched", folder: "refused",
			leaveOut: func(t *testing.T, w *longWatch) {
				t.Helper()
				require.NoError(t, os.Mkdir(filepath.Join(w.here, "refused"), 0o700))
				w.save("refused/two.txt", "two\n")
				refuses.Store(true)
				w.eng.hooks.observe.WatcherFactory = func() (syncobserve.FsWatcher, error) {
					watcher, err := fsnotify.NewWatcher()
					if err != nil {
						return nil, fmt.Errorf("new watcher: %w", err)
					}

					return refusingWatcher{Watcher: watcher, refused: "refused", refuses: &refuses}, nil
				}
			},
			endIt: func(t *testing.T, w *longWatch) {
				t.Helper()
				refuses.Store(false)
				require.NoError(t, os.Mkdir(filepath.Join(w.here, "other"), 0o700))
			},
			beside: map[string]string{"other": "/"},
		},
	}
}

// Once a plan's scan goes into a folder that was left out, what changes in it is
// noticed at once.
//
// Validates: R-2.8.13, R-2.12.6, R-2.13.2
func TestRunWatch_AFolderThatWasLeftOutIsWatchedOnceItSyncs(t *testing.T) {
	t.Parallel()

	for _, tc := range leftOutFolders() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newLongWatch(t, false)
			scanned := make(chan struct{}, 1)
			w.eng.hooks.observe.AfterSafetyScan = func() {
				select {
				case scanned <- struct{}{}:
				default:
				}
			}
			tc.leaveOut(t, w)
			w.start()
			synctest.ReceiveWithin(t, scanned, "the scan the watch starts with")

			tc.endIt(t, w)
			want := map[string]string{"kept": "kept\n", tc.folder: "/", tc.folder + "/two.txt": "two\n"}
			for name, content := range tc.beside {
				want[name] = content
			}
			w.awaitBoth(want, "it syncs once nothing keeps it out")

			w.save(tc.folder+"/two.txt", "two, changed\n")
			want[tc.folder+"/two.txt"] = "two, changed\n"
			w.awaitBoth(want, "a later change in it is noticed")
			w.stop()
		})
	}
}
