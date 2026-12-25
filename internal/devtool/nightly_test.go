package devtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nightlyTestRunID   = 4242
	nightlyTestRunHead = "aaaaaaaaaaaaaaaa"
	nightlyTestRunURL  = "https://example.invalid/run"
	nightlyTestOwner   = "fix/this-increment"
	nightlyTestOther   = "fix/other-agent"
	nightlyTestE2EJob  = "e2e"
	nightlyTestE2ELog  = "1"
	nightlyTestTest    = "TestE2E_Edge_RapidFileChurn"
	nightlyTestKey     = "e2e." + nightlyTestTest
)

// nightlyTestJobIDs are the job ids of a scheduled run in the fixtures: one
// per job the night requires, a matrix leg each.
func nightlyTestJobIDs() map[string]int64 {
	return map[string]int64{
		"verify-full (ubuntu-latest)": 10,
		"verify-full (macos-latest)":  11,
		"verify":                      12,
		"stress":                      13,
		"integration":                 14,
		nightlySeedsJob:               15,
		nightlyTestE2EJob:             1,
	}
}

// nightlyRunView is `gh run view --json` of a scheduled run of main in which
// every job the night requires passed, except where conclusions names the
// job's conclusion ("" for a job still running). Every job but a skipped one
// started on a runner and lists a step. An extra job replaces the job of its
// name, or is listed after them.
func nightlyRunView(t *testing.T, conclusions map[string]string, extra ...map[string]any) string {
	t.Helper()

	return nightlyRunViewOf(t, ciEventSchedule, mainBranchName, conclusions, extra...)
}

// nightlyRunViewOf is nightlyRunView of a run of event on branch.
func nightlyRunViewOf(t *testing.T, event string, branch string, conclusions map[string]string, extra ...map[string]any) string {
	t.Helper()

	ids := nightlyTestJobIDs()
	names := slices.Sorted(maps.Keys(ids))
	replaced := map[string]map[string]any{}
	added := []map[string]any{}
	for _, job := range extra {
		name, named := job["name"].(string)
		if _, required := ids[name]; named && required {
			replaced[name] = job
			continue
		}
		added = append(added, job)
	}
	jobs := make([]map[string]any, 0, len(names)+len(added))
	for _, name := range names {
		if job, ok := replaced[name]; ok {
			jobs = append(jobs, job)
			continue
		}
		conclusion, overridden := conclusions[name]
		if !overridden {
			conclusion = checkConclusionSuccess
		}
		jobs = append(jobs, nightlyStartedJob(ids[name], name, conclusion))
	}
	jobs = append(jobs, added...)
	view, err := json.Marshal(map[string]any{
		"databaseId": nightlyTestRunID, "headSha": nightlyTestRunHead, "url": nightlyTestRunURL,
		"event": event, "headBranch": branch, "jobs": jobs,
	})
	require.NoError(t, err)

	return string(view)
}

// nightlyInProgress is the status GitHub gives a run or job that is running.
const nightlyInProgress = "in_progress"

// nightlyStartedJob is a job a runner picked up, as `gh run view --json jobs`
// lists it: with a start time and its first step, unless it was skipped.
func nightlyStartedJob(id int64, name string, conclusion string) map[string]any {
	status := checkStatusCompleted
	if conclusion == "" {
		status = nightlyInProgress
	}
	steps := []map[string]string{{"name": "Set up job"}}
	if conclusion == checkConclusionSkipped {
		steps = []map[string]string{}
	}

	return map[string]any{
		"databaseId": id, "name": name, "status": status, "conclusion": conclusion,
		"startedAt": nightlyTestNow().Add(-9 * time.Hour).Format(time.RFC3339), "steps": steps,
	}
}

// nightlyQueuedJob is a required job canceled while it waited for a runner or
// for its concurrency group, as GitHub lists it: a start time, the time it
// was queued, and no step.
func nightlyQueuedJob(name string) map[string]any {
	return map[string]any{
		"databaseId": nightlyTestJobIDs()[name], "name": name, "status": checkStatusCompleted, "conclusion": checkConclusionCancelled,
		"startedAt": nightlyTestNow().Add(-9 * time.Hour).Format(time.RFC3339), "steps": []map[string]string{},
	}
}

// nightlyListedRun is one scheduled run of a stand-in `gh run list`: its id,
// status and conclusion, how long before nightlyTestNow it was created and, when its latest attempt started later, how long before
// nightlyTestNow that attempt started.
type nightlyListedRun struct {
	id         int64
	status     string
	conclusion string
	age        time.Duration
	attemptAge time.Duration
}

func nightlyRunList(t *testing.T, runs ...nightlyListedRun) string {
	t.Helper()

	return nightlyRunListAt(t, nightlyTestNow(), runs...)
}

// nightlyRunListAt is nightlyRunList with the runs' ages counted back from
// now.
func nightlyRunListAt(t *testing.T, now time.Time, runs ...nightlyListedRun) string {
	t.Helper()

	listed := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		started := run.age
		if run.attemptAge > 0 {
			started = run.attemptAge
		}
		listed = append(listed, map[string]any{
			"databaseId": run.id,
			"status":     run.status,
			"conclusion": run.conclusion,
			"headSha":    nightlyTestRunHead,
			"createdAt":  now.Add(-run.age).UTC().Format(time.RFC3339),
			"startedAt":  now.Add(-started).UTC().Format(time.RFC3339),
			"url":        nightlyTestRunURL,
		})
	}
	out, err := json.Marshal(listed)
	require.NoError(t, err)

	return string(out)
}

// failedStepLog is what a failed step of profile leaves in a job's log: what
// it printed, output, then its failure record.
func failedStepLog(
	t *testing.T, profile VerifyProfile, step verifyStepName, output string, overBudget ...stressTestKey,
) string {
	t.Helper()

	record, err := newVerifyStepFailure(string(profile), step, output, overBudget).line()
	require.NoError(t, err)

	return output + record
}

// stressStepLog is failedStepLog of the stress lane's multisync step.
func stressStepLog(t *testing.T, output string, overBudget ...stressTestKey) string {
	t.Helper()

	return failedStepLog(t, VerifyStress, stressMultisyncRaceStepName, output, overBudget...)
}

// nightlyE2EFailureLog is the e2e job's log when one test failed: the raw
// go test lines behind the job log's timestamps, closed by the package's
// result line, and the step's record.
func nightlyE2EFailureLog(t *testing.T) string {
	t.Helper()

	return failedStepLog(t, VerifyE2EFull, fastE2EStepName, "2026-11-09T10:20:00Z === RUN   "+nightlyTestTest+"\n"+
		"2026-11-09T10:21:00Z --- FAIL: "+nightlyTestTest+" (49.50s)\n"+
		"2026-11-09T10:21:00Z     --- FAIL: "+nightlyTestTest+"/sub (1.00s)\n"+
		"2026-11-09T10:21:01Z FAIL\t"+repoModulePath+"/e2e\t49.600s\n")
}

// claimRemote is a commandRunner that behaves like GitHub for the nightly's
// runs, issues, labels, comments and commit statuses, the ledger of the claims
// among them: comments are given IDs in the order they are stored, and a hook
// can store a racing agent's record between an agent's read and its own
// record, to model a concurrent agent.
type claimRemote struct {
	t        *testing.T
	runs     string
	jobs     string
	jobLogs  map[string]string
	prBody   string
	prBranch string
	// ledger is the issue that keeps the claims, nil for none.
	ledger *fakeIssue
	// now dates the comments the fake stores.
	now time.Time
	// beforeRecord runs once, before the next ledger record is stored.
	beforeRecord func(remote *claimRemote)
	// beforeOpen runs once, before the next ledger is opened, to model an
	// increment that opens one at the same time.
	beforeOpen func(remote *claimRemote)
	// ledgerUnlisted is how many of the next lists of ledgers leave this one out.
	ledgerUnlisted int
	// recordsForbidden makes every ledger write fail with HTTP 403, as GitHub
	// answers credentials that may not write issues, and recordsUnlisted keeps
	// a stored record out of the ledger's comment list.
	recordsForbidden bool
	recordsUnlisted  bool
	// jobLogErrs are the failures the job-log fetch of a job id answers
	// with, in order, before it returns the log; jobLogCalls counts the
	// fetches. runListErrs does the same for the run list, and labelListErrs
	// for the label list, the report's first read of the issue;
	// labelSearchErrs and issueListErrs do it for the label list and the open
	// issue list of one label.
	jobLogErrs  map[string][]error
	jobLogCalls map[string]int
	// ghRefusesEscapes makes the fake answer as newer gh releases do: a
	// response holding a terminal escape sequence is refused unless the
	// request passes --allow-escape-sequences. Without it the fake is an
	// earlier gh, which prints any response and knows no such flag.
	ghRefusesEscapes bool
	// jobLogArgs are the arguments of every job-log fetch.
	jobLogArgs      [][]string
	runListErrs     []error
	labelListErrs   []error
	labelSearchErrs map[string][]error
	issueListErrs   map[string][]error
	// runListArgs are the arguments of every run list the fake answered.
	runListArgs [][]string
	// sleeps records the backoffs the check waited out.
	sleeps recordedSleeps

	// GitHub's side of the nightly report and the claims.
	labels   map[string]bool
	issues   []*fakeIssue
	statuses []fakeStatus
	// writes lists every gh command that changed something on GitHub.
	writes []string
}

// fakeIssue is one issue of the fake repository.
type fakeIssue struct {
	number   int
	title    string
	labels   []string
	body     string
	open     bool
	comments []string
	// dates and associations are those of the ledger's comments.
	dates        []time.Time
	associations []string
}

// fakeCommentID is the ID of an issue's comment at index: IDs rise in the
// order comments are stored, as GitHub's do.
func fakeCommentID(issue *fakeIssue, index int) int64 {
	const perIssue = 1000

	return int64(issue.number*perIssue + index + 1)
}

