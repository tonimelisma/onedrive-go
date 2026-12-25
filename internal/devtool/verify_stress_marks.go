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

// stressMark, a line of its doc comment, marks a test of the sync tree the
// stress lane runs fifty times under the race detector. When in doubt a test
// is marked: a one-shot pass that runs the worker pool is, whatever its
// subject. The multisync package needs no mark: every one of its tests is
// repeated.
const (
	stressMarkPrefix = "//stress:"
	stressMark       = stressMarkPrefix + "repeat"
)

// readStressMarks reads the marks of the repository's test files, whatever
// their build constraints: the names of the tests marked to repeat, sorted,
// one name once, and an error that names, by file and line, each mark that is
// misspelled or stands on no test of the sync tree.
func readStressMarks(repoRoot string) ([]string, error) {
	var repeated []string
	var problems []error
	tree := strings.TrimSuffix(strings.TrimPrefix(syncTestTree, "./"), "...")
	err := walkRepositoryFiles(repoRoot, func(path, rel string) error {
		if !strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path) //nolint:gosec // path comes from the walk of the repository
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		inTree := strings.HasPrefix(rel, tree)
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
		if !isFunc || !inTree || !isTopLevelTest(fn) {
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
					fset.Position(mark.Pos()), syncTestTree))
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

// isTopLevelTest reports a function go test runs as a test: one without a
// receiver named Test, or Test followed by a character that is not a
// lower-case letter, other than TestMain.
func isTopLevelTest(fn *ast.FuncDecl) bool {
	rest, isTest := strings.CutPrefix(fn.Name.Name, "Test")
	next, _ := utf8.DecodeRuneInString(rest)

	return isTest && fn.Recv == nil && fn.Name.Name != "TestMain" && (rest == "" || !unicode.IsLower(next))
}
