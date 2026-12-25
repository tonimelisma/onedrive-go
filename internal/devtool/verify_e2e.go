package devtool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The full live suite's buckets, each a step of the e2e-full profile. Which
// tests a bucket runs is what discovery places in it (fullE2EFamilyBuckets).
const (
	fullE2EParallelMiscBucketName      verifyStepName = "full-parallel-misc"
	fullE2ESerialSyncBucketName        verifyStepName = "full-serial-sync"
	fullE2ESerialWatchSharedBucketName verifyStepName = "full-serial-watch-shared"
)

// fullE2EDiscoveryStepName names the e2e-full step that discovers the full
// tier and places its tests in their buckets, before the profile's first
// live call.
const fullE2EDiscoveryStepName verifyStepName = "e2e-full-discovery"

// runFullE2EDiscovery runs the discovery step and returns the buckets every
// later step of the e2e-full profile uses, the records of buckets that do not
// run included. When it fails nothing live has started: the buckets are
// recorded as not run, with no tests, and its error is returned.
func runFullE2EDiscovery(collector *verifySummaryCollector, repoRoot string, stdout io.Writer) ([]fullE2EBucketSpec, error) {
	var buckets []fullE2EBucketSpec
	err := collector.runStep(fullE2EDiscoveryStepName, func() error {
		if err := writeStatus(stdout, "==> discover the full e2e tier's buckets\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		var discoverErr error
		buckets, discoverErr = discoverFullE2EBuckets(repoRoot)

		return discoverErr
	})
	if err != nil {
		collector.recordBucketsNotRun(fullE2EBucketShapes(), "full e2e discovery failed")
		return nil, err
	}

	return buckets, nil
}

// fullE2EBucketCommandArgs is the go test command of one bucket. Its -run
// pattern names each of the bucket's tests exactly, never a prefix: the fast
// tier's tests compile into the full binary too, and a prefix such as
// TestE2E_Sync_ would run TestE2E_Sync_UploadOnly a second time.
func fullE2EBucketCommandArgs(bucket fullE2EBucketSpec) []string {
	return []string{
		"test",
		"-tags=e2e e2e_full",
		"-race",
		"-v",
		"-run=" + fullE2EBucketRunPattern(bucket.TestNames),
		"-parallel",
		strconv.Itoa(bucket.Parallel),
		"-timeout=" + bucket.Timeout,
		"./e2e/...",
	}
}

func fullE2EBucketRunPattern(testNames []string) string {
	return "^(" + strings.Join(testNames, "|") + ")$"
}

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

func authE2EPreflightArgs() []string {
	return []string{
		"test", "-tags=e2e", "-run=" + authE2EPreflightPattern, "-count=1", "-v",
		"-timeout=" + e2ePreflightTimeout, "./e2e/...",
	}
}

func fastE2EPreflightArgs() []string {
	return []string{
		"test", "-tags=e2e", "-run=" + fastE2EPreflightPattern, "-count=1", "-v",
		"-timeout=" + e2ePreflightTimeout, "./e2e/...",
	}
}

func fullE2EPreflightArgs() []string {
	return []string{
		"test", "-tags=e2e e2e_full", "-run=" + fullE2EPreflightPattern, "-count=1", "-v",
		"-timeout=" + e2ePreflightTimeout, "./e2e/...",
	}
}

// The fast live lane's steps, in the order they run.
const (
	authPreflightStepName        verifyStepName = "auth-preflight"
	fastFixturePreflightStepName verifyStepName = "fast-fixture-preflight"
	fastE2EStepName              verifyStepName = "fast-e2e"
)

func runE2E(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	authEnv := append([]string{}, env...)
	authEnv = append(authEnv, e2eRunAuthPreflightEnvVar+"=1")
	if err := runE2EPreflightAuth(
		ctx,
		runner,
		repoRoot,
		authEnv,
		collector,
		stdout,
		stderr,
	); err != nil {
		return err
	}

	fastFixtureEnv := append([]string{}, env...)
	fastFixtureEnv = append(
		fastFixtureEnv,
		e2eRunFastFixturePreflightEnvVar+"=1",
		e2eSkipSuiteScrubEnvVar+"=1",
	)
	if err := runE2EPreflightFast(ctx, runner, repoRoot, fastFixtureEnv, collector, stdout, stderr); err != nil {
		return err
	}

	fastSuiteEnv := append([]string{}, env...)
	fastSuiteEnv = append(fastSuiteEnv, e2eSkipSuiteScrubEnvVar+"=1")

	return runFastE2ESuite(ctx, runner, repoRoot, fastSuiteEnv, collector, stdout, stderr)
}

func runFastE2ESuite(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	return collector.runStep(fastE2EStepName, func() error {
		if err := writeStatus(stdout, "==> go test -tags=e2e\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		_, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "fast e2e", fastE2EArgs()...)

		return err
	})
}

// runE2EPreflightAuth runs the auth preflight.
func runE2EPreflightAuth(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	return collector.runStepWithOutcome(authPreflightStepName, func() (stepOutcome, error) {
		if err := writeStatus(stdout, "==> go test -tags=e2e auth preflight\n"); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		output, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "fast e2e auth preflight", authE2EPreflightArgs()...)
		if err != nil {
			return stepOutcome{}, fmt.Errorf("%w: %w", errE2EPreflight, err)
		}
		if !preflightSkipped(output) {
			return stepOutcome{}, nil
		}

		if err := writeStatus(stdout, authPreflightSkippedNotice+"\n"); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		return stepOutcome{skipped: true}, nil
	})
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

func runE2EPreflightFast(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	return runE2EPreflight(ctx, runner, repoRoot, env, collector, stdout, stderr, e2ePreflightSpec{
		stepName:    fastFixturePreflightStepName,
		status:      "==> go test -tags=e2e fixture preflight\n",
		description: "fast e2e fixture preflight",
		args:        fastE2EPreflightArgs(),
	})
}

// e2ePreflightSpec is one fixture preflight step.
type e2ePreflightSpec struct {
	stepName    verifyStepName
	status      string
	description string
	args        []string
}

// runE2EPreflight runs one fixture preflight; its failure wraps
// errE2EPreflight, which stops the live lane.
func runE2EPreflight(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
	spec e2ePreflightSpec,
) error {
	return collector.runStepWithOutcome(spec.stepName, func() (stepOutcome, error) {
		if err := writeStatus(stdout, spec.status); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		output, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, spec.description, spec.args...)
		if err != nil {
			return stepOutcome{}, fmt.Errorf("%w: %w", errE2EPreflight, err)
		}
		if !preflightSkipped(output) {
			return stepOutcome{}, nil
		}
		if err := writeStatus(stdout, fixturePreflightSkippedNotice+"\n"); err != nil {
			return stepOutcome{}, fmt.Errorf("write status: %w", err)
		}

		return stepOutcome{skipped: true}, nil
	})
}

// runE2EFull runs the full fixture preflight, then every one of the buckets
// discovery built (runFullE2EDiscovery).
func runE2EFull(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	buckets []fullE2EBucketSpec,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	if err := runE2EPreflightFull(ctx, runner, repoRoot, env, collector, stdout, stderr); err != nil {
		collector.recordBucketsNotRun(buckets, "full fixture preflight failed")
		return err
	}

	bucketEnv := append([]string{}, env...)
	bucketEnv = append(bucketEnv, e2eSkipSuiteScrubEnvVar+"=1")

	// Every bucket runs whatever an earlier one returned: a failure in one
	// says nothing about the others, and stopping would hide their state for
	// the night (CLAUDE.md: collect, report, continue).
	var bucketErrs []error
	notRun := 0
	for _, bucket := range buckets {
		if ctx.Err() != nil {
			collector.recordBucketsNotRun([]fullE2EBucketSpec{bucket}, "run canceled")
			notRun++
			continue
		}

		if err := collector.runBucket(bucket, func() error {
			return runFullE2EBucket(ctx, runner, repoRoot, bucketEnv, bucket, stdout, stderr)
		}); err != nil {
			bucketErrs = append(bucketErrs, fmt.Errorf("bucket %s: %w", bucket.Name, err))
		}
	}
	if notRun > 0 {
		bucketErrs = append(bucketErrs, fmt.Errorf("full e2e: %d buckets not run: %w", notRun, ctx.Err()))
	}

	return errors.Join(bucketErrs...)
}

func fastE2EArgs() []string {
	return []string{
		"test",
		"-tags=e2e",
		"-v",
		"-parallel",
		strconv.Itoa(fastE2EParallel),
		"-timeout=" + fastE2EPackageTimeout,
		"./e2e/...",
	}
}

func runFullE2EBucket(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	bucket fullE2EBucketSpec,
	stdout, stderr io.Writer,
) error {
	if err := writeStatus(stdout, fmt.Sprintf("==> go test -tags='e2e e2e_full' %s\n", bucket.Name)); err != nil {
		return fmt.Errorf("write status: %w", err)
	}

	_, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "full e2e", fullE2EBucketCommandArgs(bucket)...)

	return err
}

// fullFixturePreflightStepName names the full live suite's fixture preflight.
const fullFixturePreflightStepName verifyStepName = "full-fixture-preflight"

func runE2EPreflightFull(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
) error {
	return runE2EPreflight(ctx, runner, repoRoot, env, collector, stdout, stderr, e2ePreflightSpec{
		stepName:    fullFixturePreflightStepName,
		status:      "==> go test -tags='e2e e2e_full' fixture preflight\n",
		description: "full e2e fixture preflight",
		args:        fullE2EPreflightArgs(),
	})
}