// fakeLedgerNumber is the ledger's number, above every other issue's.
const fakeLedgerNumber = 5000

func newFakeLedger() *fakeIssue {
	return &fakeIssue{number: fakeLedgerNumber, title: nightlyLedgerTitle, labels: []string{nightlyLedgerLabel}, open: true}
}

// fakeStatus is one commit status posted to the fake repository.
type fakeStatus struct {
	sha         string
	state       string
	context     string
	targetURL   string
	description string
}

func newClaimRemote(t *testing.T, conclusion string) *claimRemote {
	t.Helper()

	return &claimRemote{
		t: t,
		runs: nightlyRunList(t, nightlyListedRun{
			id: nightlyTestRunID, status: checkStatusCompleted, conclusion: conclusion, age: 10 * time.Hour,
		}),
		jobs:        nightlyRunView(t, nil),
		jobLogs:     map[string]string{},
		ledger:      newFakeLedger(),
		now:         nightlyTestNow(),
		jobLogErrs:  map[string][]error{},
		jobLogCalls: map[string]int{},
		labels:      map[string]bool{},
	}
}

// store appends a record to the ledger as GitHub would keep it, age before
// now.
func (r *claimRemote) store(age time.Duration, record *nightlyRecord) {
	r.t.Helper()

	data, err := json.Marshal(record)
	require.NoError(r.t, err)
	r.comment(age, "OWNER", "```json\n"+string(data)+"\n```\n")
}

// comment appends a comment to the ledger, age before now.
func (r *claimRemote) comment(age time.Duration, association string, body string) {
	r.ledger.comments = append(r.ledger.comments, body)
	r.ledger.dates = append(r.ledger.dates, r.now.Add(-age))
	r.ledger.associations = append(r.ledger.associations, association)
}

// seedClaim stores owner's claim on key, age before now.
func (r *claimRemote) seedClaim(key string, owner string, age time.Duration) {
	r.t.Helper()

	r.store(age, &nightlyRecord{Event: nightlyEventClaim, Keys: []string{key}, Owner: owner})
}

// seedFix stores owner's claim on key and its fix by commit fix1, both age
// before now.
func (r *claimRemote) seedFix(key string, owner string, age time.Duration) {
	r.t.Helper()

	r.seedClaim(key, owner, age)
	r.store(age, &nightlyRecord{Event: nightlyEventFix, Keys: []string{key}, Owner: owner, FixCommit: "fix1"})
}

// claims are the claims the ledger holds.
func (r *claimRemote) claims() map[string]nightlyClaim {
	r.t.Helper()

	ledger, err := readNightlyLedger(r.t.Context(), newGHClient(r, nil), "/repo")
	require.NoError(r.t, err)

	return ledger.claims
}

// claimKeys are the keys the ledger holds, sorted.
func (r *claimRemote) claimKeys() []string {
	r.t.Helper()

	return slices.Sorted(maps.Keys(r.claims()))
}

// ledgerWrites are the gh commands that wrote to the ledger.
func (r *claimRemote) ledgerWrites() []string {
	prefix := fmt.Sprintf("gh api -X POST %s/issues/%d/", githubRepoPath, fakeLedgerNumber)

	return slices.DeleteFunc(slices.Clone(r.writes), func(write string) bool { return !strings.HasPrefix(write, prefix) })
}

func (r *claimRemote) Run(_ context.Context, _ string, _ []string, _, _ io.Writer, name string, args ...string) error {
	return fmt.Errorf("unexpected command: %s %v", name, args)
}

func (r *claimRemote) Output(_ context.Context, _ string, _ []string, name string, args ...string) ([]byte, error) {
	joined := name + " " + strings.Join(args, " ")
	if name == githubCLI {
		return r.github(joined, args)
	}
	if strings.HasPrefix(joined, "git rev-parse --abbrev-ref HEAD") {
		return []byte(nightlyTestOwner + "\n"), nil
	}
	return nil, fmt.Errorf("unexpected command: %s", joined)
}

// ghPrint answers a gh request whose response is body the way the gh the
// fake models does (ghRefusesEscapes).
func (r *claimRemote) ghPrint(args []string, body string) ([]byte, error) {
	allows := slices.Contains(args, githubAllowEscapesFlag)
	if !r.ghRefusesEscapes {
		if allows {
			return nil, ghFailure("unknown flag: " + githubAllowEscapesFlag)
		}
		return []byte(body), nil
	}
	if strings.Contains(body, "\x1b") && !allows {
		return nil, ghFailure("the response contains terminal escape sequences; pass " +
			githubAllowEscapesFlag + " to output it anyway")
	}
	return []byte(body), nil
}

// github answers the gh reads of the nightly check and report.
func (r *claimRemote) github(joined string, args []string) ([]byte, error) {
	switch {
	case strings.HasPrefix(joined, "gh run list"):
		r.runListArgs = append(r.runListArgs, slices.Clone(args))
		if len(r.runListErrs) > 0 {
			failure := r.runListErrs[0]
			r.runListErrs = r.runListErrs[1:]
			return nil, failure
		}
		return []byte(r.runs), nil
	case strings.HasPrefix(joined, "gh run view"):
		return []byte(r.jobs), nil
	case strings.HasPrefix(joined, "gh api repos/{owner}/{repo}/actions/jobs/"):
		id := strings.TrimSuffix(strings.TrimPrefix(args[1], "repos/{owner}/{repo}/actions/jobs/"), "/logs")
		r.jobLogCalls[id]++
		r.jobLogArgs = append(r.jobLogArgs, slices.Clone(args))
		if failures := r.jobLogErrs[id]; len(failures) > 0 {
			r.jobLogErrs[id] = failures[1:]
			return nil, failures[0]
		}
		return r.ghPrint(args, r.jobLogs[id])
	case strings.HasPrefix(joined, "gh api "+githubRepoPath+"/pulls/"):
		body, err := json.Marshal(map[string]any{"body": r.prBody, "head": map[string]string{"ref": r.prBranch}})
		if err != nil {
			return nil, fmt.Errorf("encode pull request: %w", err)
		}
		return body, nil
	}
	if out, handled, err := r.issueRead(joined, args); handled {
		return out, err
	}
	r.writes = append(r.writes, joined)
	return r.githubWrite(joined, args)
}

// issueRead answers the REST reads of labels and issues; handled is false
// for any other command.
func (r *claimRemote) issueRead(joined string, args []string) ([]byte, bool, error) {
	switch {
	case strings.HasPrefix(joined, "gh api "+githubRepoPath+"/labels/"):
		if len(r.labelListErrs) > 0 {
			failure := r.labelListErrs[0]
			r.labelListErrs = r.labelListErrs[1:]
			return nil, true, failure
		}
		label := strings.TrimPrefix(args[1], githubRepoPath+"/labels/")
		if failure := popRemoteErr(r.labelSearchErrs, label); failure != nil {
			return nil, true, failure
		}
		if !r.labels[label] {
			return nil, true, ghFailure("HTTP 404: Not Found (https://api.github.com/repos/o/r/labels/" + label + ")")
		}
		return []byte(`{"name":"` + label + `"}`), true, nil
	case strings.HasPrefix(joined, "gh api --paginate "+githubRepoPath+"/issues?"):
		label := restIssueListLabel(args[2])
		if failure := popRemoteErr(r.issueListErrs, label); failure != nil {
			return nil, true, failure
		}
		out, err := r.openIssueList(label)
		return out, true, err
	case strings.HasPrefix(joined, "gh api --paginate "+githubRepoPath+"/issues/"):
		number, _, _ := strings.Cut(strings.TrimPrefix(args[2], githubRepoPath+"/issues/"), "/")
		out, err := r.issueComments(number)
		return out, true, err
	case strings.HasPrefix(joined, "gh api "+githubRepoPath+"/issues/"):
		out, err := r.issueBody(strings.TrimPrefix(args[1], githubRepoPath+"/issues/"))
		return out, true, err
	}
	return nil, false, nil
}

// popRemoteErr takes the next failure errs holds for key, nil for none.
func popRemoteErr(errs map[string][]error, key string) error {
	failures := errs[key]
	if len(failures) == 0 {
		return nil
	}
	errs[key] = failures[1:]

	return failures[0]
}

