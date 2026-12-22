package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type cleanupAuditOptions struct {
	RepoRoot string
	Stdout   io.Writer
	Stderr   io.Writer
}

type cleanupClassification string

const (
	cleanupSafeRemove   cleanupClassification = "safe_remove"
	cleanupGone         cleanupClassification = "gone"
	cleanupKeepAttached cleanupClassification = "keep_attached"
	cleanupKeepDirty    cleanupClassification = "keep_dirty"
	cleanupKeepLocked   cleanupClassification = "keep_locked"
	cleanupKeepUnmerged cleanupClassification = "keep_unmerged"
	cleanupKeepMain     cleanupClassification = "keep_main"
)

const (
	cleanupDirtyWorktreeDetail    = "attached worktree has local modifications"
	cleanupRootMainWorktreeDetail = "root main worktree"
	cleanupMainBranchDetail       = "main branch"
	cleanupOriginMainBranchDetail = "origin main branch"
)

type cleanupAuditEntry struct {
	Name           string
	Path           string
	Branch         string
	Classification cleanupClassification
	Detail         string
}

type cleanupAuditReport struct {
	Worktrees      []cleanupAuditEntry
	LocalBranches  []cleanupAuditEntry
	RemoteBranches []cleanupAuditEntry
}

type gitWorktreeState struct {
	Path    string
	Head    string
	Branch  string
	Dirty   bool
	MainRef bool
	// Locked is set by a `locked` line, whose text, if any, is LockReason.
	Locked     bool
	LockReason string
	// Prunable is set when git found the worktree's directory gone.
	Prunable bool
}

type gitBranchState struct {
	Name     string
	Ref      string
	Attached bool
	Dirty    bool
}

func runCleanupAudit(ctx context.Context, runner commandRunner, opts cleanupAuditOptions) error {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}

	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}

	if opts.RepoRoot == "" {
		return errors.New("cleanup audit: missing repo root")
	}

	if err := runner.Run(ctx, opts.RepoRoot, os.Environ(), io.Discard, stderr, "git", "fetch", "--prune", "origin"); err != nil {
		return fmt.Errorf("cleanup audit: fetch --prune origin: %w", err)
	}

	worktrees, err := loadWorktreeStates(ctx, runner, opts.RepoRoot)
	if err != nil {
		return fmt.Errorf("cleanup audit: load worktrees: %w", err)
	}
	localBranches, err := loadBranchStates(ctx, runner, opts.RepoRoot, "refs/heads", worktrees)
	if err != nil {
		return fmt.Errorf("cleanup audit: load local branches: %w", err)
	}
	remoteBranches, err := loadBranchStates(ctx, runner, opts.RepoRoot, "refs/remotes/origin", nil)
	if err != nil {
		return fmt.Errorf("cleanup audit: load remote branches: %w", err)
	}

	report, err := classifyCleanupAudit(ctx, runner, opts.RepoRoot, worktrees, localBranches, remoteBranches)
	if err != nil {
		return fmt.Errorf("cleanup audit: classify repo state: %w", err)
	}

	return writeCleanupAuditText(stdout, report)
}

func loadWorktreeStates(ctx context.Context, runner commandRunner, repoRoot string) ([]gitWorktreeState, error) {
	states, err := listGitWorktrees(ctx, runner, repoRoot)
	if err != nil {
		return nil, err
	}
	for i := range states {
		if states[i].Prunable {
			// There is no folder left to ask.
			continue
		}
		dirty, dirtyErr := worktreeDirty(ctx, runner, states[i].Path)
		if dirtyErr != nil {
			return nil, fmt.Errorf("git status --porcelain %s: %w", states[i].Path, dirtyErr)
		}
		states[i].Dirty = dirty
	}

	return states, nil
}

