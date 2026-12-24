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

// Whether the stress lane runs a test of the sync tree fifty times under the
// race detector is a decision, stated on the test itself by one mark in its
// doc comment:
//
//	//stress:repeat
//	//stress:once <what the test is about, in a few words>
//
// A test whose name speaks of concurrency (stressNameNeedsMark) must hold
// one, so a new one cannot be forgotten; any other test of the tree may. When
// in doubt a test is repeated: a one-shot pass that runs the worker pool is,
// whatever its subject. The multisync package needs no mark: every one of its
// tests is repeated.
const (
	stressMarkPrefix = "//stress:"
	stressMarkRepeat = "repeat"
	stressMarkOnce   = "once"
)

// stressNameNeedsMark reports a test whose name speaks of concurrency: by its
// start the families of the watch's entry, loop and observers, of the write
// coalescing timers and the real clock, of one-shot and of the worker pool,
// and by the words of shutdown, draining, concurrency and cancellation
// anywhere. The name decides only that the test says which it is.
func stressNameNeedsMark(test string) bool {
	hasPrefix := func(prefix string) bool { return strings.HasPrefix(test, prefix) }
	holds := func(word string) bool { return strings.Contains(test, word) }

	return slices.ContainsFunc([]string{
		"TestRunWatch", "TestPhase0_RunWatch", "TestWatch", "TestRemoteObserverWatch",
		"TestHandleWrite", "TestRealClock", "TestOneShot", "TestWorkerPool",
	}, hasPrefix) || slices.ContainsFunc([]string{"Shutdown", "Drain", "Concurren", "Cancel"}, holds)
}

// readStressMarks reads the marks of the repository's test files, whatever
// their build constraints: the names of the tests marked to repeat, sorted,
// one name once, and an error that names, by file and line, each mark that
// says nothing readable or stands on no test of the sync tree, and each test
// of the tree that needs a mark and holds none.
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
		marks := stressMarksIn(fn.Doc)
		for _, mark := range marks {
			onTest[mark] = true
		}
		isRepeated, err := stressMarkOfTest(fset, fn, marks)
		if err != nil {
			problems = append(problems, err)
		}
		if isRepeated {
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

// stressMarkOfTest reports whether marks, those of test's doc comment, say to
// repeat it, or what is wrong with them.
func stressMarkOfTest(fset *token.FileSet, test *ast.FuncDecl, marks []*ast.Comment) (repeated bool, err error) {
	name := test.Name.Name
	if len(marks) == 0 {
		if !stressNameNeedsMark(name) {
			return false, nil
		}

		return false, fmt.Errorf("%s: %s speaks of concurrency by its name and holds no stress mark: end its doc comment "+
			"with %s%s, or with %s%s and what the test is about", fset.Position(test.Pos()), name,
			stressMarkPrefix, stressMarkRepeat, stressMarkPrefix, stressMarkOnce)
	}
	if len(marks) > 1 {
		return false, fmt.Errorf("%s: %s holds two stress marks", fset.Position(marks[1].Pos()), name)
	}

	verb, subject, _ := strings.Cut(strings.TrimPrefix(marks[0].Text, stressMarkPrefix), " ")
	hasSubject := strings.TrimSpace(subject) != ""
	if (verb == stressMarkRepeat && !hasSubject) || (verb == stressMarkOnce && hasSubject) {
		return verb == stressMarkRepeat, nil
	}

	return false, fmt.Errorf("%s: %s holds the stress mark %q, which is neither %s nor %s with what the test is about",
		fset.Position(marks[0].Pos()), name, marks[0].Text, stressMarkRepeat, stressMarkOnce)
}

// isTopLevelTest reports a function go test runs as a test: one without a
// receiver named Test, or Test followed by a character that is not a
// lower-case letter, other than TestMain.
func isTopLevelTest(fn *ast.FuncDecl) bool {
	rest, isTest := strings.CutPrefix(fn.Name.Name, "Test")
	next, _ := utf8.DecodeRuneInString(rest)

	return isTest && fn.Recv == nil && fn.Name.Name != "TestMain" && (rest == "" || !unicode.IsLower(next))
}
