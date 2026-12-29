package devtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
)

type VerifyProfile string

const (
	defaultCoveragePattern           = "onedrive-go-cover.*"
	fullE2ECompileArtifactName       = "onedrive-go-e2e-full.test"
	authPreflightTestName            = "TestE2E_AuthPreflight_Fast"
	fastE2EFixturePreflight          = "TestE2E_FixturePreflight_Fast"
	fullE2EFixturePreflight          = "TestE2E_FixturePreflight_Full"
	stressSlowTestLimit              = 5
	e2eSkipSuiteScrubEnvVar          = "ONEDRIVE_E2E_SKIP_SUITE_SCRUB"
	e2eRunAuthPreflightEnvVar        = "ONEDRIVE_E2E_RUN_AUTH_PREFLIGHT"
	e2eRunFastFixturePreflightEnvVar = "ONEDRIVE_E2E_RUN_FAST_FIXTURE_PREFLIGHT"
	e2eTimingEventsFileName          = "timing-events.jsonl"
	e2eTimingSummaryFileName         = "timing-summary.json"
	e2eQuirkEventsFileName           = "quirk-events.jsonl"
	e2eQuirkSummaryFileName          = "quirk-summary.json"

	// e2eParallel is how many live tests that call t.Parallel() share the
	// account.
	e2eParallel = 5

	verifySummaryStatusPass = "pass"
	verifySummaryStatusFail = "fail"
	// verifySummaryStatusNotRun is a step the profile did not start
	// because an earlier failure or a cancellation made it pointless.
	verifySummaryStatusNotRun = "not-run"
	// verifySummaryStatusSkipped is a step that ran and whose tests skipped,
	// so it verified nothing.
	verifySummaryStatusSkipped = "skipped"

	VerifyPublic      VerifyProfile = "public"
	VerifyPR          VerifyProfile = "pr"
	VerifyQuick       VerifyProfile = "quick"
	VerifyLint        VerifyProfile = "lint"
	VerifyE2E         VerifyProfile = "e2e"
	VerifyE2EFull     VerifyProfile = "e2e-full"
	VerifyIntegration VerifyProfile = "integration"
	VerifyStress      VerifyProfile = "stress"
	VerifyRace        VerifyProfile = "race"
	VerifySeeds       VerifyProfile = "seeds"
	VerifyFailedTest  VerifyProfile = "failed-test"
)

// Go test deadlines of the live profiles; the race and seeds profiles keep
// theirs beside their steps (verify_race.go, verify_seeds.go), the stress
// lane's repeated step derives its own from a budget for one pass
// (stressRepeatedCommand), its race runs of the sync tree take the race
// profile's once per run (stressSyncRaceTimeout), and the unit tiers', the
// race profile's and the linter's scale with the cores (deadlineForCores).
// Every go test a profile starts names its own, and the deadlines one CI
// job's profile can start sum with the job's setup to no more than that job's
// timeout-minutes
// (TestCIJobTimeoutsCoverEveryGoTestDeadline). A hung test then ends at go
// test's deadline, with a goroutine dump that names it and a verify summary,
// not at the job's, which leaves neither.
const (
	// e2ePreflightTimeout bounds each preflight. The auth preflight's own
	// budget is 90 seconds per endpoint per drive.
	e2ePreflightTimeout   = "10m"
	fastE2EPackageTimeout = "10m"
	// The full suite took about 36 minutes in December 2026; its deadline sits
	// well above, so a slow night passes and a hang fails at its own deadline.
	fullE2EPackageTimeout = "105m"
	// integrationTimeout bounds the integration tier, whose runs take about
	// two minutes.
	integrationTimeout = "5m"
)

