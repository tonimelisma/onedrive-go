package devtool

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ciJobSetupAllowance is the time a CI job spends outside go test's deadlines:
// checkout, the toolchain download, compiling devtool and the test binaries,
// the credential steps and the artifact uploads.
const ciJobSetupAllowance = 10 * time.Minute

// Validates: R-6.10.26
//
// When a job's timeout-minutes ends a run before go test's own deadline does,
// the log has no goroutine dump naming the hung test and devtool never writes
// its summary. So every go test deadline a job's profile can start for an
// event, in the worst case, plus the job's setup, must fit inside the job's
// timeout for that event. The e2e job runs the integration tests, then the
// fast tier on a pull request and e2e-full on the schedule; its timeout is
// one value for each.
func TestCIJobTimeoutsCoverEveryGoTestDeadline(t *testing.T) {
	t.Parallel()

	workflow, err := os.ReadFile(filepath.Join(repoRootForTest(t), ciWorkflowPath))
	require.NoError(t, err)

	integration := profileGoTestDeadlines(t, &fakeRunner{}, VerifyIntegration)
	cases := []struct {
		job       string
		event     string
		deadlines time.Duration
	}{
		{job: "verify-unit", event: ciEventPullRequest, deadlines: profileGoTestDeadlines(t, &fakeRunner{}, VerifyQuick)},
		{job: ciRaceJob, event: ciEventPush, deadlines: profileGoTestDeadlines(t, &fakeRunner{}, VerifyRace)},
		{job: "verify-full", event: ciEventSchedule, deadlines: profileGoTestDeadlines(t, &fakeRunner{}, VerifyPublic)},
		{job: "stress", event: ciEventSchedule, deadlines: profileGoTestDeadlines(t, &fakeRunner{}, VerifyStress)},
		{job: nightlySeedsJob, event: ciEventSchedule, deadlines: profileGoTestDeadlines(t, &fakeRunner{}, VerifySeeds)},
		{job: "e2e", event: ciEventPullRequest, deadlines: integration + profileGoTestDeadlines(t, &fakeRunner{}, VerifyE2E)},
		{job: "e2e", event: ciEventSchedule, deadlines: integration + profileGoTestDeadlines(t, &fakeRunner{}, VerifyE2EFull)},
	}
	for _, tc := range cases {
		timeout := ciJobTimeout(t, string(workflow), tc.job, tc.event)
		assert.LessOrEqualf(t, tc.deadlines+ciJobSetupAllowance, timeout,
			"job %s on %s: go test deadlines %s plus %s of setup exceed its timeout-minutes %s",
			tc.job, tc.event, tc.deadlines, ciJobSetupAllowance, timeout)
	}
}

// ciLintJobSetupAllowance is the time the lint job spends before the linter
// starts: checkout, the toolchain, the linter's download, the vulnerability
// scan and compiling devtool. Its recorded runs take under a minute there.
const ciLintJobSetupAllowance = 5 * time.Minute

// Validates: R-6.10.26
//
// A linter that hangs on a CI runner is ended by its own deadline, and its
// message says so, only when the lint job's timeout-minutes leaves room for
// that deadline plus the steps before it. At an equal number the job ends
// first and the log names no cause. Each leg of the job runs one lint pass
// (TestCILintJobRunsEveryLintPass), so one linter deadline is what a leg can
// start; a leg that ran every pass would need their sum.
func TestCILintJobTimeoutCoversTheLintersDeadline(t *testing.T) {
	t.Parallel()

	workflow, err := os.ReadFile(filepath.Join(repoRootForTest(t), ciWorkflowPath))
	require.NoError(t, err)

	passes, err := resolveLintPasses(lintPasses()[0].name)
	require.NoError(t, err)
	deadline := time.Duration(len(passes)) * lintTimeoutForCores(unitTestReferenceCores)
	for _, event := range []string{ciEventPullRequest, ciEventPush} {
		timeout := ciJobTimeout(t, string(workflow), "verify-lint", event)
		assert.LessOrEqualf(t, deadline+ciLintJobSetupAllowance, timeout,
			"job verify-lint on %s: the linter's deadline %s plus %s of setup exceed its timeout-minutes %s",
			event, deadline, ciLintJobSetupAllowance, timeout)
	}
}

// profileGoTestDeadlines runs one profile against the fake runner and sums the
// -timeout of every go test it started. A go test that runs tests without an
// explicit deadline fails the test: its deadline would be go test's default,
// which nothing here accounts for.
func profileGoTestDeadlines(t *testing.T, runner *fakeRunner, profile VerifyProfile) time.Duration {
	t.Helper()

	repoRoot := newFakeE2ERepo(t)
	writeCoverageRequirement(t, repoRoot, testCoverageRequirement)
	coverFile := filepath.Join(repoRoot, "cover.out")
	runner.outputs = map[string][]byte{
		"go tool cover -func=" + coverFile: []byte("total:\t(statements)\t90.0%\n"),
	}
	summaryPath := filepath.Join(t.TempDir(), "verify-summary.json")

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:     repoRoot,
		Profile:      profile,
		CoverageFile: coverFile,
		// The CI runners have at least the reference core count, so every
		// deadline that scales with the cores is derived for it, whatever
		// host runs this test.
		Cores:           unitTestReferenceCores,
		E2ELogDir:       filepath.Join(t.TempDir(), "e2e-logs"),
		SummaryJSONPath: summaryPath,
		Stdout:          &bytes.Buffer{},
		Stderr:          &bytes.Buffer{},
	})
	require.NoError(t, err, "profile %s", profile)

	commands := append(append([]recordedCommand{}, runner.runCommands...), runner.combinedCommands...)
	var total time.Duration
	for _, command := range commands {
		if command.name != goCommandName || len(command.args) == 0 || command.args[0] != goTestSubcommand ||
			slices.Contains(command.args, "-c") {
			continue
		}

		total += goTestDeadline(t, command.args)
	}

	return total
}

func goTestDeadline(t *testing.T, args []string) time.Duration {
	t.Helper()

	for _, arg := range args {
		value, ok := strings.CutPrefix(arg, "-timeout=")
		if !ok {
			continue
		}

		deadline, err := time.ParseDuration(value)
		require.NoError(t, err, "parse %s", arg)

		return deadline
	}

	require.Failf(t, "go test without an explicit deadline", "go %s", strings.Join(args, " "))

	return 0
}

// ciJobTimeout reads one job's timeout-minutes for an event through the
// reader the nightly's bound uses.
func ciJobTimeout(t *testing.T, workflow string, job string, event string) time.Duration {
	t.Helper()

	for _, candidate := range ciWorkflowJobs(workflow) {
		if candidate.name != job {
			continue
		}
		timeout, err := candidate.timeoutOn(event)
		require.NoError(t, err)

		return timeout
	}

	require.Failf(t, "job not found", "job %s in %s", job, ciWorkflowPath)

	return 0
}
