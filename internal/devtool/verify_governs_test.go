package devtool

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// governsFixture builds a throwaway repo with the directory shape the check
// expects: production Go files under internal/, and design docs under
// docs/design.
type governsFixture struct {
	root string
}

func newGovernsFixture(t *testing.T) governsFixture {
	t.Helper()

	return governsFixture{root: t.TempDir()}
}

func (f governsFixture) writeGo(t *testing.T, rel string, body string) {
	t.Helper()

	path := filepath.Join(f.root, filepath.FromSlash(rel))
	require.NoError(t, mkdirAll(filepath.Dir(path)))
	require.NoError(t, writeFile(path, []byte(body)))
}

func (f governsFixture) writeDoc(t *testing.T, name string, body string) {
	t.Helper()

	path := filepath.Join(f.root, "docs", "design", name)
	require.NoError(t, mkdirAll(filepath.Dir(path)))
	require.NoError(t, writeFile(path, []byte(body)))
}

func (f governsFixture) run(t *testing.T) error {
	t.Helper()

	return runSpecGoverns(context.Background(), &fakeRunner{}, f.root, nil, &bytes.Buffer{}, &bytes.Buffer{})
}

// Validates: R-6.10.5
func TestSpecGoverns_AcceptsFullyGovernedTree(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/*.go\n")

	require.NoError(t, f.run(t))
}

// Validates: R-6.10.5
func TestSpecGoverns_RejectsUngovernedProductionFile(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeGo(t, "internal/other/other.go", "package other\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/*.go\n")

	err := f.run(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "internal/other/other.go: no design doc GOVERNS this file")
}

// Validates: R-6.10.5
//
// Test files are not production files and must not require ownership.
func TestSpecGoverns_IgnoresTestFiles(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeGo(t, "internal/thing/thing_test.go", "package thing\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/thing.go\n")

	require.NoError(t, f.run(t))
}

// Validates: R-6.10.5
func TestSpecGoverns_RejectsPatternMatchingNothing(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/*.go, internal/thing/moved.go\n")

	err := f.run(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `GOVERNS pattern "internal/thing/moved.go" matches no file`)
}

// Validates: R-6.10.5
//
// A narrower pattern is the intended owner, so a doc can own a subset of a
// directory another doc owns broadly.
func TestSpecGoverns_MoreSpecificPatternWinsOverBroadGlob(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/cli/root.go", "package cli\n")
	f.writeGo(t, "internal/cli/drive_add.go", "package cli\n")
	f.writeDoc(t, "cli.md", "# CLI\n\nGOVERNS: internal/cli/*.go\n")
	f.writeDoc(t, "drive.md", "# Drive\n\nGOVERNS: internal/cli/drive_*.go\n")

	require.NoError(t, f.run(t))
}

// Validates: R-6.10.5
func TestSpecGoverns_RejectsEquallySpecificDoubleOwnership(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeDoc(t, "a.md", "# A\n\nGOVERNS: internal/thing/thing.go\n")
	f.writeDoc(t, "b.md", "# B\n\nGOVERNS: internal/thing/thing.go\n")

	err := f.run(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "governed by multiple design docs at equal pattern specificity")
	assert.Contains(t, err.Error(), "docs/design/a.md, docs/design/b.md")
}

// Validates: R-6.10.5
//
// Listing the same file twice in one doc is redundant but not ambiguous.
func TestSpecGoverns_AllowsOverlappingPatternsWithinOneDoc(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/engine_run.go", "package thing\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/*.go, internal/thing/engine_*.go\n")

	require.NoError(t, f.run(t))
}

// Validates: R-6.10.5
//
// Prose entries such as "README.md (Some section)" are references, not path
// patterns, and must not be treated as globs.
func TestSpecGoverns_SkipsProseGovernsEntries(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/thing/thing.go", "package thing\n")
	f.writeDoc(t, "thing.md", "# Thing\n\nGOVERNS: internal/thing/*.go, README.md (Status section)\n")

	require.NoError(t, f.run(t))
}

// Validates: R-6.10.5
//
// The lookup answers with the doc the check holds to be the owner, the
// narrower pattern's, and names a file no doc governs.
func TestPrintGoverningDocs_NamesTheOneOwnerOfEachFile(t *testing.T) {
	t.Parallel()

	f := newGovernsFixture(t)
	f.writeGo(t, "internal/cli/root.go", "package cli\n")
	f.writeGo(t, "internal/cli/drive_add.go", "package cli\n")
	f.writeGo(t, "internal/other/other.go", "package other\n")
	f.writeDoc(t, "cli.md", "# CLI\n\nGOVERNS: internal/cli/*.go\n")
	f.writeDoc(t, "drive.md", "# Drive\n\nGOVERNS: internal/cli/drive_*.go\n")

	var out bytes.Buffer
	err := PrintGoverningDocs(f.root, []string{"internal/other/other.go", "./internal/cli/root.go", "internal/cli/drive_add.go"}, &out)
	require.EqualError(t, err, "no design doc's GOVERNS: line names internal/other/other.go")
	assert.Equal(t, "./internal/cli/root.go: docs/design/cli.md\ninternal/cli/drive_add.go: docs/design/drive.md\n", out.String())
}