type VerifyOptions struct {
	RepoRoot string
	// Profile is the profile to run. Empty means the caller named none: a plain
	// run and the DoD pre-pr stage then use `pr`, the local check before a
	// push: format, lint and the repository rules, then the tests of the
	// packages the change touches.
	Profile           VerifyProfile
	CoverageThreshold float64
	CoverageFile      string
	Shard             string
	// LintPass names the one lint pass to run (--lint-pass), a matrix leg of
	// the CI lint job; empty runs every pass.
	LintPass string
	// UnitTimeout is go test's per-package deadline in the full race tier.
	// Zero derives it from Cores.
	UnitTimeout time.Duration
	// ShortUnitTimeout is go test's per-package deadline in the short unit
	// tier. Zero derives it from Cores.
	ShortUnitTimeout time.Duration
	// RaceTimeout is go test's deadline in the race profile. Zero derives it
	// from Cores.
	RaceTimeout time.Duration
	// Cores is the core count the go test deadlines that scale with the cores
	// are derived for: the unit tiers', the race profile's and the stress
	// lane's race runs of the sync tree. Zero or less is the cores this
	// process may use; a test sets it to derive a CI runner's go test
	// deadlines on any host.
	Cores           int
	E2ELogDir       string
	SummaryJSONPath string
	// VerifyLogDir is where a failed step keeps its full output
	// (--verify-log-dir). Empty is .verify-logs under RepoRoot.
	VerifyLogDir       string
	DOD                bool
	DODStage           DODStage
	DODPR              int
	DODRecentMerged    int
	DODCommentManifest string
	DODBranch          string
	// DODCITimeout ends one DoD CI wait. Zero is DefaultDODCITimeout.
	DODCITimeout  time.Duration
	FailedTestLog string
	// CheckFormat makes the format step list the files the formatters would
	// change and fail when there are any, instead of rewriting them.
	CheckFormat bool
	// SeedStart is the seeds profile's first seed (`--seed-start`). Zero
	// derives it from the UTC date of Now.
	SeedStart uint64
	// Now is the clock of the seeds profile's date; nil is the real clock.
	Now func() time.Time
	// AsUser names the user the go test steps run as when verify runs as
	// root on Linux (`--as-user`). Empty runs them as DefaultTestUser when
	// that user exists, else as root, after one warning.
	AsUser string
	Stdout io.Writer
	Stderr io.Writer

	// testUserHost stands in for the host's user database, tools and
	// effective uid in tests; nil reads the real host.
	testUserHost *testUserHost
}

type VerifySummary struct {
	Profile         string              `json:"profile"`
	Status          string              `json:"status"`
	TotalDurationMS int64               `json:"total_duration_ms"`
	Steps           []VerifyStepSummary `json:"steps"`
	QuirkEventCount int                 `json:"quirk_event_count"`
}

type VerifyStepSummary struct {
	Name       string                  `json:"name"`
	Status     string                  `json:"status"`
	DurationMS int64                   `json:"duration_ms"`
	Error      string                  `json:"error,omitempty"`
	SlowTests  []StressSlowTestSummary `json:"slow_tests,omitempty"`
	// FailedTests names the top-level tests of a failed step.
	FailedTests []string `json:"failed_tests,omitempty"`
	// LogPath is the file that kept the full output of a failed step.
	LogPath string `json:"log_path,omitempty"`
}

type StressSlowTestSummary struct {
	Package        string `json:"package,omitempty"`
	Test           string `json:"test"`
	Runs           int    `json:"runs"`
	TotalElapsedMS int64  `json:"total_elapsed_ms"`
	MaxElapsedMS   int64  `json:"max_elapsed_ms"`
}

type verifySummaryCollector struct {
	summary VerifySummary
	stdout  io.Writer
	// stderr takes the failure record of every step that fails.
	stderr          io.Writer
	summaryJSONPath string
	e2eLogDir       string
	startedAt       time.Time
	// stepLogs keeps the output of every step.
	stepLogs *stepLogs
}

func RunVerify(ctx context.Context, runner commandRunner, opts *VerifyOptions) (runErr error) {
	host := defaultTestUserHost()
	if opts.testUserHost != nil {
		host = *opts.testUserHost
	}
	_, stderr := resolveVerifyWriters(opts)
	runner, err := withTestUser(runner, opts.AsUser, host, stderr)
	if err != nil {
		return fmt.Errorf("choose test user: %w", err)
	}

	if opts.DOD {
		if err := runVerifyDOD(ctx, runner, opts); err != nil {
			return fmt.Errorf("run dod verify: %w", err)
		}

		return nil
	}

	return runVerifyProfile(ctx, runner, opts)
}

func runVerifyProfile(ctx context.Context, runner commandRunner, opts *VerifyOptions) error {
	return runVerifyProfileWithEnv(ctx, runner, opts, os.Environ())
}

