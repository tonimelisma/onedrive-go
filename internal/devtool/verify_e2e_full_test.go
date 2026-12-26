package devtool

import (
	"bytes"
	"context"
	"go/build"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runE2EFullForTest(t *testing.T, runner *fakeRunner) (VerifySummary, string, error) {
	t.Helper()

	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:        t.TempDir(),
		Profile:         VerifyE2EFull,
		E2ELogDir:       filepath.Join(t.TempDir(), "e2e-logs"),
		SummaryJSONPath: summaryPath,
		Stdout:          stdout,
		Stderr:          stderr,
	})

	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)
	assert.Equal(t, err != nil, len(stepFailuresInLog(stderr.String())) > 0,
		"a failed step leaves a record")

	return summary, stdout.String(), err
}

// Validates: R-6.10.28
//
// A test file's build line is its lane, and the nightly's suite holds both
// lanes: a test file of e2e/ that its build leaves out would hold tests
// nobody runs.
func TestEveryE2ETestFileIsBuiltForTheFullSuite(t *testing.T) {
	t.Parallel()

	fullBuild := build.Default
	fullBuild.BuildTags = strings.Fields(fullE2EBuildTags)
	fullBuild.ToolTags = append(slices.Clone(build.Default.ToolTags), "race")
	files := 0
	require.NoError(t, filepath.WalkDir(filepath.Join(repoRootForTest(t), e2eDirName),
		func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return err
			}
			files++
			built, matchErr := fullBuild.MatchFile(filepath.Dir(path), entry.Name())
			require.NoError(t, matchErr)
			assert.True(t, built, "the full suite's build leaves out %s", entry.Name())

			return nil
		}))
	assert.Positive(t, files)
}

// Validates: R-6.10.26
//
// A failed suite is red under the names of its failed tests and is not rerun.
func TestRunVerifyE2EFullNamesEveryFailedTestOfTheSuite(t *testing.T) {
	t.Parallel()

	failed := []string{"TestE2E_Edge_RapidFileChurn", "TestE2E_SyncWatch_PauseResume"}
	runner := &fakeRunner{
		runErrByKey: map[string]error{goCommandKey(fullE2EArgs()): assert.AnError},
		runStdoutFunc: func(args []string) string {
			if slices.Equal(args, fullE2EArgs()) {
				return rawFailLines(failed...)
			}

			return passingGoTestOutput(args)
		},
	}

	summary, stdout, err := runE2EFullForTest(t, runner)
	require.ErrorContains(t, err, string(fullE2EStepName))
	require.Len(t, runner.runCommands, len(e2ePreflights(true))+1)
	assert.Equal(t, verifySummaryStatusFail, summary.Status)
	assert.Equal(t, failed, requireVerifySummaryStep(t, summary, fullE2EStepName).FailedTests)
	for _, test := range failed {
		assert.Contains(t, stdout, "failed test: "+test)
	}
}

// Validates: R-6.10.26
//
// A suite that ran no test passed while verifying nothing, which go test
// reports as success.
func TestRunVerifyE2EFullFailsASuiteThatRanNoTests(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if slices.Equal(args, fullE2EArgs()) {
				return "testing: warning: no tests to run\nPASS\nok  \t" + testE2EPackage + "\t0.101s [no tests to run]\n"
			}

			return passingGoTestOutput(args)
		},
	}

	summary, _, err := runE2EFullForTest(t, runner)
	require.ErrorContains(t, err, "full-e2e matched no tests")
	assert.Equal(t, verifySummaryStatusFail, requireVerifySummaryStep(t, summary, fullE2EStepName).Status)
}

