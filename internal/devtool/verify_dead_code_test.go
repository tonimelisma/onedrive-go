package devtool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deadFunc is a function the fake tool reports, by the platform it is dead on:
// no program reaches it and, where untested is set, no test either.
type deadFunc struct {
	goos, file, name string
	untested         bool
}

// deadCodeRunner answers the deadcode command with what is dead on the
// platform it is asked for, in the tool's own JSON.
func deadCodeRunner(t *testing.T, dead []deadFunc) *fakeRunner {
	t.Helper()

	return &fakeRunner{deadCodeFunc: func(args []string) ([]byte, error) {
		packages := []deadCodePackage{}
		for _, fn := range dead {
			if !strings.Contains(strings.Join(args, " "), "GOOS="+fn.goos) || slices.Contains(args, "-test") && !fn.untested {
				continue
			}
			var found deadCodeFunc
			found.Name = fn.name
			found.Position.File, found.Position.Line = fn.file, 7
			packages = append(packages, deadCodePackage{
				Path: repoModulePath + "/" + filepath.ToSlash(filepath.Dir(fn.file)), Funcs: []deadCodeFunc{found},
			})
		}
		output, err := json.Marshal(packages)
		assert.NoError(t, err)

		return output, nil
	}}
}

// Validates: R-6.10.45
func TestDeadCode_AFunctionNoProgramReachesFails(t *testing.T) {
	t.Parallel()

	everywhere := func(file, name string) []deadFunc {
		return []deadFunc{{goos: "linux", file: file, name: name}, {goos: "darwin", file: file, name: name}, {goos: "freebsd", file: file, name: name}}
	}
	withTests := func(dead []deadFunc) []deadFunc {
		for i := range dead {
			dead[i].untested = true
		}
		return dead
	}
	for name, tc := range map[string]struct {
		dead []deadFunc
		want string
	}{
		"a leftover":                                {dead: everywhere("internal/watch/watch.go", "Loop.stopOld"), want: "internal/watch/watch.go:7: Loop.stopOld"},
		"a leftover of the tool":                    {dead: everywhere("cmd/devtool/main.go", "oldFlag"), want: "cmd/devtool/main.go:7: oldFlag"},
		"a leftover only Linux builds":              {dead: []deadFunc{{goos: "linux", file: "internal/watch/old_linux.go", name: "oldLinux"}}, want: "internal/watch/old_linux.go:7: oldLinux"},
		"a function another system uses":            {dead: []deadFunc{{goos: "linux", file: "internal/watch/watch.go", name: "kqueueOnly"}, {goos: "freebsd", file: "internal/watch/watch.go", name: "kqueueOnly"}}},
		"a seam for other packages' tests":          {dead: everywhere("internal/watch/watch_test_seams.go", "StopForTest")},
		"a test-support package":                    {dead: everywhere("internal/watchtest/fake.go", "NewFake")},
		"a live test's helper":                      {dead: everywhere("e2e/helpers.go", "retry")},
		"a Must constructor":                        {dead: everywhere("internal/watch/watch.go", "MustName")},
		"a leftover no test calls either":           {dead: withTests(everywhere("internal/watch/watch.go", "Loop.stopOld")), want: "internal/watch/watch.go:7: Loop.stopOld"},
		"a seam no test calls":                      {dead: withTests(everywhere("internal/watch/watch_test_seams.go", "StopForTest")), want: "internal/watch/watch_test_seams.go:7: StopForTest"},
		"a test-support function no test calls":     {dead: withTests(everywhere("internal/watchtest/fake.go", "NewFake")), want: "internal/watchtest/fake.go:7: NewFake"},
		"a live test's helper no test calls":        {dead: withTests(everywhere("e2e/helpers.go", "retry")), want: "e2e/helpers.go:7: retry"},
		"a Must constructor no test calls":          {dead: withTests(everywhere("internal/watch/watch.go", "MustName")), want: "internal/watch/watch.go:7: MustName"},
		"a helper only another system's tests call": {dead: []deadFunc{{goos: "linux", file: "internal/watchtest/fake.go", name: "NewFake", untested: true}, {goos: "darwin", file: "internal/watchtest/fake.go", name: "NewFake"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			writeOutputBoundaryFixture(t, root, ".golangci.yml", "          deny:\n"+
				"            - pkg: "+repoModulePath+"/internal/watchtest$\n              desc: watchtest is test support; only tests import it\n")
			for _, fn := range tc.dead {
				writeOutputBoundaryFixture(t, root, fn.file, "package p\n")
			}
			var out bytes.Buffer

			err := runDeadCode(t.Context(), deadCodeRunner(t, tc.dead), root, nil, &out, &out)

			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, 1, strings.Count(out.String()+err.Error(), tc.want), "named once")
		})
	}
}