// runVerifyProfileWithEnv runs one verify profile with baseEnv as the
// environment of every command it starts, plus the Go toolchain go.mod pins
// when baseEnv does not choose one itself.
func runVerifyProfileWithEnv(
	ctx context.Context, runner commandRunner, opts *VerifyOptions, baseEnv []string,
) (runErr error) {
	profile := opts.Profile
	if profile == "" {
		profile = VerifyPR
	}

	shard, err := parseVerifyShard(opts.Shard)
	if err != nil {
		return err
	}
	lintPasses, err := resolveLintPasses(opts.LintPass)
	if err != nil {
		return err
	}
	coverage := &coverageGate{}
	plan, err := resolveVerifyPlan(profile, &verifyStepInputs{
		opts: opts, shard: shard, lintPasses: lintPasses, coverage: coverage,
	})
	if err != nil {
		return err
	}
	if flagErr := plan.checkFlags(opts); flagErr != nil {
		return flagErr
	}
	toolchain, err := pinnedGoToolchain(opts.RepoRoot)
	if err != nil {
		return err
	}

	stdout, stderr := resolveVerifyWriters(opts)
	effectiveE2ELogDir := opts.E2ELogDir
	if plan.has(authPreflightStepName) {
		effectiveE2ELogDir = liveLogDir(opts)
	}
	collector := newVerifySummaryCollector(profile, stdout, stderr, opts.SummaryJSONPath, effectiveE2ELogDir)
	stdout, stderr = collector.keepStepLogs(
		newStepLogs(resolveVerifyLogDir(opts.VerifyLogDir, opts.RepoRoot), profile, shard), stdout, stderr,
	)
	defer func() {
		runErr = errors.Join(runErr, collector.finalize(runErr))
	}()
	if plan.has(coverageStepName) {
		cleanup, err := coverage.prepare(opts)
		if err != nil {
			return err
		}
		defer func() {
			runErr = errors.Join(runErr, cleanup())
		}()
	}
	if err := resetE2EArtifacts(effectiveE2ELogDir); err != nil {
		return err
	}

	return plan.run(ctx, runner, opts.RepoRoot, withPinnedToolchain(baseEnv, toolchain), collector, stdout, stderr)
}

// verifyPlan is what a profile runs: its steps, in order.
type verifyPlan struct {
	steps []verifyStep
	// runsEveryStep runs each step whatever an earlier one returned, so that
	// one failure hides no other. Else the first failure ends the profile.
	runsEveryStep bool
}

// verifyStepInputs are what the steps of a profile are made from, beside the
// repository: the flags, parsed, and the coverage gate's file and number,
// which are there once the steps run.
type verifyStepInputs struct {
	opts       *VerifyOptions
	shard      verifyShard
	lintPasses []lintPass
	coverage   *coverageGate
}

