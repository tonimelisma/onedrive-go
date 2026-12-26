package devtool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.5
//
// Only a test may flatten an error; no other file is exempt by its name.
func TestFindOutputBoundaryViolations_ReadsEveryFileButTests(t *testing.T) {
	t.Parallel()

	read := []string{
		"main.go", "internal/cli/root.go", "internal/config/write.go", "internal/devtool/verify.go", "cmd/devtool/main.go",
		"e2e/helpers.go", "testutil/testenv.go", "pkg/quickxorhash/quickxorhash.go",
	}
	repoRoot := t.TempDir()
	for _, rel := range append([]string{"internal/config/write_test.go", "e2e/sync_e2e_test.go"}, read...) {
		writeOutputBoundaryFixture(t, repoRoot, rel, `package sample

import "log/slog"

func attrs(logger *slog.Logger, err error) {
	logger.Warn("flattened", slog.String("error", err.Error()))
}
`)
	}

	violations, err := findOutputBoundaryViolations(repoRoot)
	require.NoError(t, err)

	reported := make([]string, 0, len(violations))
	for _, violation := range violations {
		reported = append(reported, strings.TrimRight(violation.Location, ":0123456789"))
	}
	assert.ElementsMatch(t, read, reported)
}

func writeOutputBoundaryFixture(t *testing.T, repoRoot string, rel string, content string) {
	t.Helper()

	path := filepath.Join(repoRoot, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// Validates: R-6.10.5
//
// Regression: flattened with err.Error(), an "error" attribute was shown on
// the default console as its whole wrap chain (the remote observer's outage
// warning printed the delta URL with its cursor). Logged as an error value it
// renders as a plain reason.
func TestFindOutputBoundaryViolationsRejectsFlattenedErrorAttrs(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	writeOutputBoundaryFixture(t, repoRoot, "internal/sync/bad.go", `package sync

import (
	"errors"
	"log/slog"
)

func attrs(logger *slog.Logger, err error, storedMessage string) {
	logger.Warn("flattened", slog.String("error", err.Error()))
	logger.Warn("value", slog.Any("error", err))
	logger.Warn("other key", slog.String("reason", err.Error()))
	logger.Warn("stored message", slog.String("error", storedMessage))
	_ = errors.New("x")
}
`)

	violations, err := findOutputBoundaryViolations(repoRoot)
	require.NoError(t, err)

	require.Len(t, violations, 1)
	assert.Equal(t, "internal/sync/bad.go:9", violations[0].Location)
	assert.Contains(t, violations[0].Detail, `slog.Any("error", err)`)
}
