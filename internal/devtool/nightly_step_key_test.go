package devtool

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nightlyTestUbuntuLeg is the Linux leg of the verify-full job in the fixtures.
const nightlyTestUbuntuLeg = "verify-full (ubuntu-latest)"

// nightlyTestPlannerFailure is the raw go test output of one failed test,
// internal/sync.TestPlanner.
const nightlyTestPlannerFailure = "--- FAIL: TestPlanner (0.10s)\nFAIL\t" + repoModulePath + "/internal/sync\t3.000s\n"

// Validates: R-6.10.23
//
// A step that runs no go test, a lint or repository-rule failure among them,
// fails in a way no test names: it is keyed step-<job>-<step>, with the job's
// matrix leg in it, once, and beside the failed tests of the same job. The go
// test step whose failed tests name its failure is keyed by them alone, and
// so is the job.
func TestNightlyFailureKeysKeyAStepByItsRecord(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{nightlyTestUbuntuLeg: checkConclusionFailure, "verify": checkConclusionFailure})
	remote.jobLogs["10"] = "2026-11-09T10:20:00Z ==> golangci-lint\n" +
		"2026-11-09T10:21:00Z internal/sync/a.go:1:1: an issue the linter found\n" +
		"2026-11-09T10:21:01Z " + failedStepLog(t, VerifyPublic, lintStepName, "") +
		"2026-11-09T10:21:31Z " + failedStepLog(t, VerifyPublic, specGovernsStepName, "") +
		failedStepLog(t, VerifyPublic, specGovernsStepName, "") +
		failedStepLog(t, VerifyPublic, unitTestsStepName, nightlyTestPlannerFailure)

	assert.Equal(t, map[string][]string{
		"internal/sync.TestPlanner":                    {"verify-full"},
		"step-verify-full--ubuntu-latest-lint":         {"verify-full"},
		"step-verify-full--ubuntu-latest-spec-governs": {"verify-full"},
	}, nightlyTestFailures(t, remote))
}

// Validates: R-6.10.23
//
// A package that failed without naming a test (a build or setup failure, a
// TestMain exit, a package timeout with no test running) is a failure of its
// own: its step is keyed beside the tests the step names, so that failure can
// be claimed too.
func TestNightlyFailureKeysKeyAPackageFailureWithoutATestByItsStep(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
	remote.jobLogs["13"] = stressStepLog(t, "--- FAIL: TestWatchSoak (1.00s)\nFAIL\t"+repoModulePath+"/internal/multisync\t2.000s\n"+
		"FAIL\t"+repoModulePath+"/internal/sync [build failed]\n")

	assert.Equal(t, map[string][]string{
		"internal/multisync.TestWatchSoak":    {"stress"},
		"step-stress-multisync-race-repeated": {"stress"},
	}, nightlyTestFailures(t, remote))
}

// Validates: R-6.10.23, R-6.10.24
//
// Only a record as a step prints it counts: the prefix at the start of the
// line, a verify profile and a step of the closed set, and test keys and
// replay commands of their own shape. Anything else in a log, a test's output
// quoting a record or a record holding some other word, names nothing, so a
// key and the public issue never carry it; a job whose log holds no record is
// keyed by the job.
func TestNightlyFailureKeysReadOnlyRecordsOfTheClosedSets(t *testing.T) {
	t.Parallel()

	const lint = `{"profile":"public","step":"lint","unnamed":true}`
	named := func(field string) string {
		return verifyStepFailedPrefix + `{"profile":"stress","step":"multisync-race-repeated",` + field + "}\n"
	}
	for name, log := range map[string]string{
		"an unknown step":          verifyStepFailedPrefix + `{"profile":"stress","step":"not-a-step","unnamed":true}` + "\n",
		"an unknown profile":       verifyStepFailedPrefix + `{"profile":"nightly","step":"lint","unnamed":true}` + "\n",
		"words after the record":   verifyStepFailedPrefix + lint + " extra\n",
		"no record":                verifyStepFailedPrefix + "public lint\n",
		"an indented record":       "    " + verifyStepFailedPrefix + lint + "\n",
		"a test's quoted record":   "    x_test.go:4: " + verifyStepFailedPrefix + lint + "\n",
		"a -json event":            goTestEvent("x", goTestActionOutput, "", verifyStepFailedPrefix+lint+"\n"),
		"a test that is no test":   named(`"tests":["internal/sync.helper"]`),
		"a subtest":                named(`"tests":["internal/sync.TestWatch_Loop/fixture"]`),
		"an absolute path":         named(`"over_budget":["/fixture-folder.TestWatch_Loop"]`),
		"a key with other words":   named(`"hung":["internal/sync.TestWatch_Loop fixture"]`),
		"a seed that is no replay": named(`"seeds":[{"replay":"rm -rf fixture"}],"unnamed":true`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newClaimRemote(t, checkConclusionFailure)
			remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
			remote.jobLogs["13"] = log

			assert.Equal(t, map[string][]string{"job-stress": {"stress"}}, nightlyTestFailures(t, remote))
		})
	}
}

// Validates: R-6.10.23
//
// A step key is its own claim name, which needs no quoting on a command
// line, for every step of the closed set in every job the night requires, and
// no two pairs of a job and a step share one, so two failures never merge
// into one claim. The check claims a failed step under that key and reads the
// key back from the claim record unchanged.
func TestNightlyCheckClaimsAFailedStepUnderItsOwnKey(t *testing.T) {
	t.Parallel()

	jobs := append([]string{nightlyTestUbuntuLeg, "verify-full (macos-latest)"}, nightlyRequiredJobs()...)
	pairOfKey := map[string]string{}
	for _, job := range jobs {
		for _, step := range verifyStepNames() {
			key := nightlyStepKey(job, step)
			assert.NotContains(t, pairOfKey, key, "job %q step %q shares its key with %s", job, step, pairOfKey[key])
			pairOfKey[key] = job + " " + string(step)
			assert.Equal(t, key, nightlyClaimName(key), "job %q step %q", job, step)
			assert.Empty(t, claimNameViolation(key), "job %q step %q", job, step)
		}
	}

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
	remote.jobLogs["13"] = "2026-11-09T12:00:00Z " + failedStepLog(t, VerifyStress, stressSyncRaceStepName, "")

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	const key = "step-stress-sync-tree-race-repeated"
	assert.Equal(t, []string{key}, remote.claimKeys())
	require.Len(t, remote.claimIssues(), 1)
	assert.Equal(t, nightlyClaimTitlePrefix+key, remote.claimIssues()[0].title, "the claim's issue names its key")
	claim, held := remote.claim(key)
	require.True(t, held)
	assert.Equal(t, key, claim.Key, "the claim record reads the key back unchanged")
	assert.Equal(t, nightlyTestOwner, claim.Owner)
	assert.Contains(t, out, key)
}