// Validates: R-6.10.45
func TestDeadCode_AToolThatDidNotRunFails(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeOutputBoundaryFixture(t, root, ".golangci.yml", "")
	for name, output := range map[string]string{"no answer": "", "another answer": "no packages"} {
		runner := &fakeRunner{deadCodeFunc: func([]string) ([]byte, error) {
			return []byte(output), nil
		}}
		var out bytes.Buffer
		require.Error(t, runDeadCode(t.Context(), runner, root, nil, &out, &out), name)
	}

	runner := &fakeRunner{deadCodeFunc: func([]string) ([]byte, error) { return nil, assert.AnError }}
	var out bytes.Buffer
	require.ErrorIs(t, runDeadCode(t.Context(), runner, root, nil, &out, &out), assert.AnError)
}

// Validates: R-6.10.45
//
// The packages the rule leaves out are those .golangci.yml keeps to tests.
func TestDeadCode_TestSupportPackagesComeFromTheLintRule(t *testing.T) {
	t.Parallel()

	support, err := testSupportPackages(repoRootForTest(t))
	require.NoError(t, err)
	want := map[string]bool{}
	for _, folder := range []string{"sync/internal/syncfixture", "sync/internal/syncstoretest", "synctest"} {
		want[repoModulePath+"/internal/"+folder] = true
	}
	assert.Equal(t, want, support)
}

// Validates: R-6.10.45
//
// The pinned tool itself, over a module with a leftover of the program and one
// of its tests' helpers: it needs the module proxy the first time.
func TestDeadCode_ThePinnedToolFindsALeftover(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeOutputBoundaryFixture(t, root, ".golangci.yml", "            - pkg: "+repoModulePath+"/internal/watchtest$\n              desc: only tests import it\n")
	writeOutputBoundaryFixture(t, root, "internal/watchtest/fake.go", "package watchtest\n\nfunc New() {}\n\nfunc NewOld() {}\n\nfunc NewLive() {}\n")
	writeOutputBoundaryFixture(t, root, "internal/watch/watch_test.go", watchTest("", "New"))
	writeOutputBoundaryFixture(t, root, "internal/watch/live_test.go", watchTest("//go:build e2e && e2e_full\n\n", "NewLive"))
	writeOutputBoundaryFixture(t, root, "go.mod", fmt.Sprintf("module %s\n\ngo 1.26\n", repoModulePath))
	writeOutputBoundaryFixture(t, root, "main.go", "package main\n\nimport \""+repoModulePath+"/internal/watch\"\n\nfunc main() { watch.Start() }\n")
	writeOutputBoundaryFixture(t, root, "internal/watch/watch.go", "package watch\n\nfunc Start() {}\n\nfunc StopOld() {}\n")
	var out bytes.Buffer

	err := runDeadCode(context.WithoutCancel(t.Context()), ExecRunner{}, root, os.Environ(), &out, &out)

	require.ErrorContains(t, err, "internal/watch/watch.go:5: StopOld")
	assert.NotContains(t, err.Error(), "Start")
	require.ErrorContains(t, err, "internal/watchtest/fake.go:5: NewOld")
	assert.NotContains(t, err.Error(), "NewLive")
	assert.NotContains(t, err.Error(), "fake.go:3")
}

// watchTest is a test file of the fixture's package watch, built under build,
// whose test calls the function helper of package watchtest.
func watchTest(build, helper string) string {
	return build + "package watch\n\nimport (\n\t\"testing\"\n\n\t\"" + repoModulePath +
		"/internal/watchtest\"\n)\n\nfunc Test" + helper + "(*testing.T) { watchtest." + helper + "() }\n"
}
