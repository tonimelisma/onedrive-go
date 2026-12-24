package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const checkConclusionFailure = "failure"

type NightlyAction string

const (
	NightlyActionCheck   NightlyAction = "check"
	NightlyActionRelease NightlyAction = "release"
	NightlyActionReport  NightlyAction = "report"
)

type NightlyOptions struct {
	RepoRoot string
	Action   NightlyAction
	// Branch is the increment branch that owns claims taken by this call.
	Branch string
	// Key names the claim to give up for NightlyActionRelease.
	Key string
	// RunID is the workflow run NightlyActionReport reports on.
	RunID int64
	// DryRun makes NightlyActionReport print what it would write to GitHub
	// and write nothing.
	DryRun bool
	Stdout io.Writer
	Now    func() time.Time
	// Sleep waits out the backoff before a GitHub request is repeated; nil
	// waits on the real clock.
	Sleep func(context.Context, time.Duration) error
}

type nightlyDisposition string

const (
	nightlyMine      nightlyDisposition = "mine"
	nightlyHeld      nightlyDisposition = "held"
	nightlyAwaiting  nightlyDisposition = "awaiting"
	nightlyUnclaimed nightlyDisposition = "unclaimed"
)

type nightlyKeyResult struct {
	Key         string
	Disposition nightlyDisposition
	Detail      string
}

// RunNightly is the entry point of `devtool nightly`. A GitHub request that
// still fails after the client's retries ends the command with one plain
// sentence naming GitHub and the request.
func RunNightly(ctx context.Context, runner commandRunner, opts NightlyOptions) error {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	gh := newGHClient(runner, opts.Sleep)

	switch opts.Action {
	case NightlyActionCheck:
		owner := opts.Branch
		if owner == "" {
			branch, err := currentIncrementBranch(ctx, runner, opts.RepoRoot)
			if err != nil {
				return err
			}
			owner = branch
		}
		return plainGitHubFailure(checkNightly(ctx, gh, opts.RepoRoot, owner, now, stdout))
	case NightlyActionRelease:
		return plainGitHubFailure(releaseNightlyClaim(ctx, gh, opts.RepoRoot, opts.Branch, opts.Key, stdout))
	case NightlyActionReport:
		if opts.RunID <= 0 {
			return errors.New("nightly report: --run-id is required")
		}
		return plainGitHubFailure(reportNightly(ctx, gh, opts.RepoRoot, opts.RunID, opts.DryRun, stdout))
	default:
		return fmt.Errorf("nightly: unknown action %q", opts.Action)
	}
}

// plainGitHubFailure replaces a request GitHub kept failing with the one
// plain sentence that says so, and returns any other error as it is.
func plainGitHubFailure(err error) error {
	if sentence, ok := githubUnavailableSentence(err); ok {
		return errors.New(sentence)
	}

	return err
}

// checkNightly reads the newest completed scheduled run, claims every
// failure no other increment holds, and fails when a failure is left without
// an owner or when the nightly has no verdict to act on.
func checkNightly(
	ctx context.Context,
	gh ghClient,
	repoRoot string,
	owner string,
	now func() time.Time,
	stdout io.Writer,
) error {
	verdict, err := loadNightlyVerdict(ctx, gh, repoRoot, now())
	if err != nil {
		return err
	}
	if verdict.finding != "" {
		return errors.New(verdict.finding)
	}
	if !verdict.found {
		return writeStatus(stdout, "nightly: none of the newest scheduled runs has finished yet; nothing to claim\n")
	}
	run := &verdict.run
	if attributeErr := attributeNightlyFailures(ctx, gh, repoRoot, verdict.reports); attributeErr != nil {
		return attributeErr
	}
	failures := nightlyFailureKeys(verdict.reports)
	if len(nightlyFailedJobs(verdict.reports)) == 0 && run.Conclusion != checkConclusionSuccess {
		return fmt.Errorf("nightly: run %d (%s) concluded %s, but no job of it failed, so the failure has no key to claim",
			run.DatabaseID, run.URL, run.Conclusion)
	}
	failures, seeds, err := addOpenSeedIssues(ctx, gh, repoRoot, failures)
	if err != nil {
		return err
	}
	results, err := claimNightlyFailures(ctx, gh, repoRoot, failures, owner, run, now(), stdout)
	if err != nil {
		return err
	}
	if err := writeStatus(stdout, formatNightlyCheck(run, verdict.reports, results, seeds)); err != nil {
		return err
	}

	return unclaimedNightlyFailures(results)
}

