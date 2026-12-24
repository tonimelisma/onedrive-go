package devtool

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The parts of the workflow files that only the tests read: the event of a
// manual dispatch, which runs the scheduled run's jobs, and two job keys.
const (
	ciEventWorkflowDispatch = "workflow_dispatch"
	ciJobNameKey            = "name"
	ciJobPermissionsKey     = "permissions"
)

// eventScopedWorkflowFixture has the job conditions, the timeout shape and the
// concurrency forms of ci.yml, with timeouts chosen so that every wrong
// reading gives its own window: counting the nightly-only job, reading the
// e2e expression's fallback on a pull request, or taking a step's timeout for
// its job's. The e2e job shares its concurrency group with a nightly-only job
// whose run is longer than any of e2e's own.
const eventScopedWorkflowFixture = `on:
  push:
jobs:
  verify-lint:
    if: github.event_name == 'pull_request' || github.event_name == 'push'
    timeout-minutes: 15
  verify-unit:
    timeout-minutes: 20
    if: github.event_name == 'pull_request' || github.event_name == 'push'
    steps:
      - name: Shard
        if: matrix.os == 'ubuntu-latest'
        timeout-minutes: 300
  verify-full:
    timeout-minutes: 120
    if: github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'
  # The aggregate runs on every event.
  verify:
    timeout-minutes: 5
    if: always()
  e2e:
    timeout-minutes: ${{ github.event_name == 'pull_request' && 40 || 180 }}
    concurrency:
      group: live-account-e2e
      cancel-in-progress: false
    if: needs.tested.outputs.tested != 'true' && github.event_name != 'push'
  live-soak:
    timeout-minutes: 200
    concurrency: live-account-e2e
    if: github.event_name == 'schedule'
`

// Validates: R-6.10.16
//
// A push to main runs only the PR lane's 15- and 20-minute jobs, so the
// window must not be the longest timeout anywhere in the workflow, the
// nightly e2e job's 180 minutes: a dead post-merge wait would take over three
// hours to say so.
func TestCIStallWindow_PostMergeUsesOnlyPushJobs(t *testing.T) {
	t.Parallel()

	cfg, err := newCIWaitConfig(&VerifyOptions{}, writeWorkflowFixture(t, eventScopedWorkflowFixture), ciEventPush, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute+ciStallMargin, cfg.stallWindow)
	assert.Empty(t, cfg.notStartedWindows, "no job of a concurrency group runs on a push")

	push, err := newCIWaitConfig(&VerifyOptions{}, repoRootForTest(t), ciEventPush, io.Discard)
	require.NoError(t, err)
	pullRequest, err := newCIWaitConfig(&VerifyOptions{}, repoRootForTest(t), ciEventPullRequest, io.Discard)
	require.NoError(t, err)
	workflow, err := os.ReadFile(filepath.Join(repoRootForTest(t), ciWorkflowPath))
	require.NoError(t, err)
	assert.Equal(t, ciJobTimeout(t, string(workflow), ciRaceJob, ciEventPush)+ciStallMargin, push.stallWindow,
		"the race job is the longest job a push runs")
	assert.LessOrEqual(t, push.stallWindow, pullRequest.stallWindow, "the live jobs never run on a push to main")
}

// Validates: R-6.10.16
//
// A pull request runs the e2e job's fast tier under the expression's pull
// request value, and never the nightly-only full tier. While its e2e check
// has not started it can be waiting for a whole run of its concurrency group
// from another event, so that check's window is the group's longest timeout
// on any event; the default hard cap leaves room for one such wait.
func TestCIStallWindow_PullRequestUsesOnlyPullRequestJobs(t *testing.T) {
	t.Parallel()

	opts := &VerifyOptions{DODCIMaxReruns: DefaultDODCIMaxReruns}
	cfg, err := newCIWaitConfig(opts, writeWorkflowFixture(t, eventScopedWorkflowFixture), ciEventPullRequest, io.Discard)
	require.NoError(t, err)

	eventWindow := 40*time.Minute + ciStallMargin
	groupWindow := 200*time.Minute + ciStallMargin
	assert.Equal(t, eventWindow, cfg.stallWindow)
	assert.Equal(t, map[string]time.Duration{"e2e": groupWindow}, cfg.notStartedWindows)
	assert.Equal(t, time.Duration(DefaultDODCIMaxReruns+1)*eventWindow+groupWindow, cfg.hardCap)
}

