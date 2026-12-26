package devtool

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testShortUnitTimeout is an explicit short-tier deadline that is neither
// tier's default on any host, so a test that passes it sees the option reach
// go test rather than a default that happens to match.
const (
	testShortUnitTimeout    = 12 * time.Minute
	testShortUnitTimeoutArg = "-timeout=12m0s"
)

func recordedCommandSequence(runner *fakeRunner) []string {
	sequence := make([]string, 0, len(runner.runCommands))
	for _, command := range runner.runCommands {
		goos := ""
		for _, entry := range command.env {
			if strings.HasPrefix(entry, "GOOS=") {
				goos = " " + entry
			}
		}
		args := command.args
		if len(args) > 2 {
			args = args[:2]
		}
		sequence = append(sequence, command.name+" "+strings.Join(args, " ")+goos)
	}

	return sequence
}

// Validates: R-6.10.22
func TestRunVerifyQuickRunsExpectedSteps(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	runner := &fakeRunner{}
	stdout := &bytes.Buffer{}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:         repoRoot,
		Profile:          VerifyQuick,
		ShortUnitTimeout: testShortUnitTimeout,
		Stdout:           stdout,
		Stderr:           &bytes.Buffer{},
	})
	require.NoError(t, err)

	// No lint (its own CI job), no race, no coverage profile, no compile
	// guard and no live suite: the repository rules, the builds, the tagged
	// vets and the short unit tier. --short-unit-timeout reaches go test as
	// given, whatever the host's core count.
	assert.Equal(t, quickCommandSequence(), recordedCommandSequence(runner))

	unit := runner.runCommands[len(runner.runCommands)-1]
	assert.Equal(t, []string{"test", "-short", testShortUnitTimeoutArg, "./..."}, unit.args)
	assert.Empty(t, runner.outputCommands, "quick reports no coverage")
	assert.Contains(t, stdout.String(), "==> go test -short\n")
	assert.NotContains(t, stdout.String(), "==> coverage")
	assert.NotContains(t, stdout.String(), "==> golangci-lint")
}

// Validates: R-6.10.22
func TestRunVerifyQuickShardSelectsOneSliceOfTheShortTier(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	runner := &fakeRunner{}
	stdout := &bytes.Buffer{}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:         repoRoot,
		Profile:          VerifyQuick,
		Shard:            "2/3",
		ShortUnitTimeout: testShortUnitTimeout,
		Stdout:           stdout,
		Stderr:           &bytes.Buffer{},
	})
	require.NoError(t, err)

	unit := runner.runCommands[len(runner.runCommands)-1]
	assert.Equal(t, []string{"test", "-short", testShortUnitTimeoutArg, "-run=^(.{3})*.{1}$", "./..."}, unit.args)
	assert.Contains(t, stdout.String(), "==> go test -short (shard 2/3)\n")
}

// Validates: R-6.10.22, R-6.10.26
//
// A shard whose pattern selects no test in any package passed: go test prints
// `[no tests to run]` for every package and exits 0, so a shard count or a
// pattern that came apart from the tree went unnoticed.
func TestRunVerifyQuickFailsAShardThatRanNoTest(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	runner := &fakeRunner{
		runStdoutFunc: func(args []string) string {
			if slices.Contains(args, "-short") {
				return "ok  \t" + repoModulePath + "/internal/sync\t0.012s [no tests to run]\n" +
					"?   \t" + repoModulePath + "/internal/synctest\t[no test files]\n"
			}

			return passingGoTestOutput(args)
		},
	}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot: repoRoot,
		Profile:  VerifyQuick,
		Shard:    "2/3",
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	})
	require.ErrorContains(t, err, "short unit tests matched no tests")
}

// Validates: R-6.10.22
func TestRunVerifyLintRunsOnlyLint(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot: t.TempDir(),
		Profile:  VerifyLint,
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	})
	require.NoError(t, err)

	assert.Equal(t, lintPassSequence(), recordedCommandSequence(runner))
	assert.Equal(t, hostLintCommandArgs(), runner.runCommands[0].args)
	assert.Equal(t, append(hostLintCommandArgs(), "--build-tags=e2e,e2e_full,integration,race"), runner.runCommands[1].args,
		"the darwin pass adds the race tag to the configuration's tags")
	assert.Equal(t, hostLintCommandArgs(), runner.runCommands[2].args)
}