// resolveVerifyPlan is the one table of the profiles.
//
//   - public: the full tier, on both platforms every night. It runs every
//     step: a lint or rule failure says nothing about the tests, and on the
//     nightly, the one run of this tier, stopping there would hide the tests'
//     state for a day.
//   - pr: the local check before a push, and what the DoD pre-pr stage runs
//     by default: golangci-lint over the packages changed against origin/main
//     and their direct importers (lintChangedPackages), format, the repository
//     rules, then the short tests of the changed packages alone
//     (changedTestPackages). No build, vet or other package's tests: the full
//     suite runs once, in CI, never as a local pre-push gate.
//   - quick: CI's test shards: format, the repository rules, the host and
//     cross-platform builds, the tagged vets, then the short unit tier. No
//     lint (its own CI job), no race detector, no coverage, no live test.
//   - lint: the lint steps alone, so CI runs them beside the test shards
//     instead of in front of them.
//   - e2e, e2e-full: a live lane, the pull request's or the nightly's, which
//     holds the pull request's tests too.
//   - stress: every step, since a flake in fifty runs says nothing about the
//     rest of the tree, and the nightly is the only run of this lane.
//   - race: the sync tree alone, which CI runs on every push to main.
//   - integration, seeds, failed-test: one step each.
func resolveVerifyPlan(profile VerifyProfile, in *verifyStepInputs) (verifyPlan, error) {
	cores := verifyCores(in.opts)
	format := formatStep(in.opts.CheckFormat)
	build := plainStep(buildStepName, runBuild)

	switch profile {
	case VerifyPublic:
		return verifyPlan{runsEveryStep: true, steps: slices.Concat(
			[]verifyStep{format}, lintSteps(in.lintPasses, lintWholeModule), repoRuleSteps(),
			[]verifyStep{
				build,
				unitTestsStep(in.coverage, resolveUnitTestTimeout(in.opts.UnitTimeout, cores)),
				coverageStep(in.coverage),
				plainStep(fullE2ECompileStepName, runE2EFullCompileCheck),
			},
		)}, nil
	case VerifyPR:
		return verifyPlan{steps: slices.Concat(
			lintSteps(in.lintPasses, lintChangedPackages), []verifyStep{format}, repoRuleSteps(),
			[]verifyStep{changedUnitTestsStep(resolveShortUnitTestTimeout(in.opts.ShortUnitTimeout, cores))},
		)}, nil
	case VerifyQuick:
		return verifyPlan{steps: slices.Concat(
			[]verifyStep{format}, repoRuleSteps(),
			[]verifyStep{
				build,
				plainStep(taggedVetStepName, runTaggedVet),
				shortUnitTestsStep(in.shard, resolveShortUnitTestTimeout(in.opts.ShortUnitTimeout, cores)),
			},
		)}, nil
	case VerifyLint:
		return verifyPlan{steps: lintSteps(in.lintPasses, lintWholeModule)}, nil
	case VerifyE2E, VerifyE2EFull:
		return verifyPlan{steps: liveSteps(profile == VerifyE2EFull, liveLogDir(in.opts))}, nil
	case VerifyIntegration:
		return verifyPlan{steps: []verifyStep{plainStep(integrationStepName, runIntegration)}}, nil
	case VerifyStress:
		return verifyPlan{runsEveryStep: true, steps: stressSteps(cores)}, nil
	case VerifyRace:
		return verifyPlan{steps: []verifyStep{raceStep(resolveRaceSyncTimeout(in.opts.RaceTimeout, cores))}}, nil
	case VerifySeeds:
		return verifyPlan{steps: []verifyStep{seedsStep(in.opts)}}, nil
	case VerifyFailedTest:
		return verifyPlan{steps: []verifyStep{failedTestStep(in.opts.FailedTestLog)}}, nil
	default:
		return verifyPlan{}, fmt.Errorf("usage: devtool verify [%s]", VerifyProfileUsage)
	}
}

// isVerifyProfile reports whether name is a profile of the table.
func isVerifyProfile(name string) bool {
	return slices.Contains(strings.Split(VerifyProfileUsage, "|"), name)
}

func (p verifyPlan) has(name verifyStepName) bool {
	return slices.ContainsFunc(p.steps, func(step verifyStep) bool { return step.name == name })
}

// checkFlags refuses a flag that no step of the plan reads.
func (p verifyPlan) checkFlags(opts *VerifyOptions) error {
	for _, flag := range []struct {
		given   bool
		step    verifyStepName
		message string
	}{
		{opts.Shard != "", shortUnitTestsStepName, "--shard applies to the quick profile only"},
		{opts.LintPass != "", lintStepName, "--lint-pass applies to the profiles that lint: public, pr and lint"},
		{opts.SeedStart != 0, seedsStepName, "--seed-start applies to the seeds profile only"},
		{opts.CheckFormat, formatStepName, "--check-format applies to the profiles with a format step: public, pr and quick"},
	} {
		if flag.given && !p.has(flag.step) {
			return errors.New(flag.message)
		}
	}

	return nil
}

// run runs the plan's steps in order and joins their failures. A step it
// does not start, after a failure or a cancellation, is recorded as not run,
// with the reason.
func (p verifyPlan) run(
	ctx context.Context, runner commandRunner, repoRoot string, env []string,
	collector *verifySummaryCollector, stdout, stderr io.Writer,
) error {
	var stepErrs []error
	var failed []verifyStepName
	for _, step := range p.steps {
		switch {
		case ctx.Err() != nil:
			collector.recordStepNotRun(step.name, "run canceled")
			continue
		case len(failed) > 0 && !p.runsEveryStep:
			collector.recordStepNotRun(step.name, string(failed[0])+" failed")
			continue
		case slices.Contains(failed, step.needs):
			collector.recordStepNotRun(step.name, string(step.needs)+" failed")
			continue
		}
		if err := collector.runStep(step.name, func() (stepOutcome, error) {
			return step.run(ctx, runner, repoRoot, env, stdout, stderr)
		}); err != nil {
			failed = append(failed, step.name)
			stepErrs = append(stepErrs, err)
		}
	}
	if err := ctx.Err(); err != nil {
		stepErrs = append(stepErrs, fmt.Errorf("verify steps: %w", err))
	}

	return errors.Join(stepErrs...)
}