// addOpenSeedIssues returns failures with the key of every open seed issue
// added, sorted, and the issues. A seed fails until the change that fixes it
// closes its issue, whatever later nights did: each night runs other seeds.
func addOpenSeedIssues(ctx context.Context, gh ghClient, repoRoot string, failures []string) ([]string, seedIssues, error) {
	seeds, err := findSeedIssues(ctx, gh, repoRoot, nil)
	if err != nil {
		return nil, seedIssues{}, err
	}
	for key := range seeds.open {
		if !slices.Contains(failures, key) {
			failures = append(failures, key)
		}
	}

	slices.Sort(failures)

	return failures, seeds, nil
}

// unclaimedNightlyFailures fails the check when a failure is left without an
// owner.
func unclaimedNightlyFailures(results []nightlyKeyResult) error {
	unclaimed := []string{}
	for _, result := range results {
		if result.Disposition == nightlyUnclaimed {
			unclaimed = append(unclaimed, result.Key)
		}
	}
	if len(unclaimed) > 0 {
		return fmt.Errorf(
			"nightly: %d failure(s) have no owner (%s); rerun with --branch <increment-branch> to claim and fix them in this increment",
			len(unclaimed),
			strings.Join(unclaimed, ", "),
		)
	}

	return nil
}

func formatNightlyCheck(
	run *githubRun, reports []nightlyJobReport, results []nightlyKeyResult, seeds seedIssues,
) string {
	var b strings.Builder
	writeNightlyRunVerdict(&b, run, reports)
	replays := nightlySeedReplayLines(reports, seeds)
	for _, result := range results {
		switch result.Disposition {
		case nightlyMine:
			fmt.Fprintf(&b, "  %s: claimed by this increment; fix it here (%s)\n", result.Key, result.Detail)
		case nightlyHeld:
			fmt.Fprintf(&b, "  %s: being fixed elsewhere; skip (%s)\n", result.Key, result.Detail)
		case nightlyAwaiting:
			fmt.Fprintf(&b, "  %s: fix merged, awaiting the next nightly; skip (%s)\n", result.Key, result.Detail)
		case nightlyUnclaimed:
			fmt.Fprintf(&b, "  %s: UNCLAIMED\n", result.Key)
		}
		if replay, isSeed := replays[result.Key]; isSeed {
			fmt.Fprintf(&b, "      replay: %s\n", replay)
		}
		if issue, open := seeds.open[result.Key]; open && result.Disposition == nightlyMine {
			fmt.Fprintf(&b, "      %s\n", seedIssueCloseLine(issue.number))
		}
	}
	for _, issue := range seeds.unclaimable {
		fmt.Fprintf(&b, "  seed issue #%d: its title names no seed key, or one an earlier issue names; nobody can claim it\n", issue)
	}
	return b.String()
}

func shortSHA(sha string) string {
	const shortLen = 8
	if len(sha) > shortLen {
		return sha[:shortLen]
	}
	return sha
}

// claimNightlyFailures claims for owner every failing key of run it may claim,
// in one record, and says who holds each key then. It opens the ledger when
// there is none to record the claim in. Without an owner it claims nothing.
func claimNightlyFailures(
	ctx context.Context, gh ghClient, repoRoot string, keys []string, owner string, run *githubRun, now time.Time,
	stdout io.Writer,
) ([]nightlyKeyResult, error) {
	created, err := parseRunCreated(run)
	if err != nil {
		return nil, err
	}
	before, err := readNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return nil, err
	}
	record := nightlyRecord{Event: nightlyEventClaim, Owner: owner, RunCreated: created}
	for _, key := range keys {
		if owner != "" && before.openTo(key, owner, created, now) {
			record.Keys = append(record.Keys, key)
		}
	}
	after := before
	if len(record.Keys) > 0 {
		if before.issue == 0 {
			if before.issue, err = openNightlyLedger(ctx, gh, repoRoot, stdout); err != nil {
				return nil, fmt.Errorf("claim nightly failures: %w", err)
			}
		}
		if after, err = before.append(ctx, gh, repoRoot, &record); err != nil {
			return nil, fmt.Errorf("claim nightly failures: %w", err)
		}
	}
	results := make([]nightlyKeyResult, 0, len(keys))
	for _, key := range keys {
		results = append(results, nightlyKeyHolder(key, owner, &before, &after, created, now))
	}

	return results, nil
}

