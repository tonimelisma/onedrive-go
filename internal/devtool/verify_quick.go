package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// VerifyProfileUsage lists every verify profile, the one list of their
// names: the usage line and devtool's command line show it,
// TestVerifyProfileUsageNamesExactlyTheProfiles holds it to the VerifyProfile
// constants and to the plans they resolve to, and
// TestDeveloperOnboardingListsEveryVerifyProfile holds the onboarding guide
// to it.
const VerifyProfileUsage = "public|pr|quick|lint|platform|e2e|e2e-full|integration|stress|race|seeds|failed-test"

// verifyShard is one slice of the short unit tier, `--shard index/count`.
// A zero value means the whole tier.
type verifyShard struct {
	index int
	count int
}

func (s verifyShard) enabled() bool {
	return s.count > 1
}

// runPattern is the -run regexp selecting this shard's tests: the top-level
// tests whose name length is congruent to index-1 modulo count. Name length
// is a stable hash that needs no test list, spreads every family (the
// hundred-odd TestRunOnce_ scenarios included) across the shards, and keeps
// the pattern short however many tests exist. The patterns for one count
// partition every name, so running all shards runs every test once
// (TestVerifyShardPatternsPartitionEveryName). The pattern has no "/", so it
// never filters subtests.
func (s verifyShard) runPattern() string {
	remainder := s.index - 1
	pattern := "^(.{" + strconv.Itoa(s.count) + "})*"
	if remainder > 0 {
		pattern += ".{" + strconv.Itoa(remainder) + "}"
	}

	return pattern + "$"
}

func parseVerifyShard(spec string) (verifyShard, error) {
	index, count, ok := strings.Cut(spec, "/")
	if !ok {
		return verifyShard{}, fmt.Errorf("parse --shard %q: want index/count, for example 1/2", spec)
	}
	i, err := strconv.Atoi(index)
	if err != nil {
		return verifyShard{}, fmt.Errorf("parse --shard %q: index: %w", spec, err)
	}
	n, err := strconv.Atoi(count)
	if err != nil {
		return verifyShard{}, fmt.Errorf("parse --shard %q: count: %w", spec, err)
	}
	if n < 1 || i < 1 || i > n {
		return verifyShard{}, fmt.Errorf("parse --shard %q: index must be between 1 and count", spec)
	}

	return verifyShard{index: i, count: n}, nil
}

func resolveVerifyShard(plan verifyPlan, spec string) (verifyShard, error) {
	if spec == "" {
		return verifyShard{}, nil
	}
	if !plan.runQuickChecks && !plan.runPlatformChecks {
		return verifyShard{}, errors.New("--shard applies to the quick and platform profiles only")
	}

	return parseVerifyShard(spec)
}

// runPRLaneVerification runs the per-PR profiles.
//
//   - quick: format, the repository rules, the host and cross-platform builds,
//     the tagged vets, then the short unit tier. No lint (its own CI job), no
//     race detector, no coverage, no live E2E.
//   - lint: golangci-lint and the workflow lint alone, so CI runs them beside
//     the test shards instead of in front of them.
//   - platform: the host build and the short unit tier, nothing else: the
//     secondary-OS leg exists to catch darwin-only build and behavior
//     breakage, and the repository rules are platform-independent.
//   - pr: the local check before a push, and what the DoD pre-pr stage runs
//     by default: golangci-lint over the packages changed against origin/main
//     and their direct importers (lintChangedPackages), the workflow lint,
//     format, the repository rules, then the short tests of the changed
//     packages alone (changedTestPackages). No build, vet or other package's
//     tests: the full suite runs once, in CI (verify lint and the verify
//     quick shards), never as a local pre-push gate.
//
// The race detector runs in the race profile, the sync tree alone, which CI
// runs on every push to main, and in public beside the coverage
// gate, the compile guard and the exhaustive tests, which nightly CI runs and
// which remain selectable locally.
func runPRLaneVerification(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	collector *verifySummaryCollector,
	stdout, stderr io.Writer,
	plan verifyPlan,
	shard verifyShard,
	shortUnitTimeout time.Duration,
) error {
	var steps []verifyStep
	switch {
	case plan.runLint && plan.lintChangedOnly:
		steps = append(steps, changedLintSteps(plan.lintPasses)...)
	case plan.runLint:
		steps = append(steps, lintSteps(plan.lintPasses)...)
	}
	switch {
	case plan.runQuickChecks:
		steps = append(steps, verifyStep{name: formatStepName, run: formatStep(plan.checkFormat)})
		steps = append(steps, repoRuleSteps()...)
		steps = append(steps,
			verifyStep{name: buildStepName, run: runBuild},
			verifyStep{name: taggedVetStepName, run: runTaggedVet},
		)
	case plan.runChangedTests:
		steps = append(steps, verifyStep{name: formatStepName, run: formatStep(plan.checkFormat)})
		steps = append(steps, repoRuleSteps()...)
	case plan.runPlatformChecks:
		steps = append(steps, verifyStep{name: hostBuildStepName, run: runHostBuild})
	}
	if len(steps) == 0 {
		return nil
	}
	if err := runVerifySteps(ctx, runner, repoRoot, env, collector, stdout, stderr, steps); err != nil {
		return err
	}
	if plan.runChangedTests {
		return collector.runStep(changedUnitTestsStepName, func() error {
			return runChangedUnitTests(ctx, runner, repoRoot, env, shortUnitTimeout, stdout, stderr)
		})
	}
	if !plan.runQuickChecks && !plan.runPlatformChecks {
		return nil
	}

	return collector.runStep(shortUnitTestsStepName, func() error {
		return runShortUnitTests(ctx, runner, repoRoot, env, shard, shortUnitTimeout, stdout, stderr)
	})
}