// githubWrite carries out the gh commands of the nightly report and the
// claims that change something on GitHub.
func (r *claimRemote) githubWrite(joined string, args []string) ([]byte, error) {
	if out, handled, err := r.restIssueWrite(joined, args); handled {
		return out, err
	}
	switch {
	case strings.HasPrefix(joined, "gh api -X POST repos/{owner}/{repo}/statuses/"):
		fields := ghFields(args)
		r.statuses = append(r.statuses, fakeStatus{
			sha:         strings.TrimPrefix(args[3], "repos/{owner}/{repo}/statuses/"),
			state:       fields["state"],
			context:     fields["context"],
			targetURL:   fields["target_url"],
			description: fields["description"],
		})
		return []byte("{}"), nil
	case strings.HasPrefix(joined, "gh label create "):
		r.labels[args[2]] = true
		return nil, nil
	case strings.HasPrefix(joined, "gh issue create"):
		fields := ghFields(args)
		issue := &fakeIssue{
			number: len(r.issues) + 1, title: fields["--title"], labels: []string{fields["--label"]},
			body: fields["--body"], open: true,
		}
		r.issues = append(r.issues, issue)
		return fmt.Appendf(nil, "https://example.invalid/issues/%d\n", issue.number), nil
	case strings.HasPrefix(joined, "gh issue comment "):
		issue := r.issue(args[2])
		issue.comments = append(issue.comments, ghFields(args)["--body"])
		return nil, nil
	case strings.HasPrefix(joined, "gh issue close "):
		r.issue(args[2]).open = false
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected command: %s", joined)
}

// restIssueWrite carries out the REST writes of the ledger: opening it and
// storing a record. handled is false for any other command.
func (r *claimRemote) restIssueWrite(joined string, args []string) ([]byte, bool, error) {
	const issuesPath = githubRepoPath + "/issues"
	switch {
	case strings.HasPrefix(joined, fmt.Sprintf("gh api -X POST %s/%d/comments ", issuesPath, fakeLedgerNumber)):
		if hook := r.beforeRecord; hook != nil {
			r.beforeRecord = nil
			hook(r)
		}
		if r.recordsForbidden {
			return nil, true, fakeForbidden()
		}
		id := fakeCommentID(r.ledger, len(r.ledger.comments))
		if !r.recordsUnlisted {
			r.comment(0, "OWNER", ghFields(args)["body"])
		}
		return fmt.Appendf(nil, `{"id":%d}`, id), true, nil
	case strings.HasPrefix(joined, "gh api -X POST ") && args[3] == issuesPath:
		if hook := r.beforeOpen; hook != nil {
			r.beforeOpen = nil
			hook(r)
		}
		return r.openLedger(ghFields(args)), true, nil
	case strings.HasPrefix(joined, "gh api -X PATCH "+issuesPath+"/"):
		require.Equal(r.t, "closed", ghFields(args)["state"])
		r.issue(strings.TrimPrefix(args[3], issuesPath+"/")).open = false
		return []byte("{}"), true, nil
	case strings.HasPrefix(joined, fmt.Sprintf("gh api -X POST %s/%d/comments ", issuesPath, fakeLedgerNumber+1)):
		later := r.issue(strconv.Itoa(fakeLedgerNumber + 1))
		later.comments = append(later.comments, ghFields(args)["body"])
		return fmt.Appendf(nil, `{"id":%d}`, fakeCommentID(later, len(later.comments)-1)), true, nil
	}
	return nil, false, nil
}

// openLedger opens the issue a check asked for: the ledger when there is none,
// else a second issue with its label, numbered after it.
func (r *claimRemote) openLedger(fields map[string]string) []byte {
	require.Equal(r.t, nightlyLedgerLabel, fields["labels[]"])
	opened := newFakeLedger()
	opened.title, opened.body = fields["title"], fields["body"]
	if r.ledger == nil {
		r.ledger = opened
	} else {
		opened.number++
		r.issues = append(r.issues, opened)
	}

	return fmt.Appendf(nil, `{"number":%d}`, opened.number)
}

// fakeForbidden is gh's report of GitHub refusing a write with 403.
func fakeForbidden() error {
	return ghFailure("gh: Resource not accessible by integration (HTTP 403)")
}

func (r *claimRemote) issue(number string) *fakeIssue {
	r.t.Helper()

	for _, issue := range r.allIssues() {
		if strconv.Itoa(issue.number) == number {
			return issue
		}
	}
	require.Failf(r.t, "no such issue", "issue %s", number)
	return nil
}

// allIssues are the repository's issues, the ledger among them.
func (r *claimRemote) allIssues() []*fakeIssue {
	if r.ledger == nil {
		return r.issues
	}

	return append(slices.Clone(r.issues), r.ledger)
}

// restIssueListLabel reads the label an issues list request filters by.
func restIssueListLabel(path string) string {
	_, query, _ := strings.Cut(path, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}

	return values.Get("labels")
}

// issueBody answers `gh api .../issues/<n>`.
func (r *claimRemote) issueBody(number string) ([]byte, error) {
	issue := r.issue(number)
	out, err := json.Marshal(map[string]any{
		"number": issue.number, "title": issue.title, "body": issue.body,
		"comments": len(issue.comments),
	})
	if err != nil {
		return nil, fmt.Errorf("encode issue: %w", err)
	}
	return out, nil
}

// issueComments answers `gh api --paginate .../issues/<n>/comments`, the
// comments split over two pages as --paginate prints them, one array after
// another, when there are more than one.
func (r *claimRemote) issueComments(number string) ([]byte, error) {
	issue := r.issue(number)
	pages := [][]map[string]any{{}}
	for i, comment := range issue.comments {
		if i == 1 {
			pages = append(pages, []map[string]any{})
		}
		listed := map[string]any{"id": fakeCommentID(issue, i), "body": comment}
		if i < len(issue.dates) {
			listed["created_at"], listed["author_association"] = issue.dates[i], issue.associations[i]
		}
		pages[len(pages)-1] = append(pages[len(pages)-1], listed)
	}
	return encodeFakePages(pages)
}

// fakeIssueListPageSize is how many issues one page of the fake's issue
// list holds: small, so every list a test makes spans pages.
const fakeIssueListPageSize = 2

// openIssueList answers the REST list of open issues carrying label, the
// newest issue first, with each issue's number, title, body and comment
// count, and a pull request carrying the label too, which the list must
// leave out, the whole split into pages as --paginate prints them.
func (r *claimRemote) openIssueList(label string) ([]byte, error) {
	open := []map[string]any{{"number": 9999, "title": "a pull request", "pull_request": map[string]string{"url": "x"}}}
	hidesLedger := label == nightlyLedgerLabel && r.ledgerUnlisted > 0
	if hidesLedger {
		r.ledgerUnlisted--
	}
	for _, issue := range slices.Backward(r.allIssues()) {
		if hidesLedger && issue == r.ledger {
			continue
		}
		if issue.open && slices.Contains(issue.labels, label) {
			open = append(open, map[string]any{
				"number": issue.number, "title": issue.title, "body": issue.body, "comments": len(issue.comments),
			})
		}
	}
	return encodeFakePages(slices.Collect(slices.Chunk(open, fakeIssueListPageSize)))
}

// encodeFakePages prints pages the way `gh api --paginate` does: each
// page's JSON array, one after another.
func encodeFakePages[T any](pages [][]T) ([]byte, error) {
	var out []byte
	for _, page := range pages {
		data, err := json.Marshal(page)
		if err != nil {
			return nil, fmt.Errorf("encode page: %w", err)
		}
		out = append(out, data...)
	}
	return out, nil
}

// ghFields reads a gh command's flag values: `-f key=value` pairs by key,
// and `--flag value` pairs by flag.
func ghFields(args []string) map[string]string {
	fields := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		switch {
		case args[i] == "-f":
			key, value, _ := strings.Cut(args[i+1], "=")
			fields[key] = value
			i++
		case strings.HasPrefix(args[i], "--"):
			fields[args[i]] = args[i+1]
			i++
		}
	}
	return fields
}

func (r *claimRemote) CombinedOutput(_ context.Context, _ string, _ []string, name string, args ...string) ([]byte, error) {
	return nil, fmt.Errorf("unexpected command: %s %v", name, args)
}

var _ commandRunner = (*claimRemote)(nil)

func nightlyTestNow() time.Time {
	return time.Date(2026, 11, 9, 20, 0, 0, 0, time.UTC)
}

func failingNightlyRemote(t *testing.T) *claimRemote {
	t.Helper()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{nightlyTestE2EJob: checkConclusionFailure})
	remote.jobLogs[nightlyTestE2ELog] = nightlyE2EFailureLog(t)
	return remote
}

func runNightlyCheck(t *testing.T, remote *claimRemote) (string, error) {
	t.Helper()

	return runNightlyCheckIn(t, remote, "/repo")
}

// runNightlyCheckIn runs the check from repoRoot, which holds the workflow
// when a test needs a scheduled run's bound.
func runNightlyCheckIn(t *testing.T, remote *claimRemote, repoRoot string) (string, error) {
	t.Helper()

	var stdout bytes.Buffer
	err := RunNightly(t.Context(), remote, NightlyOptions{
		RepoRoot: repoRoot,
		Action:   NightlyActionCheck,
		Branch:   nightlyTestOwner,
		Stdout:   &stdout,
		Now:      nightlyTestNow,
		Sleep:    remote.sleeps.sleep,
	})
	return stdout.String(), err
}

// nightlyTestFailures reads the failures of the remote's run view the way the
// check does, logs included.
func nightlyTestFailures(t *testing.T, remote *claimRemote) []string {
	t.Helper()

	var run githubRun
	require.NoError(t, json.Unmarshal([]byte(remote.jobs), &run))
	reports := nightlyJobReports(run.Jobs, "")
	require.NoError(t, attributeNightlyFailures(t.Context(), newGHClient(remote, nil), "/repo", reports))

	return nightlyFailureKeys(reports)
}

// Validates: R-6.10.23
//
// A failed test is keyed by its package and its top-level name; a job whose
// log names no test is keyed by the job. The aggregate verify job only
// repeats the legs it waits for, so it yields no key while another job
// failed.
func TestNightlyFailureKeysNameTestsOrJobs(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.jobs = nightlyRunView(t, map[string]string{
		nightlyTestE2EJob:             checkConclusionFailure,
		"verify-full (ubuntu-latest)": checkConclusionFailure,
		"verify-full (macos-latest)":  checkConclusionFailure,
		"verify":                      checkConclusionFailure,
	})
	remote.jobLogs["10"] = failedStepLog(t, VerifyPublic, unitTestsStepName,
		goTestEventLine(goTestActionFail, repoModulePath+"/internal/sync", "TestPlanner/case")+
			goTestEventLine(goTestActionFail, repoModulePath+"/internal/sync", ""))
	remote.jobLogs["11"] = "the build failed before any test ran\n"

	assert.Equal(t, []string{
		nightlyTestKey,
		"internal/sync.TestPlanner",
		"job-verify-full--macos-latest",
	}, nightlyTestFailures(t, remote))
	assert.Zero(t, remote.jobLogCalls["12"], "the aggregate's log is not read while a leg failed")
}

