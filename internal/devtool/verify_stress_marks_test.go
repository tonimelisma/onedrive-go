package devtool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plantStressTests writes one test file of a planted repository, rel its path
// from the root.
func plantStressTests(t *testing.T, root, rel string, lines ...string) {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("package planted\n\n"+strings.Join(lines, "\n")+"\n"), 0o600))
}

// stressRepoForTest is a planted repository whose sync tree marks one test to
// repeat, plantedStressMember.
func stressRepoForTest(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	plantStressTests(t, root, "internal/sync/planted_test.go",
		"//stress:repeat", "func "+plantedStressMember+"(t *testing.T) {}")

	return root
}

const plantedStressMember = "TestInventedMember_Spins"

// Validates: R-6.10.8
//
// Every test of the sync tree whose name speaks of concurrency says on itself
// whether the stress lane repeats it. This runs in the quick lane, so a new
// test is marked in the change that adds it.
func TestStressMarksOfTheRepositoryAreWhole(t *testing.T) {
	t.Parallel()

	repeated, err := readStressMarks(repoRootForTest(t))
	require.NoError(t, err)
	assert.NotEmpty(t, repeated)
}

// Validates: R-6.10.8
//
// The tests the lane repeats are the ones marked so, over every package of
// the tree, each name once and in name order, build constraints aside. A name
// alone selects nothing.
func TestReadStressMarksListsTheTestsMarkedToRepeat(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	plantStressTests(t, root, "internal/sync/b_test.go",
		"// TestZ holds.", "//", "//stress:repeat", "func TestZ_Holds(t *testing.T) {}",
		"", "//stress:once a pure count", "func TestZ_DrainCount(t *testing.T) {}",
		"", "func TestZ_Plain(t *testing.T) {}")
	plantStressTests(t, root, "internal/sync/inner/a_darwin_test.go",
		"//stress:repeat", "func TestA_StopsOnCancel(t *testing.T) {}",
		"", "//stress:repeat", "func TestZ_Holds(t *testing.T) {}")
	plantStressTests(t, root, "internal/syncverify/other_test.go", "func TestWatchElsewhere(t *testing.T) {}")

	repeated, err := readStressMarks(root)
	require.NoError(t, err)
	assert.Equal(t, []string{"TestA_StopsOnCancel", "TestZ_Holds"}, repeated)
}

// Validates: R-6.10.8
//
// A test whose name speaks of concurrency and that holds no mark fails the
// reading, and so does a mark nobody could act on, each by file and line.
func TestReadStressMarksNamesWhatIsMissingOrUnreadable(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		rel   string
		lines []string
		want  string
	}{
		"a prefix without a mark": {
			lines: []string{"func TestWatchGizmo(t *testing.T) {}"},
			want:  "gizmo_test.go:3:1: TestWatchGizmo speaks of concurrency by its name and holds no stress mark",
		},
		"a word without a mark": {
			lines: []string{"// Validates: R-1.1", "func TestGizmo_DrainsOnStop(t *testing.T) {}"},
			want:  "TestGizmo_DrainsOnStop speaks of concurrency",
		},
		"once without a reason": {
			lines: []string{"//stress:once", "func TestGizmo_Drains(t *testing.T) {}"},
			want:  `gizmo_test.go:3:1: TestGizmo_Drains holds the stress mark "//stress:once"`,
		},
		"a misspelled mark": {
			lines: []string{"//stress:repeated", "func TestGizmo(t *testing.T) {}"},
			want:  `TestGizmo holds the stress mark "//stress:repeated"`,
		},
		"two marks": {
			lines: []string{"//stress:repeat", "//stress:once a count", "func TestGizmo(t *testing.T) {}"},
			want:  "gizmo_test.go:4:1: TestGizmo holds two stress marks",
		},
		"a mark on a helper": {
			lines: []string{"//stress:repeat", "func gizmo() {}"},
			want:  "a stress mark stands in the doc comment of a test of ./internal/sync/... only",
		},
		"a mark cut off from its test": {
			lines: []string{"//stress:repeat", "", "func TestGizmo(t *testing.T) {}"},
			want:  "a stress mark stands in the doc comment",
		},
		"a mark outside the tree": {
			rel:   "internal/graph/gizmo_test.go",
			lines: []string{"//stress:repeat", "func TestGizmo(t *testing.T) {}"},
			want:  "internal/graph/gizmo_test.go:3:1: a stress mark stands in the doc comment",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			rel := tc.rel
			if rel == "" {
				rel = "internal/sync/inner/gizmo_test.go"
			}
			plantStressTests(t, root, rel, tc.lines...)
			_, err := readStressMarks(root)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
