package devtool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func resetE2EArtifacts(logDir string) error {
	if logDir == "" {
		return nil
	}

	for _, name := range []string{
		e2eTimingEventsFileName,
		e2eTimingSummaryFileName,
		e2eQuirkEventsFileName,
		e2eQuirkSummaryFileName,
	} {
		path := filepath.Join(logDir, name)
		if err := remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}

	return nil
}

func readE2EQuirkEventCount(logDir string) (int, error) {
	if logDir == "" {
		return 0, nil
	}

	summaryPath := filepath.Join(logDir, e2eQuirkSummaryFileName)
	data, err := readFile(summaryPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}

		return 0, fmt.Errorf("read quirk summary %s: %w", summaryPath, err)
	}

	var summary struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(data, &summary); err != nil {
		return 0, fmt.Errorf("decode quirk summary %s: %w", summaryPath, err)
	}

	return len(summary.Events), nil
}

// fullE2ECompileStepName names the step that compiles the full live suite and
// vets the tagged source sets.
const fullE2ECompileStepName verifyStepName = "e2e-full-compile"

// runE2EFullCompileCheck compiles the full-tagged E2E package without running
// it. The live suite owns a TestMain, so `go test -run=^$` would still execute
// side effects instead of acting as a pure compile guard.
func runE2EFullCompileCheck(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	stdout, stderr io.Writer,
) (runErr error) {
	artifactFile, err := os.CreateTemp(
		os.TempDir(),
		strings.TrimSuffix(fullE2ECompileArtifactName, ".test")+"-*.test",
	)
	if err != nil {
		return fmt.Errorf("create full e2e compile artifact: %w", err)
	}
	artifactPath := artifactFile.Name()
	if err := artifactFile.Close(); err != nil {
		if removeErr := remove(artifactPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return fmt.Errorf("close full e2e compile artifact: %w; cleanup error: %s", err, removeErr.Error())
		}
		return fmt.Errorf("close full e2e compile artifact: %w", err)
	}
	if err := remove(artifactPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove reserved full e2e compile artifact: %w", err)
	}
	defer func() {
		if err := remove(artifactPath); err != nil && !errors.Is(err, os.ErrNotExist) && runErr == nil {
			runErr = fmt.Errorf("remove full e2e compile artifact: %w", err)
		}
	}()

	if err := writeStatus(stdout, "==> go test -c -race -tags='e2e e2e_full' ./e2e\n"); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	if err := runner.Run(
		ctx,
		repoRoot,
		env,
		stdout,
		stderr,
		"go",
		"test",
		"-c",
		"-race",
		"-tags=e2e e2e_full",
		"-o",
		artifactPath,
		"./e2e",
	); err != nil {
		return fmt.Errorf("full e2e compile: %w", err)
	}

	return runTaggedVet(ctx, runner, repoRoot, env, stdout, stderr)
}

// taggedVetTargetCount is the number of build-tagged source sets vetted. It is
// a constant so callers can size against it without the array-length pitfall
// where len(f()) never calls f.
const taggedVetTargetCount = 3

// taggedVetTargets are the build-tagged source sets that a plain `go vet ./...`
// never sees. Compiling them proves they build; it does not run the analyzers,
// so vet findings in live-test code could only surface on a live run -- the
// slowest and least available lane there is. The sync tree under the race tag
// is one such set: its race-only files build only under -race, which no PR
// lane runs, so a race-only build break otherwise surfaced after the merge.
func taggedVetTargets() [taggedVetTargetCount][2]string {
	return [taggedVetTargetCount][2]string{
		{"-tags=e2e e2e_full", "./e2e"},
		{"-tags=" + integrationBuildTag, "./internal/graph"},
		{"-tags=race", "./internal/sync/..."},
	}
}

// taggedVetStepName names the quick profile's vet of the tagged source sets.
const taggedVetStepName verifyStepName = "tagged-vet"

func runTaggedVet(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	stdout, stderr io.Writer,
) error {
	for _, target := range taggedVetTargets() {
		tag, pkg := target[0], target[1]
		if err := writeStatus(stdout, "==> go vet "+tag+" "+pkg+"\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		if err := runner.Run(ctx, repoRoot, env, stdout, stderr, "go", "vet", tag, pkg); err != nil {
			return fmt.Errorf("vet %s %s: %w", tag, pkg, err)
		}
	}

	return nil
}

// errE2EPreflight marks a live-lane preflight failure: the account or the
// fixtures are unusable, so nothing after the preflight can verify anything.
var errE2EPreflight = errors.New("e2e preflight failed")

// authPreflightSkippedNotice is the one line printed when the auth preflight
// skipped: Microsoft reported a read-only window, and the lane is untestable.
// It names no drive, because the subtest names do.
const authPreflightSkippedNotice = "verify: auth preflight skipped: Microsoft reported a read-only window " +
	"(LI-20260823-01), so the live lane is untestable in this run"

// fixturePreflightSkippedNotice is the one line printed when a fixture
// preflight skipped: the run has one test account, and only another account
// can share an item with it.
const fixturePreflightSkippedNotice = "verify: fixture preflight skipped: the run has one test account, so " +
	"no test of two accounts, or of anything shared, runs"

// goTestSkipPrefix starts go test's line for a skipped test.
const goTestSkipPrefix = "--- SKIP: "

// The live suite's directory under the repository root, and the build tags of
// its two tiers. A file's build line is its tier: `e2e` is the lane of every
// pull request, `e2e && e2e_full` adds the nightly's tests to it.
const (
	e2eDirName       = "e2e"
	fastE2EBuildTags = "e2e"
	fullE2EBuildTags = "e2e e2e_full"
)

