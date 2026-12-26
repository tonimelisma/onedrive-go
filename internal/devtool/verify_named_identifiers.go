package devtool

import (
	"cmp"
	"context"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// goNamePattern is a word written as a Go name of more than one part:
	// two lower-case letters somewhere, and a capital after a lower-case
	// letter or digit. A single word is as likely prose or a column.
	goNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]*[a-z0-9][A-Z][A-Za-z0-9]*$`)
	lowerPairs    = regexp.MustCompile(`[a-z]{2}`)
	// goTestNamePattern is the name of a test, a benchmark or a fuzz target,
	// whatever follows the prefix: design docs cite them as evidence.
	goTestNamePattern = regexp.MustCompile(`^(?:Test|Benchmark|Fuzz)[A-Z0-9_][A-Za-z0-9_]*$`)

	// docNamePattern is a code span that is one name, qualified or not, with
	// or without the pointer's star and the call's parentheses.
	docNamePattern = regexp.MustCompile("`\\*?([A-Za-z_][A-Za-z0-9_]*(?:\\.[A-Za-z_][A-Za-z0-9_]*)*)(?:\\(\\))?`")
	// commentNamePattern is a name in a comment that is followed by "(", or
	// stands alone in parentheses.
	commentNamePattern = regexp.MustCompile(
		`\(([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)\)|([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)\(`)

	wordPattern       = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	quotedWordPattern = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)\\?"`)
)

// runNamedIdentifiers fails when a design doc or a Go comment names a Go
// identifier the source does not hold: one that was renamed or deleted, and
// whose reader now looks for it in vain. The decision records, the dated
// analyses and the incident ledger name what was there at their time and are
// not read.
func runNamedIdentifiers(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "named identifiers",
		"named identifier check failed; name the code that does this now",
		func() ([]checkViolation, error) { return findDeadNames(repoRoot) })
}

// sourceNames are the names the Go files hold.
type sourceNames struct {
	// known are the identifiers of every Go file, and the words of the
	// strings (addStringWords): a Graph field, an error code or a column is
	// written there, not declared. A test's name in a string is not its
	// declaration, so it is no evidence that the test exists.
	known map[string]bool
	// foreign are the packages of other modules, by the name they are
	// qualified with: their identifiers are not this repository's to hold.
	foreign map[string]bool
}

// namedText is a piece of text that may name code, and where it starts.
type namedText struct {
	rel  string
	line int
	text string
}

// findDeadNames returns the Go names in design docs and Go comments that no Go
// file holds.
func findDeadNames(repoRoot string) ([]checkViolation, error) {
	names := sourceNames{known: map[string]bool{}, foreign: map[string]bool{}}
	var docs, comments []namedText

	err := walkRepositoryFiles(repoRoot, func(file, rel string) error {
		isGo := strings.HasSuffix(rel, ".go")
		isDoc := strings.HasPrefix(rel, designDocsDir+"/") && strings.HasSuffix(rel, ".md")
		if !isGo && !isDoc {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if isDoc {
			docs = append(docs, namedText{rel: rel, line: 1, text: string(data)})
			return nil
		}
		comments = append(comments, names.readGoFile(rel, data)...)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan for named identifiers: %w", err)
	}

	var violations []checkViolation
	for _, doc := range docs {
		violations = append(violations, names.deadIn(doc, docNamePattern)...)
	}
	for _, comment := range comments {
		violations = append(violations, names.deadIn(comment, commentNamePattern)...)
	}
	slices.SortStableFunc(violations, func(a, b checkViolation) int { return cmp.Compare(a.Location, b.Location) })

	return violations, nil
}

// readGoFile adds the names the Go file at rel holds and returns its comments.
func (n *sourceNames) readGoFile(rel string, source []byte) []namedText {
	fset := token.NewFileSet()
	file := fset.AddFile(rel, fset.Base(), len(source))
	var (
		s        scanner.Scanner
		comments []namedText
	)
	n.addForeignPackages(rel, source)
	// A file that does not scan does not build either, which is reported
	// where it is built.
	s.Init(file, source, nil, scanner.ScanComments)
	for {
		pos, tok, literal := s.Scan()
		if tok == token.EOF {
			return comments
		}
		if tok == token.IDENT {
			n.known[literal] = true
		}
		if tok == token.COMMENT {
			comments = append(comments, namedText{rel: rel, line: file.Line(pos), text: literal})
		}
		if tok == token.STRING {
			n.addStringWords(rel, literal)
		}
	}
}

// addStringWords adds the words of a string: all of them, but of a test's only
// those a JSON body quotes, since a test's messages name code too.
func (n *sourceNames) addStringWords(rel, literal string) {
	words := wordPattern.FindAllString(literal, -1)
	if strings.HasSuffix(rel, "_test.go") {
		words = nil
		for _, quoted := range quotedWordPattern.FindAllStringSubmatch(literal[1:len(literal)-1], -1) {
			words = append(words, quoted[1])
		}
	}
	for _, word := range words {
		if !goTestNamePattern.MatchString(word) {
			n.known[word] = true
		}
	}
}

// addForeignPackages notes the packages the file imports from elsewhere.
func (n *sourceNames) addForeignPackages(rel string, source []byte) {
	file, err := parser.ParseFile(token.NewFileSet(), rel, source, parser.ImportsOnly)
	if err != nil {
		return // reported where the file is built
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err == nil && imported != repoModulePath && !strings.HasPrefix(imported, repoModulePath+"/") {
			n.foreign[path.Base(imported)] = true
		}
	}
}

// deadIn returns the names pattern finds in text that no Go file holds.
func (n *sourceNames) deadIn(text namedText, pattern *regexp.Regexp) []checkViolation {
	var dead []checkViolation
	for _, at := range pattern.FindAllStringSubmatchIndex(text.text, -1) {
		start, end := at[2], at[3]
		if start < 0 {
			start, end = at[4], at[5]
		}
		parts := strings.Split(text.text[start:end], ".")
		if len(parts) > 1 && n.foreign[parts[0]] {
			continue
		}
		for _, name := range parts {
			if n.known[name] || !namesGoCode(name) {
				continue
			}
			line := text.line + strings.Count(text.text[:start], "\n")
			dead = append(dead, checkViolation{Location: fmt.Sprintf("%s:%d", text.rel, line), Detail: name})
		}
	}

	return dead
}

// namesGoCode reports whether a word can only be meant as a Go name.
func namesGoCode(name string) bool {
	return goTestNamePattern.MatchString(name) || goNamePattern.MatchString(name) && lowerPairs.MatchString(name)
}