// nightlyKeyHolder says who holds a failing key after owner's claims, and how
// owner came by a key of its own, from what the ledger said before them.
func nightlyKeyHolder(
	key string, owner string, before *nightlyLedger, after *nightlyLedger, runCreated time.Time, now time.Time,
) nightlyKeyResult {
	claim, held := after.claims[key]
	at := claim.At.Format(time.RFC3339)
	switch {
	case held && owner != "" && claim.Owner == owner && claim.FixCommit == "":
		return nightlyKeyResult{Key: key, Disposition: nightlyMine, Detail: nightlyClaimOrigin(key, owner, before)}
	case after.openTo(key, "", runCreated, now):
		return nightlyKeyResult{Key: key, Disposition: nightlyUnclaimed}
	case claim.FixCommit != "":
		return nightlyKeyResult{Key: key, Disposition: nightlyAwaiting, Detail: shortSHA(claim.FixCommit) + " by " + claim.Owner}
	default:
		return nightlyKeyResult{Key: key, Disposition: nightlyHeld, Detail: claim.Owner + " since " + at}
	}
}

// nightlyClaimOrigin says what owner's claim on key follows.
func nightlyClaimOrigin(key string, owner string, before *nightlyLedger) string {
	earlier, held := before.claims[key]
	switch {
	case !held:
		return "new claim"
	case earlier.FixCommit != "":
		return fmt.Sprintf("the earlier fix %s by %s did not hold", shortSHA(earlier.FixCommit), earlier.Owner)
	case earlier.Owner == owner:
		return "claim renewed"
	default:
		return fmt.Sprintf("taken over from %s, whose claim of %s expired", earlier.Owner, earlier.At.Format(time.RFC3339))
	}
}

// releaseNightlyClaim gives up the claim owner holds on key.
func releaseNightlyClaim(ctx context.Context, gh ghClient, repoRoot string, owner string, key string, stdout io.Writer) error {
	if owner == "" || key == "" {
		return errors.New("nightly release: --branch and --key are required")
	}
	ledger, err := readNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return err
	}
	if !slices.Contains(ledger.heldBy(owner), key) {
		return fmt.Errorf("nightly release: %s holds no claim on %s", owner, key)
	}
	record := nightlyRecord{Event: nightlyEventRelease, Keys: []string{key}, Owner: owner}
	if _, err := ledger.append(ctx, gh, repoRoot, &record); err != nil {
		return fmt.Errorf("nightly release %s: %w", key, err)
	}

	return writeStatus(stdout, fmt.Sprintf("nightly: released %s; the next increment that checks the nightly will claim it\n", key))
}

// renewNightlyClaims claims again every key owner holds, so an increment that
// runs longer than the lease keeps the failures it is fixing. It returns the
// keys owner still holds; one another increment took meanwhile is in the
// error.
func renewNightlyClaims(ctx context.Context, gh ghClient, repoRoot string, owner string) ([]string, error) {
	ledger, err := readNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return nil, err
	}
	keys := ledger.heldBy(owner)
	if len(keys) == 0 {
		return nil, nil
	}
	after, err := ledger.append(ctx, gh, repoRoot, &nightlyRecord{Event: nightlyEventClaim, Keys: keys, Owner: owner})
	if err != nil {
		return nil, fmt.Errorf("renew nightly claims: %w", err)
	}
	held := after.heldBy(owner)
	lost := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return slices.Contains(held, key) })
	if len(lost) > 0 {
		err = fmt.Errorf("renew nightly claims: %s no longer holds %s", owner, strings.Join(lost, ", "))
	}

	return slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(lost, key) }), err
}

