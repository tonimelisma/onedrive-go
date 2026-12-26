package devtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ciWaitCommit  = "head-sha"
	ciWaitTimeout = 5 * time.Hour

	ciWaitListCommand = "gh run list --workflow ci.yml --event pull_request --commit head-sha --limit 1 " +
		"--json conclusion,databaseId,status,url"

	ciWaitRunURL = "https://github.com/o/r/actions/runs/111"
)

// ciWaitRun is GitHub's list of the commit's one run, as gh prints it.
func ciWaitRun(status, conclusion string) string {
	return fmt.Sprintf(`[{"conclusion":%q,"databaseId":111,"status":%q,"url":%q}]`,
		conclusion, status, ciWaitRunURL)
}

// ghScript answers gh commands from a list of answers per command. Each call
// takes the next answer and the last one repeats. A command the script does
// not name fails, so a passing wait also proves what it did not ask.
type ghScript struct {
	answers map[string][]string
	calls   map[string]int
}

// ghScriptFailure starts an answer that is a failure of the command, with the
// rest as gh's stderr.
const ghScriptFailure = "FAIL: "

func (s *ghScript) output(_ string, _ []string, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	answers := s.answers[key]
	if len(answers) == 0 {
		return nil, fmt.Errorf("unscripted command %q", key)
	}
	index := min(s.calls[key], len(answers)-1)
	s.calls[key]++
	if stderr, failed := strings.CutPrefix(answers[index], ghScriptFailure); failed {
		return nil, ghFailure(stderr)
	}

	return []byte(answers[index]), nil
}

// runScriptedCIWait runs a pull request's wait against script on a clock that
// a sleep moves, and returns what it printed.
func runScriptedCIWait(ctx context.Context, answers map[string][]string) (*ghScript, string, error) {
	return runScriptedCIWaitFor(ctx, ciWaitTarget{commit: ciWaitCommit}, answers)
}

func runScriptedCIWaitFor(ctx context.Context, target ciWaitTarget, answers map[string][]string) (*ghScript, string, error) {
	script := &ghScript{answers: answers, calls: map[string]int{}}
	clock := time.Date(2026, time.November, 11, 12, 0, 0, 0, time.UTC)
	stdout := &bytes.Buffer{}
	gh := newGHClient(&fakeRunner{outputFunc: script.output}, func(ctx context.Context, d time.Duration) error {
		clock = clock.Add(d)

		return ctx.Err()
	})
	err := (&ciWait{
		gh: gh, repoRoot: testDodRepoRoot, label: prCILabel, event: ciEventPullRequest,
		target:  func(context.Context) (ciWaitTarget, error) { return target, nil },
		timeout: ciWaitTimeout, now: func() time.Time { return clock }, stdout: stdout,
	}).run(ctx)

	return script, stdout.String(), err
}

