package config

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repoRootFromConfigPackage(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	require.NoError(t, err)

	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func templateCommentedKeys(template string) []string {
	re := regexp.MustCompile(`(?m)^# ([a-z0-9_]+) =`)
	matches := re.FindAllStringSubmatch(template, -1)
	keys := make([]string, 0, len(matches))

	for _, match := range matches {
		keys = append(keys, match[1])
	}

	slices.Sort(keys)

	return keys
}

func docFieldKeys(t *testing.T, header string) []string {
	t.Helper()

	docPath := filepath.Join(repoRootFromConfigPackage(t), "docs", "design", "config.md")
	//nolint:gosec // test intentionally reads a repo-owned doc path
	data, err := os.ReadFile(docPath)
	require.NoError(t, err)

	lines := strings.Split(string(data), "\n")
	var keys []string
	inSection := false

	for _, line := range lines {
		switch {
		case strings.TrimSpace(line) == header:
			inSection = true
		case inSection && strings.HasPrefix(line, "### "):
			inSection = false
		case inSection && strings.HasPrefix(line, "| `"):
			parts := strings.Split(line, "|")
			require.GreaterOrEqual(t, len(parts), 3, "unexpected field-reference row: %q", line)
			key := strings.TrimSpace(parts[1])
			keys = append(keys, strings.Trim(key, "`"))
		}
	}

	slices.Sort(keys)

	return keys
}

// Validates: R-4.2.1, R-4.9.4
func TestDefaultConfigTemplate_ExactGlobalKeySet(t *testing.T) {
	t.Parallel()

	assert.Equal(t, globalKeys(), templateCommentedKeys(defaultConfigTemplate()))
}

// Validates: R-4.9.4
func TestConfigDesignFieldReference_ExactKeySets(t *testing.T) {
	t.Parallel()

	assert.Equal(t, globalKeys(), docFieldKeys(t, "### Global Fields"))
	assert.Equal(t, slices.Sorted(maps.Keys(driveKeyTypes())), docFieldKeys(t, "### Per-Drive Fields"))
}
