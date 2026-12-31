package sync

import (
	"io/fs"
	"path/filepath"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The move-and-recreate scenarios (newRecreateScenarioEngine) run on the
// host's volume, which on Linux is byte-exact. Several of them make a name
// pair OneDrive takes for one name, such as a folder renamed here to x2
// while OneDrive makes X2, and on a case-insensitive volume (macOS by
// default) those two names are one entry here too, which changes what the
// engine meets. Run on Linux alone, a defect that shows only there reached
// main and failed the macOS nightly. A test can run a scenario on an
// emulated case-insensitive volume instead (synctest.CaseInsensitive), as it
// runs one under a dispatch order (runUnderDispatchOrder).

//nolint:gochecknoglobals // a registry test engines consult by test name, as registeredDispatchOrders is
var registeredScenarioVolumes stdsync.Map

// scenarioVolume is the emulated volume registered for a test.
type scenarioVolume struct {
	// used says that the test has put an engine on it (registeredScenarioVolume).
	used atomic.Bool
}

// runOnCaseInsensitiveVolume runs fn as t with every scenario engine it
// builds on an emulated case-insensitive volume. A test that builds its engine
// on the host's volume is skipped there (skipOffTheScenarioVolume).
func runOnCaseInsensitiveVolume(t *testing.T, fn func(*testing.T)) {
	t.Helper()

	registeredScenarioVolumes.Store(t.Name(), &scenarioVolume{})
	t.Cleanup(func() { registeredScenarioVolumes.Delete(t.Name()) })
	fn(t)
}

// requireNamesAVolumeCanHold fails a scenario that left two names in one
// folder that its emulated volume takes for one: the test wrote them itself,
// past the emulation, and on a real such volume the write fails.
func requireNamesAVolumeCanHold(t *testing.T, syncRoot string) {
	t.Helper()

	if scenarioVolumeOf(t) == nil {
		return
	}
	t.Cleanup(func() {
		held := make(map[string]string)
		require.NoError(t, filepath.WalkDir(syncRoot, func(name string, _ fs.DirEntry, err error) error {
			key := filepath.Join(filepath.Dir(name), strings.ToLower(filepath.Base(name)))
			if other, taken := held[key]; taken {
				assert.Fail(t, "a case-insensitive volume cannot hold both names", "%s and %s: call skipUnlessNamesCoexist", other, name)
			}
			held[key] = name

			return err
		}))
	})
}

// skipUnlessNamesCoexist skips a scenario that needs a and b as two entries of
// one folder, on the host's volume or the emulated one.
func skipUnlessNamesCoexist(t *testing.T, a, b string) {
	t.Helper()

	if scenarioVolumeOf(t) != nil {
		t.Skipf("skipping: a case-insensitive volume cannot hold %q and %q as separate files", a, b)
	}
	synctest.SkipUnlessNamesCoexist(t, a, b)
}

// registeredScenarioVolume is the filesystem emulation registered for t or an
// ancestor, for the engine t builds now, nil for the host's volume.
func registeredScenarioVolume(t *testing.T) func(synctree.Handle) synctree.Handle {
	t.Helper()

	volume := scenarioVolumeOf(t)
	if volume == nil {
		return nil
	}
	volume.used.Store(true)

	return synctest.CaseInsensitive
}

// skipOffTheScenarioVolume skips a test that is run on an emulated volume and
// has no engine on it: it is what the test did when it ran by itself. A child
// process plays it all the same, as its parent takes a skipped test for one
// that did not run (synctest.RequireChildPassed).
func skipOffTheScenarioVolume(t *testing.T) {
	t.Helper()

	if volume := scenarioVolumeOf(t); volume != nil && !volume.used.Load() && !synctest.InChild(t) {
		t.Skip("a repeat: this engine is on the host's volume, as when the test runs by itself")
	}
}

func scenarioVolumeOf(t *testing.T) *scenarioVolume {
	t.Helper()

	for name := t.Name(); name != ""; name = parentTestName(name) {
		if registered, ok := registeredScenarioVolumes.Load(name); ok {
			volume, isVolume := registered.(*scenarioVolume)
			require.True(t, isVolume)

			return volume
		}
	}

	return nil
}

// Validates: R-6.10.31
//
// The run on the emulated volume plays a scenario only where it can end in
// another way than the scenario by itself.
func TestCaseInsensitiveVolume_SkipsWhatIsNotOnIt(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		scenario func(t *testing.T)
		skipped  bool
	}{
		"an engine on the host's volume": {func(t *testing.T) { //nolint:thelper // a test body, like a t.Run subtest
			newTestEngine(t, &syncfixture.EngineMockClient{})
		}, true},
		"an engine on the emulated one, and another beside it": {func(t *testing.T) { //nolint:thelper // a test body, like a t.Run subtest
			newRecreateScenarioEngine(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)))
			newTestEngine(t, &syncfixture.EngineMockClient{})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var skipped bool
			t.Run("run", func(t *testing.T) {
				t.Cleanup(func() { skipped = t.Skipped() })
				runOnCaseInsensitiveVolume(t, tt.scenario)
			})
			assert.Equal(t, tt.skipped, skipped)
		})
	}
}

// Validates: R-2.17.6
//
// The two scenarios that failed on macOS, run on an emulated
// case-insensitive volume in every tier: a folder OneDrive made at a name
// that, here, a folder whose rename waits holds in another case is not made
// into that folder.
func TestCaseInsensitiveVolume_AFolderOneDriveMadeAtAHeldFoldersNameWaits(t *testing.T) {
	t.Parallel()

	for _, scenario := range []func(*testing.T){
		TestRunOnce_AFileEditedHereThatBothSidesMovedStaysOneItem,
		TestRunOnce_AFileWhoseMoveWaitsKeepsItsSyncedRowAndIsNeverCopied,
	} {
		t.Run(testFuncName(scenario), func(t *testing.T) {
			t.Cleanup(func() { assert.False(t, t.Skipped(), "the scenario is not on the emulated volume") })
			runOnCaseInsensitiveVolume(t, scenario)
		})
	}
}

// caseInsensitiveSampleStride is the share of the scenarios a run outside the
// full tier re-runs on the emulated volume (syncfixture.FullTier), as
// reverseDispatchSampleStride is for the reversed re-run.
const caseInsensitiveSampleStride = 8

// Validates: R-2.17.6, R-2.13.2, R-6.10.31
//
// The emulation gives a name the entry that a case-insensitive volume finds
// for it. On such a volume (macOS's default) every scenario has met that by
// itself, and there is nothing left to emulate.
func TestCaseInsensitiveVolume_RunOnceScenariosPass(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	if !synctest.NamesCoexist(t, "k", "K") {
		t.Skip("a repeat: the host's volume is case-insensitive, and every scenario runs on it by itself")
	}

	stride := 1
	if !syncfixture.FullTier() {
		stride = caseInsensitiveSampleStride
	}
	for i, scenario := range runOnceScenarios() {
		if i%stride != 0 {
			continue
		}
		t.Run(scenario.Name, func(t *testing.T) {
			runOnCaseInsensitiveVolume(t, scenario.F)
		})
	}
}