// Validates: R-6.10.23
//
// Two packages can hold tests of one name, and one key for both let the fix
// of one hide the failure of the other.
func TestNightlyFailureKeysKeepSameNamedTestsOfTwoPackagesApart(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{
		"verify-full (ubuntu-latest)": checkConclusionFailure,
		"verify-full (macos-latest)":  checkConclusionFailure,
		"verify":                      checkConclusionFailure,
	})
	remote.jobLogs["10"] = failedStepLog(t, VerifyPublic, unitTestsStepName,
		"--- FAIL: TestRetry (0.10s)\nFAIL\t"+repoModulePath+"/internal/sync\t3.000s\n"+
			"--- FAIL: TestRetry (0.20s)\nFAIL\t"+repoModulePath+"/internal/graph\t1.000s\n")
	remote.jobLogs["11"] = failedStepLog(t, VerifyPublic, unitTestsStepName,
		"--- FAIL: TestRetry (0.10s)\nFAIL\t"+repoModulePath+"/internal/sync\t3.000s\n")

	assert.Equal(t, []string{
		"internal/graph.TestRetry",
		"internal/sync.TestRetry",
	}, nightlyTestFailures(t, remote))
}

// goTestEventLine is one `go test -json` event of a fixture log; an empty
// test makes it the package's own event.
func goTestEventLine(action string, pkg string, test string) string {
	return fmt.Sprintf(`{"Action":%q,"Package":%q,"Test":%q}`, action, pkg, test) + "\n"
}

// Validates: R-6.10.23
//
// Each failed step names its own failures, so nothing another step prints
// hides or adds one: a test that a later step's go test passes stays keyed, a
// test two steps failed is keyed once, a later step whose package failed
// without naming a test is keyed as a step beside the first one's test, and
// lines of go test output that no record repeats key nothing. A test that
// failed one iteration of -count and passed the next failed, and a -json
// result printed as output too is one result.
func TestNightlyFailureKeysTakeEachStepsOwnFailures(t *testing.T) {
	t.Parallel()

	const spins, syncs = "TestWidgetSpins", "TestWidgetSyncs"
	widget := repoModulePath + "/internal/widget"
	failedLine := `{"Action":"output","Package":"` + widget + `","Output":"FAIL\t` + widget + `\t0.500s\n"}` + "\n"
	fails := func(tests ...string) string {
		var b strings.Builder
		for _, test := range tests {
			b.WriteString(goTestEventLine(goTestActionFail, widget, test))
		}

		return b.String() + failedLine + goTestEventLine(goTestActionFail, widget, "")
	}
	passes := goTestEventLine(goTestActionPass, widget, spins) + goTestEventLine(goTestActionPass, widget, "")
	first := stressStepLog(t, "--- FAIL: "+spins+" (0.10s)\nFAIL\t"+widget+"\t5.000s\n")
	treeStep := func(output string) string {
		return failedStepLog(t, VerifyStress, stressSyncRaceStepName, output)
	}
	spinsOnly := []string{"internal/widget." + spins}
	cases := map[string]struct {
		log  string
		want []string
	}{
		"a pass in a later step": {log: first + passes, want: spinsOnly},
		"a pass in a later step beside its own failure": {
			log:  first + treeStep(goTestEventLine(goTestActionPass, widget, spins)+fails(syncs)),
			want: []string{"internal/widget." + spins, "internal/widget." + syncs},
		},
		"the same test failing in a later step": {log: first + treeStep(fails(spins)), want: spinsOnly},
		"a package failure without a test in a later step": {
			log: first + treeStep(fails()),
			want: []string{
				"internal/widget." + spins,
				"step-stress-sync-tree-race-repeated",
			},
		},
		"one failed iteration of -count": {
			log:  stressStepLog(t, goTestEventLine(goTestActionFail, widget, spins)+goTestEventLine(goTestActionPass, widget, spins)+fails()),
			want: spinsOnly,
		},
		"go test output without a record": {log: fails(spins), want: []string{"job-stress"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newClaimRemote(t, checkConclusionFailure)
			remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
			remote.jobLogs["13"] = tc.log

			assert.Equal(t, tc.want, nightlyTestFailures(t, remote))
		})
	}
}

// Validates: R-6.10.23
//
// The check counts every job of the run, the report job too: a night whose
// required jobs all passed but whose report job failed is red, keyed by the
// report job. Leaving the job out would turn GitHub's red conclusion into a
// red run with no failed job, which fails every start stage.
func TestNightlyCheckKeysAFailedReportJob(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, nil, nightlyStartedJob(nightlyTestReportJobID, nightlyReportJob, checkConclusionFailure))

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Contains(t, out, "  "+nightlyReportJob+": failed\n")
	assert.Equal(t, []string{nightlyJobKeyPrefix + nightlyReportJob}, remote.claimKeys())
}

// Validates: R-6.10.23
//
// The aggregate verify job repeats only the verify jobs it waits for: beside
// a failure of one of them it yields no key, but when it failed beside jobs
// it does not wait for, or alone, it is named.
func TestNightlyFailureKeysNameTheAggregateThatFailedOnItsOwn(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.jobs = nightlyRunView(t, map[string]string{
		nightlyTestE2EJob: checkConclusionFailure,
		"verify":          checkConclusionFailure,
	})
	remote.jobLogs["12"] = "the runner lost contact\n"

	assert.Equal(t, []string{
		nightlyTestKey,
		"job-verify",
	}, nightlyTestFailures(t, remote))
	assert.Equal(t, 1, remote.jobLogCalls["12"], "the aggregate's log is read when no job it waits for failed")
}

// Validates: R-6.10.23
//
// The keys for "the log never named a package" and "the module's root
// package" are not the key of any real package path, and a package path's
// separators stay in its key, so two packages never share one.
func TestNightlyFailedTestKeyKeepsPackagesApart(t *testing.T) {
	t.Parallel()

	key := func(pkg string) string { return nightlyFailedTestKey(goTestFailure{pkg: pkg, test: "TestX"}) }
	assert.Equal(t, "internal/sync.TestX", key("./internal/sync"))
	assert.NotEqual(t, key("./a/b-c"), key("./a-b/c"))
	assert.NotEqual(t, key(""), key("./unknown-package"))
	assert.NotEqual(t, key("."), key("./module-root"))
	assert.NotEqual(t, key("."), key(""))
	for _, sentinel := range []string{nightlyUnknownPackage, nightlyRootPackage} {
		assert.True(t, strings.ContainsAny(sentinel, "()"), "%s holds a character no Go import path holds", sentinel)
	}
}

// Validates: R-6.10.23
//
// A required job canceled while it waited for a runner or for its
// concurrency group never started: it did not run, which keeps the night
// red, but no increment can fix it, so the check prints it, claims nothing
// for it, reads no log of it, and does not fail on it. A job canceled after
// it started keeps its key.
func TestNightlyCheckClaimsNothingForAJobThatDidNotRun(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionCancelled)
	remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionCancelled},
		nightlyQueuedJob(nightlyTestE2EJob))

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Contains(t, out, "  e2e: did not run; nothing to claim\n")
	assert.Contains(t, out, "  stress: canceled\n")
	assert.Equal(t, []string{"job-stress"}, remote.claimKeys())
	assert.Zero(t, remote.jobLogCalls[nightlyTestE2ELog], "a job that did not run has no log")

	queuedOnly := newClaimRemote(t, checkConclusionCancelled)
	queuedOnly.jobs = nightlyRunView(t, nil, nightlyQueuedJob(nightlyTestE2EJob))
	out, err = runNightlyCheck(t, queuedOnly)
	require.NoError(t, err, "a night red only because a job did not run fails no start stage")
	assert.Contains(t, out, "e2e: did not run")
	assert.Empty(t, queuedOnly.claimKeys())
}

// Validates: R-6.10.23, R-6.10.24
//
// One rule gives every job of a scheduled run its result, for the check and
// for the report: a timed-out or canceled job fails the night under its own
// name, and a job the night requires that was skipped did not run.
func TestNightlyJobOutcomeNamesEveryResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		conclusion string
		required   bool
		// queued is a job no runner picked up: no step.
		queued     bool
		want       nightlyJobResult
		failsNight bool
	}{
		{conclusion: checkConclusionSuccess, required: true, want: nightlyJobPassed},
		{conclusion: checkConclusionFailure, required: true, want: nightlyJobFailed, failsNight: true},
		{conclusion: "timed_out", required: true, want: nightlyJobTimedOut, failsNight: true},
		{conclusion: checkConclusionCancelled, required: true, want: nightlyJobCanceled, failsNight: true},
		{conclusion: checkConclusionCancelled, required: true, queued: true, want: nightlyJobNotRun, failsNight: true},
		{conclusion: checkConclusionCancelled, required: false, queued: true, want: nightlyJobNotRun, failsNight: true},
		{conclusion: checkConclusionSkipped, required: true, want: nightlyJobNotRun, failsNight: true},
		{conclusion: checkConclusionSkipped, required: false, want: nightlyJobSkipped},
		{conclusion: "", required: true, want: nightlyJobUnfinished, failsNight: true},
		{conclusion: "startup_failure", required: false, want: nightlyJobFailed, failsNight: true},
		{conclusion: "neutral", required: true, want: nightlyJobFailed, failsNight: true},
	}
	for _, tc := range cases {
		job := githubJob{Name: "job", Conclusion: tc.conclusion, StartedAt: nightlyTestNow().Format(time.RFC3339)}
		if !tc.queued {
			job.Steps = []json.RawMessage{json.RawMessage(`{"name":"Set up job"}`)}
		}
		got := nightlyJobOutcome(job, tc.required)
		assert.Equal(t, tc.want, got, "conclusion %q, required %v, queued %v", tc.conclusion, tc.required, tc.queued)
		assert.Equal(t, tc.failsNight, got.failsTheNight(), "conclusion %q", tc.conclusion)
	}
	assert.Equal(t, nightlyJobNotRun, nightlyJobOutcome(githubJob{Conclusion: checkConclusionCancelled}, true),
		"a job with no start time did not run")

	reports := nightlyJobReports([]githubJob{{DatabaseID: 1, Name: "stress", Conclusion: checkConclusionSuccess}}, "")
	missing := []string{}
	for _, report := range reports {
		if report.result == nightlyJobNotRun {
			missing = append(missing, report.name)
		}
	}
	assert.Equal(t, []string{"verify-full", "verify", nightlySeedsJob, "integration", "e2e"}, missing,
		"a required job the run does not list did not run")
}