// Validates: R-6.10.45
//
// The dead code check asks for every system itself, so it runs once, whether
// one job lints for all of them or each has a job, and beside lint in every
// profile that lints.
func TestRunVerifyLintRunsTheDeadCodeCheckInOnePass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		profile VerifyProfile
		pass    string
		want    int
	}{
		{profile: VerifyLint, want: 1},
		{profile: VerifyLint, pass: "linux", want: 1},
		{profile: VerifyLint, pass: "darwin-race", want: 0},
		{profile: VerifyLint, pass: "freebsd", want: 0},
		{profile: VerifyPR, want: 1},
		{profile: VerifyPublic, want: 1},
		{profile: VerifyQuick, want: 0},
	} {
		runner := &fakeRunner{}
		repoRoot := t.TempDir()
		writeCoverageRequirement(t, repoRoot, "76")
		// The profile's other steps may fail on the empty tree.
		runErr := RunVerify(context.Background(), runner, &VerifyOptions{
			RepoRoot: repoRoot,
			Profile:  tc.profile,
			LintPass: tc.pass,
			Stdout:   &bytes.Buffer{},
			Stderr:   &bytes.Buffer{},
		})
		assert.Equal(t, 2*tc.want, runner.deadCodeRuns, "%s %s asks what programs and what tests reach (%v)", tc.profile, tc.pass, runErr)
	}
}

// lintPassSequence is what the lint step runs, one golangci-lint per pass,
// as recordedCommandSequence reports it.
func lintPassSequence() []string {
	return []string{
		"golangci-lint run --allow-parallel-runners GOOS=linux",
		"golangci-lint run --allow-parallel-runners GOOS=darwin",
		"golangci-lint run --allow-parallel-runners GOOS=freebsd",
	}
}

// hostLintCommandArgs is the linter's command line on the host the tests run
// on: its deadline follows the cores this process may use.
func hostLintCommandArgs() []string {
	return lintCommandArgs(runtime.GOMAXPROCS(0))
}

// lintCommandKey is that command line as the fake runner keys a command.
func lintCommandKey() string {
	return lintBinaryName + " " + strings.Join(hostLintCommandArgs(), " ")
}

// quickCommandSequence is what the quick profile runs, as
// recordedCommandSequence reports it.
func quickCommandSequence() []string {
	return []string{
		"gofumpt -w .",
		"goimports -local github.com/tonimelisma/onedrive-go",
		"go build ./...",
		"go build ./... GOOS=linux",
		"go build ./... GOOS=darwin",
		"go build ./... GOOS=freebsd",
		"go vet -tags=e2e e2e_full",
		"go vet -tags=integration",
		"go vet -tags=race",
		"go test -short",
	}
}

// prCommandSequence is what the pr profile runs for a change: lint, format,
// then the short tests of the changed packages. No build, no vet and no other
// package's tests: those run once, in CI.
func prCommandSequence() []string {
	return append(lintPassSequence(),
		"gofumpt -w .",
		"goimports -local github.com/tonimelisma/onedrive-go",
		"go test -short",
	)
}

// Validates: R-6.10.22
//
// The pr profile is the local check before a push: the seconds-long checks
// (lint, format, the repository rules) and the tests of the packages the
// change touches, never the full suite, which runs once, in CI. Lint goes
// first because it fails fastest.
func TestRunVerifyPRRunsLintThenTheTouchedPackagesTests(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	runner := changedPackagesRunner(t, repoRoot, "internal/a/a.go\n")
	stdout := &bytes.Buffer{}

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:         repoRoot,
		Profile:          VerifyPR,
		ShortUnitTimeout: testShortUnitTimeout,
		Stdout:           stdout,
		Stderr:           &bytes.Buffer{},
	})
	require.NoError(t, err)

	assert.Equal(t, prCommandSequence(), recordedCommandSequence(runner))
	assert.Equal(t, append(hostLintCommandArgs(), "./internal/a", "./internal/b"), runner.runCommands[0].args,
		"pr lints the changed package and its direct importer, not the one that imports neither")

	unit := runner.runCommands[len(runner.runCommands)-1]
	assert.Equal(t, []string{"test", "-short", testShortUnitTimeoutArg, "./internal/a"}, unit.args,
		"pr tests the changed package alone, not its importers or the tree")
	for _, command := range runner.outputCommands {
		assert.Contains(t, []string{"git", "go"}, command.name, "pr runs no race tier and reports no coverage")
		if command.name == goCommandName {
			assert.Equal(t, "list", command.args[0], "the only go command pr reads is the package list")
		}
	}
	assert.NotContains(t, stdout.String(), "==> coverage")
}

