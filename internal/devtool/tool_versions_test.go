package devtool

import (
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CI and the cloud environment's setup script each install the formatters
// and the linter, in shells that share no file. Every place names the same
// version of each tool, so a session formats and lints as CI does.
func TestCIAndTheCloudEnvironmentInstallTheSameToolVersions(t *testing.T) {
	t.Parallel()

	repoRoot := repoRootForTest(t)
	ci := ciWorkflowText(t, repoRoot)
	cloud, err := readFile(filepath.Join(repoRoot, "docs", "reference", "cloud-development.md"))
	require.NoError(t, err)

	tools := []struct{ name, inCI, inCloud string }{
		{name: "gofumpt", inCI: `mvdan\.cc/gofumpt@(\S+)`, inCloud: `mvdan\.cc/gofumpt@(\S+)`},
		{name: "goimports", inCI: `cmd/goimports@(\S+)`, inCloud: `cmd/goimports@(\S+)`},
		{
			name:    "golangci-lint",
			inCI:    `golangci-lint-action@[^\n]+\n\s+with:\n\s+version: (\S+)`,
			inCloud: `cmd/golangci-lint@(\S+)`,
		},
	}
	for _, tool := range tools {
		pinned := regexp.MustCompile(tool.inCloud).FindStringSubmatch(string(cloud))
		require.NotNil(t, pinned, "cloud-development.md installs no %s", tool.name)

		inCI := regexp.MustCompile(tool.inCI).FindAllStringSubmatch(ci, -1)
		require.NotEmpty(t, inCI, "ci.yml installs no %s", tool.name)
		for _, match := range inCI {
			assert.Equal(t, pinned[1], match[1], "%s in ci.yml and in cloud-development.md", tool.name)
		}
	}
}