// Validates: R-6.10.23
//
// GitHub answers a share of requests with a 5xx, and one such answer to a
// job-log fetch used to end the DoD start stage. The fetch is repeated after
// a backoff and the check goes on.
func TestNightlyCheck_RetriesAJobLog5xxThenSucceeds(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.jobLogErrs["1"] = []error{githubBadGateway()}

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, 2, remote.jobLogCalls["1"])
	assert.Equal(t, githubBackoffs()[:1], remote.sleeps.waits)
	assert.Equal(t, nightlyTestOwner, remote.claims()[nightlyTestKey].Owner)
	assert.Contains(t, out, nightlyTestKey+": claimed by this increment")
}

// Validates: R-6.10.23
//
// When GitHub keeps failing the run list, the check gives up after the retry
// bound and says so: which call, and what GitHub answered. It claims nothing,
// since it does not know what failed.
func TestNightlyCheck_SaysGitHubFailedAfterTheRetryBound(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runListErrs = slices.Repeat([]error{githubBadGateway()}, githubAttempts+1)

	_, err := runNightlyCheck(t, remote)
	require.Error(t, err)

	assert.Contains(t, err.Error(), "nightly run list")
	assert.Contains(t, err.Error(), fmt.Sprintf("GitHub answered HTTP 502 on all %d attempts", githubAttempts))
	assert.Len(t, remote.runListArgs, githubAttempts)
	assert.Equal(t, githubBackoffs(), remote.sleeps.waits)
	assert.Empty(t, remote.ledgerWrites())
	assert.Empty(t, remote.claimKeys())
}

// Validates: R-6.10.23
//
// A job log the check cannot read, after the client's retries, never changes
// a verdict and never stops the check: the job is keyed by its name, the
// check says in the job's line that its log could not be read, and the next
// job's log is read and keyed as usual.
func TestNightlyCheckKeysAJobWhoseLogCannotBeRead(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.jobs = nightlyRunView(t, map[string]string{
		nightlyTestE2EJob: checkConclusionFailure,
		"stress":          checkConclusionFailure,
	})
	remote.jobLogErrs[nightlyTestE2ELog] = slices.Repeat([]error{githubBadGateway()}, githubAttempts)
	remote.jobLogs["13"] = stressStepLog(t, "--- FAIL: TestWatchSoak (1.00s)\nFAIL\t"+repoModulePath+"/internal/multisync\t2.000s\n")

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, githubAttempts, remote.jobLogCalls[nightlyTestE2ELog], "the log is still read with the client's retries")
	assert.Contains(t, out, fmt.Sprintf("  e2e: failed; its log could not be read (GitHub answered HTTP 502 on all %d attempts)\n", githubAttempts),
		"the line says why the log could not be read, never with gh's text")
	assert.Equal(t, []string{"internal/multisync.TestWatchSoak", "job-e2e"}, remote.claimKeys())
}

// Validates: R-6.10.23
//
// The check reads scheduled runs of ci.yml on main only: push, pull-request
// and manual runs would otherwise fill the page or read as the nightly.
func TestNightlyCheckListsScheduledRunsOfMainOnly(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	_, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	require.Len(t, remote.runListArgs, 1)
	flags := ghFields(remote.runListArgs[0])
	assert.Equal(t, ciEventSchedule, flags["--event"])
	assert.Equal(t, mainBranchName, flags["--branch"])
	assert.Equal(t, ciWorkflowFile, flags["--workflow"])
}

// Validates: R-6.10.16, R-6.10.23
//
// GitHub can fail a request more than once in a row and then answer: the
// check waits out each backoff and goes on.
func TestNightlyCheck_GitHubFailingTwiceThenAnsweringPasses(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runListErrs = []error{githubBadGateway(), githubBadGateway()}

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, githubBackoffs()[:2], remote.sleeps.waits)
	assert.Contains(t, out, nightlyTestKey+": claimed by this increment")
}

// Validates: R-6.10.23
func TestNightlyCheckClaimsUnownedFailure(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, map[string]nightlyClaim{nightlyTestKey: {Owner: nightlyTestOwner, At: nightlyTestNow()}}, remote.claims())
	assert.Contains(t, out, nightlyTestKey+": claimed by this increment; fix it here (new claim)")
	require.Len(t, remote.ledgerWrites(), 1)
	assert.Equal(t, "```json\n"+
		`{"event":"claim","keys":["`+nightlyTestKey+`"],"owner":"`+nightlyTestOwner+`","run_created":"2026-11-09T10:00:00Z"}`+
		"\n```\n", remote.ledger.comments[0], "a record is public and names no machine")
}

// nightlyBoundWorkflow is a workflow whose scheduled run can take at most
// 380 minutes: the e2e job waits up to one 180-minute run of its group, runs
// up to 180 minutes, and the report job after it up to 10, plus the margin.
const nightlyBoundWorkflow = `jobs:
  verify-unit:
    timeout-minutes: 20
    if: github.event_name == 'pull_request' || github.event_name == 'push'
  verify-full:
    timeout-minutes: 45
    if: github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'
  verify:
    timeout-minutes: 5
    needs: [verify-unit, verify-full]
    if: always()
  e2e:
    timeout-minutes: ${{ github.event_name == 'pull_request' && 40 || 180 }}
    concurrency:
      group: live-account-e2e
      cancel-in-progress: false
    if: needs.tested.outputs.tested != 'true' && github.event_name != 'push'
  nightly-report:
    timeout-minutes: 10
    needs: [verify, e2e]
    if: always() && github.event_name == 'schedule' || always() && github.event_name == 'workflow_dispatch'
`

// nightlyTestBound is nightlyBoundWorkflow's bound.
const nightlyTestBound = 380 * time.Minute

// Validates: R-6.10.23
//
// The bound on a scheduled run is read from the workflow: the longest chain
// of jobs that run on the schedule, linked by needs:, each waiting a whole
// run of its concurrency group and then running to its timeout.
func TestNightlyRunBoundIsTheLongestScheduledChain(t *testing.T) {
	t.Parallel()

	bound, err := nightlyRunBound(ciWorkflowJobs(nightlyBoundWorkflow))
	require.NoError(t, err)
	assert.Equal(t, nightlyTestBound, bound)

	jobs, err := readCIWorkflowJobs(repoRootForTest(t))
	require.NoError(t, err)
	repoBound, err := nightlyRunBound(jobs)
	require.NoError(t, err)
	assert.Greater(t, repoBound, 3*time.Hour, "the repository's nightly e2e job alone runs up to three hours")
}

// Validates: R-6.10.23
//
// A newer scheduled run that is still within its bound has no verdict yet;
// the newest completed run decides, whatever its conclusion.
func TestNightlyCheckReadsTheNewestCompletedRun(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runs = nightlyRunList(t,
		nightlyListedRun{id: 5000, status: nightlyInProgress, age: time.Hour},
		nightlyListedRun{id: nightlyTestRunID, status: checkStatusCompleted, conclusion: checkConclusionCancelled, age: 25 * time.Hour},
	)

	out, err := runNightlyCheckIn(t, remote, writeWorkflowFixture(t, nightlyBoundWorkflow))
	require.NoError(t, err)

	assert.Contains(t, out, fmt.Sprintf("run %d", nightlyTestRunID))
	claimed := slices.Contains(remote.claimKeys(), nightlyTestKey)
	assert.True(t, claimed)
}

// Validates: R-6.10.23
//
// A scheduled run still running past the longest a scheduled run can take
// has no verdict and will not get one in time: the check says so in one
// sentence and fails, instead of reading an older verdict as current.
func TestNightlyCheckFindsARunStillRunningPastItsBound(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runs = nightlyRunList(t,
		nightlyListedRun{id: 5000, status: nightlyInProgress, age: nightlyTestBound + time.Minute},
		nightlyListedRun{id: nightlyTestRunID, status: checkStatusCompleted, conclusion: checkConclusionFailure, age: 30 * time.Hour},
	)

	_, err := runNightlyCheckIn(t, remote, writeWorkflowFixture(t, nightlyBoundWorkflow))
	require.Error(t, err)

	assert.Contains(t, err.Error(), "run 5000")
	assert.Contains(t, err.Error(), "still running")
	assert.NotContains(t, err.Error(), "\n")
	assert.Empty(t, remote.ledgerWrites(), "a run without a verdict claims nothing")
}

// Validates: R-6.10.23
//
// A rerun puts a scheduled run back to running and keeps the time the run was
// created: the bound counts from the start of its latest attempt, so a rerun
// started within it is passed over and the older completed run decides.
func TestNightlyCheckPassesOverARerunStartedWithinItsBound(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runs = nightlyRunList(t,
		nightlyListedRun{id: 5000, status: nightlyInProgress, age: 30 * time.Hour, attemptAge: time.Hour},
		nightlyListedRun{id: nightlyTestRunID, status: checkStatusCompleted, conclusion: checkConclusionFailure, age: 34 * time.Hour},
	)

	out, err := runNightlyCheckIn(t, remote, writeWorkflowFixture(t, nightlyBoundWorkflow))
	require.NoError(t, err)

	assert.Contains(t, out, fmt.Sprintf("run %d", nightlyTestRunID))
	claimed := slices.Contains(remote.claimKeys(), nightlyTestKey)
	assert.True(t, claimed, "the older completed run decides")
}

