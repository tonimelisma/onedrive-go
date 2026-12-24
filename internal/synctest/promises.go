package synctest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testedPackages are the directories, from the module's root, of the packages
// whose tests AssertPromisesKept knows by their package's name.
func testedPackages() map[string]string {
	return map[string]string{
		"multisync":   "internal/multisync",
		"sync":        "internal/sync",
		"syncdecide":  "internal/sync/internal/syncdecide",
		"syncexec":    "internal/sync/internal/syncexec",
		"syncobserve": "internal/sync/internal/syncobserve",
		"syncplan":    "internal/sync/internal/syncplan",
		"syncstore":   "internal/sync/syncstore",
	}
}

var validatesLine = regexp.MustCompile(`(?m)^Validates: (.+)$`)

// retiredRequirements are requirements that go with their mechanism, and why
// nothing they promise the user goes with them. A test of one of them alone
// still names the tests that keep the promise.
func retiredRequirements() map[string]string {
	return map[string]string{
		"R-2.8.9": "a planned action is compared with the store before it runs; a step carries what its side " +
			"must still hold (Step.Before), and the executor compares that with the side itself (R-2.8.10)",
	}
}

// AssertPromisesKept checks that what tests of the package pkg promise stays
// proven once they are deleted: gone names each with the tests that take its
// place, as package.Test or package.Test/case. All of them exist, and those
// that stay name every requirement the one that goes names, but for the
// retired ones. A case is text of
// its package's test files or one of played. It returns the names of all tests
// of pkg.
func AssertPromisesKept(t *testing.T, pkg string, gone map[string][]string, played ...string) []string {
	t.Helper()

	requirements, texts := map[string]map[string][]string{}, map[string]string{}
	read := func(name string) map[string][]string {
		if requirements[name] == nil {
			dir, known := testedPackages()[name]
			require.True(t, known, "%s is a package of tests", name)
			requirements[name], texts[name] = testRequirements(t, filepath.Join(moduleRoot(t), dir))
		}

		return requirements[name]
	}
	for name, places := range gone {
		promised, found := read(pkg)[name]
		assert.True(t, found, "%s is a test of %s", name, pkg)
		assert.NotEmpty(t, places, "%s: a promise needs a test that keeps it", name)
		proven := map[string]bool{}
		for _, place := range places {
			test, scenario, _ := strings.Cut(place, "/")
			in, stays, _ := strings.Cut(test, ".")
			names, exists := read(in)[stays]
			assert.True(t, exists, "%s, in the place of %s, is a test", place, name)
			assert.True(t, strings.Contains(texts[in], scenario) || slices.Contains(played, scenario),
				"%s, in the place of %s, is a case", place, name)
			if in == pkg {
				assert.NotContains(t, gone, stays, "%s goes too", place)
			}
			for _, requirement := range names {
				proven[requirement] = true
			}
		}
		for _, requirement := range promised {
			assert.True(t, proven[requirement] || retiredRequirements()[requirement] != "",
				"%s, which %s proves, is proven by none of %v", requirement, name, places)
		}
	}
	names := make([]string, 0, len(read(pkg)))
	for name := range read(pkg) {
		names = append(names, name)
	}

	return names
}

func moduleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err = os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		require.NotEqual(t, dir, up, "no module holds this test")
		dir = up
	}
}

// testRequirements are the requirements each test function in dir names, and
// all that its test files say.
func testRequirements(t *testing.T, dir string) (byTest map[string][]string, text string) {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	require.NoError(t, err)
	byTest = map[string][]string{}
	var all strings.Builder
	for _, name := range files {
		source, err := os.ReadFile(name) //nolint:gosec // this repository's own tests
		require.NoError(t, err)
		all.Write(source)
		file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.ParseComments)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			if !isFunc || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
				continue
			}
			byTest[fn.Name.Name] = []string{}
			for _, tag := range validatesLine.FindAllStringSubmatch(fn.Doc.Text(), -1) {
				byTest[fn.Name.Name] = append(byTest[fn.Name.Name], strings.Split(tag[1], ", ")...)
			}
		}
	}

	return byTest, all.String()
}