// listGitWorktrees is every worktree of the repository, the main one first.
func listGitWorktrees(ctx context.Context, runner commandRunner, repoRoot string) ([]gitWorktreeState, error) {
	output, err := runner.Output(ctx, repoRoot, os.Environ(), "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}

	return parseGitWorktreePorcelain(string(output), repoRoot), nil
}

func parseGitWorktreePorcelain(output string, repoRoot string) []gitWorktreeState {
	blocks := strings.Split(strings.TrimSpace(output), "\n\n")
	states := make([]gitWorktreeState, 0, len(blocks))
	canonicalRepoRoot := canonicalCleanupPath(repoRoot)

	for _, block := range blocks {
		if strings.TrimSpace(block) == "" {
			continue
		}

		state := gitWorktreeState{}
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				state.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			case strings.HasPrefix(line, "HEAD "):
				state.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
			case strings.HasPrefix(line, "branch "):
				state.Branch = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "branch ")), "refs/heads/")
			case line == "locked" || strings.HasPrefix(line, "locked "):
				state.Locked = true
				state.LockReason = strings.TrimSpace(strings.TrimPrefix(line, "locked"))
			case line == "prunable" || strings.HasPrefix(line, "prunable "):
				state.Prunable = true
			}
		}

		state.MainRef = canonicalCleanupPath(state.Path) == canonicalRepoRoot && state.Branch == mainBranchName
		states = append(states, state)
	}

	return states
}

func worktreeDirty(ctx context.Context, runner commandRunner, worktreePath string) (bool, error) {
	output, err := runner.Output(ctx, worktreePath, os.Environ(), "git", "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("git status --porcelain: %w", err)
	}

	return strings.TrimSpace(string(output)) != "", nil
}

func loadBranchStates(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	refRoot string,
	worktrees []gitWorktreeState,
) ([]gitBranchState, error) {
	output, err := runner.Output(
		ctx,
		repoRoot,
		os.Environ(),
		"git",
		"for-each-ref",
		"--format=%(refname:short)|%(refname)",
		refRoot,
	)
	if err != nil {
		return nil, fmt.Errorf("git for-each-ref %s: %w", refRoot, err)
	}

	attachedBranches := make(map[string]gitWorktreeState, len(worktrees))
	for _, worktree := range worktrees {
		if worktree.Branch != "" {
			attachedBranches[worktree.Branch] = worktree
		}
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	branches := make([]gitBranchState, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}

		parts := strings.SplitN(line, "|", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("parse branch listing %q", line)
		}

		shortName := strings.TrimSpace(parts[0])
		fullRef := strings.TrimSpace(parts[1])
		if shortName == "origin/HEAD" || shortName == "origin" {
			continue
		}

		branch := gitBranchState{
			Name: shortName,
			Ref:  fullRef,
		}
		if refRoot == "refs/heads" {
			if attached, ok := attachedBranches[shortName]; ok {
				branch.Attached = true
				branch.Dirty = attached.Dirty
			}
		}

		branches = append(branches, branch)
	}

	return branches, nil
}

func canonicalCleanupPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return filepath.Clean(resolved)
	}

	return filepath.Clean(path)
}

// classifyCleanupAudit judges each worktree and branch by the rule that
// `worktree prune-merged` removes by (worktreeJudge.workInOriginMain): this
// repository squash-merges, so a merged branch's own commits never reach
// main. The audit fetches origin/main first and judges against that: a local
// main is never moved in a cloud session.
func classifyCleanupAudit(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	worktrees []gitWorktreeState,
	localBranches []gitBranchState,
	remoteBranches []gitBranchState,
) (cleanupAuditReport, error) {
	report := cleanupAuditReport{
		Worktrees:      make([]cleanupAuditEntry, 0, len(worktrees)),
		LocalBranches:  make([]cleanupAuditEntry, 0, len(localBranches)),
		RemoteBranches: make([]cleanupAuditEntry, 0, len(remoteBranches)),
	}
	judge, err := newWorktreeJudge(ctx, runner, repoRoot)
	if err != nil {
		return cleanupAuditReport{}, err
	}

	for _, worktree := range worktrees {
		entry, auditErr := judge.auditWorktree(ctx, worktree)
		if auditErr != nil {
			return cleanupAuditReport{}, auditErr
		}
		report.Worktrees = append(report.Worktrees, entry)
	}

	for _, branch := range localBranches {
		entry, auditErr := judge.auditLocalBranch(ctx, branch)
		if auditErr != nil {
			return cleanupAuditReport{}, auditErr
		}
		report.LocalBranches = append(report.LocalBranches, entry)
	}

	for _, branch := range remoteBranches {
		entry := cleanupAuditEntry{
			Name: branch.Name, Classification: cleanupKeepMain, Detail: cleanupOriginMainBranchDetail,
		}
		if branch.Name != originMainRef {
			if entry.Classification, entry.Detail, err = judge.auditMerged(ctx, branch.Ref); err != nil {
				return cleanupAuditReport{}, err
			}
		}
		report.RemoteBranches = append(report.RemoteBranches, entry)
	}

	return report, nil
}