// Validates: R-6.10.23
//
// No scheduled run in the last 36 hours is itself a finding: a nightly that
// stopped running must not read as a nightly that passed.
func TestNightlyCheckFindsNoScheduledRunInTheLast36Hours(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"the newest run is old": nightlyRunList(t, nightlyListedRun{
			id: nightlyTestRunID, status: checkStatusCompleted, conclusion: checkConclusionSuccess,
			age: nightlyStaleAfter + time.Minute,
		}),
		"there is no run": "[]",
	}
	for name, runs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newClaimRemote(t, checkConclusionSuccess)
			remote.runs = runs

			_, err := runNightlyCheck(t, remote)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "36 hours")
			assert.NotContains(t, err.Error(), "\n")
		})
	}
}

// Validates: R-6.10.23
//
// A red run from which no failure can be keyed would leave nothing to claim
// and pass the check; it is a finding instead.
func TestNightlyCheckFailsOnRedRunWithoutKeys(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)

	_, err := runNightlyCheck(t, remote)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no job of it failed")
	assert.Empty(t, remote.ledgerWrites())
}

// Validates: R-6.10.23
//
// A job that timed out or that the runner canceled failed the night: the job
// itself is claimed, since the step that ran when it was ended left no record,
// and so are the tests an earlier step of it recorded; the check names how
// each job ended.
func TestNightlyCheckCountsTimedOutAndCanceledJobsAsFailures(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{
		"stress":                     "timed_out",
		"verify-full (macos-latest)": checkConclusionCancelled,
		"verify":                     checkConclusionFailure,
	})
	remote.jobLogs["13"] = stressStepLog(t, "panic: test timed out after 40m0s\n\trunning tests:\n\t\tTestWatchSoak (39m59s)\n"+
		"FAIL\t"+repoModulePath+"/internal/multisync\t2400.100s\n") +
		goTestEventLine(goTestActionFail, repoModulePath+"/internal/sync", "TestCutShort")

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Contains(t, out, "stress: timed out")
	assert.Contains(t, out, "verify-full (macos-latest): canceled")
	assert.Equal(t, []string{"internal/multisync.TestWatchSoak", "job-stress", "job-verify-full--macos-latest"}, remote.claimKeys())
}

// Validates: R-6.10.23
//
// A go test deadline's panic lists every test still running, sorted by name.
// Only the top-level test that ran longest hung; the tests running beside it
// were cut short by the same alarm and are no failure of their own, so the
// night keys the hung test alone, its subtest folded into it.
func TestNightlyCheckKeysOnlyTheTestATimeoutPanicShowsHung(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
	remote.jobLogs["13"] = stressStepLog(t, "panic: test timed out after 40m0s\n\trunning tests:\n"+
		"\t\tTestAlpha_Parallel (12s)\n"+
		"\t\tTestWatchSoak (39m59s)\n"+
		"\t\tTestWatchSoak/burst (39m58s)\n"+
		"\t\tTestZeta_Parallel/sub (3s)\n\n"+
		"goroutine 7 [running]:\ntesting.(*M).startAlarm.func1()\n"+
		"FAIL\t"+repoModulePath+"/internal/multisync\t2400.100s\n")

	_, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, []string{"internal/multisync.TestWatchSoak"}, remote.claimKeys())
}

// Validates: R-6.10.23
//
// A stress member over its budget of one run is in its step's record, and the
// night keys it as the member's test whatever else failed: with a failed test
// in the same step, both are keyed.
func TestNightlyCheckKeysAStressMemberOverItsBudgetBesideAFailedTest(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionFailure)
	remote.jobs = nightlyRunView(t, map[string]string{"stress": checkConclusionFailure})
	remote.jobLogs["13"] = stressStepLog(t, "--- FAIL: TestWatchSoak (1.00s)\nFAIL\t"+repoModulePath+"/internal/multisync\t2.000s\n",
		stressTestKey{pkg: stressMultisyncPackagePath, test: "TestOrchestrator_Drains"})

	_, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, []string{"internal/multisync.TestOrchestrator_Drains", "internal/multisync.TestWatchSoak"}, remote.claimKeys())
}

// Validates: R-6.10.23
//
// A job log that cannot be read is named with why, in the report's own
// words: the HTTP status GitHub answered, how GitHub failed on every attempt,
// or that the request failed without a status. None of gh's text, which
// quotes the request, reaches the line.
func TestNightlyLogReadFailureNamesTheStatusAndNoText(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "GitHub answered HTTP 403",
		nightlyLogReadFailure(ghFailure("Resource not accessible by integration (HTTP 403)")))
	assert.Equal(t, "GitHub answered HTTP 404", nightlyLogReadFailure(ghFailure("HTTP 404: Not Found (https://x/fixture-7f3a)")))
	assert.Equal(t, fmt.Sprintf("GitHub answered HTTP 502 on all %d attempts", githubAttempts),
		nightlyLogReadFailure(&githubUnavailableError{call: "c", cause: "answered HTTP 502", err: githubBadGateway()}))
	assert.Equal(t, "the gh request failed without an HTTP status",
		nightlyLogReadFailure(errors.New("exec: \"gh\": executable file not found in $PATH /fixture-7f3a")))
}

// Validates: R-6.10.23
func TestNightlyCheckSkipsFailureHeldByAnotherIncrement(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.seedClaim(nightlyTestKey, nightlyTestOther, time.Hour)

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Empty(t, remote.ledgerWrites())
	assert.Contains(t, out, nightlyTestKey+": being fixed elsewhere; skip ("+nightlyTestOther+" since 2026-11-09T19:00:00Z)")
}

// Validates: R-6.10.23
//
// Of two increments that claim one key at once, the record GitHub stored
// first holds it: the other reads the key as held elsewhere, and still gets
// the key it alone claimed in the same record. The same holds for a key whose
// lease is over and for one whose fix did not hold, where both saw the key
// free.
func TestNightlyCheckLosesTheRaceForAKeyToTheRecordStoredFirst(t *testing.T) {
	t.Parallel()

	for name, seed := range map[string]func(remote *claimRemote){
		"a key nobody holds":           func(*claimRemote) {},
		"a key whose lease is over":    func(remote *claimRemote) { remote.seedClaim(nightlyTestKey, "fix/gone", NightlyClaimLease+time.Hour) },
		"a key whose fix did not hold": func(remote *claimRemote) { remote.seedFix(nightlyTestKey, "fix/gone", 11*time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := failingNightlyRemote(t)
			remote.jobs = nightlyRunView(t, map[string]string{nightlyTestE2EJob: checkConclusionFailure, "stress": checkConclusionFailure})
			seed(remote)
			remote.beforeRecord = func(remote *claimRemote) {
				remote.store(time.Second, &nightlyRecord{
					Event: nightlyEventClaim, Keys: []string{nightlyTestKey}, Owner: nightlyTestOther,
					RunCreated: nightlyTestNow().Add(-10 * time.Hour),
				})
			}

			out, err := runNightlyCheck(t, remote)
			require.NoError(t, err)

			claims := remote.claims()
			assert.Equal(t, nightlyTestOther, claims[nightlyTestKey].Owner)
			assert.Equal(t, nightlyTestOwner, claims["job-stress"].Owner)
			assert.Contains(t, out, nightlyTestKey+": being fixed elsewhere")
			assert.Contains(t, out, "job-stress: claimed by this increment")
			assert.Len(t, remote.ledgerWrites(), 1, "the loser writes nothing more")
		})
	}
}

// Validates: R-6.10.23
//
// Only what the holder of a key records ends or moves its claim: another
// increment's release, fix or early claim has no effect, nor has a claim of a
// fixed key from a run created before the fix, a comment that is no record,
// or a record by someone who may not write to the repository.
func TestNightlyLedgerIgnoresARecordItsOwnerMayNotMake(t *testing.T) {
	t.Parallel()

	const key = "e2e.TestHeld"
	record := func(event nightlyEvent, owner string) *nightlyRecord {
		return &nightlyRecord{Event: event, Keys: []string{key}, Owner: owner, FixCommit: "fix2"}
	}
	for name, add := range map[string]func(remote *claimRemote){
		"a claim within the lease":        func(remote *claimRemote) { remote.store(time.Hour, record(nightlyEventClaim, nightlyTestOther)) },
		"another increment's release":     func(remote *claimRemote) { remote.store(0, record(nightlyEventRelease, nightlyTestOther)) },
		"another increment's fix":         func(remote *claimRemote) { remote.store(0, record(nightlyEventFix, nightlyTestOther)) },
		"an unknown event":                func(remote *claimRemote) { remote.store(0, record("steal", nightlyTestOwner)) },
		"a record without an owner":       func(remote *claimRemote) { remote.store(0, record(nightlyEventRelease, "")) },
		"a comment of a person":           func(remote *claimRemote) { remote.comment(0, "OWNER", "looking at "+key) },
		"a comment of another json block": func(remote *claimRemote) { remote.comment(0, "OWNER", "```json\n[1]\n```\n") },
		"a stranger's record": func(remote *claimRemote) {
			remote.comment(0, "NONE", "```json\n"+`{"event":"release","keys":["`+key+`"],"owner":"`+nightlyTestOwner+`"}`+"\n```\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newClaimRemote(t, checkConclusionSuccess)
			remote.seedClaim(key, nightlyTestOwner, 2*time.Hour)
			want := remote.claims()
			require.Contains(t, want, key)
			add(remote)
			assert.Equal(t, want, remote.claims())
		})
	}

	t.Run("a claim of a fixed key from a run older than the fix", func(t *testing.T) {
		t.Parallel()

		remote := newClaimRemote(t, checkConclusionSuccess)
		remote.seedFix(key, nightlyTestOwner, 2*time.Hour)
		want := remote.claims()
		require.Equal(t, "fix1", want[key].FixCommit)
		early := record(nightlyEventClaim, nightlyTestOther)
		early.RunCreated = nightlyTestNow().Add(-3 * time.Hour)
		remote.store(0, early)
		assert.Equal(t, want, remote.claims())
	})
}