// Validates: R-6.10.16, R-6.10.26
//
// The reader understands the shapes the workflow uses and nothing more. A
// condition or a timeout it cannot evaluate fails loudly, naming the job,
// instead of silently leaving a job out of the stall window or the deadline
// check.
func TestCIWorkflow_RejectsAnExpressionItDoesNotKnow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		job     string
		wantErr string
	}{
		{
			name:    "a timeout from an input",
			job:     "    timeout-minutes: ${{ inputs.minutes }}\n",
			wantErr: "timeout-minutes",
		},
		{
			name:    "a zero that the expression would turn into its fallback",
			job:     "    timeout-minutes: ${{ github.event_name == 'pull_request' && 0 || 180 }}\n",
			wantErr: "timeout-minutes",
		},
		{
			name:    "a function the reader does not know",
			job:     "    timeout-minutes: 15\n    if: contains(github.ref, 'release')\n",
			wantErr: "if:",
		},
		{
			name:    "a negation",
			job:     "    timeout-minutes: 15\n    if: ${{ !failure() }}\n",
			wantErr: "if:",
		},
		{
			name:    "parentheses",
			job:     "    timeout-minutes: 15\n    if: (github.event_name == 'push') && always()\n",
			wantErr: "if:",
		},
		{
			name:    "a block scalar",
			job:     "    timeout-minutes: 15\n    if: >\n      always()\n",
			wantErr: "if:",
		},
		{
			name:    "a job that runs without a timeout",
			job:     "    if: github.event_name == 'pull_request'\n    steps: []\n",
			wantErr: "timeout-minutes",
		},
		{
			name:    "a concurrency group from an expression",
			job:     "    timeout-minutes: 15\n    concurrency: ci-${{ github.ref }}\n",
			wantErr: "concurrency",
		},
		{
			name:    "a concurrency key the reader does not know",
			job:     "    timeout-minutes: 15\n    concurrency:\n      group: live\n      queue: max\n",
			wantErr: "concurrency",
		},
		{
			name:    "a concurrency map without a group",
			job:     "    timeout-minutes: 15\n    concurrency:\n      cancel-in-progress: true\n",
			wantErr: "concurrency",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := writeWorkflowFixture(t, "jobs:\n  odd-job:\n"+tc.job)
			_, err := newCIWaitConfig(&VerifyOptions{}, root, ciEventPullRequest, io.Discard)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "odd-job")
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// Validates: R-6.10.23, R-6.10.24
//
// A job's needs are read in the three forms YAML allows: one name, a flow
// list and a block list; anything else fails naming the job.
func TestCIWorkflowJobNeedsReadsEveryForm(t *testing.T) {
	t.Parallel()

	workflow := `jobs:
  one:
    needs: build
  flow:
    needs: [build, test]
  block:
    needs:
      - build
      - test # the slow one
  none:
    timeout-minutes: 5
  odd:
    needs: ${{ fromJSON(inputs.jobs) }}
`
	want := map[string][]string{
		"one": {"build"}, "flow": {"build", "test"}, "block": {"build", "test"}, "none": nil,
	}
	for _, job := range ciWorkflowJobs(workflow) {
		needs, err := job.needs()
		if job.name == "odd" {
			require.ErrorContains(t, err, "odd")
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, want[job.name], needs, "job %s", job.name)
	}
}

// Validates: R-6.10.22
//
// The race job runs on every push to main and on nothing else, and the
// aggregate verify job, the required check, waits for it and fails on any
// result of it but success or skipped, as it does for every job it needs: a
// need whose result the check does not read would let a red job pass.
func TestCIRaceJobRunsOnEveryPushInsideTheAggregate(t *testing.T) {
	t.Parallel()

	jobs, err := readCIWorkflowJobs(repoRootForTest(t))
	require.NoError(t, err)
	byName := map[string]ciWorkflowJob{}
	for _, job := range jobs {
		byName[job.name] = job
	}
	race, ok := byName[ciRaceJob]
	require.True(t, ok, "ci.yml has no %s job", ciRaceJob)
	for event, want := range map[string]bool{
		ciEventPush: true, ciEventPullRequest: false, ciEventSchedule: false, ciEventWorkflowDispatch: false,
	} {
		runs, runsErr := race.runsOn(event)
		require.NoError(t, runsErr)
		assert.Equal(t, want, runs, "%s on %s", ciRaceJob, event)
	}
	assert.True(t, slices.ContainsFunc(race.lines, func(line string) bool {
		return strings.HasSuffix(strings.TrimSpace(line), "go run ./cmd/devtool verify "+string(VerifyRace))
	}), "the job runs the race profile")

	aggregate := byName[nightlyAggregateJob]
	needs, err := aggregate.needs()
	require.NoError(t, err)
	require.Contains(t, needs, ciRaceJob)
	loop := ""
	for _, line := range aggregate.lines {
		if strings.Contains(line, "for result in") {
			loop = line
		}
	}
	for _, need := range needs {
		if need == ciTestedJob {
			// The tree check is no verify job: the aggregate reads its verdict,
			// which excuses a run in which no verify job ran, and the gate its
			// result.
			assert.True(t, slices.ContainsFunc(aggregate.lines, func(line string) bool {
				return strings.HasSuffix(strings.TrimSpace(line), ": ${{ needs."+ciTestedJob+".outputs.tested }}")
			}), "the aggregate reads the tree check's verdict")
			continue
		}
		variable := ""
		for _, line := range aggregate.lines {
			name, value, found := strings.Cut(strings.TrimSpace(line), ": ")
			if found && value == "${{ needs."+need+".result }}" {
				variable = name
			}
		}
		require.NotEmpty(t, variable, "the aggregate reads no result of %s", need)
		assert.Contains(t, loop, `"${`+variable+`}"`, "the aggregate's check ignores %s", need)
	}
}

// Validates: R-6.10.25
//
// The seeds job runs the night's rotated seeds on the schedule and on a
// dispatch, and on no pull request and no push: a seed the night drew that
// fails is a finding for an issue, not a red check on a change that did not
// cause it.
func TestCISeedsJobRunsOnTheScheduleAndOnDispatchOnly(t *testing.T) {
	t.Parallel()

	jobs, err := readCIWorkflowJobs(repoRootForTest(t))
	require.NoError(t, err)
	index := slices.IndexFunc(jobs, func(job ciWorkflowJob) bool { return job.name == nightlySeedsJob })
	require.GreaterOrEqual(t, index, 0, "ci.yml has no %s job", nightlySeedsJob)
	seeds := jobs[index]
	for event, want := range map[string]bool{
		ciEventPush: false, ciEventPullRequest: false, ciEventSchedule: true, ciEventWorkflowDispatch: true,
	} {
		runs, runsErr := seeds.runsOn(event)
		require.NoError(t, runsErr)
		assert.Equal(t, want, runs, "%s on %s", nightlySeedsJob, event)
	}
	assert.True(t, slices.ContainsFunc(seeds.lines, func(line string) bool {
		return strings.Contains(line, "go run ./cmd/devtool verify "+string(VerifySeeds)+" ")
	}), "the job runs the seeds profile")
}

// ciTestMasksFile is the file, under the runner's temp directory, in which
// the masking script lists every spelling it masked, for the step that
// redacts a job's artifacts.
const ciTestMasksFile = "onedrive-test-masks"

// ciMaskScript is the script that masks a live job's test drives and account
// allowlist and exports them to the job's later steps.
const ciMaskScript = "scripts/ci-mask-test-drives.sh"

// ciShortcutFixtureSources lists, per live job, which of its drive variables
// holds each shortcut fixture, by name: the masking step states it so, and
// the script exports the fixture variable from that drive.
func ciShortcutFixtureSources() map[string]map[string]string {
	return map[string]map[string]string{
		"e2e": {
			"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE_FROM": "ONEDRIVE_TEST_DRIVE",
			"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE_FROM": "ONEDRIVE_TEST_DRIVE_2",
		},
	}
}

// ciLiveJobVariables lists, per live job, the variables that carry its test
// drives, the account allowlist and the credential bundle's catalog, each with
// the Key Vault secret that holds it: the masking step names the secret, never
// the value.
func ciLiveJobVariables() map[string]map[string]string {
	return map[string]map[string]string{
		"integration": {
			"ONEDRIVE_TEST_DRIVE":            "onedrive-test-drive-integration",
			"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": "onedrive-test-allowed-accounts",
			"ONEDRIVE_TEST_CATALOG":          "onedrive-test-catalog",
		},
		"e2e": {
			"ONEDRIVE_TEST_DRIVE":            "onedrive-test-drive-e2e",
			"ONEDRIVE_TEST_DRIVE_2":          "onedrive-test-drive-e2e-2",
			"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": "onedrive-test-allowed-accounts",
			"ONEDRIVE_TEST_CATALOG":          "onedrive-test-catalog",
		},
	}
}

// ciFromVaultSuffix ends the masking step's env entry that names the Key
// Vault secret holding a test drive or the allowlist.
const ciFromVaultSuffix = "_FROM_VAULT"

// ciLiveJobAzureEnv is the job-level env of every live job: the `live`
// environment's variables, which the Key Vault script reads.
func ciLiveJobAzureEnv() map[string]string {
	return map[string]string{
		"AZURE_CLIENT_ID": "${{ vars.AZURE_CLIENT_ID }}",
		"AZURE_TENANT_ID": "${{ vars.AZURE_TENANT_ID }}",
		"AZURE_KEY_VAULT": "${{ vars.AZURE_KEY_VAULT }}",
	}
}

// ciLiveEnvironment is the GitHub environment every live job runs in: the
// Entra app trusts only this repository's jobs in it.
const ciLiveEnvironment = "    environment: live"

// Validates: R-6.10.27
//
// The repository's logs are public, and GitHub prints a step's env values in
// its header. The test drives and the account allowlist are therefore no
// repository variables and in no step's env: they reach a job only from Key
// Vault, read by the step that runs the masking script, which nothing but
// the checkout precedes and which names each value by its vault secret; the
// job runs in the `live` environment, whose variables name the vault; every later step reads the masked values and the names the
// script derives; and an artifact, which masking does not reach, is uploaded
// only after a step redacted the masked spellings in it, and only when that
// step succeeded.
func TestCIWorkflowSetsNoTestDriveInJobEnv(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join(repoRootForTest(t), ciWorkflowPath))
	require.NoError(t, err)
	workflow := string(data)
	assert.Empty(t, ciDriveExposures(workflow))

	// The same workflow with a step run ahead of the e2e job's masking step,
	// with the allowlist back in the integration job's env, and with a step
	// that derives a drive's spelling itself.
	e2eAt := strings.Index(workflow, "\n  e2e:\n")
	require.Positive(t, e2eAt)
	runFirst := workflow[:e2eAt] + strings.Replace(workflow[e2eAt:],
		"    steps:\n", "    steps:\n      - run: go version\n", 1)
	assert.Contains(t, ciDriveExposures(runFirst), "e2e: step 1 runs before the masking script")

	jobEnv := strings.Replace(workflow, "\n  integration:\n", "\n  integration:\n"+
		"    env:\n      ONEDRIVE_ALLOWED_TEST_ACCOUNTS: ${{ vars.ONEDRIVE_ALLOWED_TEST_ACCOUNTS }}\n", 1)
	assert.Contains(t, ciDriveExposures(jobEnv), "integration: job-level env sets ONEDRIVE_ALLOWED_TEST_ACCOUNTS")

	rederived := workflow[:e2eAt] + strings.Replace(workflow[e2eAt:],
		"      - name: Run E2E tests\n        run: |\n",
		"      - name: Run E2E tests\n        run: |\n          echo \"$ONEDRIVE_TEST_DRIVE\" | sed 's/:/_/'\n", 1)
	require.NotEqual(t, workflow, rederived)
	assert.Contains(t, ciDriveExposures(rederived), "e2e: a step derives a spelling with sed; the masking script exports it")

	// The same workflow uploading a file from outside the directory the
	// redaction step rewrites, and with that step rewriting another directory.
	const summary = "            /tmp/e2e-debug-logs/e2e-verify-summary.json\n"
	outside := strings.Replace(workflow, summary, "            ${{ runner.temp }}/e2e-verify-summary.json\n", 1)
	require.NotEqual(t, workflow, outside)
	assert.Contains(t, strings.Join(ciDriveExposures(outside), "\n"),
		"uploads ${{ runner.temp }}/e2e-verify-summary.json, which no earlier step redacted")

	elsewhere := strings.Replace(workflow, ciRedactScript+" /tmp/e2e-debug-logs", ciRedactScript+" /tmp/other-logs", 1)
	require.NotEqual(t, workflow, elsewhere)
	assert.Contains(t, strings.Join(ciDriveExposures(elsewhere), "\n"),
		"uploads /tmp/e2e-debug-logs, which no earlier step redacted")

	// The same workflow uploading the debug logs whatever the redaction did.
	always := strings.Replace(workflow, "        if: failure() && steps.redact.outcome == 'success'\n", "        if: failure()\n", 1)
	require.NotEqual(t, workflow, always)
	assert.Contains(t, strings.Join(ciDriveExposures(always), "\n"), "uploads even when the redaction failed")

	// The same workflow handing the masking step a drive's value, as a
	// repository variable did, and naming another vault secret.
	const fromVault = "          ONEDRIVE_TEST_DRIVE_FROM_VAULT: onedrive-test-drive-integration\n"
	byValue := strings.Replace(workflow, fromVault,
		"          ONEDRIVE_TEST_DRIVE: ${{ vars.ONEDRIVE_TEST_DRIVE_INTEGRATION }}\n", 1)
	require.NotEqual(t, workflow, byValue)
	problems := strings.Join(ciDriveExposures(byValue), "\n")
	assert.Contains(t, problems, "integration: the masking step receives ONEDRIVE_TEST_DRIVE itself; it reads it from Key Vault")
	assert.Contains(t, problems, "integration: the masking step names no vault secret for ONEDRIVE_TEST_DRIVE")
	assert.Contains(t, problems, "integration: step 2 reads a test drive variable itself")

	otherSecret := strings.Replace(workflow, fromVault,
		"          ONEDRIVE_TEST_DRIVE_FROM_VAULT: onedrive-test-drive-e2e\n", 1)
	assert.Contains(t, ciDriveExposures(otherSecret),
		`integration: the masking step reads ONEDRIVE_TEST_DRIVE from "onedrive-test-drive-e2e", want "onedrive-test-drive-integration"`)

	// And with the integration job outside the `live` environment, and with
	// its vault named by another variable.
	integrationAt := strings.Index(workflow, "\n  integration:\n")
	require.Positive(t, integrationAt)
	noEnvironment := workflow[:integrationAt] + strings.Replace(workflow[integrationAt:],
		ciLiveEnvironment+"\n", "", 1)
	assert.Contains(t, ciDriveExposures(noEnvironment), "integration: the job does not run in the live environment")
	otherVault := workflow[:integrationAt] + strings.Replace(workflow[integrationAt:],
		"AZURE_KEY_VAULT: ${{ vars.AZURE_KEY_VAULT }}", "AZURE_KEY_VAULT: kv-other", 1)
	assert.Contains(t, strings.Join(ciDriveExposures(otherVault), "\n"), `integration: job-level env sets AZURE_KEY_VAULT to "kv-other"`)
}

