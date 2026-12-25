package devtool

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// e2eFullCommandsBeforeBuckets is how many go test commands the e2e-full
// profile starts before its first bucket: the auth
// preflight, the fast fixture preflight, the fast suite and the full fixture
// preflight.
const e2eFullCommandsBeforeBuckets = 4

// bucketFailureOutput returns a fake go test stdout that prints a `--- FAIL:`
// line for each test named for the bucket of fakeFullE2EBuckets whose command
// runs; every other command, and a bucket with no test named, passes.
func bucketFailureOutput(t *testing.T, failedByBucket map[verifyStepName][]string) func(args []string) string {
	t.Helper()

	buckets := fakeFullE2EBuckets(t)
	return func(args []string) string {
		for _, bucket := range buckets {
			failed := failedByBucket[bucket.Name]
			if len(failed) > 0 && slices.Equal(args, fullE2EBucketCommandArgs(bucket)) {
				return rawFailLines(failed...)
			}
		}

		return passingGoTestOutput(args)
	}
}

func runE2EFullForTest(t *testing.T, runner *fakeRunner) (VerifySummary, string, error) {
	t.Helper()

	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:        newFakeE2ERepo(t),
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

// Validates: R-6.10.26
//
// A failure in the first bucket used to end the profile, so the state of the
// other two buckets stayed unknown that night, and a fix claimed for a test in
// them read as confirmed although the test never ran.
func TestRunVerifyE2EFullRunsEveryBucketAfterOneFails(t *testing.T) {
	t.Parallel()

	misc := fakeFullE2EBucket(t, fullE2EParallelMiscBucketName)
	runner := &fakeRunner{
		runErrByKey:   map[string]error{goCommandKey(fullE2EBucketCommandArgs(misc)): assert.AnError},
		runStdoutFunc: bucketFailureOutput(t, map[verifyStepName][]string{misc.Name: {"TestE2E_Edge_RapidFileChurn"}}),
	}

	summary, _, err := runE2EFullForTest(t, runner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), string(misc.Name))

	buckets := fakeFullE2EBuckets(t)
	require.Len(t, runner.runCommands, e2eFullCommandsBeforeBuckets+len(buckets))
	for i, bucket := range buckets {
		assert.Equal(t, fullE2EBucketCommandArgs(bucket), runner.runCommands[e2eFullCommandsBeforeBuckets+i].args)
	}

	assert.Equal(t, verifySummaryStatusFail, summary.Status)
	require.Len(t, summary.E2EFullBuckets, len(buckets))
	assert.Equal(t,
		[]string{verifySummaryStatusFail, verifySummaryStatusPass, verifySummaryStatusPass},
		bucketStatuses(summary))
	assert.Equal(t, []string{"TestE2E_Edge_RapidFileChurn"}, summary.E2EFullBuckets[0].FailedTests)
}

// Validates: R-6.10.26
//
// A bucket's -run pattern names its tests, and the fast suite runs the smoke
// tests; one that ran none of them passed while verifying nothing, which go
// test reports as success.
func TestRunVerifyE2EFullFailsASuiteThatRanNoTests(t *testing.T) {
	t.Parallel()

	serial := fakeFullE2EBucket(t, fullE2ESerialSyncBucketName)
	emptyRun := "testing: warning: no tests to run\nPASS\nok  \t" + testE2EPackage + "\t0.101s [no tests to run]\n"
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if slices.Equal(args, fullE2EBucketCommandArgs(serial)) || slices.Equal(args, fastE2EArgs()) {
				return emptyRun
			}

			return passingGoTestOutput(args)
		},
	}

	summary, _, err := runE2EFullForTest(t, runner)
	require.ErrorContains(t, err, "fast e2e matched no tests")
	require.ErrorContains(t, err, "bucket "+string(serial.Name)+": full e2e matched no tests")
	assert.Equal(t,
		[]string{verifySummaryStatusPass, verifySummaryStatusFail, verifySummaryStatusPass},
		bucketStatuses(summary))
	assert.Equal(t, verifySummaryStatusFail, requireVerifySummaryStep(t, summary, fastE2EStepName).Status)
}

