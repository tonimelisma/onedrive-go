package devtool

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.11
//
// The audit's classification against a real repository: a merged and an
// unmerged branch, pushed, and a dirty attached worktree.
func TestRunCleanupAuditClassifiesARealRepository(t *testing.T) {
	t.Parallel()

	repoRoot := cleanupAuditTestRepo(t)

	// A worktree someone locked, and one whose folder is gone, which failed
	// the whole audit.
	lockedPath := filepath.Join(canonicalTempDir(t), "locked")
	cleanupTestGit(t, repoRoot, "worktree", "add", "-b", "refactor/locked", lockedPath, "main")
	cleanupTestGit(t, repoRoot, "worktree", "lock", "--reason", "on a USB disk", lockedPath)
	gonePath := filepath.Join(canonicalTempDir(t), "gone")
	cleanupTestGit(t, repoRoot, "worktree", "add", "-b", "refactor/gone", gonePath, "main")
	require.NoError(t, os.RemoveAll(gonePath))

	worktreePath := filepath.Join(t.TempDir(), "wt")
	cleanupTestGit(t, repoRoot, "worktree", "add", "-b", "refactor/attached", worktreePath, "main")
	require.NoError(t, os.WriteFile(filepath.Join(worktreePath, "dirty.txt"), []byte("dirty\n"), 0o600))
	canonicalRepoRoot, err := filepath.EvalSymlinks(repoRoot)
	require.NoError(t, err)
	canonicalWorktreePath, err := filepath.EvalSymlinks(worktreePath)
	require.NoError(t, err)

	detachedPath := filepath.Join(canonicalTempDir(t), "detached")
	cleanupTestGit(t, repoRoot, "worktree", "add", "--detach", detachedPath, "main")

	var out, errOut bytes.Buffer
	require.NoError(t, runCleanupAudit(t.Context(), ExecRunner{}, cleanupAuditOptions{
		RepoRoot: repoRoot,
		Stdout:   &out,
		Stderr:   &errOut,
	}), errOut.String())
	stdout := out.String()
	assert.Contains(t, stdout, "cleanup audit: worktrees")
	assert.Contains(t, stdout, "keep_attached: "+detachedPath+" (detached HEAD: no branch to judge)")
	assert.Contains(t, stdout, "keep_main: "+canonicalRepoRoot+" (branch: main; root main worktree)")
	assert.Contains(t, stdout, "keep_dirty: "+canonicalWorktreePath+" (branch: refactor/attached; has uncommitted or untracked changes)")
	assert.Contains(t, stdout, "keep_attached: refactor/attached (branch is attached to a worktree)")
	assert.Contains(t, stdout, "safe_remove: refactor/merged (every commit is in origin/main)")
	assert.Contains(t, stdout, "keep_unmerged: refactor/topic (has changes origin/main does not contain)")
	assert.Contains(t, stdout, "safe_remove: origin/refactor/merged (every commit is in origin/main)")
	assert.Contains(t, stdout, "keep_unmerged: origin/refactor/topic (has changes origin/main does not contain)")
	assert.Contains(t, stdout, "safe_remove: refactor/squashed (its changes are already in origin/main (squash-merged))")
	assert.Contains(t, stdout, "keep_locked: "+lockedPath+" (branch: refactor/locked; locked (\"on a USB disk\")")
	assert.Contains(t, stdout, "gone: "+gonePath+" (branch: refactor/gone; its directory is gone")
}

// cleanupAuditTestRepo makes a repository with an origin and four branches:
// main, one merged into it, one squash-merged and one with work of its own.
func cleanupAuditTestRepo(t *testing.T) string {
	t.Helper()

	remoteRoot := filepath.Join(t.TempDir(), "origin.git")
	cleanupTestGit(t, "", "init", "--bare", remoteRoot)
	noAutoMaintenance(t, remoteRoot)

	repoRoot := filepath.Join(t.TempDir(), "repo")
	cleanupTestGit(t, "", "clone", remoteRoot, repoRoot)
	noAutoMaintenance(t, repoRoot)
	cleanupTestGit(t, repoRoot, "checkout", "-b", "main")
	cleanupTestGit(t, repoRoot, "config", "user.name", "Test User")
	cleanupTestGit(t, repoRoot, "config", "user.email", "test@example.com")
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("main\n"), 0o600))
	cleanupTestGit(t, repoRoot, "add", "README.md")
	cleanupTestGit(t, repoRoot, "commit", "-m", "initial")
	cleanupTestGit(t, repoRoot, "push", "-u", "origin", "main")

	cleanupTestGit(t, repoRoot, "checkout", "-b", "refactor/merged")
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "merged.txt"), []byte("merged\n"), 0o600))
	cleanupTestGit(t, repoRoot, "add", "merged.txt")
	cleanupTestGit(t, repoRoot, "commit", "-m", "merged branch")
	cleanupTestGit(t, repoRoot, "checkout", "main")
	cleanupTestGit(t, repoRoot, "merge", "--ff-only", "refactor/merged")
	cleanupTestGit(t, repoRoot, "push", "origin", "main")
	cleanupTestGit(t, repoRoot, "push", "-u", "origin", "refactor/merged")

	cleanupTestGit(t, repoRoot, "checkout", "-b", "refactor/topic")
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "topic.txt"), []byte("topic\n"), 0o600))
	cleanupTestGit(t, repoRoot, "add", "topic.txt")
	cleanupTestGit(t, repoRoot, "commit", "-m", "topic branch")
	cleanupTestGit(t, repoRoot, "push", "-u", "origin", "refactor/topic")
	cleanupTestGit(t, repoRoot, "checkout", "main")

	// Squash-merged: main holds the change and none of the branch's commits.
	cleanupTestGit(t, repoRoot, "checkout", "-b", "refactor/squashed")
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "squashed.txt"), []byte("one\n"), 0o600))
	cleanupTestGit(t, repoRoot, "add", "squashed.txt")
	cleanupTestGit(t, repoRoot, "commit", "-m", "first step")
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "squashed.txt"), []byte("one\ntwo\n"), 0o600))
	cleanupTestGit(t, repoRoot, "commit", "-am", "second step")
	cleanupTestGit(t, repoRoot, "checkout", "main")
	cleanupTestGit(t, repoRoot, "merge", "--squash", "refactor/squashed")
	cleanupTestGit(t, repoRoot, "commit", "-m", "squashed")
	cleanupTestGit(t, repoRoot, "push", "origin", "main")

	return repoRoot
}

// cleanupTestGit runs git in cwd for a test's throwaway repository.
func cleanupTestGit(t *testing.T, cwd string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...)
	if cwd != "" {
		cmd.Dir = cwd
	}

	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
}
