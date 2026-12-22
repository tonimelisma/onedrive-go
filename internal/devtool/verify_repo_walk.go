package devtool

import (
	"fmt"
	"io/fs"
	"path/filepath"
)

// The folders every repository-rule walk leaves out. Each rule reads the
// repository's own sources, so a folder that holds another checkout, local
// state or third-party code is none of its business; a tree nested in such a
// folder must be read by every rule or by none, never by some.
const (
	verifyGitDir = ".git"
	// verifyTestdataDir is the local test-credential bundle, not Go test data.
	verifyTestdataDir = ".testdata"
	// verifyClaudeDir holds the agent harness's local state, its worktrees
	// (whole other trees) among it.
	verifyClaudeDir      = ".claude"
	verifyNodeModulesDir = "node_modules"
	verifyVendorDir      = "vendor"
)

// skipRepositoryRuleDir reports whether a repository-rule walk leaves out a
// directory of this name, at any depth. It is the one skip set of the
// output-boundary, test-convention, spec-ownership, undefined-label, mutex-doc and
// requirement-traceability walks. It also leaves out defaultVerifyLogDirName,
// where verify keeps the output of failed go test steps: verify's own output,
// which may quote any source, and, written by root, unreadable to the test
// user `--as-user` runs the walks' tests as. Two walks follow the go command's own
// pattern rules instead, on purpose: the e2e tier's list of test files
// (e2eTestFiles) and the lint-pass check (filesNoLintPassBuilds) ask what
// `go test ./e2e/...` and `./...` build, and the go command skips testdata
// and every folder whose name starts with `.` or `_`, the dot folders above
// among them.
func skipRepositoryRuleDir(name string) bool {
	switch name {
	case verifyGitDir, verifyTestdataDir, verifyClaudeDir, verifyNodeModulesDir, verifyVendorDir,
		defaultVerifyLogDirName:
		return true
	default:
		return false
	}
}

// walkRepositoryFiles calls visit for each file the repository rules read, in
// lexical order, with its path and its slash-separated path relative to
// repoRoot. It is the one walk of every rule that reads the whole repository.
func walkRepositoryFiles(repoRoot string, visit func(path, rel string) error) error {
	err := filepath.WalkDir(repoRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %s: %w", path, err)
		}
		if entry.IsDir() {
			if path != repoRoot && skipRepositoryRuleDir(entry.Name()) {
				return filepath.SkipDir
			}

			return nil
		}

		return visit(path, repoRelative(repoRoot, path))
	})
	if err != nil {
		return fmt.Errorf("read the repository's files: %w", err)
	}

	return nil
}

// repoRelative is path relative to repoRoot, slash-separated.
func repoRelative(repoRoot string, path string) string {
	rel, err := filepath.Rel(repoRoot, path)
	if err != nil {
		return filepath.ToSlash(path)
	}

	return filepath.ToSlash(rel)
}

// The size of a rule's line scanner: a generated or table-formatted source
// line can be longer than bufio's default limit.
const (
	sourceScanInitialBufBytes = 64 * 1024
	sourceScanMaxLineBytes    = 1024 * 1024
)
