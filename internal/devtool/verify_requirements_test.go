package devtool

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeRequirementFixture(t *testing.T, requirements, design, goSource string) string {
	t.Helper()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(root, designDocsDir), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "demo"), 0o750))

	require.NoError(t, os.WriteFile(
		filepath.Join(root, "docs", "requirements-reqs.md"), []byte(requirements), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, designDocsDir, "design.md"), []byte(design), 0o600))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "internal", "demo", "demo_test.go"), []byte(goSource), 0o600))

	return root
}

// Validates: R-6.10.12
func TestFindRequirementViolations_ResolvedReferencesPass(t *testing.T) {
	root := writeRequirementFixture(t,
		"## R-1 Group\n\n- R-1.1: does a thing. [verified]\n",
		"Implements: R-1\n",
		"package demo\n\n// "+validatesMarker+" R-1.1\nfunc TestThing() {}\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	assert.Empty(t, violations)
}

// Validates: R-6.10.12
//
// A renamed or deleted requirement must not leave citations pointing at
// nothing, which is how a test keeps looking like evidence for a rule that no
// longer exists.
func TestFindRequirementViolations_DanglingValidatesReferenceFails(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: does a thing. [verified]\n",
		"Implements: R-1.1\n",
		"package demo\n\n// "+validatesMarker+" R-9.9.9\nfunc TestThing() {}\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Contains(t, violations[0].Detail, "R-9.9.9")
	assert.Contains(t, violations[0].Location, "demo_test.go")
}

// Validates: R-6.10.12
func TestFindRequirementViolations_DanglingImplementsReferenceFails(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: does a thing. [verified]\n",
		"Implements: R-1.1, R-8.8\n",
		"package demo\n\n// "+validatesMarker+" R-1.1\nfunc TestThing() {}\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Contains(t, violations[0].Detail, "R-8.8")
}

// Validates: R-6.10.12
//
// The reverse direction is the dangerous one: a verified status with no
// evidence reads as proof of behavior nobody demonstrated.
func TestFindRequirementViolations_VerifiedWithoutEvidenceFails(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: does a thing. [verified]\n- R-2.1: does another. [verified]\n",
		"Implements: R-1.1\n",
		"package demo\n\n// "+validatesMarker+" R-1.1\nfunc TestThing() {}\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Contains(t, violations[0].Detail, "R-2.1")
	assert.Contains(t, violations[0].Detail, "no test cites it")
}

// Validates: R-6.10.12
//
// Docs cite groups and tests cite criteria, so group-level evidence has to
// count for the criteria underneath it.
func TestFindRequirementViolations_GroupLevelEvidenceCoversItsCriteria(t *testing.T) {
	root := writeRequirementFixture(t,
		"## R-1 Group\n\n- R-1.1: a. [verified]\n- R-1.2: b. [verified]\n",
		"Implements: R-1\n",
		"package demo\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	assert.Empty(t, violations)
}

// Validates: R-6.10.12
//
// Only verified claims need evidence; planned and designed work does not.
func TestFindRequirementViolations_UnverifiedStatusesNeedNoEvidence(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: planned work. [planned]\n- R-1.2: designed work. [designed]\n",
		"",
		"package demo\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	assert.Empty(t, violations)
}

// Validates: R-6.10.12
//
// Two requirement lines declared one ID and the check passed: every citation
// of the ID resolved, to whichever of the two a reader found first, and the
// status of one could stand in for the other's.
func TestRequirementTraceability_RefusesAnIDDefinedTwice(t *testing.T) {
	t.Parallel()

	root := writeRequirementFixture(t,
		"## R-1 Group\n\n- R-1.1: does a thing. [verified]\n- R-1.2: does another. [planned]\n",
		"Implements: R-1\n",
		"package demo\n\n// "+validatesMarker+" R-1.1\nfunc TestThing() {}\n")
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "docs", "requirements-more.md"),
		[]byte("## R-2 Other\n\n- R-1.1: does a different thing. [planned]\n"), 0o600))

	var stdout bytes.Buffer
	err := runRequirementTraceability(t.Context(), nil, root, nil, &stdout, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "R-1.1 is defined by more than one requirement line")
	assert.Contains(t, err.Error(), "docs/requirements-more.md:3")
	assert.Contains(t, err.Error(), "docs/requirements-reqs.md:3")
	assert.NotContains(t, err.Error(), "R-1.2", "an ID defined once is not reported")
}

// Validates: R-6.10.12
func TestFindRequirementViolations_RealRepoIsClean(t *testing.T) {
	violations, err := findRequirementViolations(repoRootForTest(t))
	require.NoError(t, err)
	assert.Empty(t, violations)
}

// Validates: R-6.10.12
//
// A criterion that wraps over several lines carries its status on the last
// one. The check read the first line alone, so seventeen criteria had no
// status it knew of and a verified one among them needed no evidence.
func TestFindRequirementViolations_ReadsTheStatusOfAWrappedCriterion(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: does a thing\n  over two lines. [verified]\n\nProse. [aside]\n",
		"No implementation line.\n",
		"package demo\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Contains(t, violations[0].Detail, "R-1.1 is marked [verified] but no test cites it")
}

// Validates: R-6.10.12
func TestFindRequirementViolations_EveryCriterionEndsWithAStatusOfTheLegend(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: has none.\n- R-1.2: has prose after it. [future] Later.\n- R-1.3: is unknown. [done]\n- R-1.4: is fine. [future]\n",
		"No implementation line.\n",
		"package demo\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 3)
	for i, id := range []string{"R-1.1", "R-1.2", "R-1.3"} {
		assert.Contains(t, violations[i].Detail, id+" does not end with a status of the legend")
		assert.Equal(t, fmt.Sprintf("docs/requirements-reqs.md:%d", i+1), violations[i].Location)
	}
}

// Validates: R-6.10.12
//
// The requirement line owns the status. A design doc that repeated it told
// another one for ten IDs.
func TestFindRequirementViolations_ADesignDocRepeatsNoStatus(t *testing.T) {
	root := writeRequirementFixture(t,
		"- R-1.1: does a thing. [verified]\n",
		"Implements: R-1.1 [designed]\n",
		"package demo\n")

	violations, err := findRequirementViolations(root)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Equal(t, "docs/design/design.md:1", violations[0].Location)
	assert.Contains(t, violations[0].Detail, "names a status; the requirement line owns it")
}