// hostBuildStepName names the platform profile's build step, the host build
// alone.
const hostBuildStepName verifyStepName = "host-build"

func runHostBuild(ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, stderr io.Writer) error {
	if err := writeStatus(stdout, "==> go build\n"); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	if err := runner.Run(ctx, repoRoot, env, stdout, stderr, "go", "build", "./..."); err != nil {
		return fmt.Errorf("build: %w", err)
	}

	return nil
}

// shortUnitTestsStepName names the short unit tier's step.
const shortUnitTestsStepName verifyStepName = "short-unit-tests"

// runShortUnitTests runs the short unit tier: `go test -short` without the
// race detector or a coverage profile, optionally one shard of it. -short
// skips the tests marked exhaustive (grep `exhaustive: runs in the full
// verify profiles`), which are breadth, replay and randomized variants of
// behavior the targeted tests cover; nothing else changes. The deadline is
// go test's per-package one (resolveShortUnitTestTimeout).
func runShortUnitTests(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	shard verifyShard,
	timeout time.Duration,
	stdout, stderr io.Writer,
) error {
	args := []string{"test", "-short", "-timeout=" + timeout.String()}
	status := "==> go test -short"
	if shard.enabled() {
		args = append(args, "-run="+shard.runPattern())
		status += fmt.Sprintf(" (shard %d/%d)", shard.index, shard.count)
	}
	args = append(args, "./...")
	if err := writeStatus(stdout, status+"\n"); err != nil {
		return fmt.Errorf("write status: %w", err)
	}

	// A shard's pattern matches nothing in many packages, which is expected;
	// a shard or a tier in which no package ran a test fails the guard.
	_, err := runGoTestMatching(ctx, runner, repoRoot, env, stdout, stderr, "short unit tests", args...)

	return err
}

// changedUnitTestsStepName names the pr profile's test step, the short tests
// of the packages the change touches.
const changedUnitTestsStepName verifyStepName = "changed-unit-tests"

// runChangedUnitTests runs `go test -short` over the packages whose tests read
// what changed against origin/main (changedTestPackages). Such a package may
// hold no test of its own, so no guard requires a test to have run: the step
// checks what the change touched, and CI runs every test.
func runChangedUnitTests(
	ctx context.Context,
	runner commandRunner,
	repoRoot string,
	env []string,
	timeout time.Duration,
	stdout, stderr io.Writer,
) error {
	packages, err := changedTestPackages(ctx, runner, repoRoot, env)
	if err != nil {
		return fmt.Errorf("changed unit tests: %w", err)
	}
	if len(packages) == 0 {
		if err := writeStatus(stdout, "==> go test -short: nothing changed against "+originMainRef+"\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}

		return nil
	}
	if err := writeStatus(stdout, fmt.Sprintf("==> go test -short (%d packages the change touches)\n", len(packages))); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	args := append([]string{"test", "-short", "-timeout=" + timeout.String()}, packages...)
	if _, err := runGoTeed(ctx, runner, repoRoot, env, stdout, stderr, "changed unit tests", args...); err != nil {
		return err
	}

	return nil
}
