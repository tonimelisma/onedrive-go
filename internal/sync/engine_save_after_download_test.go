package sync

import (
	"os"
	"path/filepath"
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
		"as long, in place":         {inPlace, "mine"},
		"as long, as a new file":    {replacing, "mine"},
		"another length":            {inPlace, "mine, longer"},
		"another length, a new one": {replacing, "mine, longer"},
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
