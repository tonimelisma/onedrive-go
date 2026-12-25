package syncdecide

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-6.10.25
//
// A failing seed logs one command that replays it from this package.
func TestLogSeedReplayOnFailure_TheDecisionsFamilyReplaysInThisPackage(t *testing.T) {
	t.Parallel()

	const test = "TestModel_RandomHistories"
	failing := &syncfixture.FakeSeedReplayTB{TestName: test + "/some mix", HasFailed: true}
	syncfixture.LogSeedReplayOnFailure(failing, syncfixture.DecideSeedVars().Single, 7003)
	failing.End()
	require.Len(t, failing.Logs(), 1)
	command, found := strings.CutPrefix(failing.Logs()[0], syncfixture.SeedReplayPrefix)
	require.True(t, found)
	replay := syncfixture.ParseSeedReplayCommand(t, command)
	require.Contains(t, replay.Assignments, "ONEDRIVE_GO_DECIDE_SEED=7003")
	require.Equal(t, "^"+test+"$", replay.RunPattern)
	require.Contains(t, syncfixture.PackageTestSources(t), "func "+test+"(t *testing.T)")
	syncfixture.AssertIsThisPackage(t, replay.Pkg)
}
