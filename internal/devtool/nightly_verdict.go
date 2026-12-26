package devtool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// One rule judges a scheduled CI run, for the nightly check that hands its
// failures to increments and for the nightly report that shows its verdict
// on GitHub, so what an increment acts on and what the repository shows
// cannot disagree.
const (
	// nightlyReportJob is the job of ci.yml that reports the run it is part
	// of. It runs after every other job, so the report leaves it out.
	nightlyReportJob = "nightly-report"
	// nightlySeedsJob runs the seeds profile, the night's search of new model
	// seeds.
	nightlySeedsJob = "model-seeds"
	// ciRaceJob runs the race profile on every push to main; the schedule
	// skips it.
	ciRaceJob           = "verify-race"
	nightlyRunListLimit = "10"
	// nightlyStaleAfter ends a nightly verdict's life. The schedule is daily,
	// GitHub has started scheduled runs up to ten hours late, and a run takes
	// about three, so last night's run still decides 37 hours after it began.
	nightlyStaleAfter = 48 * time.Hour

	// A failed test's key is its package as go test names it, relative to the
	// module, a dot and its top-level name; a failing model seed's adds `/`,
	// its variable, `=` and the seed (seedReplay.key); a failure of a step that
	// no failed test names is keyed by the step (nightlyStepKey), and one of a
	// job that no step recorded by the job. A test's name
	// and a seed's assignment hold no dot, so the last dot of a test or seed
	// key ends its package, and a step or job key holds none.
	nightlyJobKeyPrefix  = "job-"
	nightlyStepKeyPrefix = "step-"
	nightlyKeySeparator  = "."
	// nightlyUnknownPackage and nightlyRootPackage stand for a log that never
	// named the package and for the module's root package. A Go import path
	// holds no parenthesis, so neither is the key of a real package.
	nightlyUnknownPackage = "(unknown-package)"
	nightlyRootPackage    = "(module-root)"

	checkConclusionTimedOut = "timed_out"

	nightlyRunListFields = "databaseId,status,conclusion,headSha,createdAt,url"
	nightlyRunViewFields = "databaseId,event,headBranch,headSha,url,jobs"
)

// ciTestedJob is the CI job that decides whether the slow jobs may skip a
// tree an earlier run passed (script/ci-tested-tree). It runs on every event
// and never skips anything on the schedule. The night does not require it
// itself: when it fails, the required live jobs that need it are skipped,
// and a required job that did not pass fails the night.
const ciTestedJob = "tested"

// nightlyRequiredJobs are the jobs of ci.yml every scheduled run must pass,
// by job key; a matrix job's legs carry the key and their values in
// parentheses. TestNightlyRequiredJobsExistInWorkflow holds the list to the
// workflow's scheduled jobs and to the report job's needs.
func nightlyRequiredJobs() []string {
	return []string{"verify-full", "stress", nightlySeedsJob, "e2e"}
}

// nightlyJobResult is how one job of a scheduled run ended, in the words the
// check and the report print.
type nightlyJobResult string

const (
	nightlyJobPassed nightlyJobResult = "passed"
	// nightlyJobSkipped is a job the night does not require, skipped by its
	// own condition: the PR lane on the schedule.
	nightlyJobSkipped  nightlyJobResult = "skipped"
	nightlyJobFailed   nightlyJobResult = "failed"
	nightlyJobTimedOut nightlyJobResult = "timed out"
	nightlyJobCanceled nightlyJobResult = "canceled"
	// nightlyJobNotRun is a job the night requires that was skipped or that
	// the run does not list, or a job canceled before a runner picked it up:
	// its tests did not run, which is not a pass. No change to the code can
	// make it run, so no increment claims it.
	nightlyJobNotRun nightlyJobResult = "did not run"
	// nightlyJobUnfinished is a job without a conclusion yet.
	nightlyJobUnfinished nightlyJobResult = "did not finish"
)

// failsTheNight reports whether a job that ended so makes the night red.
func (r nightlyJobResult) failsTheNight() bool {
	return r != nightlyJobPassed && r != nightlyJobSkipped
}

