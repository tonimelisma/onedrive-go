package devtool

import (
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
	for _, family := range seededFamilies() {
		assert.Contains(t, workflow, family.test, "the sweep searches %s", family.test)
	}
	for name := range seedsCounts() {
		assert.Contains(t, workflow, name+"=")
	}
	assert.Contains(t, workflow, "comm -23 branch.txt main.txt > new.txt")
	assert.Contains(t, workflow, "test ! -s new.txt")
}