func (j worktreeJudge) auditWorktree(ctx context.Context, worktree gitWorktreeState) (cleanupAuditEntry, error) {
	entry := cleanupAuditEntry{Path: worktree.Path, Branch: worktree.Branch}

	switch {
	case worktree.MainRef:
		entry.Classification, entry.Detail = cleanupKeepMain, cleanupRootMainWorktreeDetail
		return entry, nil
	case worktree.Prunable:
		entry.Classification, entry.Detail = cleanupGone, worktreeGoneReason
		return entry, nil
	case worktree.Dirty:
		entry.Classification, entry.Detail = cleanupKeepDirty, cleanupDirtyWorktreeDetail
		return entry, nil
	case worktree.Locked:
		if held, reason := j.lockHeld(worktree.LockReason); held {
			entry.Classification, entry.Detail = cleanupKeepLocked, reason
			return entry, nil
		}
	}

	ref := worktree.Head
	if worktree.Branch != "" {
		ref = "refs/heads/" + worktree.Branch
	}
	var err error
	entry.Classification, entry.Detail, err = j.auditMerged(ctx, ref)

	return entry, err
}

func (j worktreeJudge) auditLocalBranch(ctx context.Context, branch gitBranchState) (cleanupAuditEntry, error) {
	entry := cleanupAuditEntry{Name: branch.Name}

	switch {
	case branch.Name == mainBranchName:
		entry.Classification, entry.Detail = cleanupKeepMain, cleanupMainBranchDetail
		return entry, nil
	case branch.Dirty:
		entry.Classification, entry.Detail = cleanupKeepDirty, cleanupDirtyWorktreeDetail
		return entry, nil
	case branch.Attached:
		entry.Classification, entry.Detail = cleanupKeepAttached, "branch is attached to a worktree"
		return entry, nil
	}

	var err error
	entry.Classification, entry.Detail, err = j.auditMerged(ctx, branch.Ref)

	return entry, err
}

func (j worktreeJudge) auditMerged(ctx context.Context, ref string) (cleanupClassification, string, error) {
	merged, reason, err := j.workInOriginMain(ctx, ref)
	if err != nil {
		return "", "", err
	}
	if merged {
		return cleanupSafeRemove, reason, nil
	}

	return cleanupKeepUnmerged, reason, nil
}

func writeCleanupAuditText(w io.Writer, report cleanupAuditReport) error {
	sections := []struct {
		title   string
		entries []cleanupAuditEntry
	}{
		{title: "worktrees", entries: report.Worktrees},
		{title: "local branches", entries: report.LocalBranches},
		{title: "remote branches", entries: report.RemoteBranches},
	}

	for _, section := range sections {
		if _, err := fmt.Fprintf(w, "cleanup audit: %s\n", section.title); err != nil {
			return fmt.Errorf("cleanup audit: write section header: %w", err)
		}
		if len(section.entries) == 0 {
			if _, err := io.WriteString(w, "- none\n"); err != nil {
				return fmt.Errorf("cleanup audit: write empty section: %w", err)
			}
			continue
		}

		for _, entry := range section.entries {
			label := entry.Name
			if entry.Path != "" {
				label = entry.Path
			}
			if entry.Branch != "" {
				if _, err := fmt.Fprintf(w, "- %s: %s (branch: %s; %s)\n", entry.Classification, label, entry.Branch, entry.Detail); err != nil {
					return fmt.Errorf("cleanup audit: write entry: %w", err)
				}
				continue
			}
			if _, err := fmt.Fprintf(w, "- %s: %s (%s)\n", entry.Classification, label, entry.Detail); err != nil {
				return fmt.Errorf("cleanup audit: write entry: %w", err)
			}
		}
	}

	return nil
}
