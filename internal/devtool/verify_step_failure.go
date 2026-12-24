package devtool

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// verifyStepFailedPrefix starts the line that holds a failed step's record.
const verifyStepFailedPrefix = "verify step failed: "

// verifyStepFailure is a failed step's record: one line on stderr after the
// step's own output, the prefix and this record as JSON. The step makes it
// where its failure is known, and the nightly reader takes nothing else from
// a job's log (stepFailuresInLog), so what a night is keyed by never depends on
// how the lines of a log mix. The record is printed, not uploaded as an
// artifact, because a cloud session, where the nightly check runs, reaches
// GitHub's job logs and not its artifact storage. The public issue carries
// what a record names, so it holds only names: a profile, a step, test keys
// and replay commands, never a path, an error or a line of output.
type verifyStepFailure struct {
	Profile string         `json:"profile"`
	Step    verifyStepName `json:"step"`
	// Tests are the keys of the step's failed tests, a failing seed keyed by
	// its replay in place of its test.
	Tests []string `json:"tests,omitempty"`
	// Hung are the keys, of those, of the tests a go test deadline ended: the
	// test the timeout panic shows ran longest, never every test it lists.
	Hung []string `json:"hung,omitempty"`
	// OverBudget are the test keys of the stress members whose slowest run
	// was over the budget of one run.
	OverBudget []string `json:"over_budget,omitempty"`
	// Seeds are the failing seeds, each the key of one of Tests.
	Seeds []verifySeedFailure `json:"seeds,omitempty"`
	// Unnamed says the step failed in a way none of these name: it runs no go
	// test, no test failed, or a package failed without naming one (a build or
	// setup failure, a TestMain exit, a package timeout with no test running).
	Unnamed bool `json:"unnamed,omitempty"`
}

// verifySeedFailure is one failing seed of a record.
type verifySeedFailure struct {
	// Replay is the command that replays the seed (seedReplay.command).
	Replay string `json:"replay"`
	// FromSubtestName says the test printed no replay line, so Replay is
	// built from the name of its subtest.
	FromSubtestName bool `json:"from_subtest_name,omitempty"`
}

// verifyTestKeyPattern is the shape of a test key in a record: a package, a
// dot, a top-level test and, for a seed, its assignment.
var verifyTestKeyPattern = regexp.MustCompile(
	`^(\(unknown-package\)|\(module-root\)|[A-Za-z0-9_][A-Za-z0-9_./~+-]*)\.Test[\p{L}\p{N}_]*(/[A-Z][A-Z0-9_]*=[0-9]+)?$`)

// newVerifyStepFailure is the record of a failed step of profile that printed
// output, empty for a step that runs no go test, and whose members overBudget
// ran over the budget of one run.
func newVerifyStepFailure(
	profile string, step verifyStepName, output string, overBudget []stressTestKey,
) *verifyStepFailure {
	log := parseGoTestLog(output)
	failure := &verifyStepFailure{Profile: profile, Step: step}
	var seeds []seedReplay
	failure.Tests, failure.Hung, seeds = nightlyFailureNames(log, seedReplaysFromLog(output))
	for _, seed := range seeds {
		failure.Seeds = append(failure.Seeds, verifySeedFailure{Replay: seed.command(), FromSubtestName: seed.fromSubtestName})
	}
	for _, member := range overBudget {
		failure.OverBudget = append(failure.OverBudget,
			nightlyFailedTestKey(goTestFailure{pkg: normalizeFailedGoTestPackage(member.pkg), test: member.test}))
	}
	failure.Unnamed = len(failure.Tests) == 0 && len(failure.OverBudget) == 0 || log.failedPackageWithoutTest()

	return failure
}

// line is the line the step prints.
func (f *verifyStepFailure) line() (string, error) {
	data, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("encode step failure: %w", err)
	}

	return verifyStepFailedPrefix + string(data) + "\n", nil
}

// seedReplays are the record's failing seeds.
func (f *verifyStepFailure) seedReplays() []seedReplay {
	replays := make([]seedReplay, 0, len(f.Seeds))
	for _, seed := range f.Seeds {
		if replay, ok := parseSeedReplay(seed.Replay); ok {
			replay.fromSubtestName = seed.FromSubtestName
			replays = append(replays, replay)
		}
	}

	return replays
}

// stepFailuresInLog are the records in a job's log, in log order.
func stepFailuresInLog(log string) []verifyStepFailure {
	failures := []verifyStepFailure{}
	for line := range strings.Lines(log) {
		if failure, ok := readVerifyStepFailure(trimJobLogLine(line)); ok {
			failures = append(failures, failure)
		}
	}

	return failures
}

// readVerifyStepFailure reads one line as a failed step's record: the prefix
// at the start of the line and a record whose every name has its shape, the
// profile and the step of their closed sets. Any other line is none, a test's
// output that quotes a record among them, and names nothing.
func readVerifyStepFailure(line string) (verifyStepFailure, bool) {
	record, isRecord := strings.CutPrefix(line, verifyStepFailedPrefix)
	if !isRecord {
		return verifyStepFailure{}, false
	}
	var failure verifyStepFailure
	if err := json.Unmarshal([]byte(record), &failure); err != nil {
		return verifyStepFailure{}, false
	}
	if _, err := resolveVerifyPlan(VerifyProfile(failure.Profile)); err != nil || !slices.Contains(verifyStepNames(), failure.Step) {
		return verifyStepFailure{}, false
	}
	for _, key := range slices.Concat(failure.Tests, failure.Hung, failure.OverBudget) {
		if !verifyTestKeyPattern.MatchString(key) {
			return verifyStepFailure{}, false
		}
	}

	return failure, len(failure.seedReplays()) == len(failure.Seeds)
}

// nightlyFailureNames keys a log's failed top-level tests: a test whose
// failing seeds the log names, in replay lines or in the names of failing
// subtests that printed none, by the key of each seed, once; any other test
// by its test key. A seeded family's failing subtest whose name holds no seed
// keeps its test's key beside the seeds, so the failure stays claimable. The
// second list holds the keys, of the first, of a test a go test deadline
// ended, so the issue can say which failures hung.
func nightlyFailureNames(log goTestLog, replays []seedReplay) ([]string, []string, []seedReplay) {
	keys := []string{}
	hung := []string{}
	seeds := []seedReplay{}
	seen := map[string]bool{}
	add := func(key string, timedOut bool) {
		keys = append(keys, key)
		if timedOut {
			hung = append(hung, key)
		}
	}
	for _, failure := range log.failedTopLevelTestsByPackage() {
		failing, complete := failingSeedsOf(failure, log.failures, replays)
		for _, seed := range failing {
			if key := seed.key(); !seen[key] {
				seen[key] = true
				add(key, failure.timedOut)
				seeds = append(seeds, seed)
			}
		}
		if len(failing) == 0 || !complete {
			add(nightlyFailedTestKey(failure), failure.timedOut)
		}
	}

	return keys, hung, seeds
}