// ciDriveExposures lists every way the CI workflow's live jobs could print a
// test drive or the account allowlist in a public log or artifact.
func ciDriveExposures(workflow string) []string {
	return workflowDriveExposures(workflow, ciLiveJobVariables())
}

// workflowDriveExposures lists every way a workflow's live jobs could print a
// test drive or the account allowlist in a public log or artifact; expected
// names each live job of the workflow and the variables it receives.
func workflowDriveExposures(workflow string, expected map[string]map[string]string) []string {
	var problems []string
	live := []string{}
	for _, job := range ciWorkflowJobs(workflow) {
		if !slices.ContainsFunc(job.lines, func(line string) bool { return strings.Contains(line, "ONEDRIVE_") }) {
			continue
		}
		live = append(live, job.name)
		names, known := expected[job.name]
		if !known {
			problems = append(problems, job.name+": a job that uses a test drive is not a known live job")
			continue
		}
		problems = append(problems, ciLiveJobExposures(job, names)...)
	}
	known := make([]string, 0, len(expected))
	for name := range expected {
		known = append(known, name)
	}
	sort.Strings(known)
	sort.Strings(live)
	if !slices.Equal(known, live) {
		problems = append(problems, fmt.Sprintf("live jobs are %v, want %v", live, known))
	}

	return problems
}

