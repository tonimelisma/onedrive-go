package devtool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultDODCITimeout ends a DoD CI wait (`--ci-timeout`). GitHub ends
	// every job at its own timeout, so a run always finishes; the longest one
	// is a pull request's whose live jobs first wait for the nightly's.
	DefaultDODCITimeout = 6 * time.Hour

	checkConclusionCancelled = "cancelled" //nolint:misspell // GitHub's spelling of the conclusion

	// ciGateJob is the required status check, the job that needs every other
	// job of a pull request's or a push's run.
	ciGateJob = "CI gate"

	prCILabel        = "dod pre-merge PR CI"
	postMergeCILabel = "dod post-merge CI"
)

// ciWaitTarget is what a wait looks for a run of.
type ciWaitTarget struct {
	commit string
	// conflicts says GitHub found the pull request in conflict with its base
	// branch; GitHub starts no run for such a pull request.
	conflicts bool
}

// ciWait waits for the CI run of one commit. The run succeeds exactly when
// `CI gate`, the one required check, does, since the gate needs each of its
// jobs, so the run's conclusion is all the wait reads.
type ciWait struct {
	gh       ghClient
	repoRoot string
	label    string
	// event starts the run: another event's run of the same commit, a
	// nightly's on main, is not the verdict.
	event string
	// target is asked before every poll: a pull request's head can move.
	target  func(context.Context) (ciWaitTarget, error)
	timeout time.Duration
	now     func() time.Time
	stdout  io.Writer
}

// waitForPRCI waits for the CI run of the pull request's head.
func waitForPRCI(ctx context.Context, gh ghClient, opts *VerifyOptions, stdout io.Writer) error {
	return (&ciWait{
		gh: gh, repoRoot: opts.RepoRoot, label: prCILabel, event: ciEventPullRequest,
		target:  func(ctx context.Context) (ciWaitTarget, error) { return pullRequestCITarget(ctx, gh, opts) },
		timeout: cmp.Or(opts.DODCITimeout, DefaultDODCITimeout), now: time.Now, stdout: stdout,
	}).run(ctx)
}

// pullRequestCITarget reads the pull request's head and whether it conflicts
// with its base; GitHub answers null while it has not computed that yet.
func pullRequestCITarget(ctx context.Context, gh ghClient, opts *VerifyOptions) (ciWaitTarget, error) {
	pr, err := loadPullRequest(ctx, gh, opts.RepoRoot, opts.DODPR)
	if err != nil {
		return ciWaitTarget{}, err
	}

	return ciWaitTarget{commit: pr.Head.SHA, conflicts: pr.Mergeable != nil && !*pr.Mergeable}, nil
}

// waitForPostMergeCI waits for the push run of the merge commit on main.
func waitForPostMergeCI(ctx context.Context, gh ghClient, opts *VerifyOptions, mergeCommit string, stdout io.Writer) error {
	return (&ciWait{
		gh: gh, repoRoot: opts.RepoRoot, label: postMergeCILabel, event: ciEventPush,
		target:  func(context.Context) (ciWaitTarget, error) { return ciWaitTarget{commit: mergeCommit}, nil },
		timeout: cmp.Or(opts.DODCITimeout, DefaultDODCITimeout), now: time.Now, stdout: stdout,
	}).run(ctx)
}