// requireNightlyClaimsInPR is the pre-merge gate: an increment may not merge
// while it holds a nightly claim its pull request does not account for. A
// claimed seed whose issue is open stays failing until the issue closes, so
// the pull request must also close that issue (`Closes #N`); the gate reads
// the open seed issues as the check does, and only when it holds a seed key.
// It returns the pull request's branch, the owner of its claims.
func requireNightlyClaimsInPR(ctx context.Context, gh ghClient, repoRoot string, prNumber int) (string, error) {
	pr, err := loadPullRequest(ctx, gh, repoRoot, prNumber)
	if err != nil {
		return "", err
	}
	ledger, err := readNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return "", err
	}
	missing := []string{}
	seedKeys := []string{}
	for _, key := range ledger.heldBy(pr.Head.Ref) {
		if !nightlyBodyNamesKey(pr.Body, key) {
			missing = append(missing, key)
		}
		if isSeedKey(key) {
			seedKeys = append(seedKeys, key)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf(
			"dod pre-merge: %s holds nightly claims the PR body does not name (%s); "+
				"describe each fix under a \"Nightly failures\" heading, or give one up with "+
				"`devtool nightly release --branch %s --key <key>`",
			pr.Head.Ref,
			strings.Join(missing, ", "),
			pr.Head.Ref,
		)
	}
	if len(seedKeys) == 0 {
		return pr.Head.Ref, nil
	}
	issues, err := findSeedIssues(ctx, gh, repoRoot, nil)
	if err != nil {
		return "", err
	}
	if unclosed := seedIssueCloseMissing(seedKeys, issues, pr.Body); len(unclosed) > 0 {
		return "", fmt.Errorf(
			"dod pre-merge: %s holds seed claims whose open issues the PR body does not close (%s); "+
				"a seed fails for as long as its issue is open, so add the issue's `%s #N` line to the body",
			pr.Head.Ref,
			strings.Join(unclosed, ", "),
			seedIssueCloseKeyword,
		)
	}

	return pr.Head.Ref, nil
}

// nightlyBodyNamesKey reports whether body names key as a whole word, not as
// part of a longer key. A key's package holds the characters of a Go import
// path (letters, digits, '_', '-', '.', '~', '+' and '/'), and no key ends
// with '.', so a '.' after the key continues it only when a key character
// follows the '.'; otherwise it ends a sentence.
func nightlyBodyNamesKey(body string, key string) bool {
	for offset := 0; offset < len(body); {
		i := strings.Index(body[offset:], key)
		if i < 0 {
			return false
		}
		start, end := offset+i, offset+i+len(key)
		continuesBefore := start > 0 && isNightlyKeyChar(body[start-1])
		continuesAfter := end < len(body) && isNightlyKeyChar(body[end]) &&
			(body[end] != '.' || end+1 < len(body) && isNightlyKeyChar(body[end+1]) && body[end+1] != '.')
		if !continuesBefore && !continuesAfter {
			return true
		}
		offset = start + 1
	}
	return false
}

func isNightlyKeyChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_-.~+/", c) >= 0
}

// markNightlyClaimsFixed records that the merge of owner's increment fixed the
// keys it holds. A fixed key is claimable again only when it fails in a run
// created later.
func markNightlyClaimsFixed(ctx context.Context, gh ghClient, repoRoot string, owner string, mergeCommit string) error {
	ledger, err := readNightlyLedger(ctx, gh, repoRoot)
	if err != nil {
		return err
	}
	keys := ledger.heldBy(owner)
	if len(keys) == 0 {
		return nil
	}
	record := nightlyRecord{Event: nightlyEventFix, Keys: keys, Owner: owner, FixCommit: mergeCommit}
	if _, err := ledger.append(ctx, gh, repoRoot, &record); err != nil {
		return fmt.Errorf("dod post-merge mark nightly claims fixed: %w", err)
	}

	return nil
}

// currentIncrementBranch returns the checked-out branch, or "" on main or a
// detached HEAD, where no increment owns the work yet.
func currentIncrementBranch(ctx context.Context, runner commandRunner, repoRoot string) (string, error) {
	out, err := runner.Output(ctx, repoRoot, os.Environ(), "git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", fmt.Errorf("nightly current branch: %w", err)
	}
	branch := strings.TrimSpace(string(out))
	if branch == mainBranchName || branch == "HEAD" {
		return "", nil
	}
	return branch, nil
}