func ciLiveJobExposures(job ciWorkflowJob, secrets map[string]string) []string {
	var problems []string
	jobEnv := ciBlockEntries(job.lines, "    env:")
	for name := range jobEnv {
		if strings.HasPrefix(name, "ONEDRIVE_") {
			problems = append(problems, job.name+": job-level env sets "+name)
		}
	}
	for name, want := range ciLiveJobAzureEnv() {
		if got := jobEnv[name]; got != want {
			problems = append(problems, fmt.Sprintf("%s: job-level env sets %s to %q, want %q", job.name, name, got, want))
		}
	}
	if !slices.Contains(job.lines, ciLiveEnvironment) {
		problems = append(problems, job.name+": the job does not run in the live environment")
	}

	steps := ciJobSteps(job)
	masking := slices.IndexFunc(steps, func(step []string) bool { return strings.Contains(ciStepRun(step), ciMaskScript) })
	if masking < 0 {
		return append(problems, job.name+": no step runs "+ciMaskScript)
	}
	// Only steps that run nothing of this repository's and see no drive may
	// come first: the checkout the script needs.
	for i, step := range steps[:masking] {
		if ciStepRun(step) != "" || slices.ContainsFunc(step, func(line string) bool { return strings.Contains(line, "ONEDRIVE_") }) {
			problems = append(problems, fmt.Sprintf("%s: step %d runs before the masking script", job.name, i+1))
		}
	}
	if slices.ContainsFunc(steps[masking], ciReadsTestDriveVariable) {
		problems = append(problems, fmt.Sprintf("%s: step %d reads a test drive variable itself", job.name, masking+1))
	}
	problems = append(problems, ciMaskingStepInputExposures(job.name, steps[masking], secrets)...)

	return append(problems, ciLaterStepExposures(job.name, steps[masking+1:], masking+2)...)
}

// ciLaterStepExposures checks the steps after the masking step, the first of
// them numbered first: they read the masked values and the names the script
// exports, derive no spelling themselves, and upload an artifact only after
// a step redacted it.
func ciLaterStepExposures(job string, steps [][]string, first int) []string {
	var problems []string
	usesDerivedNames := false
	var redacted []string
	for i, step := range steps {
		number := first + i
		run := ciStepRun(step)
		if slices.ContainsFunc(step, ciReadsTestDriveVariable) {
			problems = append(problems, fmt.Sprintf("%s: step %d reads a test drive variable itself", job, number))
		}
		if strings.Contains(run, "sed ") {
			problems = append(problems, job+": a step derives a spelling with sed; the masking script exports it")
		}
		if strings.Contains(run, "_VAULT_SECRET") && strings.Contains(run, "_TOKEN_FILE") {
			usesDerivedNames = true
		}
		if m := ciRedactedDirPattern.FindStringSubmatch(run); m != nil && slices.Contains(step, "        id: redact") {
			redacted = append(redacted, strings.TrimSuffix(m[1], "/"))
		}
		problems = append(problems, ciUploadExposures(job, step, number, redacted)...)
	}
	if !usesDerivedNames {
		problems = append(problems, job+": no credential step reads the vault secret and token file names the script exports")
	}

	return problems
}