// run polls until the commit's newest run succeeds. A run that failed only
// because jobs of its first attempt were canceled is rerun once. Every change
// of what the wait sees is one line of output.
func (w *ciWait) run(ctx context.Context) error {
	deadline := w.now().Add(w.timeout)
	rerunOf := int64(0)
	last := ""
	for {
		run, commit, err := w.newestRun(ctx)
		if err != nil {
			return err
		}

		var state string
		switch {
		case run == nil:
			state = "no run of " + shortSHA(commit) + " yet"
		case run.Status != checkStatusCompleted:
			state = fmt.Sprintf("%s is %s", run.URL, run.Status)
		case run.Conclusion == checkConclusionSuccess:
			return nil
		default:
			// The first attempt still shows until GitHub starts the rerun.
			if run.Attempt > 1 || rerunOf != run.DatabaseID {
				if err := w.rerunIfCanceled(ctx, run); err != nil {
					return err
				}
				rerunOf = run.DatabaseID
			}
			state = run.URL + " was asked to rerun its canceled jobs"
		}

		if state != last {
			last = state
			if err := writeStatus(w.stdout, w.label+": "+state+"\n"); err != nil {
				return err
			}
		}
		if !w.now().Before(deadline) {
			return fmt.Errorf("%s timed out after %s: %s", w.label, w.timeout, state)
		}
		if err := w.gh.sleep(ctx, prCIPollInterval); err != nil {
			return fmt.Errorf("%s wait: %w", w.label, err)
		}
	}
}

// newestRun reads the newest CI run the event started for the commit waited
// for, and names that commit. The run is nil while GitHub has started none, and
// a pull request it will start none for, since it conflicts, is the error.
func (w *ciWait) newestRun(ctx context.Context) (*githubRun, string, error) {
	target, err := w.target(ctx)
	if err != nil {
		return nil, "", err
	}
	if target.commit == "" {
		return nil, "", fmt.Errorf("%s: GitHub names no commit to wait for", w.label)
	}
	out, err := w.gh.output(ctx, w.repoRoot, w.label+" run list", "run", "list", "--workflow", ciWorkflowFile,
		"--event", w.event, "--commit", target.commit, "--limit", "1", "--json", "attempt,conclusion,databaseId,status,url")
	if err != nil {
		return nil, "", err
	}
	var runs []githubRun
	if err := json.Unmarshal(out, &runs); err != nil {
		return nil, "", fmt.Errorf("decode %s run list: %w", w.label, err)
	}
	switch {
	case len(runs) > 0:
		return &runs[0], target.commit, nil
	case target.conflicts:
		return nil, "", fmt.Errorf("%s: no run of %s: the pull request conflicts with its base branch, "+
			"and GitHub starts none until that is resolved", w.label, shortSHA(target.commit))
	default:
		return nil, target.commit, nil
	}
}

// rerunIfCanceled asks GitHub to rerun the canceled jobs of a finished run
// that did not succeed. It fails, naming the jobs, when one failed for real
// or the run is a rerun already.
func (w *ciWait) rerunIfCanceled(ctx context.Context, run *githubRun) error {
	id := strconv.FormatInt(run.DatabaseID, 10)
	out, err := w.gh.output(ctx, w.repoRoot, w.label+" run view "+id, "run", "view", id, "--json", "jobs")
	if err != nil {
		return err
	}
	var view githubRun
	if err = json.Unmarshal(out, &view); err != nil {
		return fmt.Errorf("decode %s run view %s: %w", w.label, id, err)
	}

	var failed, canceled []string
	for _, job := range view.Jobs {
		switch job.Conclusion {
		case checkConclusionSuccess, checkConclusionSkipped:
		case checkConclusionCancelled:
			canceled = append(canceled, job.Name)
		default:
			// The gate fails with any job it needs.
			if job.Name != ciGateJob {
				failed = append(failed, job.Name)
			}
		}
	}
	if len(failed) > 0 || len(canceled) == 0 || run.Attempt > 1 {
		return fmt.Errorf("%s: %s concluded %s (failed: %s; canceled: %s)", w.label, run.URL, run.Conclusion,
			cmp.Or(strings.Join(failed, ", "), "none"), cmp.Or(strings.Join(canceled, ", "), "none"))
	}

	_, err = w.gh.outputUnlessDone(ctx, w.repoRoot, w.label+" rerun run "+id, isRerunAlreadyRunning,
		"run", "rerun", id, "--failed")

	return err
}

// isRerunAlreadyRunning recognizes GitHub's refusal to rerun a run that is
// running: "This workflow is already running".
func isRerunAlreadyRunning(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "already running")
}

// sleepContext waits for d or until ctx ends, whichever comes first.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("sleep: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