// nightlyJobOutcome gives one job its result. A job that timed out, or that
// was canceled after it started, failed the night under its own name; any
// conclusion this rule does not name (neutral, action_required, stale,
// startup_failure and the like) fails it too.
func nightlyJobOutcome(job githubJob, required bool) nightlyJobResult {
	switch strings.ToLower(job.Conclusion) {
	case "":
		return nightlyJobUnfinished
	case checkConclusionSuccess:
		return nightlyJobPassed
	case checkConclusionSkipped:
		if required {
			return nightlyJobNotRun
		}
		return nightlyJobSkipped
	case checkConclusionTimedOut:
		return nightlyJobTimedOut
	case checkConclusionCancelled:
		if !job.started() {
			return nightlyJobNotRun
		}
		return nightlyJobCanceled
	default:
		return nightlyJobFailed
	}
}

// nightlyJobReport is one job of a scheduled run under the verdict rule.
type nightlyJobReport struct {
	// name is the job as the run lists it, a matrix leg with its values.
	name string
	// id is the job's id, zero for a required job the run does not list.
	id     int64
	result nightlyJobResult
	// tests, hung, overBudget and seeds are those of the failure records its
	// steps printed (verifyStepFailure), each once and in log order.
	tests      []string
	hung       []string
	overBudget []string
	seeds      []seedReplay
	// steps are the keys of the failed steps whose records name a failure no
	// test names, each once and in log order.
	steps []string
	// logReadFailure says, in the report's own words, why its log could not
	// be read: the HTTP status GitHub answered, or the class of the failure.
	// It is empty when the log was read or never asked for, and never holds
	// text of the failure, which can quote the request or the answer.
	logReadFailure string
	// logReadDetail is the failure's own first line, every URL's query cut
	// (nightlyLogReadDetail), for the report's job log, which only the run's
	// readers see. It never reaches the issue.
	logReadDetail string
}

// workflowJob is the ci.yml job the report's job is a run of: its name up to
// the parenthesized values of a matrix leg.
func (r *nightlyJobReport) workflowJob() string {
	job, _, _ := strings.Cut(r.name, " (")

	return job
}

// needsJobKey reports whether something failed the job that no record of its
// steps names: it left no record, since it failed outside devtool or died
// first, or it was ended from outside after the records it left, so the step
// that ran then left none.
func (r *nightlyJobReport) needsJobKey() bool {
	return len(r.tests) == 0 && len(r.overBudget) == 0 && len(r.steps) == 0 ||
		r.result == nightlyJobTimedOut || r.result == nightlyJobCanceled
}

// addStepFailures adds what the job's step failure records name.
func (r *nightlyJobReport) addStepFailures(failures []verifyStepFailure) {
	add := func(to *[]string, keys ...string) {
		for _, key := range keys {
			if !slices.Contains(*to, key) {
				*to = append(*to, key)
			}
		}
	}
	for i := range failures {
		failure := &failures[i]
		add(&r.tests, failure.Tests...)
		add(&r.hung, failure.Hung...)
		add(&r.overBudget, failure.OverBudget...)
		if failure.Unnamed {
			add(&r.steps, nightlyStepKey(r.name, failure.Step))
		}
		r.seeds = append(r.seeds, failure.seedReplays()...)
	}
}

// hasLog reports whether the job ran far enough to leave a log that can name
// failed tests.
func (r *nightlyJobReport) hasLog() bool {
	return r.id != 0 && slices.Contains(
		[]nightlyJobResult{nightlyJobFailed, nightlyJobTimedOut, nightlyJobCanceled}, r.result)
}

// nightlyJobReports judges every job of a run but the one named ignore, and
// adds each required job the run does not list as not run.
func nightlyJobReports(jobs []githubJob, ignore string) []nightlyJobReport {
	required := nightlyRequiredJobs()
	listed := map[string]bool{}
	reports := make([]nightlyJobReport, 0, len(jobs)+len(required))
	for _, job := range jobs {
		if job.Name == ignore {
			continue
		}
		report := nightlyJobReport{name: job.Name, id: job.DatabaseID}
		listed[report.workflowJob()] = true
		report.result = nightlyJobOutcome(job, slices.Contains(required, report.workflowJob()))
		reports = append(reports, report)
	}
	for _, name := range required {
		if !listed[name] {
			reports = append(reports, nightlyJobReport{name: name, result: nightlyJobNotRun})
		}
	}

	return reports
}

