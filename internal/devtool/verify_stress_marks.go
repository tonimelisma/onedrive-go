package devtool

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// stressMark, a line of its doc comment, marks a test of stressMarkedTargets
// that the stress lane runs fifty times under the race detector: one of what
// goroutines do to each other, as in a watch, a reload, the control socket, the
// fan-out to workers, drives or shared folders, a panic boundary, a
// cancellation or a shutdown. When in doubt a test is marked. A one-shot sync
// checked by the state it ends in is not, though workers run in it: the
// full race tier runs it once a night.
const (
	stressMarkPrefix = "//stress:"
	stressMark       = stressMarkPrefix + "repeat"
)

// readStressMarks reads the marks of the repository's test files, whatever
// their build constraints: the names of the tests marked to repeat, sorted,
// one name once, and an error that names, by file and line, each mark that is
// misspelled or stands on no test of stressMarkedTargets.
func readStressMarks(repoRoot string) ([]string, error) {
	var repeated []string
	var problems []error
	err := walkRepositoryFiles(repoRoot, func(path, rel string) error {
		if !strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		inTree := slices.ContainsFunc(stressMarkedTargets(), func(target string) bool {
			return strings.HasPrefix(rel, strings.TrimSuffix(strings.TrimPrefix(target, "./"), "..."))
		})
		if !inTree && !bytes.Contains(source, []byte("\n"+stressMarkPrefix)) {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, source, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		tests, fileProblems := stressMarksOfFile(fset, file, inTree)
		repeated = append(repeated, tests...)
		problems = append(problems, fileProblems...)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read stress marks: %w", err)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	slices.Sort(repeated)

	return slices.Compact(repeated), nil
}

// stressMarksOfFile is readStressMarks for one parsed test file.
func stressMarksOfFile(fset *token.FileSet, file *ast.File, inTree bool) (repeated []string, problems []error) {
	onTest := map[*ast.Comment]bool{}
	for _, decl := range file.Decls {
		fn, isFunc := decl.(*ast.FuncDecl)
		if !isFunc || !inTree || fn.Recv != nil || !isGoTestName(fn.Name.Name) || fn.Name.Name == testMainName {
			continue
		}
		for _, mark := range stressMarksIn(fn.Doc) {
			onTest[mark] = true
			if mark.Text != stressMark {
				problems = append(problems, fmt.Errorf("%s: %s holds the stress mark %q; the one mark is %s",
					fset.Position(mark.Pos()), fn.Name.Name, mark.Text, stressMark))
				continue
			}
			repeated = append(repeated, fn.Name.Name)
		}
	}
	for _, group := range file.Comments {
		for _, mark := range stressMarksIn(group) {
			if !onTest[mark] {
				problems = append(problems, fmt.Errorf("%s: a stress mark stands in the doc comment of a test of %s only",
					fset.Position(mark.Pos()), strings.Join(stressMarkedTargets(), " or ")))
			}
		}
	}

	return repeated, problems
}

// stressMarksIn are the marks of one comment group, none for no group.
func stressMarksIn(group *ast.CommentGroup) []*ast.Comment {
	if group == nil {
		return nil
	}
	var marks []*ast.Comment
	for _, comment := range group.List {
		if strings.HasPrefix(comment.Text, stressMarkPrefix) {
			marks = append(marks, comment)
		}
	}

	return marks
}

// testMainName is the test binary's entry point, which go test does not run as
// a test.
const testMainName = "TestMain"

// isGoTestName reports whether go test runs a function of this name as a test:
// Test, then nothing or a character that is not a lower-case letter.
func isGoTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(rest)

	return rest == "" || !unicode.IsLower(first)
}
