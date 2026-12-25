package devtool

import (
	"context"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// runTestConventions refuses a test the integration tier would never run. The
// other test conventions (testify for failures, no wall-clock sleep, no
// fixed-wait absence assertion) are lint rules: forbidigo in .golangci.yml.
func runTestConventions(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "test conventions", "test convention check failed",
		func() ([]checkViolation, error) { return findTestConventionViolations(repoRoot) })
}

func findTestConventionViolations(repoRoot string) ([]checkViolation, error) {
	var violations []checkViolation
	fset := token.NewFileSet()

	err := walkRepositoryFiles(repoRoot, func(path, rel string) error {
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}
		violations = append(violations, integrationTestNameViolations(fset, rel, file)...)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk test convention sources: %w", err)
	}

	return violations, nil
}

// testMainName is the test binary's entry point, which go test does not run as
// a test.
const testMainName = "TestMain"

// integrationTestNameViolations holds every test of a file built with the
// integration tag to integrationTestPrefix. The integration tier selects its
// tests by that prefix, so a test under any other name would never run there
// and the tier would not say so.
func integrationTestNameViolations(fset *token.FileSet, rel string, file *ast.File) []checkViolation {
	if !fileBuildConstraintNames(file, integrationBuildTag) {
		return nil
	}

	var violations []checkViolation
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		name := fn.Name.Name
		if !isGoTestName(name) || name == testMainName || strings.HasPrefix(name, integrationTestPrefix) {
			continue
		}
		violations = append(violations, checkViolation{
			Location: sourceLocation(fset, rel, fn.Pos()),
			Detail: fmt.Sprintf("%s is in a file built with the %s tag but is not named %s...; "+
				"the integration tier runs -run=^%s and would never run it",
				name, integrationBuildTag, integrationTestPrefix, integrationTestPrefix),
		})
	}

	return violations
}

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

// fileBuildConstraintNames reports whether the file's //go:build constraint
// names tag outside a negation: `integration`, `integration && linux` and
// `linux || integration` do, `!integration` does not, because that file is
// built exactly when the tag is off. A constraint that does not parse names
// nothing here: the go command refuses to build such a file, so the build
// reports it.
func fileBuildConstraintNames(file *ast.File, tag string) bool {
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			if !constraint.IsGoBuild(comment.Text) {
				continue
			}
			expr, err := constraint.Parse(comment.Text)
			if err != nil {
				continue
			}
			if constraintNamesTag(expr, tag, false) {
				return true
			}
		}
	}

	return false
}

// constraintNamesTag walks one constraint expression for tag. negated says
// whether an odd number of ! operators enclose expr.
func constraintNamesTag(expr constraint.Expr, tag string, negated bool) bool {
	switch node := expr.(type) {
	case *constraint.TagExpr:
		return !negated && node.Tag == tag
	case *constraint.NotExpr:
		return constraintNamesTag(node.X, tag, !negated)
	case *constraint.AndExpr:
		return constraintNamesTag(node.X, tag, negated) || constraintNamesTag(node.Y, tag, negated)
	case *constraint.OrExpr:
		return constraintNamesTag(node.X, tag, negated) || constraintNamesTag(node.Y, tag, negated)
	default:
		return false
	}
}
