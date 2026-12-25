package devtool

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stressSyncPackagePath is the import path go test reports for the sync step.
const stressSyncPackagePath = repoModulePath + "/internal/sync"

// Validates: R-6.10.8
//
// The repeated step's -run selects the tests marked to repeat and nothing
// else, in the sync tree and the multisync package alike: the names are
// anchored, so a marked test does not bring in one whose name extends its own.
func TestStressRepeatedStepRunsExactlyTheMarkedTests(t *testing.T) {
	t.Parallel()

	args := stressRepeatedCommand(unitTestReferenceCores, []string{"TestGizmo_Holds", "TestGizmo_Spins"}).args
	assert.Equal(t, []string{
		"-run", "^(TestGizmo_Holds|TestGizmo_Spins)$", "./internal/sync/...", "./internal/multisync/...",
	}, args[len(args)-4:])
}

// Validates: R-6.10.8, R-6.10.26
//
// The repeated step's go test deadline is what one pass of its members may
// cost on the cores, times the runs, times the margin, so a deadline is never
// a bare number: 75 minutes on a CI runner, and on 2 cores the small-host
// budget halved, times the same runs and margin. The runs are one constant in
// the arguments and the status line, which names the marked tests by their
// count instead of their pattern. Every deadline is a literal.
func TestStressRepeatedStepDeadlineFollowsFromItsPassBudget(t *testing.T) {
	t.Parallel()

	for cores, deadline := range map[int]string{4: "1h15m0s", 2: "7h30m0s"} {
		where := strconv.Itoa(cores) + " cores"
		command := stressRepeatedCommand(cores, []string{plantedStressMember})
		head := []string{"test", "-json", "-race", "-count=50", "-shuffle=on", "-timeout=" + deadline}
		require.GreaterOrEqual(t, len(command.args), len(head), where)
		assert.Equal(t, head, command.args[:len(head)], where)
		assert.Equal(t, "==> go "+strings.Join(head, " ")+
			" -run <tests marked //stress:repeat: 1> ./internal/sync/... ./internal/multisync/...\n", command.statusLine, where)
	}
	assert.Equal(t, 50, stressRepeatRuns)
	assert.Equal(t, 30*time.Second, stressMemberRunBudgetFor(4))
	assert.Equal(t, 90*time.Second, stressMemberRunBudgetFor(2))
	assert.Equal(t, 180*time.Second, stressMemberRunBudgetFor(1))
}

// stressMultisyncPackagePath is the import path go test reports for the
// multisync package.
const stressMultisyncPackagePath = repoModulePath + "/internal/multisync"

// stressRunEvents are the go test -json events of one run of pkg's test.
func stressRunEvents(pkg, test string, elapsed time.Duration) string {
	seconds := strconv.FormatFloat(elapsed.Seconds(), 'f', -1, 64)

	return `{"Action":"run","Package":"` + pkg + `","Test":"` + test + `"}` + "\n" +
		`{"Action":"pass","Package":"` + pkg + `","Test":"` + test + `","Elapsed":` + seconds + "}\n"
}