func resolveVerifyWriters(opts *VerifyOptions) (io.Writer, io.Writer) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}

	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	return stdout, stderr
}

// formatterCommand is one formatter the format step runs over the tree.
type formatterCommand struct {
	name string
	// args come before the mode flag (-w rewrites, -l lists) and the tree.
	args []string
}

func formatterCommands() []formatterCommand {
	return []formatterCommand{
		{name: "gofumpt"},
		{name: "goimports", args: []string{"-local", repoModulePath}},
	}
}

func (f formatterCommand) argsWithMode(mode string) []string {
	return append(append([]string{}, f.args...), mode, ".")
}

// formatStepName names the format step.
const formatStepName verifyStepName = "format"

// formatStep is the format step: rewrite the tree, or, with --check-format,
// only check it.
func formatStep(checkOnly bool) verifyStep {
	if checkOnly {
		return plainStep(formatStepName, checkFormat)
	}

	return plainStep(formatStepName, runFormat)
}

func runFormat(ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer) error {
	for _, formatter := range formatterCommands() {
		if err := writeStatus(stdout, "==> "+formatter.name+"\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}
		if err := runner.Run(ctx, repoRoot, env, stdout, stderr, formatter.name, formatter.argsWithMode("-w")...); err != nil {
			return fmt.Errorf("format %s: %w", formatter.name, err)
		}
	}

	return nil
}

// checkFormat lists the files each formatter would change, changes none, and
// fails when there are any. A step that rewrites the checkout and returns nil
// can never fail, so CI passes --check-format.
func checkFormat(ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer) error {
	var unformatted []string
	for _, formatter := range formatterCommands() {
		if err := writeStatus(stdout, "==> "+formatter.name+" -l\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		var listed bytes.Buffer
		err := runner.Run(ctx, repoRoot, env, io.MultiWriter(stdout, &listed), stderr, formatter.name, formatter.argsWithMode("-l")...)
		if err != nil {
			return fmt.Errorf("check format %s: %w", formatter.name, err)
		}
		for _, file := range strings.Split(listed.String(), "\n") {
			if file = strings.TrimSpace(file); file != "" {
				unformatted = append(unformatted, formatter.name+" "+file)
			}
		}
	}
	if len(unformatted) == 0 {
		return nil
	}

	return fmt.Errorf(
		"check format: the formatters would change %s (verify without --check-format rewrites them)",
		strings.Join(unformatted, ", "),
	)
}

// lintCommandArgs is golangci-lint's command line for the cores the run may
// use. The deadline is passed here, over the `run.timeout` of .golangci.yml,
// because a configuration file cannot follow the host: the fixed value that
// fits a CI runner ends a healthy whole-repository run on a 2-core host that
// other work shares.
func lintCommandArgs(cores int) []string {
	return []string{"run", "--allow-parallel-runners", "--timeout=" + lintTimeoutForCores(cores).String()}
}

// supportedPlatformCount is the number of GOOS values README.md claims support
// for. It is a constant so callers can size things against it; the array
// return type below makes the two impossible to drift apart.
const supportedPlatformCount = 3

// supportedPlatforms returns the GOOS values README.md claims support for.
// Every one is cross-compiled on every verify run so a platform claim cannot
// rot into a build failure that only a user discovers.
func supportedPlatforms() [supportedPlatformCount]string {
	return [supportedPlatformCount]string{"linux", "darwin", "freebsd"}
}

// buildStepName names the build step: the host build, then the build for
// every supported platform.
const buildStepName verifyStepName = "build"

func runBuild(ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer) error {
	if err := writeStatus(stdout, "==> go build\n"); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	if err := runner.Run(ctx, repoRoot, env, stdout, stderr, "go", "build", "./..."); err != nil {
		return fmt.Errorf("build: %w", err)
	}

	return runCrossPlatformBuild(ctx, runner, repoRoot, env, stdout, stderr)
}

func runCrossPlatformBuild(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	stdout, stderr io.Writer,
) error {
	for _, goos := range supportedPlatforms() {
		if err := writeStatus(stdout, "==> go build GOOS="+goos+"\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		platformEnv := append(append([]string{}, env...), "GOOS="+goos, "GOARCH=amd64")
		if err := runner.Run(ctx, repoRoot, platformEnv, stdout, stderr, "go", "build", "./..."); err != nil {
			return fmt.Errorf("build GOOS=%s: %w", goos, err)
		}
	}

	return nil
}

// unitTestsStepName names the full unit tier's step.
const unitTestsStepName verifyStepName = "unit-tests"

// unitTestsStep runs every test under the race detector and writes the
// coverage profile that coverageStep gates.
func unitTestsStep(coverage *coverageGate, timeout time.Duration) verifyStep {
	return plainStep(unitTestsStepName, func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
	) error {
		if err := writeStatus(stdout, "==> go test -race -coverpkg=./... -coverprofile\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		// Through the empty-run guard like every go test step: a tier in which no
		// package ran a test fails, instead of handing the coverage gate a profile
		// of nothing. The coverage gate reads the profile file, not this output.
		_, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "unit tests",
			"test",
			"-race",
			// Explicit, not go test's 10-minute default: internal/sync under
			// -race on a CI macOS runner came within seconds of the default and
			// then past it. A deadline with headroom fails a real hang, not a
			// slow runner.
			"-timeout="+timeout.String(),
			// Every package's tests count toward every package's statements.
			// Without it a statement counts only when a test of its own package
			// runs it, so code another package's tests exercise reads as
			// uncovered and the total understates what the suite proves.
			"-coverpkg=./...",
			"-coverprofile="+coverage.file,
			"./...",
		)

		return err
	})
}

const (
	// unitTestBaseTimeout is go test's per-package deadline in the full verify
	// profiles (race detector on, every exhaustive test running) on a host
	// with at least unitTestReferenceCores cores. internal/sync takes 31 to 47
	// minutes on the macOS runner and 20 to 44 on the Linux one: the runners
	// differ that much in speed.
	unitTestBaseTimeout = 70 * time.Minute

	// unitTestReferenceCores is the core count the base deadline was set on:
	// GitHub's macOS runner, which has 3 cores and is where internal/sync
	// takes longest under -race. The verify-full job's
	// timeout-minutes sits above the base deadline; a larger reference would
	// push the macOS deadline past it and let the job, not go test, end a
	// hang, without the goroutine dump.
	unitTestReferenceCores = 3

	// unitTestSmallHostCoreBudget is the deadline of a host with fewer cores
	// than the reference, as core time: the deadline is the budget divided by
	// the cores. It is measured, not scaled from the base: a host that small
	// is a developer's machine, slower per core than a CI runner and doing
	// other work beside the run. On a shared 2-core host internal/sync took
	// 63 minutes under -race with -coverpkg, 126 core-minutes, where twice the
	// base deadline (40 minutes) had ended it as a hang. 180 leaves that run
	// about 40% of headroom: 90 minutes on 2 cores, 180 on one.
	unitTestSmallHostCoreBudget = 180 * time.Minute

	// shortUnitTestBaseTimeout is go test's per-package deadline in the short
	// unit tier (no race detector, no exhaustive tests) on a host with at
	// least unitTestReferenceCores cores: a package that takes ten minutes
	// there is hung, not slow.
	shortUnitTestBaseTimeout = 10 * time.Minute

	// shortUnitTestSmallHostCoreBudget is the short tier's deadline on a host
	// with fewer cores than the reference, as core time. It is measured, like
	// the race tier's: on a shared 2-core host internal/sync's short tier
	// passed in 2 to 8 minutes and ran into the 10-minute deadline in a
	// pre-PR gate with no test hung, the same tests taking 2.5 times as long
	// when other work shared the cores. The budget gives that host three
	// times the run that failed: 30 minutes on 2 cores, 60 on one.
	shortUnitTestSmallHostCoreBudget = 60 * time.Minute

	// lintBaseTimeout is golangci-lint's deadline on a host with at least
	// unitTestReferenceCores cores. It is the `run.timeout` .golangci.yml
	// holds for a linter started by hand, and a test keeps the two equal.
	lintBaseTimeout = 15 * time.Minute

	// lintSmallHostCoreBudget is the linter's deadline on a host with fewer
	// cores than the reference, as core time. It is measured, like the unit
	// tiers': on a shared 2-core host the whole-repository lint reported no
	// issue and then ran into the 15-minute deadline in a pre-PR gate, at 16.6
	// minutes, while other builds shared the cores. The budget gives that host
	// three times the deadline that failed: 45 minutes on 2 cores, 90 on one.
	lintSmallHostCoreBudget = 90 * time.Minute
)

// deadlineForCores is the deadline of a CPU-bound verify step (a unit tier's
// go test, the race profile's, the linter) for the cores the run may use. A
// deadline that fits a CI runner fails a healthy run on a 2-core host, so a
// host below the reference gets the step's small-host budget divided by its
// cores. A host at the reference or above keeps the base deadline: more cores
// do not shorten the deadline a real hang is measured against, and the CI job
// timeouts are set above it.
func deadlineForCores(cores int, base, smallHostCoreBudget time.Duration) time.Duration {
	if cores < 1 {
		cores = 1
	}
	if cores >= unitTestReferenceCores {
		return base
	}

	return smallHostCoreBudget / time.Duration(cores)
}

// verifyCores is the core count a run's core-scaled go test deadlines are
// derived for: opts.Cores when it is above zero, else the cores this process
// may use.
func verifyCores(opts *VerifyOptions) int {
	if opts.Cores > 0 {
		return opts.Cores
	}

	return runtime.GOMAXPROCS(0)
}

// unitTestTimeoutForCores is the full race tier's go test deadline for the
// cores the run may use.
func unitTestTimeoutForCores(cores int) time.Duration {
	return deadlineForCores(cores, unitTestBaseTimeout, unitTestSmallHostCoreBudget)
}

// shortUnitTestTimeoutForCores is the short unit tier's go test deadline for
// the cores the run may use.
func shortUnitTestTimeoutForCores(cores int) time.Duration {
	return deadlineForCores(cores, shortUnitTestBaseTimeout, shortUnitTestSmallHostCoreBudget)
}

// lintTimeoutForCores is golangci-lint's deadline for the cores the run may
// use.
func lintTimeoutForCores(cores int) time.Duration {
	return deadlineForCores(cores, lintBaseTimeout, lintSmallHostCoreBudget)
}

// resolveUnitTestTimeout returns the explicit deadline (`--unit-timeout`) when
// one was given, else the race tier's deadline for the cores.
func resolveUnitTestTimeout(explicit time.Duration, cores int) time.Duration {
	if explicit > 0 {
		return explicit
	}

	return unitTestTimeoutForCores(cores)
}

// resolveShortUnitTestTimeout returns the explicit deadline
// (`--short-unit-timeout`) when one was given, else the short tier's deadline
// for the cores.
func resolveShortUnitTestTimeout(explicit time.Duration, cores int) time.Duration {
	if explicit > 0 {
		return explicit
	}

	return shortUnitTestTimeoutForCores(cores)
}

// verifyStepName is the stable name of a step a verify profile runs:
// lower-case words joined by
// hyphens, a constant declared beside its step, never built from a path, a
// package list, a count or a command line. The summary records a step under
// it, a failed step's record names it, and the nightly reader keys a
// failed job by it, so a step's name is part of a nightly key.
type verifyStepName string

// verifyStepNames is the closed set of step names: every constant of type
// verifyStepName, each once. TestVerifyProfilesNameEveryStepOnceFromTheClosedSet
// holds it to the constants the package declares and, both ways, to the
// steps the profiles run; the nightly reader takes a record only for a
// name in it.
func verifyStepNames() []verifyStepName {
	return []verifyStepName{
		formatStepName,
		lintStepName,
		workflowLintStepName,
		deadCodeStepName,
		outputBoundariesStepName,
		specGovernsStepName,
		requirementTraceabilityStepName,
		markdownLinksStepName,
		namedIdentifiersStepName,
		buildStepName,
		taggedVetStepName,
		unitTestsStepName,
		coverageStepName,
		fullE2ECompileStepName,
		shortUnitTestsStepName,
		changedUnitTestsStepName,
		authPreflightStepName,
		fastFixturePreflightStepName,
		fastE2EStepName,
		fullFixturePreflightStepName,
		fullE2EStepName,
		integrationStepName,
		stressSyncConcurrencyRaceStepName,
		stressSyncRaceStepName,
		raceStepName,
		seedsStepName,
		failedTestRerunStepName,
	}
}

// stepFunc does the work of one step: it runs its commands in the repository
// with env, prints to stdout and stderr, and returns why the step failed.
type stepFunc = func(
	ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
) error

// verifyStep is one named step of a verify profile, recorded in the summary
// under its name with the outcome that run reports.
type verifyStep struct {
	name verifyStepName
	run  func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
	) (stepOutcome, error)
	// needs is the step whose failure makes this one pointless, in a plan
	// that runs every step; empty is none.
	needs verifyStepName
}

// plainStep is a step that has nothing to report beside its error.
func plainStep(name verifyStepName, run stepFunc) verifyStep {
	return verifyStep{name: name, run: func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
	) (stepOutcome, error) {
		return stepOutcome{}, run(ctx, runner, repoRoot, env, stdout, stderr)
	}}
}