// ciUploadExposures checks that step number, when it uploads an artifact,
// uploads only from the redacted directories and only once the redaction
// succeeded.
func ciUploadExposures(job string, step []string, number int, redacted []string) []string {
	if !slices.ContainsFunc(step, func(line string) bool { return strings.Contains(line, "actions/upload-artifact") }) {
		return nil
	}

	var problems []string
	if !slices.ContainsFunc(step, func(line string) bool {
		return strings.HasPrefix(line, "        if: ") && strings.HasSuffix(line, "() && steps.redact.outcome == 'success'")
	}) {
		problems = append(problems, fmt.Sprintf("%s: step %d uploads even when the redaction failed", job, number))
	}
	paths := ciUploadPaths(step)
	if len(paths) == 0 {
		problems = append(problems, fmt.Sprintf("%s: step %d uploads an artifact whose path this check cannot read", job, number))
	}
	for _, path := range paths {
		if !slices.ContainsFunc(redacted, func(dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }) {
			problems = append(problems, fmt.Sprintf("%s: step %d uploads %s, which no earlier step redacted", job, number, path))
		}
	}

	return problems
}

// ciRedactScript is the script that redacts a directory before its upload.
const ciRedactScript = "scripts/ci-redact.sh"

// ciRedactedDirPattern finds the directory a redaction step rewrites.
var ciRedactedDirPattern = regexp.MustCompile(`\bbash ` + regexp.QuoteMeta(ciRedactScript) + ` (/\S+)`)

// ciUploadPaths returns the paths an upload-artifact step uploads, from a
// single-line or a block `path:`, with a directory's trailing slash dropped.
func ciUploadPaths(step []string) []string {
	const pathKey = "          path: "
	var paths []string
	in := false
	for _, line := range step {
		if value, ok := strings.CutPrefix(line, pathKey); ok {
			if value != "|" {
				return []string{strings.TrimSuffix(strings.TrimSpace(value), "/")}
			}
			in = true
			continue
		}
		if !in {
			continue
		}
		if !strings.HasPrefix(line, "            ") {
			break
		}
		paths = append(paths, strings.TrimSuffix(strings.TrimSpace(line), "/"))
	}

	return paths
}

// ciReadsTestDriveVariable reports whether a workflow line reads a test drive
// or the allowlist from a repository variable or secret, which no step may:
// they live in Key Vault alone.
func ciReadsTestDriveVariable(line string) bool {
	return strings.Contains(line, "vars.ONEDRIVE_") || strings.Contains(line, "secrets.ONEDRIVE_")
}

// ciMaskingStepInputExposures checks that the masking step receives none of
// the job's values, only the vault and, for each value, the name of the vault
// secret that holds it.
func ciMaskingStepInputExposures(job string, step []string, secrets map[string]string) []string {
	var problems []string
	env := ciBlockEntries(step, "        env:")
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if _, ok := env[name]; ok {
			problems = append(problems, job+": the masking step receives "+name+" itself; it reads it from Key Vault")
		}
		secret, ok := env[name+ciFromVaultSuffix]
		if !ok {
			problems = append(problems, job+": the masking step names no vault secret for "+name)
			continue
		}
		if secret != secrets[name] {
			problems = append(problems, fmt.Sprintf("%s: the masking step reads %s from %q, want %q", job, name, secret, secrets[name]))
		}
	}
	for name := range env {
		if base, ok := strings.CutSuffix(name, ciFromVaultSuffix); ok {
			if _, known := secrets[base]; !known {
				problems = append(problems, job+": the masking step reads "+base+", which the job does not receive")
			}
		}
	}
	sources := map[string]string{}
	for name, value := range env {
		if strings.HasSuffix(name, "_FROM") {
			sources[name] = value
		}
	}
	if want := ciShortcutFixtureSources()[job]; !maps.Equal(sources, want) && (len(sources) > 0 || len(want) > 0) {
		problems = append(problems, fmt.Sprintf("%s: the masking step maps the shortcut fixtures as %v, want %v", job, sources, want))
	}

	return problems
}

// Validates: R-6.10.27
//
// The redaction script replaces every listed spelling in every file, the
// longest first, and fails when it cannot tell what to redact or could not
// rewrite a file: the upload steps run only when it succeeded.
func TestCIRedactScript_RedactsEverySpellingOrFails(t *testing.T) {
	t.Parallel()

	script := filepath.Join(repoRootForTest(t), ciRedactScript)
	redact := func(runnerTemp, dir string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", script, dir) //nolint:gosec // the repository's own script under a fixed interpreter
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RUNNER_TEMP=" + runnerTemp}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	const line = "drive personal:aliceaccount of alice.a@example.test\n"

	runnerTemp, logs := t.TempDir(), t.TempDir()
	nested := filepath.Join(logs, "a test", "debug.log")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
	require.NoError(t, os.WriteFile(nested, []byte(line), 0o600))

	out, err := redact(runnerTemp, logs)
	require.Error(t, err, "without the list nothing may be uploaded: %s", out)
	assert.Contains(t, out, "no list of the spellings to redact")

	require.NoError(t, os.WriteFile(filepath.Join(runnerTemp, ciTestMasksFile),
		[]byte("alice.a@example.test\n\npersonal:aliceaccount\n"), 0o600))
	out, err = redact(runnerTemp, logs)
	require.NoError(t, err, out)
	got, err := readFile(nested)
	require.NoError(t, err)
	assert.Equal(t, "drive *** of ***\n", string(got))

	// A spelling the rewrite left behind: a perl that rewrites nothing.
	require.NoError(t, os.WriteFile(nested, []byte(line), 0o600))
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "perl"), []byte("#!/bin/sh\nexit 0\n"), 0o700)) //nolint:gosec // an executable stand-in the test runs
	cmd := exec.CommandContext(t.Context(), "bash", script, logs)                                      //nolint:gosec // the repository's own script under a fixed interpreter
	cmd.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "RUNNER_TEMP=" + runnerTemp}
	left, err := cmd.CombinedOutput()
	require.Error(t, err, string(left))
	assert.Contains(t, string(left), "still named")
	assert.NotContains(t, string(left), "alice", "the public log names no account")

	out, err = redact(runnerTemp, filepath.Join(logs, "missing"))
	require.NoError(t, err, "a job that wrote no logs has nothing to redact: %s", out)
}