// Validates: R-6.10.1, R-6.10.22
//
// A plain verify names no profile and runs the local check before a push, as the DoD
// pre-pr stage does: the full tier is named (`verify public`), never implied,
// because it takes more than an hour on a small host.
func TestRunVerifyWithNoProfileRunsThePRProfile(t *testing.T) {
	t.Parallel()

	repoRoot := t.TempDir()
	runner := changedPackagesRunner(t, repoRoot, "internal/a/a.go\n")

	err := RunVerify(context.Background(), runner, &VerifyOptions{
		RepoRoot:         repoRoot,
		ShortUnitTimeout: testShortUnitTimeout,
		Stdout:           &bytes.Buffer{},
		Stderr:           &bytes.Buffer{},
	})
	require.NoError(t, err)

	assert.Equal(t, prCommandSequence(), recordedCommandSequence(runner))
}

// Validates: R-6.10.22
//
// The tests of a change are those that read what it touched: the package
// whose folder holds the file, the tests of the repository itself for a file
// no package holds, and never a folder without Go files. No change runs none.
func TestRunVerifyPRTestsFollowTheChange(t *testing.T) {
	t.Parallel()

	repository := []string{"./internal/devtool", "./testutil"}
	for _, tc := range []struct {
		name    string
		changed string
		want    []string
	}{
		{name: "nothing", changed: "", want: nil},
		{name: "docs", changed: "README.md\ndocs/design/system.md\n", want: repository},
		{name: "a workflow", changed: ".github/workflows/ci.yml\n", want: repository},
		{name: "a script", changed: "script/ci-tested-tree\n", want: repository},
		{name: "the lint config", changed: ".golangci.yml\n", want: repository},
		{name: "a fixture", changed: "internal/a/testdata/golden.txt\n", want: []string{"./internal/a"}},
		{name: "the last Go file of a folder deleted", changed: "internal/a/gone/gone.go\n", want: []string{"./internal/a"}},
		{name: "the main package", changed: "main.go\n", want: []string{"."}},
		{name: "both", changed: "docs/lessons.md\ninternal/b/b.go\n", want: append([]string{"./internal/b"}, repository...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repoRoot := t.TempDir()
			runner := changedPackagesRunner(t, repoRoot, tc.changed)
			stdout := &bytes.Buffer{}
			require.NoError(t, RunVerify(context.Background(), runner, &VerifyOptions{
				RepoRoot:         repoRoot,
				Profile:          VerifyPR,
				ShortUnitTimeout: testShortUnitTimeout,
				Stdout:           stdout,
				Stderr:           &bytes.Buffer{},
			}))

			var tested []string
			for _, command := range runner.runCommands {
				if command.name == goCommandName && command.args[0] == "test" {
					tested = append(tested, command.args[3:]...)
				}
				assert.NotContains(t, command.args, "./internal/a/gone", "a folder without Go files is no package")
			}
			assert.ElementsMatch(t, tc.want, tested)
			if tc.want == nil {
				assert.Contains(t, stdout.String(), "nothing changed against "+originMainRef)
			}
		})
	}
}

// changedPackagesRunner is a fake runner whose git reports changed as the
// files changed against origin/main, on a tree of the main package, the two
// packages that test the repository itself, and three more: a, which holds a
// folder without Go files, b importing a, and c importing neither.
func changedPackagesRunner(t *testing.T, repoRoot string, changed string) *fakeRunner {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "internal", "a", "gone"), 0o750))
	for _, file := range []string{
		"main.go", "internal/a/a_test.go", "internal/b/b_test.go", "internal/c/c_test.go", "internal/devtool/devtool_test.go", "testutil/testutil_test.go",
	} {
		name := filepath.Join(repoRoot, filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o750))
		require.NoError(t, os.WriteFile(name, []byte("package x\n"), 0o600))
	}
	listed := strings.Join([]string{
		filepath.Join(repoRoot, "internal", "a") + "\texample/internal/a\tfmt ",
		filepath.Join(repoRoot, "internal", "b") + "\texample/internal/b\tfmt example/internal/a ",
		filepath.Join(repoRoot, "internal", "c") + "\texample/internal/c\tfmt  testing",
	}, "\n")

	return &fakeRunner{outputFunc: func(_ string, _ []string, name string, args ...string) ([]byte, error) {
		switch {
		case name == testGitName && args[0] == testMergeBase:
			return []byte("base\n"), nil
		case name == testGitName && args[0] == "diff":
			return []byte(strings.ReplaceAll(changed, "\n", "\x00")), nil // -z ends each name with a NUL
		case name == goCommandName && args[0] == "list":
			return []byte(listed), nil
		default:
			return nil, nil
		}
	}}
}