// The lint profile's steps.
const (
	lintStepName         verifyStepName = "lint"
	workflowLintStepName verifyStepName = "workflow-lint"
	deadCodeStepName     verifyStepName = "dead-code"
)

// lintSteps are the steps of every profile that lints: golangci-lint over
// scope in each of passes, actionlint over the workflow files and the dead
// code check. That check asks for every system itself, so of CI's lint jobs,
// one per pass, only the first pass's runs it.
func lintSteps(passes []lintPass, scope lintScope) []verifyStep {
	steps := []verifyStep{
		plainStep(lintStepName, lintStepRun(passes, scope)),
		plainStep(workflowLintStepName, runWorkflowLint),
	}
	if len(passes) > 0 && passes[0].name == lintPasses()[0].name {
		steps = append(steps, plainStep(deadCodeStepName, runDeadCode))
	}

	return steps
}

// The repository rules' steps.
const (
	outputBoundariesStepName        verifyStepName = "output-boundaries"
	specGovernsStepName             verifyStepName = "spec-governs"
	requirementTraceabilityStepName verifyStepName = "requirement-traceability"
	markdownLinksStepName           verifyStepName = "markdown-links"
	namedIdentifiersStepName        verifyStepName = "named-identifiers"
)

// repoRuleSteps are the repository's static rules that lint cannot state: the
// flattened-error-attribute, spec-ownership, traceability, Markdown-link and
// named-identifier checks. They take seconds, so every profile that builds
// the tree runs them.
func repoRuleSteps() []verifyStep {
	return []verifyStep{
		plainStep(outputBoundariesStepName, runOutputBoundaries),
		plainStep(specGovernsStepName, runSpecGoverns),
		plainStep(requirementTraceabilityStepName, runRequirementTraceability),
		plainStep(markdownLinksStepName, runMarkdownLinks),
		plainStep(namedIdentifiersStepName, runNamedIdentifiers),
	}
}