// Validates: R-6.10.26
func TestRunVerifyE2EFullReportsEveryFailingBucket(t *testing.T) {
	t.Parallel()

	misc := fakeFullE2EBucket(t, fullE2EParallelMiscBucketName)
	watch := fakeFullE2EBucket(t, fullE2ESerialWatchSharedBucketName)
	runner := &fakeRunner{
		runErrByKey: map[string]error{
			goCommandKey(fullE2EBucketCommandArgs(misc)):  assert.AnError,
			goCommandKey(fullE2EBucketCommandArgs(watch)): assert.AnError,
		},
		runStdoutFunc: bucketFailureOutput(t, map[verifyStepName][]string{
			misc.Name:  {"TestE2E_Edge_RapidFileChurn", "TestE2E_Edge_InvalidFilenameRejection"},
			watch.Name: {"TestE2E_SyncWatch_PauseResume"},
		}),
	}

	summary, stdout, err := runE2EFullForTest(t, runner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), string(misc.Name))
	assert.Contains(t, err.Error(), string(watch.Name))

	require.Len(t, summary.E2EFullBuckets, len(fullE2EBucketShapes()))
	assert.Equal(t,
		[]string{verifySummaryStatusFail, verifySummaryStatusPass, verifySummaryStatusFail},
		bucketStatuses(summary))
	assert.Equal(t,
		[]string{"TestE2E_Edge_RapidFileChurn", "TestE2E_Edge_InvalidFilenameRejection"},
		summary.E2EFullBuckets[0].FailedTests)
	assert.Empty(t, summary.E2EFullBuckets[1].FailedTests)
	assert.Equal(t, []string{"TestE2E_SyncWatch_PauseResume"}, summary.E2EFullBuckets[2].FailedTests)
	assert.Contains(t, stdout, "failed test: TestE2E_Edge_InvalidFilenameRejection")
	assert.Contains(t, stdout, "failed test: TestE2E_SyncWatch_PauseResume")
}

// Validates: R-6.10.26
//
// A preflight failure means the account or the fixtures are unusable, so the
// buckets do not run; the summary still lists all three, as not run and with
// the tests discovery placed in each, so a reader can tell "did not run" from
// "absent".
func TestRunVerifyE2EFullRecordsBucketsNotRunAfterPreflightFailure(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		failing     []string
		commandsRun int
	}{
		{name: "auth preflight", failing: authE2EPreflightArgs(), commandsRun: 1},
		{name: "fast fixture preflight", failing: fastE2EPreflightArgs(), commandsRun: 2},
		{name: "full fixture preflight", failing: fullE2EPreflightArgs(), commandsRun: e2eFullCommandsBeforeBuckets},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runner := &fakeRunner{runErrByKey: map[string]error{goCommandKey(tc.failing): assert.AnError}}

			summary, stdout, err := runE2EFullForTest(t, runner)
			require.ErrorIs(t, err, errE2EPreflight)
			require.Len(t, runner.runCommands, tc.commandsRun)

			buckets := fakeFullE2EBuckets(t)
			require.Len(t, summary.E2EFullBuckets, len(buckets))
			for i, bucket := range buckets {
				assert.Equal(t, string(bucket.Name), summary.E2EFullBuckets[i].Name)
				assert.Equal(t, fullE2EBucketRunPattern(bucket.TestNames), summary.E2EFullBuckets[i].RunPattern)
				assert.Equal(t, verifySummaryStatusNotRun, summary.E2EFullBuckets[i].Status)
				assert.Contains(t, summary.E2EFullBuckets[i].Error, "preflight")
			}
			assert.Contains(t, stdout, string(buckets[0].Name)+": "+verifySummaryStatusNotRun)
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

	authKey := goCommandKey(authE2EPreflightArgs())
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

	fixtureKey := goCommandKey(fastE2EPreflightArgs())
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
