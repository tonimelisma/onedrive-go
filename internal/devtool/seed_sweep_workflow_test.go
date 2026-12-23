package devtool

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.43
//
// The sweep runs every seeded family on the branch and on main over the same
// range, holds no credential, and fails when the branch alone fails a seed.
func TestSeedSweepWorkflowComparesTheBranchWithMain(t *testing.T) {
	t.Parallel()

	const path = workflowDir + "/seed-sweep.yml"
	data, err := readFile(filepath.Join(repoRootFromDevtoolPackage(t), path))
	require.NoError(t, err)
	workflow := string(data)

	assert.Contains(t, workflow, "\non:\n  workflow_dispatch:\n")
	assert.NotContains(t, workflow, "pull_request:")
	assert.Contains(t, workflow, "\npermissions:\n  contents: read\n\njobs:\n")
	assert.NotContains(t, workflow, "secrets.")
	assert.NotContains(t, workflow, "environment:")
	assert.Empty(t, workflowPinFindings(path, workflow))

	assert.Contains(t, workflow, "side: [branch, main]")
	assert.Contains(t, workflow, `run: bash scripts/seed-sweep.sh search "${SIDE}" "${SHARD}" "${START}" "${NAMED}"`)
	assert.Contains(t, workflow, `run: bash scripts/seed-sweep.sh compare "${NAMED}"`)

	data, err = readFile(filepath.Join(repoRootFromDevtoolPackage(t), seedSweepScript))
	require.NoError(t, err)
	script := string(data)
	for _, family := range seededFamilies() {
		assert.Contains(t, script, family.test, "the sweep searches %s", family.test)
	}
	for name := range seedsCounts() {
		assert.Contains(t, script, name+"=")
	}
}

const seedSweepScript = "scripts/seed-sweep.sh"

// runSeedSweepScript runs the sweep's script in dir with a go in front of the
// real one that prints output and exits with status.
func runSeedSweepScript(t *testing.T, dir, output string, status int, args ...string) (string, error) {
	t.Helper()

	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "output"), []byte(output), 0o600))
	stub := fmt.Sprintf("#!/bin/sh\ncat %q\nexit %d\n", filepath.Join(bin, "output"), status)
	//nolint:gosec // The stand-in must be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o700))

	// macOS's wc pads its count with spaces.
	wc, err := exec.LookPath("wc")
	require.NoError(t, err)
	stub = fmt.Sprintf("#!/bin/sh\nprintf '%%8d\\n' \"$(%q \"$@\")\"\n", wc)
	//nolint:gosec // The stand-in must be executable.
	require.NoError(t, os.WriteFile(filepath.Join(bin, "wc"), []byte(stub), 0o700))

	script := filepath.Join(repoRootFromDevtoolPackage(t), seedSweepScript)
	cmd := exec.CommandContext(t.Context(), "bash", append([]string{script}, args...)...) //nolint:gosec // the repository's own script under a fixed interpreter
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_STEP_SUMMARY=")
	printed, err := cmd.CombinedOutput()

	return string(printed), err
}

const (
	seedSweepReplay = "seed-replay: ONEDRIVE_GO_MODEL_SEED=7 go test -run '^TestX$' ./internal/sync"
	seedSweepFailed = "--- FAIL: TestX (0.10s)\n    x_test.go:1: " + seedSweepReplay + "\nFAIL\n"
)

// Validates: R-6.10.43
//
// A search ends with the failing seeds it found, or with an error: a test
// that failed without naming a seed, a run without a test and one that did not
// reach its end are never "no failing seed".
func TestSeedSweepSearchHidesNoFailure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		output  string
		status  int
		seeds   string
		refused string
	}{
		{name: "every seed passes", output: "ok  \tx\t1.0s\n"},
		{name: "a failing seed", output: seedSweepFailed, status: 1, seeds: seedSweepReplay + "\n"},
		{name: "another test failed too", output: seedSweepFailed + "--- FAIL: TestY (0.00s)\n", status: 1, refused: "TestY failed and names no seed"},
		{name: "a build that failed", output: "FAIL\tx [build failed]\n", status: 1, refused: "ended without a result"},
		{name: "the deadline", output: seedSweepFailed + "panic: test timed out after 40m0s\n", status: 2, refused: "ended without a result"},
		{name: "no test", output: "ok  \tx\t0.1s [no tests to run]\n", refused: "ran no test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			printed, err := runSeedSweepScript(t, dir, tc.output, tc.status, "search", "branch", "0", "7", "7")
			if tc.refused != "" {
				require.Error(t, err, printed)
				assert.Contains(t, printed, tc.refused)

				return
			}
			require.NoError(t, err, printed)
			found, err := readFile(filepath.Join(dir, "results", "branch-0.txt"))
			require.NoError(t, err)
			assert.Equal(t, tc.seeds, string(found))
		})
	}
}

// Validates: R-6.10.43
//
// A range of seeds answers whether the branch adds a failure; named seeds
// answer whether they pass, so one that fails on both sides fails the sweep.
func TestSeedSweepCompareAnswersWhatWasAsked(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, branch, main, named, refused, says string
	}{
		{name: "none fails"},
		{name: "none of the named fails", named: "7"},
		{name: "the branch adds one", branch: seedSweepReplay, refused: "the branch fails a seed that main passes"},
		{name: "one fails on both", branch: seedSweepReplay, main: seedSweepReplay, says: "::warning::1 seeds fail on both sides"},
		{name: "a named one fails on both", branch: seedSweepReplay, main: seedSweepReplay, named: "7", refused: "a named seed still fails"},
		{name: "a named one fails on main alone", main: seedSweepReplay, named: "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "results"), 0o750))
			for side, seeds := range map[string]string{"branch": tc.branch, "main": tc.main} {
				if seeds != "" {
					seeds += "\n"
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "results", side+"-0.txt"), []byte(seeds), 0o600))
			}
			printed, err := runSeedSweepScript(t, dir, "", 0, "compare", tc.named)
			if tc.refused != "" {
				require.Error(t, err, printed)
				assert.Contains(t, printed, tc.refused)

				return
			}
			require.NoError(t, err, printed)
			assert.Contains(t, printed, tc.says)
		})
	}
}
