package devtool

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.11
//
// The branch clean-up fails when GitHub does not list the branches: it read a
// failed listing as a repository without branches and reported success.
func TestBranchCleanupScript_AFailedListingIsAFailure(t *testing.T) {
	t.Parallel()

	run := func(branches string) (string, error) {
		bin := t.TempDir()
		stub := `#!/bin/sh
case "$*" in
*"/branches?"*) ` + branches + ` ;;
*) echo main ;;
esac
`
		require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o700))                                         //nolint:gosec // an executable stand-in the test runs
		cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(repoRootFromDevtoolPackage(t), "script", "branch-cleanup")) //nolint:gosec // the repository's own script under a fixed interpreter
		cmd.Env = []string{
			"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"GITHUB_REPOSITORY=owner/repo", "DRY_RUN=1",
		}
		out, err := cmd.CombinedOutput()

		return string(out), err
	}

	out, err := run(`echo "HTTP 502" >&2; exit 1`)
	require.Error(t, err, out)

	out, err = run(`echo "1111 false main"; echo "2222 true held"`)
	require.NoError(t, err, out)
	assert.Equal(t, "kept held: protected\n", out)
}