// nightlyFailedJobs are the reports whose jobs made the night red.
func nightlyFailedJobs(reports []nightlyJobReport) []nightlyJobReport {
	failed := []nightlyJobReport{}
	for i := range reports {
		if reports[i].result.failsTheNight() {
			failed = append(failed, reports[i])
		}
	}

	return failed
}

// attributeNightlyFailures reads the log of every job that failed the night
// and has one, and records what the failure records in it name
// (verifyStepFailure), the one thing taken from a log. A log that cannot be read,
// after the client's retries, is recorded as such and the next job's log is
// read: a job's verdict never depends on its log; why the read failed is kept
// with the job, so the report says it (nightlyLogReadFailure). Only a
// canceled context ends the reads.
func attributeNightlyFailures(ctx context.Context, gh ghClient, repoRoot string, reports []nightlyJobReport) error {
	for i := range reports {
		if !reports[i].hasLog() {
			continue
		}
		log, err := readNightlyJobLog(ctx, gh, repoRoot, reports[i].name, reports[i].id)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("read nightly job log %s: %w", reports[i].name, ctx.Err())
			}
			reports[i].logReadFailure = nightlyLogReadFailure(err)
			reports[i].logReadDetail = nightlyLogReadDetail(err)
			continue
		}
		reports[i].addStepFailures(stepFailuresInLog(string(log)))
	}

	return nil
}

// githubAllowEscapesFlag asks newer gh releases to print a response that
// holds terminal escape sequences, which they otherwise refuse
// (githubEscapeRefusalPattern). Earlier releases print any response and
// reject the flag as unknown.
const githubAllowEscapesFlag = "--allow-escape-sequences"

// githubEscapeRefusalPattern finds gh's refusal to print a response holding
// terminal escape sequences, which names the flag that allows it.
var githubEscapeRefusalPattern = regexp.MustCompile(
	`terminal escape sequences; pass ` + regexp.QuoteMeta(githubAllowEscapesFlag))

// readNightlyJobLog fetches the log of the job jobID, named jobName. GitHub's job logs hold the escape
// sequences of the runner's colored output, which newer gh releases refuse to
// print unasked, and the flag that asks is unknown to earlier releases, the
// gh of a session among them: the read is made plainly, and repeated once
// with the flag only when gh refused it naming the flag, which proves the gh
// knows it (LI-20261121-02).
func readNightlyJobLog(ctx context.Context, gh ghClient, repoRoot string, jobName string, jobID int64) ([]byte, error) {
	id := strconv.FormatInt(jobID, 10)
	call := fmt.Sprintf("nightly job log %s (GET repos/{owner}/{repo}/actions/jobs/%s/logs)", jobName, id)
	args := []string{"api", "repos/{owner}/{repo}/actions/jobs/" + id + "/logs"}
	log, err := gh.output(ctx, repoRoot, call, args...)
	if err == nil || !githubEscapeRefusalPattern.MatchString(err.Error()) {
		return log, err
	}

	return gh.output(ctx, repoRoot, call, append(args, githubAllowEscapesFlag)...)
}

// githubStatusPattern finds the HTTP status in gh's error text: `HTTP 404:
// Not Found (url)` from most commands, `Not Found (HTTP 404)` from `gh api`.
var githubStatusPattern = regexp.MustCompile(`HTTP (\d{3})\b`)

// nightlyLogReadFailure says why a job log could not be read, in words the
// public issue may carry: the HTTP status GitHub answered, or the class of
// the failure when it named none. The failure's own text never reaches it,
// since gh quotes the request and can quote the answer.
func nightlyLogReadFailure(err error) string {
	var unavailable *githubUnavailableError
	if errors.As(err, &unavailable) {
		return fmt.Sprintf("GitHub %s on all %d attempts", unavailable.cause, githubAttempts)
	}
	if m := githubStatusPattern.FindStringSubmatch(err.Error()); m != nil {
		return "GitHub answered HTTP " + m[1]
	}

	return "the gh request failed without an HTTP status"
}