// Validates: R-6.10.27
//
// The masking script, run as a live job runs it with synthetic values in a
// stand-in vault: it prints nothing but mask commands, masks every spelling
// the job, its tests and Graph URLs can print, lists them for the artifact
// redaction, and exports the values and each drive's vault secret and token
// file names.
func TestCIMaskScript_MasksEverySpellingAndExportsTheNames(t *testing.T) {
	t.Parallel()

	const (
		first     = "personal:aliceaccount"
		second    = "business:bobbaccounta"
		allowlist = first + ", " + second
		catalog   = `{"accounts":{"a":{"email":"Alice.A@example.test"},"b":{"email":"bob_b@example.test"},"c":{}}}`
	)
	dir := t.TempDir()
	githubEnv := filepath.Join(dir, "github-env")
	stdout, environment := runCIMaskScript(t, dir, githubEnv, map[string]string{
		"ONEDRIVE_TEST_DRIVE":            first,
		"ONEDRIVE_TEST_DRIVE_2":          second,
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": allowlist,
		"ONEDRIVE_TEST_CATALOG":          catalog,
	}, map[string]string{
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE_FROM": "ONEDRIVE_TEST_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE_FROM": "ONEDRIVE_TEST_DRIVE_2",
	})

	masked := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		spelling, ok := strings.CutPrefix(line, "::add-mask::")
		require.True(t, ok, "the script printed %q", line)
		masked[spelling] = true
	}
	for _, spelling := range []string{
		first, second, allowlist,
		"Alice.A@example.test", "alice.a@example.test", "bob_b@example.test",
		"Alice.A%40example.test", "alice.a%40example.test",
		"aliceaccount", "personal%3Aaliceaccount", "personal-aliceaccount", "personal_aliceaccount",
		"bobbaccounta", "business-bobbaccounta", "business_bobbaccounta",
	} {
		assert.True(t, masked[spelling], "%q is not masked", spelling)
	}
	firstMasks := strings.Split(stdout, "\n")[:3]
	assert.ElementsMatch(t, []string{"::add-mask::" + first, "::add-mask::" + second, "::add-mask::" + allowlist}, firstMasks,
		"each value is masked the moment it is read")

	list, err := readFile(filepath.Join(dir, ciTestMasksFile))
	require.NoError(t, err)
	assert.ElementsMatch(t, slices.Sorted(maps.Keys(masked)), strings.Split(strings.TrimSpace(string(list)), "\n"))

	assert.ElementsMatch(t, []string{
		"ONEDRIVE_TEST_DRIVE=" + first,
		"ONEDRIVE_TEST_DRIVE_2=" + second,
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS=" + allowlist,
		"ONEDRIVE_TEST_DRIVE_VAULT_SECRET=onedrive-cache-personal-aliceaccount",
		"ONEDRIVE_TEST_DRIVE_TOKEN_FILE=token_personal_aliceaccount.json",
		"ONEDRIVE_TEST_DRIVE_2_VAULT_SECRET=onedrive-cache-business-bobbaccounta",
		"ONEDRIVE_TEST_DRIVE_2_TOKEN_FILE=token_business_bobbaccounta.json",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE=" + first,
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE=" + second,
	}, environment)

	// A job with one drive exports nothing for the second, and a value the
	// environment already holds is dropped for the vault's.
	single := t.TempDir()
	_, environment = runCIMaskScript(t, single, filepath.Join(single, "github-env"), map[string]string{
		"ONEDRIVE_TEST_DRIVE":            first,
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": first,
		"ONEDRIVE_TEST_CATALOG":          catalog,
	}, map[string]string{
		"ONEDRIVE_TEST_DRIVE_2": second,
	})
	assert.ElementsMatch(t, []string{
		"ONEDRIVE_TEST_DRIVE=" + first,
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS=" + first,
		"ONEDRIVE_TEST_DRIVE_VAULT_SECRET=onedrive-cache-personal-aliceaccount",
		"ONEDRIVE_TEST_DRIVE_TOKEN_FILE=token_personal_aliceaccount.json",
	}, environment)
}

// Validates: R-6.10.27
//
// A shortcut fixture may be mapped only to one of the job's drives, by
// name; any other value stops the job, naming the variable, not the value.
func TestCIMaskScript_RefusesAShortcutMappingToAnotherVariable(t *testing.T) {
	t.Parallel()

	stderr := failCIMaskScript(t, map[string]string{
		"ONEDRIVE_TEST_DRIVE":            "personal:aliceaccount",
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": "personal:aliceaccount",
		"ONEDRIVE_TEST_CATALOG":          `{"accounts":{}}`,
	}, map[string]string{
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE_FROM": "HOME",
	})
	assert.Contains(t, stderr, "ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE_FROM must name")
}

// Validates: R-6.10.27
//
// The drive, the allowlist and the catalog a job needs come from the vault or the job
// stops: a missing secret name, a secret the vault does not hold and an
// empty one each fail, naming the variable, never a value.
func TestCIMaskScript_RefusesAValueTheVaultDoesNotGive(t *testing.T) {
	t.Parallel()

	const drive = "personal:aliceaccount"
	noAllowlist := failCIMaskScript(t, map[string]string{"ONEDRIVE_TEST_DRIVE": drive}, nil)
	assert.Contains(t, noAllowlist, "ONEDRIVE_ALLOWED_TEST_ACCOUNTS_FROM_VAULT must name the Key Vault secret")
	assert.NotContains(t, noAllowlist, drive)

	empty := failCIMaskScript(t, map[string]string{"ONEDRIVE_TEST_DRIVE": drive, "ONEDRIVE_ALLOWED_TEST_ACCOUNTS": " "}, nil)
	assert.Contains(t, empty, "the Key Vault secret ONEDRIVE_ALLOWED_TEST_ACCOUNTS_FROM_VAULT names holds nothing")

	allowed := map[string]string{"ONEDRIVE_TEST_DRIVE": drive, "ONEDRIVE_ALLOWED_TEST_ACCOUNTS": drive}
	noCatalog := failCIMaskScript(t, allowed, nil)
	assert.Contains(t, noCatalog, "ONEDRIVE_TEST_CATALOG_FROM_VAULT must name the Key Vault secret")
	allowed["ONEDRIVE_TEST_CATALOG"] = "alice.a@example.test"
	noAccounts := failCIMaskScript(t, allowed, nil)
	assert.Contains(t, noAccounts, "the Key Vault secret ONEDRIVE_TEST_CATALOG_FROM_VAULT names holds no catalog")
	assert.NotContains(t, noAccounts, "alice")

	unknown := failCIMaskScript(t, map[string]string{"ONEDRIVE_ALLOWED_TEST_ACCOUNTS": drive}, map[string]string{
		"ONEDRIVE_TEST_DRIVE_FROM_VAULT": "onedrive-test-missing",
	})
	assert.Contains(t, unknown, "SecretNotFound")
	assert.NotContains(t, unknown, drive)
}

