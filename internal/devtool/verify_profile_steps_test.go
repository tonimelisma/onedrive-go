package devtool

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.26
//
// A profile that stops at its first failure lists the steps it did not reach,
// and why: a summary that ended at the failed step read as if the profile had
// no others.
func TestRunVerify_AProfileThatStopsListsTheStepsItDidNotReach(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		profile VerifyProfile
		failing string
		failed  verifyStepName
		notRun  []verifyStepName
	}{
		{
			profile: VerifyQuick, failing: "go build ./...", failed: buildStepName,
			notRun: []verifyStepName{taggedVetStepName, shortUnitTestsStepName},
		},
		{
			profile: VerifyE2EFull, failing: goCommandKey(e2ePreflightArgs(fastE2EBuildTags, authPreflightTestName)), failed: authPreflightStepName,
			notRun: []verifyStepName{fastFixturePreflightStepName, fullFixturePreflightStepName, fullE2EStepName},
		},
	} {
		t.Run(string(tc.profile), func(t *testing.T) {
			t.Parallel()

			summary, err := verifySummaryOf(t, t.Context(), &fakeRunner{runErrByKey: map[string]error{tc.failing: assert.AnError}}, tc.profile)
			require.ErrorIs(t, err, assert.AnError)

			assert.Equal(t, verifySummaryStatusFail, requireVerifySummaryStep(t, summary, tc.failed).Status)
			require.GreaterOrEqual(t, len(summary.Steps), len(tc.notRun))
			for i, step := range summary.Steps[len(summary.Steps)-len(tc.notRun):] {
				assert.Equal(t, string(tc.notRun[i]), step.Name)
				assert.Equal(t, verifySummaryStatusNotRun, step.Status, step.Name)
				assert.Equal(t, string(tc.failed)+" failed", step.Error, step.Name)
			}
		})
	}
}

// Validates: R-6.10.26
//
// A canceled run starts nothing more, in a profile that runs every step too:
// its stress steps were started against the dead context.
func TestRunVerify_ACanceledRunStartsNoStep(t *testing.T) {
	t.Parallel()

	for _, profile := range []VerifyProfile{VerifyStress, VerifyQuick, VerifyE2E} {
		t.Run(string(profile), func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			runner := &fakeRunner{}
			summary, err := verifySummaryOf(t, ctx, runner, profile)
			require.ErrorIs(t, err, context.Canceled)

			assert.Empty(t, runner.runCommands)
			require.NotEmpty(t, summary.Steps)
			for _, step := range summary.Steps {
				assert.Equal(t, verifySummaryStatusNotRun, step.Status, step.Name)
				assert.Equal(t, "run canceled", step.Error, step.Name)
			}
		})
	}
}

// verifySummaryOf runs one profile over a repository with a test marked for
// the stress lane and returns the summary it wrote.
func verifySummaryOf(
	t *testing.T, ctx context.Context, runner commandRunner, profile VerifyProfile,
) (VerifySummary, error) {
	t.Helper()

	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")
	runErr := RunVerify(ctx, runner, &VerifyOptions{
		RepoRoot:        stressRepoForTest(t),
		Profile:         profile,
		E2ELogDir:       filepath.Join(t.TempDir(), "e2e-logs"),
		SummaryJSONPath: summaryPath,
		Stdout:          &bytes.Buffer{},
		Stderr:          &bytes.Buffer{},
	})
	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)

	return summary, runErr
}