// urlQueryPattern finds a URL's query, which for a job log's redirect holds a
// signed token.
var urlQueryPattern = regexp.MustCompile(`(https?://[^\s?]+)\?\S*`)

// nightlyLogReadDetail is a failed log read's own words for the report's job
// log: the first line of the error, each URL's query replaced, so a CI
// failure can be diagnosed from the run without the public issue quoting a
// request or a token.
func nightlyLogReadDetail(err error) string {
	first, _, _ := strings.Cut(err.Error(), "\n")

	return urlQueryPattern.ReplaceAllString(strings.TrimSpace(first), "$1?<query removed>")
}

// nightlyFailureKeys names what failed in a run, sorted, each key once: every
// failed test, every stress member over its budget, every failed step whose
// failure no test names, and the job itself when something failed it that no
// record names (needsJobKey). A job that did not run yields no key.
func nightlyFailureKeys(reports []nightlyJobReport) []string {
	keys := []string{}
	for i := range reports {
		report := &reports[i]
		if !report.result.failsTheNight() || report.result == nightlyJobNotRun {
			continue
		}
		if report.needsJobKey() {
			keys = append(keys, nightlyJobKeyPrefix+sanitizeNightlyKey(report.name))
		}
		keys = slices.Concat(keys, report.steps, report.tests, report.overBudget)
	}
	slices.Sort(keys)

	return slices.Compact(keys)
}

// nightlyFailedTestKey is the claim key of a failed test: its package as go
// test names it, relative to the module (internal/sync), a dot and its
// top-level name. The key keeps the package's separators, so two packages
// never share one.
func nightlyFailedTestKey(failure goTestFailure) string {
	qualifier := strings.TrimPrefix(failure.pkg, "./")
	switch failure.pkg {
	case "":
		qualifier = nightlyUnknownPackage
	case ".":
		qualifier = nightlyRootPackage
	}

	return qualifier + nightlyKeySeparator + failure.test
}

// sanitizeNightlyKey maps a job's name, a matrix leg's values included, or a
// step's name onto letters, digits, '_' and '-', so a job or step key needs no
// quoting on a command line: `verify-full (macos-latest)` is keyed
// job-verify-full--macos-latest.
func sanitizeNightlyKey(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// nightlyStepKey is the claim key of a failed step of a job: step-, the job
// and the step, each through sanitizeNightlyKey, so the key of the lint step
// of `verify-full (macos-latest)` is step-verify-full--macos-latest-lint.
func nightlyStepKey(job string, step verifyStepName) string {
	return nightlyStepKeyPrefix + sanitizeNightlyKey(job) + "-" + sanitizeNightlyKey(string(step))
}

// nightlyVerdict is what the scheduled runs say about main now.
type nightlyVerdict struct {
	// run is the newest completed scheduled run, its jobs included.
	run githubRun
	// reports are run's jobs under the verdict rule.
	reports []nightlyJobReport
	// finding is set when the nightly has no verdict to act on: one plain
	// sentence that says why.
	finding string
}

// loadNightlyVerdict reads the newest completed scheduled run of ci.yml on
// main and its jobs; a newer run has no verdict until it completes. When the
// newest completed run was created longer than nightlyStaleAfter ago, or there
// is none, that is the finding: a rerun of an old run does not make the
// nightly current, so its creation counts.
func loadNightlyVerdict(ctx context.Context, gh ghClient, repoRoot string, now time.Time) (nightlyVerdict, error) {
	runs, err := listNightlyRuns(ctx, gh, repoRoot)
	if err != nil {
		return nightlyVerdict{}, err
	}

	newest := ""
	completed := slices.IndexFunc(runs, func(run githubRun) bool {
		return strings.EqualFold(run.Status, checkStatusCompleted)
	})
	if completed >= 0 {
		run := &runs[completed]
		created, parseErr := parseRunCreated(run)
		if parseErr != nil {
			return nightlyVerdict{}, parseErr
		}
		if now.Sub(created) <= nightlyStaleAfter {
			return loadNightlyVerdictOf(ctx, gh, repoRoot, run)
		}
		newest = fmt.Sprintf(" (the newest that finished, run %d, started at %s)", run.DatabaseID, run.CreatedAt)
	}

	return nightlyVerdict{finding: fmt.Sprintf(
		"nightly: no scheduled run of %s on %s started in the last %d hours has finished%s, so the nightly has no verdict",
		ciWorkflowFile, mainBranchName, int(nightlyStaleAfter.Hours()), newest)}, nil
}

// listNightlyRuns lists at most limit scheduled runs of ci.yml on main,
// through the retrying client: the one list the nightly check and the
// nightly report read. The runs are sorted newest first by their creation,
// whatever order GitHub lists them in.
func listNightlyRuns(ctx context.Context, gh ghClient, repoRoot string) ([]githubRun, error) {
	out, err := gh.output(
		ctx, repoRoot,
		fmt.Sprintf("nightly run list (GET repos/{owner}/{repo}/actions/workflows/%s/runs)", ciWorkflowFile),
		"run", "list",
		"--workflow", ciWorkflowFile,
		"--event", ciEventSchedule,
		"--branch", mainBranchName,
		"--limit", nightlyRunListLimit,
		"--json", nightlyRunListFields,
	)
	if err != nil {
		return nil, err
	}
	var runs []githubRun
	if decodeErr := json.Unmarshal(out, &runs); decodeErr != nil {
		return nil, fmt.Errorf("decode nightly run list: %w", decodeErr)
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].CreatedAt > runs[j].CreatedAt })

	return runs, nil
}