// ciFakeVaultName is the vault the masking script's tests point it at.
const ciFakeVaultName = "kv-test"

// ciFakeCurl stands in for curl, answering the three requests
// scripts/ci-keyvault.sh makes: the job's OIDC token, the Entra token
// exchange, and a read or a write (PUT) of a secret of the fake vault, kept
// in the file of the secret's name. A secret with no file is Key Vault's 404 SecretNotFound; any
// other request is refused.
const ciFakeCurl = `#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
out = args[args.index("-o") + 1]
url = [a for a in args if a.startswith("http")][-1]
def answer(status, doc):
    with open(out, "w") as f:
        json.dump(doc, f)
    sys.stdout.write(str(status))
if url.startswith(os.environ["ACTIONS_ID_TOKEN_REQUEST_URL"]):
    answer(200, {"value": "fake-oidc"})
elif url.startswith("https://login.microsoftonline.com/"):
    answer(200, {"access_token": "fake-access"})
elif url.startswith("https://` + ciFakeVaultName + `.vault.azure.net/secrets/"):
    name = url.split("/secrets/")[1].split("?")[0]
    path = os.path.join(os.environ["FAKE_VAULT_DIR"], name)
    if "PUT" in args:
        doc = json.load(open(args[args.index("--data-binary") + 1][1:]))
        with open(path, "w") as f:
            f.write(doc["value"])
        with open(path + ".content-type", "w") as f:
            f.write(doc["contentType"])
        answer(200, {"id": name})
    elif os.path.exists(path):
        answer(200, {"value": open(path).read()})
    else:
        answer(404, {"error": {"code": "SecretNotFound", "message": "not found"}})
else:
    sys.stderr.write("fake curl: unexpected request: %s\n" % url)
    sys.exit(2)
`

// ciMaskScriptCommand is the masking script, ready to run with only the
// runner's variables and the given ones, and with the fake curl first
// on PATH answering for a vault that holds vault's values: each under a
// secret of its own, which the command's environment names through
// <NAME>_FROM_VAULT.
func ciMaskScriptCommand(t *testing.T, runnerTemp, githubEnv string, vault, vars map[string]string) *exec.Cmd {
	t.Helper()

	fake := t.TempDir()
	bin := filepath.Join(fake, "bin")
	secrets := filepath.Join(fake, "vault")
	require.NoError(t, os.MkdirAll(bin, 0o750))
	require.NoError(t, os.MkdirAll(secrets, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), []byte(ciFakeCurl), 0o700)) //nolint:gosec // an executable stand-in the test runs

	script := filepath.Join(repoRootForTest(t), ciMaskScript)
	env := []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"RUNNER_TEMP=" + runnerTemp, "GITHUB_ENV=" + githubEnv,
		"AZURE_KEY_VAULT=" + ciFakeVaultName, "FAKE_VAULT_DIR=" + secrets,
		"AZURE_CLIENT_ID=fake-client", "AZURE_TENANT_ID=fake-tenant",
		"ACTIONS_ID_TOKEN_REQUEST_URL=https://token.actions.invalid/token?x=1",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN=fake-request",
	}
	for name, value := range vault {
		secret := "secret-" + strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		require.NoError(t, os.WriteFile(filepath.Join(secrets, secret), []byte(value+"\n"), 0o600))
		env = append(env, name+ciFromVaultSuffix+"="+secret)
	}
	for name, value := range vars {
		env = append(env, name+"="+value)
	}
	cmd := exec.CommandContext(t.Context(), "bash", script) //nolint:gosec // the repository's own script under a fixed interpreter
	cmd.Env = env

	return cmd
}

// runCIMaskScript runs the masking script with only the given vault values
// and variables and the runner's, and returns what it printed and what it
// exported.
func runCIMaskScript(t *testing.T, runnerTemp, githubEnv string, vault, vars map[string]string) (string, []string) {
	t.Helper()

	cmd := ciMaskScriptCommand(t, runnerTemp, githubEnv, vault, vars)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), "stderr: %s", stderr.String())
	assert.Empty(t, stderr.String())

	exported, err := readFile(githubEnv)
	require.NoError(t, err)

	return stdout.String(), strings.Split(strings.TrimSpace(string(exported)), "\n")
}

// failCIMaskScript runs the masking script as runCIMaskScript does, requires
// it to fail, and returns what it printed to stderr.
func failCIMaskScript(t *testing.T, vault, vars map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	cmd := ciMaskScriptCommand(t, dir, filepath.Join(dir, "github-env"), vault, vars)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	require.Error(t, cmd.Run())

	return stderr.String()
}

// ciJobSteps splits a job's `steps:` list into its steps' lines.
func ciJobSteps(job ciWorkflowJob) [][]string {
	var steps [][]string
	inSteps := false
	for _, line := range job.lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     ") {
			inSteps = line == "    steps:"
			continue
		}
		if !inSteps {
			continue
		}
		if strings.HasPrefix(line, "      - ") {
			steps = append(steps, []string{"        " + strings.TrimPrefix(line, "      - ")})
			continue
		}
		if len(steps) > 0 {
			steps[len(steps)-1] = append(steps[len(steps)-1], line)
		}
	}

	return steps
}

// ciBlockEntries returns the `KEY: value` entries of the map that header
// opens, two spaces deeper than the header.
func ciBlockEntries(lines []string, header string) map[string]string {
	entries := map[string]string{}
	indent := strings.Repeat(" ", len(header)-len(strings.TrimLeft(header, " "))+2)
	in := false
	for _, line := range lines {
		if line == header {
			in = true
			continue
		}
		trimmed := strings.TrimSpace(line)
		if !in || trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(line, indent+" ") {
			continue
		}
		if !strings.HasPrefix(line, indent) {
			in = false
			continue
		}
		if key, value, ok := strings.Cut(trimmed, ": "); ok {
			entries[key] = value
		}
	}

	return entries
}

