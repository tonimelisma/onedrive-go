package sync

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// recordsNaming are the debug records with an attribute that is path, or that
// speaks of it.
func recordsNaming(capture *synctest.LogCapture, path string) []string {
	var naming []string
	for _, record := range capture.Records() {
		if record.Level != slog.LevelDebug {
			continue
		}
		line := record.Message
		names := false
		for key, value := range record.Attrs {
			names = names || value == path
			line += " " + key + "=" + value
		}
		if names {
			naming = append(naming, line)
		}
	}

	return naming
}

// What a run leaves as it is says why in the log, by its path: the mode that
// does not do it, or the folder that cannot be read. What stands like that
// every run is not logged item by item without end.
//
// Validates: R-6.6.42
func TestEngineLog_SaysWhyAnItemIsLeft(t *testing.T) {
	t.Parallel()

	t.Run("the mode", func(t *testing.T) {
		t.Parallel()

		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		remote.addFile(t, "item-new", "root", "new.txt", "new\n")
		capture, logger := synctest.NewLogCapture()
		eng, _ := newTestEngineWithLogger(t, remote.client(t), logger)
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
		require.NoError(t, err)

		assert.Contains(t, strings.Join(recordsNaming(capture, "new.txt"), "\n"), syncdomain.SyncUploadOnly.String())
	})

	t.Run("a folder that cannot be read", func(t *testing.T) {
		t.Parallel()

		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		remote.addFolder("item-d", "root", "d")
		remote.addFile(t, "item-f", "item-d", "f.txt", "f\n")
		capture, logger := synctest.NewLogCapture()
		eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
		runScenarioPass(t, eng)
		folder := scenarioLocalPath(syncRoot)("d")
		require.NoError(t, os.Chmod(folder, 0))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(folder, 0o700)) }) //nolint:gosec // the test's own folder
		if _, err := os.ReadDir(folder); err == nil {
			t.Skip("this user reads every folder")
		}
		remote.putFileAt(t, "d/f.txt", "changed\n")
		before := len(recordsNaming(capture, "d/f.txt"))
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)

		said := recordsNaming(capture, "d/f.txt")[before:]
		assert.Contains(t, strings.Join(said, "\n"), "read", "%d records", len(said))
	})

	t.Run("bounded", func(t *testing.T) {
		t.Parallel()

		const files, bound = 260, 200
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		for i := range files {
			remote.addFile(t, fmt.Sprintf("item-%d", i), "root", fmt.Sprintf("f%d.txt", i), fmt.Sprintf("%d\n", i))
		}
		capture, logger := synctest.NewLogCapture()
		eng, _ := newTestEngineWithLogger(t, remote.client(t), logger)
		run := func() map[string]int {
			seen := len(capture.Records())
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
			require.NoError(t, err)
			by := map[string]int{}
			for _, record := range capture.Records()[seen:] {
				by[record.Message]++
			}

			return by
		}
		run()
		for message, count := range run() { // when nothing is new
			assert.LessOrEqual(t, count, bound, message)
		}
	})
}
