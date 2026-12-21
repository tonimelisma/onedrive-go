package devtool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.18
func TestFindUndefinedLabelViolations_FlagsALabelInCodeAndDocs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for path, content := range map[string]string{
		"internal/demo/demo.go":   "package demo\n\n// kept in the trash (P-4).\n",
		"docs/design/demo.md":     "A rule (P-6) and a requirement (R-2.17.6).\n",
		"docs/lessons.md":         "An old note (P-4).\n",
		"internal/demo/old.go":    "package demo\n\n// falls back to a download (B-207).\nfunc TestUpload_B068_Filled() {}\n",
		"internal/demo/defect.go": "package demo\n\n// never a delete (D-059c).\n",
		"internal/demo/clean.go":  "package demo\n\n// kept in the trash (R-6.4.9), see UTF-8, B-tree, L-32 and ABCD-1234.\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}

	violations, err := findUndefinedLabelViolations(root)
	require.NoError(t, err)

	locations := make([]string, 0, len(violations))
	for _, violation := range violations {
		locations = append(locations, violation.Location)
	}
	assert.ElementsMatch(t, []string{
		"internal/demo/demo.go:3", "docs/design/demo.md:1", "docs/lessons.md:1",
		"internal/demo/old.go:3", "internal/demo/old.go:4", "internal/demo/defect.go:3",
	}, locations)
}

// Validates: R-6.10.18
func TestFindUndefinedLabelViolations_RealRepoIsClean(t *testing.T) {
	violations, err := findUndefinedLabelViolations(repoRootForTest(t))
	require.NoError(t, err)
	assert.Empty(t, violations, "undefined labels left in the tree")
}
