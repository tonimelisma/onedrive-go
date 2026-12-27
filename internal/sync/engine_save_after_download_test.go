package sync

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The user saves a file in the moment between a download taking its name and
// sync's record of it. What sync records is the download, so the next pass finds
// the save and uploads it, also when it is as long as the download.
//
// Validates: R-2.2.4
func TestRunOnce_ASaveOverADownloadJustPutInPlaceIsUploaded(t *testing.T) {
	t.Parallel()

	inPlace := func(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }
	replacing := func(path, content string) error {
		if err := inPlace(path+"~", content); err != nil {
			return err
		}

		return os.Rename(path+"~", path)
	}
	for name, save := range map[string]struct {
		how     func(path, content string) error
		content string
	}{
		"as long, in place":           {inPlace, "mine"},
		"as long, with the time kept": {overwriteKeepingTime, "mine"},
		"as long, as a new file":      {replacing, "mine"},
		"another length":              {inPlace, "mine, longer"},
		"another length, a new one":   {replacing, "mine, longer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "old1")
			eng, syncRoot := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)

			remote.putFileAt(t, "a.txt", "old2")
			saved := false
			eng.armExecCrash(func(point string) error {
				if point != syncdomain.CrashPointDownloadRenamed || saved {
					return nil
				}
				saved = true

				return save.how(filepath.Join(syncRoot, "a.txt"), save.content)
			})
			runScenarioPass(t, eng)
			require.True(t, saved)
			// Long enough for a scan to trust a file that is as recorded.
			installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(time.Hour)))
			runScenarioPass(t, eng)

			assert.Equal(t, map[string]string{"a.txt": save.content}, remote.tree())
			assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// The user edits a file in the moment between sync's move of it and the record of
// the move, and the edit keeps the file's size and sets its time back. The change
// time recorded is the move's, so the next pass finds the edit.
//
// Validates: R-2.2.4, R-2.17.3
func TestRunOnce_AnEditOfAFileJustMovedIsUploaded(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "old1")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	remote.move("item-a", "root", "b.txt")
	edited := false
	eng.armExecCrash(func(point string) error {
		if point != syncdomain.CrashPointLocalMoveDone || edited {
			return nil
		}
		edited = true

		return overwriteKeepingTime(filepath.Join(syncRoot, "b.txt"), "mine")
	})
	runScenarioPass(t, eng)
	require.True(t, edited)
	installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(time.Hour)))
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"b.txt": "mine"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}

// The user edits a file between sync's look at it and its move of it, and the edit
// keeps the file's size and sets its time back. The move carries the edit, and
// what it records does not vouch for the file, so the next pass finds the edit.
//
// Validates: R-2.2.4, R-2.17.3
func TestRunOnce_AnEditOfAFileAboutToBeMovedIsUploaded(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "old1")
	remote.addFile(t, "item-b", "root", "b.txt", "other")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(time.Hour)))
	runScenarioPass(t, eng)

	// The move of a.txt waits for the one that frees its new name.
	remote.move("item-b", "root", "c.txt")
	remote.move("item-a", "root", "b.txt")
	edited := false
	eng.armExecCrash(func(point string) error {
		if point != syncdomain.CrashPointLocalMoveDone || edited {
			return nil
		}
		edited = true

		return overwriteKeepingTime(filepath.Join(syncRoot, "a.txt"), "mine")
	})
	runScenarioPass(t, eng)
	require.Equal(t, map[string]string{"b.txt": "mine", "c.txt": "other"}, harnessLocalTree(t, syncRoot))
	installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(2*time.Hour)))
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"b.txt": "mine", "c.txt": "other"}, remote.tree())
	requireScenarioQuietPlan(t, eng)
}

// An edit that sync has missed, since the file still looks as recorded: the check
// that keeps a changed file from being replaced, deleted or sent as another one
// finds it, and the next look reads the file. Each side would keep its own for
// ever otherwise, and no pass would say so.
//
// Validates: R-2.2.4, R-2.2.5
func TestRunOnce_AMissedEditThatACheckFindsIsReadByTheNextLook(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		online func(t *testing.T, remote *moveScenarioRemote)
		want   []string
	}{
		"a new version on OneDrive": {
			online: func(t *testing.T, remote *moveScenarioRemote) { t.Helper(); remote.putFileAt(t, "a.txt", "old2") },
			want:   []string{"mine", "old2"},
		},
		"deleted on OneDrive": {
			online: func(_ *testing.T, remote *moveScenarioRemote) { remote.remove("item-a") },
			want:   []string{"mine"},
		},
		"moved, then a new version": {
			online: func(t *testing.T, remote *moveScenarioRemote) {
				t.Helper()
				remote.move("item-a", "root", "b.txt")
				remote.putFileAt(t, "b.txt", "old2")
			},
			want: []string{"mine", "old2"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-a", "root", "a.txt", "old1")
			remote.addFile(t, "item-z", "root", "z.txt", "other")
			eng, syncRoot := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			changeContentUnseen(t, eng, syncRoot, "a.txt", "mine")

			tc.online(t, remote)
			for hours := range 3 {
				installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(time.Duration(hours+1)*time.Hour)))
				runScenarioPass(t, eng)
			}

			here := harnessLocalTree(t, syncRoot)
			assert.Equal(t, remote.tree(), here)
			delete(here, "z.txt")
			assert.ElementsMatch(t, tc.want, slices.Collect(maps.Values(here)), "nobody's content is lost")
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// overwriteKeepingTime writes content over the file at path and sets the file's
// time back to what it was, as `rsync --inplace --times` can.
func overwriteKeepingTime(path, content string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if err = os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("set the time of %s: %w", path, err)
	}

	return nil
}