// ciStepRun returns a step's `run:` script, block or single line.
func ciStepRun(step []string) string {
	const runKey = "        run: "
	var script []string
	in := false
	for _, line := range step {
		if value, ok := strings.CutPrefix(line, runKey); ok {
			if value != "|" {
				return value
			}
			in = true
			continue
		}
		if in {
			if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "          ") {
				break
			}
			script = append(script, strings.TrimPrefix(line, "          "))
		}
	}

	return strings.Join(script, "\n")
}

// Validates: R-6.10.27
//
// The Key Vault script, against the stand-in vault: a download writes the
// secret's value byte for byte, an upload sets the secret to the file's
// content as JSON, and a missing secret fails naming it and Key Vault's error
// code, never a value.
func TestCIKeyVaultScript_DownloadsAndUploadsSecrets(t *testing.T) {
	t.Parallel()

	fake := t.TempDir()
	bin := filepath.Join(fake, "bin")
	vault := filepath.Join(fake, "vault")
	require.NoError(t, os.MkdirAll(bin, 0o750))
	require.NoError(t, os.MkdirAll(vault, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "curl"), []byte(ciFakeCurl), 0o700)) //nolint:gosec // an executable stand-in the test runs
	const token = "token one\twith a tab\n"
	require.NoError(t, os.WriteFile(filepath.Join(vault, "cache"), []byte(token), 0o600))

	script := filepath.Join(repoRootForTest(t), "scripts", "ci-keyvault.sh")
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{script}, args...)...) //nolint:gosec // the repository's own script under a fixed interpreter
		cmd.Env = []string{
			"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"AZURE_KEY_VAULT=" + ciFakeVaultName, "FAKE_VAULT_DIR=" + vault,
			"AZURE_CLIENT_ID=fake-client", "AZURE_TENANT_ID=fake-tenant",
			"ACTIONS_ID_TOKEN_REQUEST_URL=https://token.actions.invalid/token?x=1",
			"ACTIONS_ID_TOKEN_REQUEST_TOKEN=fake-request",
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	downloaded := filepath.Join(fake, "token.json")
	out, err := run("download", "cache", downloaded)
	require.NoError(t, err, out)
	got, err := readFile(downloaded)
	require.NoError(t, err)
	assert.Equal(t, token, string(got), "the value is written byte for byte")

	rotated := filepath.Join(fake, "rotated.json")
	require.NoError(t, os.WriteFile(rotated, []byte("token two\n"), 0o600))
	out, err = run("upload", "cache", rotated)
	require.NoError(t, err, out)
	assert.Empty(t, out, "an upload prints nothing")
	stored, err := readFile(filepath.Join(vault, "cache"))
	require.NoError(t, err)
	assert.Equal(t, "token two\n", string(stored))
	contentType, err := readFile(filepath.Join(vault, "cache.content-type"))
	require.NoError(t, err)
	assert.Equal(t, "application/json", string(contentType))

	out, err = run("get", "missing")
	require.Error(t, err)
	assert.Contains(t, out, "read secret missing: HTTP 404 SecretNotFound")
}

// Validates: R-6.10.22
//
// CI never tests the same tree twice. The PR lane's slow jobs and the live
// jobs wait for the tree check and skip, on a pull request and a push, when
// it found the tree already passed; the race job, which no pull request runs,
// never skips; and `CI gate` needs the tree check, fails unless it succeeded,
// and records the passed tree as the artifact the check looks for.
func TestCISlowJobsSkipATreeAnEarlierRunPassed(t *testing.T) {
	t.Parallel()

	jobs, err := readCIWorkflowJobs(repoRootForTest(t))
	require.NoError(t, err)
	byName := map[string]ciWorkflowJob{}
	for _, job := range jobs {
		byName[job.name] = job
	}
	const skipTerm = ciTestedTreeOperand + " != 'true'"

	tested, ok := byName[ciTestedJob]
	require.True(t, ok, "ci.yml has no %s job", ciTestedJob)
	_, conditioned, err := tested.key(ciJobIfKey)
	require.NoError(t, err)
	assert.False(t, conditioned, "the tree check runs on every event")
	assert.Contains(t, tested.blockEntries(ciJobPermissionsKey), "actions: read")
	for _, want := range []string{`script/ci-tested-tree self-test`, `script/ci-tested-tree "$EVENT_NAME" >> "$GITHUB_OUTPUT"`} {
		assert.True(t, slices.ContainsFunc(tested.lines, func(line string) bool {
			return strings.HasSuffix(strings.TrimSpace(line), "run: "+want)
		}), "the tree check runs %s", want)
	}

	for _, name := range []string{"verify-lint", "verify-unit", prCheckIntegration, prCheckE2E} {
		job, exists := byName[name]
		require.True(t, exists, "ci.yml has no %s job", name)
		needs, needsErr := job.needs()
		require.NoError(t, needsErr)
		assert.Contains(t, needs, ciTestedJob, "%s waits for the tree check", name)
		condition, _, keyErr := job.key(ciJobIfKey)
		require.NoError(t, keyErr)
		for _, conjunction := range strings.Split(unwrapCIExpression(condition), " || ") {
			if strings.Contains(conjunction, "'"+ciEventPullRequest+"'") || strings.Contains(conjunction, "'"+ciEventPush+"'") {
				assert.Contains(t, conjunction, skipTerm, "%s skips a tested tree on %q", name, conjunction)
			} else {
				assert.NotContains(t, conjunction, skipTerm, "%s never skips on %q", name, conjunction)
			}
		}
	}

	race, ok := byName[ciRaceJob]
	require.True(t, ok)
	condition, _, err := race.key(ciJobIfKey)
	require.NoError(t, err)
	assert.NotContains(t, condition, ciTestedTreeOperand, "no pull request tested the tree under the race detector")

	gate, ok := byName["gate"]
	require.True(t, ok, "ci.yml has no gate job")
	needs, err := gate.needs()
	require.NoError(t, err)
	assert.Contains(t, needs, ciTestedJob)
	gateText := strings.Join(gate.lines, "\n")
	assert.Contains(t, gateText, `jq -e '.tested.result == "success"'`, "the gate fails unless the tree check succeeded")
	assert.Contains(t, gateText, "name: ci-passed-${{ needs.tested.outputs.tree }}", "the gate records the passed tree")
}