func parseRunCreated(run *githubRun) (time.Time, error) {
	created, err := time.Parse(time.RFC3339, run.CreatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("nightly run %d creation %q: %w", run.DatabaseID, run.CreatedAt, err)
	}

	return created, nil
}

// loadNightlyVerdictOf reads the jobs of the completed run listed.
func loadNightlyVerdictOf(ctx context.Context, gh ghClient, repoRoot string, listed *githubRun) (nightlyVerdict, error) {
	viewed, err := loadNightlyRun(ctx, gh, repoRoot, listed.DatabaseID)
	if err != nil {
		return nightlyVerdict{}, err
	}
	run := *listed
	run.Jobs = viewed.Jobs

	return nightlyVerdict{run: run, reports: nightlyJobReports(run.Jobs, "")}, nil
}

// loadNightlyRun reads one workflow run with the jobs of its latest attempt.
func loadNightlyRun(ctx context.Context, gh ghClient, repoRoot string, runID int64) (githubRun, error) {
	id := strconv.FormatInt(runID, 10)
	out, err := gh.output(
		ctx, repoRoot,
		fmt.Sprintf("nightly run view %s (GET repos/{owner}/{repo}/actions/runs/%s/jobs)", id, id),
		"run", "view", id, "--json", nightlyRunViewFields,
	)
	if err != nil {
		return githubRun{}, err
	}
	var run githubRun
	if decodeErr := json.Unmarshal(out, &run); decodeErr != nil {
		return githubRun{}, fmt.Errorf("decode nightly run view %s: %w", id, decodeErr)
	}

	return run, nil
}

// writeNightlyRunVerdict prints a run's verdict: one line for the run and
// one for each job that made the night red, in the words of the verdict rule,
// saying when a job's log could not be read and that a job that did not run
// leaves nothing to claim.
func writeNightlyRunVerdict(b *strings.Builder, run *githubRun, reports []nightlyJobReport) {
	fmt.Fprintf(b, "nightly: run %d on %s concluded %s (%s)\n", run.DatabaseID, shortSHA(run.HeadSHA), run.Conclusion, run.URL)
	failed := nightlyFailedJobs(reports)
	for i := range failed {
		report := &failed[i]
		fmt.Fprintf(b, "  %s: %s", report.name, report.result)
		switch {
		case report.result == nightlyJobNotRun:
			b.WriteString("; nothing to claim")
		case report.logReadFailure != "":
			fmt.Fprintf(b, "; its log could not be read (%s)", report.logReadFailure)
		}
		b.WriteString("\n")
	}
}