// The integration tier's build tag and the name prefix of its tests. The tier
// runs `-run=^TestIntegration_` over one package, and
// TestEveryIntegrationTestIsOneTheTierRuns holds every test of a file built
// with the tag to both, so the tier cannot silently leave a new one out.
const (
	integrationBuildTag   = "integration"
	integrationTestPrefix = "TestIntegration_"
	integrationTestDir    = "internal/graph"
)

// integrationStepName names the integration tier's one step.
const integrationStepName verifyStepName = "integration"

func runIntegration(
	ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer,
) error {
	if err := writeStatus(stdout, "==> go test -tags=integration\n"); err != nil {
		return fmt.Errorf("write status: %w", err)
	}

	// The integration tests only: graph's untagged unit tests belong to the
	// unit tiers, and running them here would pass the tier when no
	// integration test ran.
	_, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "integration tests",
		"test",
		"-tags="+integrationBuildTag,
		"-race",
		"-v",
		"-run=^"+integrationTestPrefix,
		"-timeout="+integrationTimeout,
		"./"+integrationTestDir+"/...",
	)

	return err
}

func writeStatus(w io.Writer, text string) error {
	_, err := io.WriteString(w, text)
	if err != nil {
		return fmt.Errorf("write status output: %w", err)
	}

	return nil
}

// TierDeadlineDefaults are the go test deadlines of the full race tier, the
// short tier and the race profile on a host with the CI runners' cores, for
// the command line's help to state the values the verifier uses instead of
// copies of them.
func TierDeadlineDefaults() (unit, short, race time.Duration) {
	return unitTestBaseTimeout, shortUnitTestBaseTimeout, raceSyncBaseTimeout
}