// Validates: R-6.10.23
//
// The ledger is the lowest-numbered open issue with its label, never a pull
// request that carries it, and its comments are read over every page.
func TestNightlyLedgerIsTheLowestNumberedIssueReadWhole(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionSuccess)
	later := newFakeLedger()
	later.number++
	later.comments = []string{"```json\n" + `{"event":"claim","keys":["e2e.TestElsewhere"],"owner":"x"}` + "\n```\n"}
	remote.issues = append(remote.issues, later)
	for _, key := range []string{"a.TestOne", "b.TestTwo", "c.TestThree"} {
		remote.seedClaim(key, nightlyTestOther, time.Hour)
	}

	assert.Equal(t, []string{"a.TestOne", "b.TestTwo", "c.TestThree"}, remote.claimKeys())
}

// Validates: R-6.10.23, R-6.10.40
//
// The ledger is written by a call of GitHub's REST API through `gh api`: no
// git push, no GraphQL and no gh subcommand that would use it, so the claims
// are written wherever REST reaches GitHub, as from a Claude Code cloud
// session.
func TestNightlyClaimsAreWrittenOverRESTAlone(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	_, err := runNightlyCheck(t, remote)
	require.NoError(t, err)
	require.NoError(t, RunNightly(t.Context(), remote, NightlyOptions{
		RepoRoot: "/repo", Action: NightlyActionRelease, Branch: nightlyTestOwner, Key: nightlyTestKey,
	}))

	require.Len(t, remote.writes, 2, "the claim and the release")
	assert.Equal(t, remote.writes, remote.ledgerWrites())
	assert.Empty(t, remote.claimKeys())
}

// Validates: R-6.10.23
//
// The ledger is opened by the first check that has a claim to record: a green
// night, and a check that owns no increment, open none.
func TestNightlyCheckOpensTheLedgerForItsFirstClaim(t *testing.T) {
	t.Parallel()

	green := newClaimRemote(t, checkConclusionSuccess)
	green.ledger = nil
	_, err := runNightlyCheck(t, green)
	require.NoError(t, err)
	assert.Empty(t, green.writes)

	red := failingNightlyRemote(t)
	red.ledger = nil
	require.Error(t, checkNightly(t.Context(), newGHClient(red, nil), "/repo", "", nightlyTestNow, io.Discard))
	assert.Empty(t, red.writes)

	out, err := runNightlyCheck(t, red)
	require.NoError(t, err)
	assert.Contains(t, out, "nightly: opened issue #5000, which keeps the nightly claims")
	assert.Equal(t, nightlyLedgerBody, red.ledger.body)
	assert.Equal(t, nightlyTestOwner, red.claims()[nightlyTestKey].Owner)
	_, err = runNightlyCheck(t, red)
	require.NoError(t, err)
	assert.Empty(t, red.issues, "one ledger")
}

// Validates: R-6.10.23
//
// Two increments that each open a ledger at once end up with one: the later
// one closes its own and claims in the other's, whose claim came first.
func TestNightlyCheckOpeningALedgerBesideAnotherKeepsTheFirst(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.ledger = nil
	remote.beforeOpen = func(r *claimRemote) {
		r.ledger = newFakeLedger()
		r.seedClaim(nightlyTestKey, nightlyTestOther, 0)
	}

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Contains(t, out, "nightly: issue #5000, opened at the same time, keeps the nightly claims; closed #5001")
	assert.Contains(t, out, nightlyTestKey+": being fixed elsewhere; skip ("+nightlyTestOther)
	require.Len(t, remote.issues, 1)
	assert.False(t, remote.issues[0].open)
	assert.Empty(t, remote.issues[0].comments)
	assert.True(t, remote.ledger.open)
}

// Validates: R-6.10.23
//
// GitHub may list another increment's ledger only after this one's: a claim
// recorded in the wrong issue is never taken for made, and the next check
// claims in the right one.
func TestNightlyCheckRefusesAClaimInALedgerThatIsNot(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.ledger = nil
	remote.beforeOpen = func(r *claimRemote) {
		r.ledger = newFakeLedger()
		r.ledgerUnlisted = 1
	}

	_, err := runNightlyCheck(t, remote)
	require.ErrorContains(t, err, "issue #5001, which has the record, no longer keeps the claims; run it again")
	assert.Empty(t, remote.claimKeys())

	_, err = runNightlyCheck(t, remote)
	require.NoError(t, err)
	assert.Equal(t, nightlyTestOwner, remote.claims()[nightlyTestKey].Owner)
}

// Validates: R-6.10.23
//
// A ledger GitHub opened but does not list, as when it dropped the label,
// takes no claim.
func TestNightlyCheckFailsWhenTheLedgerItOpenedIsNotListed(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.ledger = nil
	remote.beforeOpen = func(r *claimRemote) { r.ledgerUnlisted = 1 }

	_, err := runNightlyCheck(t, remote)
	require.ErrorContains(t, err, "GitHub does not list issue #5000")
	assert.Empty(t, remote.ledger.comments)
}

// Validates: R-6.10.23
//
// A record GitHub stored but does not list yet decides nothing: the command
// fails and says to run it again, and never takes the claim for made or lost.
func TestNightlyCheckFailsWhenItsRecordIsNotListedYet(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.recordsUnlisted = true

	_, err := runNightlyCheck(t, remote)
	require.ErrorContains(t, err, "does not list record")
}

// Validates: R-6.10.23
func TestNightlyCheckTakesOverExpiredClaim(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.seedClaim(nightlyTestKey, nightlyTestOther, NightlyClaimLease)

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, nightlyTestOwner, remote.claims()[nightlyTestKey].Owner)
	assert.Contains(t, out, "taken over from "+nightlyTestOther+", whose claim of 2026-11-08T20:00:00Z expired")
}

// Validates: R-6.10.23
func TestNightlyCheckRenewsOwnClaim(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.seedClaim(nightlyTestKey, nightlyTestOwner, 23*time.Hour)

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, nightlyTestNow(), remote.claims()[nightlyTestKey].At)
	assert.Contains(t, out, "claim renewed")
}

// Validates: R-6.10.23
//
// A scheduled run tests the main of its creation, so a run created before a
// fix was recorded says nothing about the fix.
func TestNightlyCheckWaitsForMergedFixTheRunDidNotContain(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.seedFix(nightlyTestKey, nightlyTestOther, 9*time.Hour)

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, "fix1", remote.claims()[nightlyTestKey].FixCommit)
	assert.Empty(t, remote.ledgerWrites())
	assert.Contains(t, out, "awaiting the next nightly; skip (fix1 by "+nightlyTestOther+")")
}

// Validates: R-6.10.23
//
// The run is ten hours old, and the fix was recorded an hour before it.
func TestNightlyCheckReclaimsFailureWhoseFixDidNotHold(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.seedFix(nightlyTestKey, nightlyTestOther, 11*time.Hour)

	out, err := runNightlyCheck(t, remote)
	require.NoError(t, err)

	assert.Equal(t, nightlyClaim{Owner: nightlyTestOwner, At: nightlyTestNow()}, remote.claims()[nightlyTestKey])
	assert.Contains(t, out, "the earlier fix fix1 by "+nightlyTestOther+" did not hold")
}

// Validates: R-6.10.23
func TestNightlyCheckFailsWhenNoIncrementCanOwnTheFailure(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	var stdout bytes.Buffer
	err := checkNightly(t.Context(), newGHClient(remote, nil), "/repo", "", nightlyTestNow, &stdout)
	require.Error(t, err)
	assert.Contains(t, err.Error(), nightlyTestKey)
	assert.Contains(t, stdout.String(), "UNCLAIMED")
	assert.Empty(t, remote.claimKeys())
}

// Validates: R-6.10.23, R-6.10.40
//
// Taking a claim must reach GitHub: where GitHub refuses the record with 403,
// a red night fails the check naming why, instead of leaving the failure
// unowned.
func TestNightlyCheckFailsToClaimWhereClaimsMayNotBeWritten(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.recordsForbidden = true

	_, err := runNightlyCheck(t, remote)
	require.ErrorContains(t, err, "claim nightly failures")
	require.ErrorContains(t, err, "HTTP 403")
	assert.Empty(t, remote.claimKeys())
}

// Validates: R-6.10.23
func TestNightlyPreMergeGateRequiresHeldClaimsInPRBody(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionSuccess)
	remote.prBranch = nightlyTestOwner
	remote.seedClaim(nightlyTestKey, nightlyTestOwner, time.Hour)
	remote.seedClaim("TestSomeoneElses", nightlyTestOther, time.Hour)

	remote.prBody = "## Summary\nUnrelated change."
	_, err := requireNightlyClaimsInPR(t.Context(), newGHClient(remote, nil), "/repo", 7)
	require.Error(t, err)
	assert.Contains(t, err.Error(), nightlyTestKey)
	assert.NotContains(t, err.Error(), "TestSomeoneElses")

	remote.prBody = "## Nightly failures\n- " + nightlyTestKey + ": reruns sync until it converges."
	head, err := requireNightlyClaimsInPR(t.Context(), newGHClient(remote, nil), "/repo", 7)
	require.NoError(t, err)
	assert.Equal(t, nightlyTestOwner, head)
}