// Validates: R-6.10.16
//
// The wait follows the commit's run from before it exists to its success,
// repeats a poll GitHub failed, and prints one line per change of state.
func TestCIWait_EndsWhenTheCommitsRunSucceeds(t *testing.T) {
	t.Parallel()

	script, out, err := runScriptedCIWait(t.Context(), map[string][]string{
		ciWaitListCommand: {
			"[]", ghScriptFailure + "HTTP 502: Bad Gateway", ciWaitRun("queued", ""), ciWaitRun("queued", ""),
			ciWaitRun(checkStatusCompleted, checkConclusionSuccess),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 5, script.calls[ciWaitListCommand])
	assert.Equal(t, "dod pre-merge PR CI: no run of head-sha yet\n"+
		"dod pre-merge PR CI: "+ciWaitRunURL+" is queued\n", out)
}

// Validates: R-6.10.16
//
// A run that ended in anything but success ends the wait at once and names
// the run; nothing asks GitHub to run it again.
func TestCIWait_ARunThatDidNotSucceedEndsTheWait(t *testing.T) {
	t.Parallel()

	for _, conclusion := range []string{checkConclusionFailure, checkConclusionCancelled, checkConclusionTimedOut} {
		script, _, err := runScriptedCIWait(t.Context(), map[string][]string{
			ciWaitListCommand: {ciWaitRun("in_progress", ""), ciWaitRun(checkStatusCompleted, conclusion)},
		})
		require.EqualError(t, err, "dod pre-merge PR CI: "+ciWaitRunURL+" concluded "+conclusion+
			"; `gh run view 111` names the jobs")
		assert.Equal(t, 2, script.calls[ciWaitListCommand])
	}
}

// Validates: R-6.10.16
func TestCIWait_TimesOutSayingWhereTheRunStands(t *testing.T) {
	t.Parallel()

	for answer, want := range map[string]string{
		"[]":                    "timed out after 5h0m0s: no run of head-sha yet",
		ciWaitRun("queued", ""): "timed out after 5h0m0s: " + ciWaitRunURL + " is queued",
	} {
		_, _, err := runScriptedCIWait(t.Context(), map[string][]string{ciWaitListCommand: {answer}})
		require.ErrorContains(t, err, want)
	}
}

// Validates: R-6.10.16
//
// GitHub starts no run for a pull request that conflicts with its base, so
// the wait ends at its first look instead of at its limit.
func TestCIWait_AConflictingPullRequestWithoutARunEndsTheWait(t *testing.T) {
	t.Parallel()

	target := ciWaitTarget{commit: ciWaitCommit, conflicts: true}
	script, _, err := runScriptedCIWaitFor(t.Context(), target, map[string][]string{ciWaitListCommand: {"[]"}})
	require.ErrorContains(t, err, "no run of head-sha: the pull request conflicts with its base branch")
	assert.Equal(t, 1, script.calls[ciWaitListCommand])

	// A run that started before the conflict still decides.
	_, _, err = runScriptedCIWaitFor(t.Context(), target, map[string][]string{
		ciWaitListCommand: {ciWaitRun(checkStatusCompleted, checkConclusionSuccess)},
	})
	require.NoError(t, err)
}

// Validates: R-6.10.16
//
// `mergeable` is null until GitHub has computed it, which is no conflict.
func TestPullRequestCITarget_OnlyAComputedConflictIsOne(t *testing.T) {
	t.Parallel()

	for mergeable, want := range map[string]bool{"null": false, "true": false, "false": true} {
		gh := newGHClient(&fakeRunner{outputFunc: func(string, []string, string, ...string) ([]byte, error) {
			return fmt.Appendf(nil, `{"head":{"sha":"head-sha"},"mergeable":%s}`, mergeable), nil
		}}, func(context.Context, time.Duration) error { return nil })
		target, err := pullRequestCITarget(t.Context(), gh, &VerifyOptions{RepoRoot: testDodRepoRoot, DODPR: 7})
		require.NoError(t, err)
		assert.Equal(t, ciWaitTarget{commit: ciWaitCommit, conflicts: want}, target, "mergeable %s", mergeable)
	}
}

// Validates: R-6.10.16
func TestCIWait_EndsWithItsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := runScriptedCIWait(ctx, map[string][]string{ciWaitListCommand: {ciWaitRun("queued", "")}})
	require.ErrorIs(t, err, context.Canceled)
}

// Validates: R-6.10.16
//
// Before the merge the wait follows the pull request's head of the moment,
// after it the push run of the merge commit: a nightly of the same commit is
// another event's and no verdict on the merge.
func TestDODCIWaits_FollowTheHeadAndTheMergeCommit(t *testing.T) {
	t.Parallel()

	stop := errors.New("stop")
	heads := []string{"old-head", "new-head"}
	var lists []string
	gh := newGHClient(&fakeRunner{outputFunc: func(_ string, _ []string, _ string, args ...string) ([]byte, error) {
		if strings.HasSuffix(args[1], "/pulls/7") {
			head := heads[0]
			heads = heads[1:]

			return fmt.Appendf(nil, `{"head":{"sha":%q}}`, head), nil
		}
		lists = append(lists, strings.Join(args[4:8], " "))
		if len(lists) == 1 {
			return []byte(ciWaitRun("queued", "")), nil
		}

		return nil, stop
	}}, func(context.Context, time.Duration) error { return nil })
	opts := &VerifyOptions{RepoRoot: testDodRepoRoot, DODPR: 7}

	require.ErrorIs(t, waitForPRCI(t.Context(), gh, opts, &bytes.Buffer{}), stop)
	require.ErrorIs(t, waitForPostMergeCI(t.Context(), gh, opts, "merge-sha", &bytes.Buffer{}), stop)
	assert.Equal(t, []string{
		"--event pull_request --commit old-head", "--event pull_request --commit new-head", "--event push --commit merge-sha",
	}, lists)

	require.ErrorContains(t, waitForPostMergeCI(t.Context(), gh, opts, "", &bytes.Buffer{}), "names no commit")
}

// Validates: R-6.10.16
func TestSleepContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, sleepContext(ctx, time.Hour), context.Canceled)

	require.NoError(t, sleepContext(context.Background(), time.Nanosecond))
}