// Validates: R-6.10.22
//
// A change to the build or the lint config lints every package, and a change
// with no Go package in it lints none.
func TestRunVerifyPRLintScopeFollowsTheChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		changed string
		want    []string
	}{
		{name: "go.mod", changed: "go.mod\ninternal/a/a.go\n", want: hostLintCommandArgs()},
		{name: "lint config", changed: ".golangci.yml\n", want: hostLintCommandArgs()},
		{name: "importer only", changed: "internal/b/b_test.go\n", want: append(hostLintCommandArgs(), "./internal/b")},
		{name: "docs", changed: "README.md\n", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repoRoot := t.TempDir()
			runner := changedPackagesRunner(t, repoRoot, tc.changed)
			err := RunVerify(context.Background(), runner, &VerifyOptions{
				RepoRoot:         repoRoot,
				Profile:          VerifyPR,
				ShortUnitTimeout: testShortUnitTimeout,
				Stdout:           &bytes.Buffer{},
				Stderr:           &bytes.Buffer{},
			})
			require.NoError(t, err)

			var lint []string
			for _, command := range runner.runCommands {
				if command.name == lintBinaryName {
					lint = command.args
					break
				}
			}
			assert.Equal(t, tc.want, lint)
		})
	}
}

// The short tier's 10-minute deadline fits the CI runners, whose core count is
// the reference. At the reference and above the deadline stays, so no CI job's
// deadline moves past its job timeout. Below it the deadline is 60 core-minutes
// divided by the cores, because the same tests take several times as long on a
// small host that other work shares; a host that reports no cores counts as
// one.
//
// Validates: R-6.10.22
func TestShortUnitTestTimeoutForCoresGivesSmallHostsACoreBudget(t *testing.T) {
	t.Parallel()

	for _, cores := range []int{3, 4, 8} {
		assert.Equal(t, 10*time.Minute, shortUnitTestTimeoutForCores(cores), "cores %d", cores)
	}

	assert.Equal(t, 30*time.Minute, shortUnitTestTimeoutForCores(2))
	assert.Equal(t, 60*time.Minute, shortUnitTestTimeoutForCores(1))
	assert.Equal(t, 60*time.Minute, shortUnitTestTimeoutForCores(0))
}

// Validates: R-6.10.22
func TestResolveShortUnitTestTimeoutPrefersTheExplicitValue(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 15*time.Minute, resolveShortUnitTestTimeout(15*time.Minute, 2))
	assert.Equal(t, 30*time.Minute, resolveShortUnitTestTimeout(0, 2))
	assert.Equal(t, 10*time.Minute, resolveShortUnitTestTimeout(0, 8))
}

// Validates: R-6.10.22
//
// With no --short-unit-timeout, every profile that runs the short tier gives
// go test the deadline of the cores this process may use.
func TestRunVerifyShortTierDeadlineComesFromTheCoresByDefault(t *testing.T) {
	t.Parallel()

	want := "-timeout=" + shortUnitTestTimeoutForCores(runtime.GOMAXPROCS(0)).String()

	for _, profile := range []VerifyProfile{VerifyQuick, VerifyPR} {
		repoRoot := t.TempDir()
		runner := changedPackagesRunner(t, repoRoot, "internal/a/a.go\n")

		err := RunVerify(context.Background(), runner, &VerifyOptions{
			RepoRoot: repoRoot,
			Profile:  profile,
			Stdout:   &bytes.Buffer{},
			Stderr:   &bytes.Buffer{},
		})
		require.NoError(t, err, "profile %s", profile)

		unit := runner.runCommands[len(runner.runCommands)-1]
		assert.Equal(t, []string{"test", "-short", want}, unit.args[:3], "profile %s", profile)
	}
}