// Validates: R-6.10.8, R-6.10.26
//
// A member fails its step when the slowest run of the member itself or of one
// of its subtests is over the budget of one run, once the step's tests ran,
// with one line per member naming it, the test or subtest of that run, its
// time and the budget. A parallel subtest runs after its parent's own time is
// taken, so a parent that reports 10 ms bounds nothing: its subtest's run is
// what counts. A test that failed in the same step stays reported beside it.
// A multisync member is bounded as one of the sync tree is.
func TestRunVerifyStressFailsAStepWhoseMemberRunsOverItsBudget(t *testing.T) {
	t.Parallel()

	repeatedArgs := stressRepeatedCommand(unitTestReferenceCores, []string{plantedStressMember}).args
	over := stressMemberRunBudget + 1500*time.Millisecond
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if !slices.Equal(args, repeatedArgs) {
				return passingGoTestOutput(args)
			}

			return stressRunEvents(stressMultisyncPackagePath, "TestInventedRunner_Stalls", over) +
				stressRunEvents(stressMultisyncPackagePath, "TestInventedRunner_Quick", time.Second) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Spins", time.Second) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Spins/one_case", over) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Spins", over) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Quick", stressMemberRunBudget) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Fans/one_lane", over) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Fans/other_lane", time.Second) +
				stressRunEvents(stressSyncPackagePath, "TestInventedMember_Fans", 10*time.Millisecond)
		},
		runErrByKey: map[string]error{goCommandKey(repeatedArgs): assert.AnError},
	}
	summaryPath := filepath.Join(t.TempDir(), "stress-summary.json")
	var stderr bytes.Buffer

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:        stressRepoForTest(t),
		Profile:         VerifyStress,
		Cores:           unitTestReferenceCores,
		SummaryJSONPath: summaryPath,
		Stdout:          &bytes.Buffer{},
		Stderr:          &stderr,
	})

	require.ErrorIs(t, err, assert.AnError, "the failed go test stays reported")
	failures := stepFailuresInLog(stderr.String())
	require.Len(t, failures, 1)
	assert.Equal(t, []string{
		"internal/multisync.TestInventedRunner_Stalls",
		"internal/sync.TestInventedMember_Fans", "internal/sync.TestInventedMember_Spins",
	}, failures[0].OverBudget)
	assert.False(t, failures[0].Unnamed, "the members over their budget name the failure")
	var budgetLines []string
	for line := range strings.Lines(err.Error()) {
		if strings.Contains(line, "budget") {
			budgetLines = append(budgetLines, strings.TrimSpace(line))
		}
	}
	step := string(stressSyncConcurrencyRaceStepName) + ": member "
	member := step + stressSyncPackagePath
	assert.Equal(t, []string{
		step + stressMultisyncPackagePath +
			" TestInventedRunner_Stalls took 31.5s in its slowest run, over the 30s budget of one run",
		member + " TestInventedMember_Fans took 31.5s in its slowest run, of subtest TestInventedMember_Fans/one_lane, " +
			"over the 30s budget of one run",
		member + " TestInventedMember_Spins took 31.5s in its slowest run, over the 30s budget of one run",
	}, budgetLines)

	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)
	assert.Equal(t, verifySummaryStatusFail, requireVerifySummaryStep(t, summary, stressSyncConcurrencyRaceStepName).Status)
}

// Validates: R-6.10.8
//
// A stress step runs through go test -json, but what reaches the log is text:
// a failed test's output, and nothing of a test that passed, so the failure a
// person looks for is not one escaped event among the events of every passing
// run. The summary names each failed test of the step.
func TestRunVerifyStressLogsTextAndNamesTheFailedTests(t *testing.T) {
	t.Parallel()

	repeatedArgs := stressRepeatedCommand(unitTestReferenceCores, []string{plantedStressMember}).args
	event := func(action, test, output string) string {
		return goTestEvent(stressSyncPackagePath, action, test, output)
	}
	failLine := rawGoTestPackageFailPrefix + stressSyncPackagePath + "\t0.02s\n"
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if !slices.Equal(args, repeatedArgs) {
				return passingGoTestOutput(args)
			}

			return event(goTestActionRun, "TestInventedMember_Holds", "") +
				event(goTestActionOutput, "TestInventedMember_Holds", "    holds_test.go:8: the holder chatters\n") +
				event(goTestActionPass, "TestInventedMember_Holds", "") +
				event(goTestActionRun, "TestInventedMember_Breaks", "") +
				event(goTestActionOutput, "TestInventedMember_Breaks", "    breaks_test.go:12: the gizmo broke\n") +
				event(goTestActionOutput, "TestInventedMember_Breaks", "--- FAIL: TestInventedMember_Breaks (0.00s)\n") +
				event(goTestActionFail, "TestInventedMember_Breaks", "") +
				event(goTestActionOutput, "", failLine) +
				event(goTestActionFail, "", "")
		},
		runErrByKey: map[string]error{goCommandKey(repeatedArgs): assert.AnError},
	}
	summaryPath := filepath.Join(t.TempDir(), "stress-summary.json")
	stdout := &bytes.Buffer{}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:        stressRepoForTest(t),
		Profile:         VerifyStress,
		Cores:           unitTestReferenceCores,
		SummaryJSONPath: summaryPath,
		Stdout:          stdout,
		Stderr:          &bytes.Buffer{},
	})

	require.ErrorIs(t, err, assert.AnError)
	assert.Contains(t, stdout.String(), "    breaks_test.go:12: the gizmo broke\n--- FAIL: TestInventedMember_Breaks (0.00s)\n")
	assert.Contains(t, stdout.String(), failLine)
	assert.NotContains(t, stdout.String(), "the holder chatters", "a passing test's output stays out of the log")
	assert.NotContains(t, stdout.String(), `"Action"`, "the log holds no events")

	var summary VerifySummary
	readVerifySummaryFile(t, summaryPath, &summary)
	step := requireVerifySummaryStep(t, summary, stressSyncConcurrencyRaceStepName)
	assert.Equal(t, verifySummaryStatusFail, step.Status)
	assert.Equal(t, []string{"TestInventedMember_Breaks"}, step.FailedTests)
}