// The live lanes' steps, in the order they run: the preflights, then the one
// suite of the lane.
const (
	authPreflightStepName        verifyStepName = "auth-preflight"
	fastFixturePreflightStepName verifyStepName = "fast-fixture-preflight"
	fullFixturePreflightStepName verifyStepName = "full-fixture-preflight"
	fastE2EStepName              verifyStepName = "fast-e2e"
	fullE2EStepName              verifyStepName = "full-e2e"
)

// e2ePreflight is one step ahead of a live suite: one test that shows whether
// the account or the fixtures can be used at all.
type e2ePreflight struct {
	stepName verifyStepName
	args     []string
	env      []string
	// skippedNotice is the one line printed when the test skipped.
	skippedNotice string
}

// e2ePreflights are the preflights of a lane. The first scrubs the test drives
// of what earlier runs left, so everything after it skips the scrub.
func e2ePreflights(full bool) []e2ePreflight {
	preflights := []e2ePreflight{{
		stepName:      authPreflightStepName,
		args:          e2ePreflightArgs(fastE2EBuildTags, authPreflightTestName),
		env:           []string{e2eRunAuthPreflightEnvVar + "=1"},
		skippedNotice: authPreflightSkippedNotice,
	}, {
		stepName:      fastFixturePreflightStepName,
		args:          e2ePreflightArgs(fastE2EBuildTags, fastE2EFixturePreflight),
		env:           []string{e2eRunFastFixturePreflightEnvVar + "=1", e2eSkipSuiteScrubEnvVar + "=1"},
		skippedNotice: fixturePreflightSkippedNotice,
	}}
	if full {
		preflights = append(preflights, e2ePreflight{
			stepName:      fullFixturePreflightStepName,
			args:          e2ePreflightArgs(fullE2EBuildTags, fullE2EFixturePreflight),
			env:           []string{e2eSkipSuiteScrubEnvVar + "=1"},
			skippedNotice: fixturePreflightSkippedNotice,
		})
	}

	return preflights
}

func e2ePreflightArgs(tags, test string) []string {
	return []string{
		"test", "-tags=" + tags, "-run=^" + test + "$", "-count=1", "-v",
		"-timeout=" + e2ePreflightTimeout, "./e2e/...",
	}
}

func fastE2EArgs() []string {
	return []string{
		"test", "-tags=" + fastE2EBuildTags, "-v",
		"-parallel", strconv.Itoa(e2eParallel), "-timeout=" + fastE2EPackageTimeout, "./e2e/...",
	}
}

// fullE2EArgs runs both tiers as one suite. go test runs the tests one after
// another and then, beside each other, those that call t.Parallel(), so each
// test says itself whether it may share the account. The full fixture
// preflight has run already.
func fullE2EArgs() []string {
	return []string{
		"test", "-tags=" + fullE2EBuildTags, "-race", "-v", "-skip=^" + fullE2EFixturePreflight + "$",
		"-parallel", strconv.Itoa(e2eParallel), "-timeout=" + fullE2EPackageTimeout, "./e2e/...",
	}
}

// liveLogDir is where the live suite writes its own logs and events
// (--e2e-log-dir).
func liveLogDir(opts *VerifyOptions) string {
	return cmp.Or(opts.E2ELogDir, filepath.Join(os.TempDir(), "e2e-debug-logs"))
}

// liveSteps are a live lane: its preflights, then its suite, all writing
// their logs to logDir. A preflight that fails stops the lane, because the
// account or the fixtures are unusable.
func liveSteps(full bool, logDir string) []verifyStep {
	logEnv := "E2E_LOG_DIR=" + logDir
	suiteName, suiteArgs := fastE2EStepName, fastE2EArgs()
	if full {
		suiteName, suiteArgs = fullE2EStepName, fullE2EArgs()
	}

	var steps []verifyStep
	for _, preflight := range e2ePreflights(full) {
		steps = append(steps, preflight.step(logEnv))
	}

	return append(steps, plainStep(suiteName, func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
	) error {
		if err := writeStatus(stdout, "==> "+string(suiteName)+"\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}
		suiteEnv := slices.Concat(env, []string{logEnv, e2eSkipSuiteScrubEnvVar + "=1"})
		_, err := runGoTestMatching(ctx, runner, repoRoot, suiteEnv, stdout, stderr, string(suiteName), suiteArgs...)

		return err
	}))
}

// step runs the preflight; its failure wraps errE2EPreflight.
func (p e2ePreflight) step(logEnv string) verifyStep {
	return verifyStep{name: p.stepName, run: func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
	) (stepOutcome, error) {
		if err := writeStatus(stdout, "==> "+string(p.stepName)+"\n"); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		output, err := runGoTestMatching(ctx, runner, repoRoot, slices.Concat(env, []string{logEnv}, p.env), stdout, stderr,
			string(p.stepName), p.args...)
		if err != nil {
			return stepOutcome{}, fmt.Errorf("%w: %w", errE2EPreflight, err)
		}
		if !preflightSkipped(output) {
			return stepOutcome{}, nil
		}
		if err := writeStatus(stdout, p.skippedNotice+"\n"); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		return stepOutcome{skipped: true}, nil
	}}
}

// preflightSkipped reports whether go test output of a preflight, which runs
// one test, shows that test or one of its subtests skipped.
func preflightSkipped(output string) bool {
	for line := range strings.Lines(output) {
		text, _, _ := decodeGoTestLogLine(line)
		if strings.HasPrefix(strings.TrimSpace(text), goTestSkipPrefix) {
			return true
		}
	}

	return false
}