// Validates: R-6.10.23
//
// The body names a key only as a whole word: a longer key that starts with
// it, or one that ends with it, is another test.
func TestNightlyPreMergeGateMatchesWholeKeys(t *testing.T) {
	t.Parallel()

	const key = "internal/sync.TestFoo"
	cases := map[string]bool{
		"- `internal/sync.TestFoo`: fixed.":      true,
		"Fixed internal/sync.TestFoo.":           true,
		"internal/sync.TestFoo":                  true,
		"(internal/sync.TestFoo, the race)":      true,
		"- internal/sync.TestFooBar: fixed.":     false,
		"- internal/sync.TestFoo_Leg: fixed.":    false,
		"- internal/sync.TestFoo.Sub: fixed.":    false,
		"- internal/sync.TestFoo/sub: fixed.":    false,
		"- x-internal/sync.TestFoo: fixed.":      false,
		"- multi.internal/sync.TestFoo: fixed.":  false,
		"- other/internal/sync.TestFoo: fixed.":  false,
		"- sync.TestFoo and internal/sync.TestF": false,
	}
	for body, want := range cases {
		remote := newClaimRemote(t, checkConclusionSuccess)
		remote.prBranch = nightlyTestOwner
		remote.prBody = body
		remote.seedClaim(key, nightlyTestOwner, time.Hour)

		_, err := requireNightlyClaimsInPR(t.Context(), newGHClient(remote, nil), "/repo", 7)
		assert.Equal(t, want, err == nil, "body %q", body)
	}
}

// Validates: R-6.10.23
//
// pre-merge's nightly step owns a pull request's claims through its head
// branch: the gate refuses a body that does not name a claim the head holds,
// which fails the stage, and once the body names them it renews them for
// that branch and no other, and prints the latest verdict.
func TestDODPreMergeNightlyGatesAndRenewsThePRHeadsClaims(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.prBranch = nightlyTestOther
	old := nightlyTestNow().Add(-20 * time.Hour)
	remote.seedClaim(nightlyTestKey, nightlyTestOther, 20*time.Hour)
	remote.seedClaim("e2e.TestNotThisPRs", nightlyTestOwner, 20*time.Hour)
	gh := newGHClient(remote, nil)

	var stdout bytes.Buffer
	remote.prBody = "## Summary\nNames no nightly failure."
	err := runDODPreMergeNightly(t.Context(), gh, "/repo", 7, nightlyTestNow, &stdout)
	require.Error(t, err)
	assert.Contains(t, err.Error(), nightlyTestKey)
	assert.Empty(t, remote.ledgerWrites(), "a refused gate renews nothing")

	remote.prBody = "## Nightly failures\n- " + nightlyTestKey + ": fixed."
	require.NoError(t, runDODPreMergeNightly(t.Context(), gh, "/repo", 7, nightlyTestNow, &stdout))

	claims := remote.claims()
	assert.Equal(t, nightlyTestNow(), claims[nightlyTestKey].At, "the PR head's claim is renewed")
	assert.Equal(t, old, claims["e2e.TestNotThisPRs"].At, "a claim of another branch is not")
	assert.Contains(t, stdout.String(), "nightly: renewed "+nightlyTestOther+"'s claim on "+nightlyTestKey)
	assert.Contains(t, stdout.String(), fmt.Sprintf("nightly: run %d on", nightlyTestRunID))
}

// Validates: R-6.10.23
func TestNightlyPostMergeMarksHeldClaimsFixed(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionSuccess)
	remote.seedClaim(nightlyTestKey, nightlyTestOwner, time.Hour)
	remote.seedClaim("TestSomeoneElses", nightlyTestOther, time.Hour)

	gh := newGHClient(remote, nil)
	require.NoError(t, markNightlyClaimsFixed(t.Context(), gh, "/repo", nightlyTestOwner, "merge1"))
	require.NoError(t, markNightlyClaimsFixed(t.Context(), gh, "/repo", "fix/holds-nothing", "merge2"))

	claims := remote.claims()
	assert.Equal(t, nightlyClaim{Owner: nightlyTestOwner, FixCommit: "merge1", At: nightlyTestNow()}, claims[nightlyTestKey])
	assert.Empty(t, claims["TestSomeoneElses"].FixCommit)
	assert.Len(t, remote.ledgerWrites(), 1, "a branch that holds nothing records nothing")
}

// Validates: R-6.10.23
func TestNightlyReleaseGivesUpOnlyTheHoldersClaim(t *testing.T) {
	t.Parallel()

	remote := newClaimRemote(t, checkConclusionSuccess)
	remote.seedClaim(nightlyTestKey, nightlyTestOther, time.Hour)

	release := NightlyOptions{RepoRoot: "/repo", Action: NightlyActionRelease, Branch: nightlyTestOwner, Key: nightlyTestKey}
	require.ErrorContains(t, RunNightly(t.Context(), remote, release), "holds no claim")
	assert.Equal(t, []string{nightlyTestKey}, remote.claimKeys())

	release.Branch = nightlyTestOther
	require.NoError(t, RunNightly(t.Context(), remote, release))
	assert.Empty(t, remote.claimKeys())
}

// Validates: R-6.10.23
//
// An increment renews its claims at every stage, not only when it starts, so
// one that runs for more than a day keeps the failures it is fixing. A key
// another increment took meanwhile is reported, and the others are renewed.
func TestNightlyRenewClaimsRestampsOnlyTheOwnersClaims(t *testing.T) {
	t.Parallel()

	const taken = "e2e.TestTakenMeanwhile"
	remote := newClaimRemote(t, checkConclusionSuccess)
	old := 25 * time.Hour
	remote.seedClaim(nightlyTestKey, nightlyTestOwner, old)
	remote.seedClaim(taken, nightlyTestOwner, old)
	remote.seedFix("e2e.TestFixedHere", nightlyTestOwner, old)
	remote.seedClaim("e2e.TestSomeoneElses", nightlyTestOther, old)
	want := remote.claims()
	remote.beforeRecord = func(remote *claimRemote) { remote.seedClaim(taken, nightlyTestOther, time.Second) }

	renewed, err := renewNightlyClaims(t.Context(), newGHClient(remote, nil), "/repo", nightlyTestOwner)
	require.ErrorContains(t, err, "no longer holds "+taken)

	assert.Equal(t, []string{nightlyTestKey}, renewed)
	want[nightlyTestKey] = nightlyClaim{Owner: nightlyTestOwner, At: nightlyTestNow()}
	want[taken] = nightlyClaim{Owner: nightlyTestOther, At: nightlyTestNow().Add(-time.Second)}
	assert.Equal(t, want, remote.claims())
}

// Validates: R-6.10.16, R-6.10.23
//
// When GitHub still fails a nightly read after every retry, the start stage
// fails with one plain sentence that names GitHub and the endpoint, and no
// output of gh beyond it.
func TestDODNightlyStartFailsWithOneSentenceWhenGitHubKeepsFailing(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	remote.runListErrs = slices.Repeat([]error{githubBadGateway()}, githubAttempts)

	var stdout bytes.Buffer
	err := runDODNightly(t.Context(), newGHClient(remote, remote.sleeps.sleep), "/repo",
		DODStageStart, nightlyTestOwner, nightlyTestNow, &stdout)
	require.Error(t, err)

	assert.Equal(t, fmt.Sprintf(
		"GitHub answered HTTP 502 on all %d attempts at nightly run list "+
			"(GET repos/{owner}/{repo}/actions/workflows/ci.yml/runs); run it again once GitHub answers",
		githubAttempts), err.Error())
	assert.Empty(t, remote.ledgerWrites())
}

// Validates: R-6.10.16, R-6.10.23
//
// An increment that has started is not stopped by GitHub failing a nightly
// read: pre-pr, pre-merge and post-merge print the same sentence as a
// warning and pass. pre-pr and pre-merge renew the branch's claims first.
func TestDODNightlyLaterStagesRenewAndWarn(t *testing.T) {
	t.Parallel()

	for _, stage := range []DODStage{DODStagePrePR, DODStagePreMerge, DODStagePostMerge} {
		t.Run(string(stage), func(t *testing.T) {
			t.Parallel()

			remote := failingNightlyRemote(t)
			remote.runListErrs = slices.Repeat([]error{githubBadGateway()}, githubAttempts)
			old := nightlyTestNow().Add(-20 * time.Hour)
			remote.seedClaim(nightlyTestKey, nightlyTestOwner, 20*time.Hour)

			var stdout bytes.Buffer
			require.NoError(t, runDODNightly(t.Context(), newGHClient(remote, remote.sleeps.sleep), "/repo",
				stage, nightlyTestOwner, nightlyTestNow, &stdout))

			assert.Contains(t, stdout.String(), "warning: GitHub answered HTTP 502 on all")
			claim := remote.claims()[nightlyTestKey]
			if stage == DODStagePostMerge {
				assert.Equal(t, old, claim.At, "post-merge marks claims fixed; it renews none")
			} else {
				assert.Equal(t, nightlyTestNow(), claim.At)
			}
		})
	}
}

// Validates: R-6.10.16, R-6.10.23
//
// A later stage reports the nightly's verdict and its findings without
// failing on them: a red nightly the increment did not touch is not its
// failure.
func TestDODNightlyLaterStagesReportARedNightlyWithoutFailing(t *testing.T) {
	t.Parallel()

	remote := failingNightlyRemote(t)
	var stdout bytes.Buffer
	require.NoError(t, runDODNightly(t.Context(), newGHClient(remote, nil), "/repo",
		DODStagePostMerge, nightlyTestOwner, nightlyTestNow, &stdout))

	assert.Contains(t, stdout.String(), "e2e: failed")
	assert.Empty(t, remote.ledgerWrites(), "a later stage claims nothing")

	remote.runs = "[]"
	stdout.Reset()
	require.NoError(t, runDODNightly(t.Context(), newGHClient(remote, nil), "/repo",
		DODStagePreMerge, "", nightlyTestNow, &stdout))
	assert.Contains(t, stdout.String(), "warning: nightly: no scheduled run")
}
