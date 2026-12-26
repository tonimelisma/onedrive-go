package devtool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// deadcodeModule is the pinned tool that lists the functions no program
	// of the module reaches, with the module path and version `go run` takes:
	// nothing is installed for it and go.mod does not name it.
	deadcodeModule = "golang.org/x/tools/cmd/deadcode@v0.53.0"
	// deadCodeTimeout bounds one platform's run, the first run's module
	// download and build included.
	deadCodeTimeout = 5 * time.Minute
)

// deadCodePackage is one package of the tool's -json output.
type deadCodePackage struct {
	Path  string
	Funcs []deadCodeFunc
}

type deadCodeFunc struct {
	Name     string
	Position struct {
		File string
		Line int
	}
}

// testSupportPattern matches a package .golangci.yml keeps to tests.
var testSupportPattern = regexp.MustCompile(`(?m)^ *- pkg: (\S+)\$\n *desc: .*only tests import it$`)

// testSupportPackages are the packages only tests may import, which the lint
// rule test-support-only-in-tests lists.
func testSupportPackages(repoRoot string) (map[string]bool, error) {
	config, err := os.ReadFile(filepath.Join(repoRoot, ".golangci.yml"))
	if err != nil {
		return nil, fmt.Errorf("read the lint configuration: %w", err)
	}
	packages := map[string]bool{}
	for _, match := range testSupportPattern.FindAllStringSubmatch(string(config), -1) {
		packages[match[1]] = true
	}

	return packages, nil
}

// mustConstructorPattern matches a constructor that panics on a bad value,
// which stays beside the checked one for the tests of every package.
var mustConstructorPattern = regexp.MustCompile(`^Must[A-Z]`)

// isForTests reports whether a function is there for tests to call, so that no
// program reaching it is no fault: a test seam, a Must constructor, a function
// of a test-support package, or one of a package that is neither product nor
// tool code, as the live tests' own.
func (f *deadCodeFunc) isForTests(packagePath string, testSupport map[string]bool) bool {
	inside := strings.TrimPrefix(packagePath, repoModulePath)
	isProgramCode := inside == "" || strings.HasPrefix(inside, "/internal/") ||
		strings.HasPrefix(inside, "/pkg/") || strings.HasPrefix(inside, "/cmd/")

	return !isProgramCode || testSupport[packagePath] ||
		strings.HasSuffix(f.Position.File, "_test_seams.go") || mustConstructorPattern.MatchString(f.Name)
}

// runDeadCode fails on a function no program of the module reaches, and on one
// that is there for tests and that no test reaches either: what a change left
// behind when it deleted the last caller. Lint's own check sees one package at a
// time and takes every exported name for used.
func runDeadCode(ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, _ io.Writer) error {
	return runViolationCheck(stdout, "dead code",
		"dead code check failed; delete what nothing calls, or move what only one package's tests use to a test file",
		func() ([]checkViolation, error) {
			var violations []checkViolation
			for _, forTests := range []bool{false, true} {
				leftovers, err := leftoversAmong(ctx, runner, repoRoot, env, forTests)
				if err != nil {
					return nil, err
				}
				for i := range leftovers {
					violations = append(violations, leftovers[i].violation())
				}
			}

			return violations, nil
		})
}

// leftoversAmong returns the leftovers among the functions that are there for
// tests, or among the others.
//
// Linux is asked first. A function it reports may serve another system, so
// each other one that builds the function's file has to report it too; they
// are asked only then.
func leftoversAmong(
	ctx context.Context, runner commandRunner, repoRoot string, env []string,
	forTests bool,
) ([]deadCodeFunc, error) {
	passes := lintPasses()
	packages, err := deadCodeOn(ctx, runner, repoRoot, env, passes[0], forTests)
	if err != nil || len(packages) == 0 {
		return nil, err
	}
	testSupport, err := testSupportPackages(repoRoot)
	if err != nil {
		return nil, err
	}
	var leftovers []deadCodeFunc
	for i := range packages {
		for _, fn := range packages[i].Funcs {
			if fn.isForTests(packages[i].Path, testSupport) == forTests {
				leftovers = append(leftovers, fn)
			}
		}
	}
	for _, pass := range passes[1:] {
		if len(leftovers) == 0 {
			break
		}
		leftovers, err = alsoDeadOn(ctx, runner, repoRoot, env, pass, forTests, leftovers)
		if err != nil {
			return nil, err
		}
	}

	return leftovers, nil
}

func (f *deadCodeFunc) violation() checkViolation {
	return checkViolation{Location: fmt.Sprintf("%s:%d", f.Position.File, f.Position.Line), Detail: f.Name}
}

// alsoDeadOn returns the leftovers that are dead on pass's system too, or
// whose file it does not build.
func alsoDeadOn(
	ctx context.Context, runner commandRunner, repoRoot string, env []string,
	pass lintPass, forTests bool, leftovers []deadCodeFunc,
) ([]deadCodeFunc, error) {
	packages, err := deadCodeOn(ctx, runner, repoRoot, env, pass, forTests)
	if err != nil {
		return nil, err
	}
	isDeadHere := map[deadCodeFunc]bool{}
	for i := range packages {
		for _, fn := range packages[i].Funcs {
			isDeadHere[fn] = true
		}
	}

	var dead []deadCodeFunc
	for _, fn := range leftovers {
		file := filepath.Join(repoRoot, fn.Position.File)
		isBuilt, err := pass.buildsFile(filepath.Dir(file), filepath.Base(file))
		if err != nil {
			return nil, err
		}
		if !isBuilt || isDeadHere[fn] {
			dead = append(dead, fn)
		}
	}

	return dead, nil
}

// deadCodeOn returns what no program built for pass's system reaches and, with
// tests, no test either, the live ones included.
func deadCodeOn(
	ctx context.Context, runner commandRunner, repoRoot string, env []string,
	pass lintPass, tests bool,
) ([]deadCodePackage, error) {
	runCtx, cancel := context.WithTimeout(ctx, deadCodeTimeout)
	defer cancel()

	// The tool runs on this host and reads the tree as built for the pass's:
	// -exec sets the platform for the tool alone, not for its own build.
	args := []string{"run", "-exec", "env GOOS=" + pass.goos + " GOARCH=" + lintPassArch, deadcodeModule, "-json"}
	if tests {
		args = append(args, "-test", "-tags", strings.Join(pass.buildTags(), ","))
	}
	output, err := runner.Output(runCtx, repoRoot, env, goCommandName, append(args, "./...")...)
	if err != nil {
		return nil, fmt.Errorf("list dead code for %s: %w", pass.goos, err)
	}
	var packages []deadCodePackage
	if err := json.Unmarshal(output, &packages); err != nil {
		return nil, fmt.Errorf("read the dead code listed for %s: %w", pass.goos, err)
	}

	return packages, nil
}