// The linter's 15-minute deadline fits the CI runners, so at their core count
// and above it stays. Below it the deadline is 90 core-minutes divided by the
// cores: the whole-repository lint is CPU-bound and ran past 15 minutes on a
// 2-core host that other builds shared, with no issue to report. A host that
// reports no cores counts as one.
//
// Validates: R-6.10.22
func TestLintTimeoutForCoresGivesSmallHostsACoreBudget(t *testing.T) {
	t.Parallel()

	for _, cores := range []int{3, 4, 8} {
		assert.Equal(t, 15*time.Minute, lintTimeoutForCores(cores), "cores %d", cores)
	}

	assert.Equal(t, 45*time.Minute, lintTimeoutForCores(2))
	assert.Equal(t, 90*time.Minute, lintTimeoutForCores(1))
	assert.Equal(t, 90*time.Minute, lintTimeoutForCores(0))
}

// The deadline reaches golangci-lint as its --timeout flag, which wins over
// the configuration file's value.
//
// Validates: R-6.10.22
func TestLintCommandArgsCarryTheDeadlineOfTheCores(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"run", "--allow-parallel-runners", "--timeout=15m0s"}, lintCommandArgs(4))
	assert.Equal(t, []string{"run", "--allow-parallel-runners", "--timeout=45m0s"}, lintCommandArgs(2))
}

// Validates: R-6.10.22
func TestVerifyShardRejectsBadSpecsAndOtherProfiles(t *testing.T) {
	t.Parallel()

	for _, spec := range []string{"1", "0/2", "3/2", "a/2", "1/b", "1/0"} {
		_, err := parseVerifyShard(spec)
		require.Error(t, err, spec)
	}

	err := RunVerify(context.Background(), &fakeRunner{}, &VerifyOptions{
		RepoRoot: t.TempDir(),
		Profile:  VerifyPublic,
		Shard:    "1/2",
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--shard applies to the quick and platform profiles only")
}

// Validates: R-6.10.22
//
// Running every shard of one count must run every test exactly once, whatever
// the test is called, so the shard patterns must partition all names.
func TestVerifyShardPatternsPartitionEveryName(t *testing.T) {
	t.Parallel()

	names := []string{
		"TestA",
		"TestRunOnce_RandomizedBidirectionalEditsConverge",
		"TestReverseDispatch_RunOnceScenariosPass",
		"FuzzDriveItemUnmarshal",
		"ExampleX",
	}
	for length := range 80 {
		names = append(names, "Test"+strings.Repeat("x", length))
	}

	for count := 1; count <= 4; count++ {
		patterns := make([]*regexp.Regexp, 0, count)
		for index := 1; index <= count; index++ {
			shard, err := parseVerifyShard(strconv.Itoa(index) + "/" + strconv.Itoa(count))
			require.NoError(t, err)
			patterns = append(patterns, regexp.MustCompile(shard.runPattern()))
		}
		for _, name := range names {
			matches := 0
			for _, pattern := range patterns {
				if pattern.MatchString(name) {
					matches++
				}
			}
			assert.Equal(t, 1, matches, "count %d name %q", count, name)
		}
	}
}

func TestVerifyShardSingleSliceRunsTheWholeTier(t *testing.T) {
	t.Parallel()

	shard, err := parseVerifyShard("1/1")
	require.NoError(t, err)
	assert.False(t, shard.enabled())
}

// Validates: R-6.10.22
//
// The onboarding guide's section on the verifier lists every profile the
// usage line names, so a profile cannot be added without the guide saying
// what it is for.
func TestDeveloperOnboardingListsEveryVerifyProfile(t *testing.T) {
	t.Parallel()

	data, err := readFile(filepath.Join(repoRootForTest(t), "docs", "reference", "developer-onboarding.md"))
	require.NoError(t, err)
	_, section, found := strings.Cut(string(data), "### 10.3 Verifier-owned workflow\n")
	require.True(t, found, "the guide has its verifier section")
	section, _, _ = strings.Cut(section, "\n### ")
	for _, profile := range strings.Split(VerifyProfileUsage, "|") {
		assert.Contains(t, section, "- `"+profile+"`", "the verifier section lists no profile %s", profile)
	}
}