// Validates: R-6.10.26
//
// A preflight failure means the account or the fixtures are unusable, so the
// suite does not run; the summary still lists it, as not run and with the
// reason, so a reader can tell "did not run" from "absent".
func TestRunVerifyE2EFullRecordsTheSuiteNotRunAfterAPreflightFailure(t *testing.T) {
	t.Parallel()

	for i, preflight := range e2ePreflights(true) {
		t.Run(string(preflight.stepName), func(t *testing.T) {
			t.Parallel()

			runner := &fakeRunner{runErrByKey: map[string]error{goCommandKey(preflight.args): assert.AnError}}

			summary, stdout, err := runE2EFullForTest(t, runner)
			require.ErrorIs(t, err, errE2EPreflight)
			require.Len(t, runner.runCommands, i+1)
			suite := requireVerifySummaryStep(t, summary, fullE2EStepName)
			assert.Equal(t, verifySummaryStatusNotRun, suite.Status)
			assert.Equal(t, string(preflight.stepName)+" failed", suite.Error)
			assert.Contains(t, stdout, "full-e2e: "+verifySummaryStatusNotRun)
		})
	}
}

// Validates: R-6.10.26
//
// The auth preflight skips when Microsoft reports a read-only window: the
// lane could not run. Recording that as a pass would claim a verification
// that did not happen.
func TestRunVerifyRecordsASkippedAuthPreflightAsSkipped(t *testing.T) {
	t.Parallel()

	authKey := goCommandKey(e2ePreflightArgs(fastE2EBuildTags, authPreflightTestName))
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if goCommandKey(args) != authKey {
				return passingGoTestOutput(args)
			}

			return "=== RUN   " + authPreflightTestName + "\n" +
				"    --- SKIP: " + authPreflightTestName + "/personal_example (0.20s)\n" +
				"--- PASS: " + authPreflightTestName + " (0.20s)\n"
		},
	}

	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")
	stdout := &bytes.Buffer{}
	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:        t.TempDir(),
		Profile:         VerifyE2E,
		E2ELogDir:       filepath.Join(t.TempDir(), "e2e-logs"),
		SummaryJSONPath: summaryPath,
		Stdout:          stdout,
		Stderr:          &bytes.Buffer{},
	})
	require.NoError(t, err)

	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)
	assert.Equal(t, verifySummaryStatusSkipped, requireVerifySummaryStep(t, summary, authPreflightStepName).Status)
	assert.Contains(t, stdout.String(), authPreflightSkippedNotice)
	assert.Contains(t, stdout.String(), string(authPreflightStepName)+": "+verifySummaryStatusSkipped)
}

// Validates: R-6.10.26
//
// With one test account a fixture preflight has no shared item to check and
// skips. The summary and the log say so, and the live tests still run.
func TestRunVerifyRecordsASkippedFixturePreflightAsSkipped(t *testing.T) {
	t.Parallel()

	fixtureKey := goCommandKey(e2ePreflightArgs(fastE2EBuildTags, fastE2EFixturePreflight))
	ranTheSuite := false
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			ranTheSuite = ranTheSuite || goCommandKey(args) == goCommandKey(fastE2EArgs())
			if goCommandKey(args) != fixtureKey {
				return passingGoTestOutput(args)
			}

			return "=== RUN   TestE2E_FixturePreflight_Fast\n--- SKIP: TestE2E_FixturePreflight_Fast (0.00s)\nPASS\n" +
				"ok  \tgithub.com/tonimelisma/onedrive-go/e2e\t3.210s\n"
		},
	}

	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")
	stdout := &bytes.Buffer{}
	require.NoError(t, RunVerify(t.Context(), runner, &VerifyOptions{
		RepoRoot:        t.TempDir(),
		Profile:         VerifyE2E,
		E2ELogDir:       filepath.Join(t.TempDir(), "e2e-logs"),
		SummaryJSONPath: summaryPath,
		Stdout:          stdout,
		Stderr:          &bytes.Buffer{},
	}))

	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)
	assert.Equal(t, verifySummaryStatusSkipped, requireVerifySummaryStep(t, summary, fastFixturePreflightStepName).Status)
	assert.Contains(t, stdout.String(), "no test of two accounts, or of anything shared, runs")
	assert.True(t, ranTheSuite, "the tests that need one account still run")
}
