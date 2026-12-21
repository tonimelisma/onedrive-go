package devtool

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.42
func TestFindMarkdownLinkViolations_FlagsAMissingFileAndAMissingHeading(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	fence := "```"
	for name, content := range map[string]string{
		"README.md": "# Demo\n\n" +
			"[file](docs/a.md) [heading](docs/a.md#the-get-command-and-its-flags) [repeat](docs/a.md#setup-1)\n" +
			"[here](#demo) [site](https://example.com/x#y) [folder](docs) [rooted](/docs/a.md) [id](docs/a.md#kept)\n" +
			"[gone](docs/b.md) [renamed](docs/a.md#old-name)\n" +
			"`[code](nowhere.md)`\n" +
			fence + "\n[fenced](nowhere.md)\n" + fence + "\n" +
			"[no such section](#missing)\n",
		"docs/a.md": "# A\n\n## The `get` command, and its [flags](../README.md)\n\n## Setup\n\n## Setup\n\n" +
			"<a id=\"kept\"></a>\n\n" + fence + "\n## old name\n" + fence + "\n",
		".claude/worktrees/w/README.md": "[gone](nowhere.md)\n",
	} {
		require.NoError(t, writeFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content)))
	}

	violations, err := findMarkdownLinkViolations(root)
	require.NoError(t, err)

	assert.Equal(t, []checkViolation{
		{Location: "README.md:5", Detail: "link docs/b.md: no such file"},
		{Location: "README.md:5", Detail: "link docs/a.md#old-name: no such heading"},
		{Location: "README.md:10", Detail: "link #missing: no such heading"},
	}, violations)
}

// Validates: R-6.10.42
func TestFindMarkdownLinkViolations_RealRepoIsClean(t *testing.T) {
	violations, err := findMarkdownLinkViolations(repoRootForTest(t))
	require.NoError(t, err)
	assert.Empty(t, violations)
}
