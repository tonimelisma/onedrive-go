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

// runTestConventions refuses a test the integration tier would never run, a
// test wait bounded by a literal duration (verify_test_waits.go), or a
// production use of a test seam. The other test conventions (testify for
// failures, no wall-clock sleep, no fixed-wait absence assertion) are lint
// rules: forbidigo in .golangci.yml.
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
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		isTest := strings.HasSuffix(path, "_test.go")
		if !isTest && isSyncTestSupportFile(rel) {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}
		if isTest {
			violations = append(violations, integrationTestNameViolations(fset, rel, file)...)
			violations = append(violations, literalWaitViolations(fset, rel, file)...)
		} else {
			violations = append(violations, hookSettingViolations(fset, rel, file)...)
		}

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

// isSyncTestSupportFile reports whether rel is a file of a package that holds
// the sync tests' shared support code, which may set a hook like a test file.
func isSyncTestSupportFile(rel string) bool {
	return strings.HasPrefix(rel, "internal/sync/internal/syncfixture/") ||
		strings.HasPrefix(rel, "internal/sync/internal/syncstoretest/")
}

// hooksTypeSuffix ends the name of a hooks type: a package's test seams in
// one value whose zero value is production behavior (engineHooks,
// syncexec.Hooks).
const hooksTypeSuffix = "Hooks"

// hooksFieldNames are the names a struct field holding a hooks value has.
func hooksFieldNames() []string {
	return []string{"hooks", hooksTypeSuffix}
}

// hookSettingViolations holds every place a production file sets a test seam:
// a composite literal of a hooks type with a field in it, or an assignment
// to a field of a hooks value at any depth (x.hooks.F = ...). Production
// code may pass a hooks value through, an empty one included, and read its
// fields; setting one is a test's job (R-6.10.29). The rule is by name, without type
// information: a type whose name ends in Hooks, a field named hooks or Hooks.
func hookSettingViolations(fset *token.FileSet, rel string, file *ast.File) []checkViolation {
	var violations []checkViolation
	report := func(node ast.Node, message string) {
		violations = append(violations, checkViolation{
			Location: sourceLocation(fset, rel, node.Pos()),
			Detail:   message,
		})
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if name := typeExprName(node.Type); strings.HasSuffix(name, hooksTypeSuffix) && len(node.Elts) > 0 {
				report(node, fmt.Sprintf("%s is a hooks type: only test files may build one with a field set; "+
					"production passes the zero value", name))
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if field, ok := hooksFieldAssigned(lhs); ok {
					report(lhs, fmt.Sprintf("%s is a test seam: only test files may assign a field of a hooks value", field))
				}
			}
		}

		return true
	})

	return violations
}

// typeExprName is the name of a composite literal's type: T, pkg.T, or empty
// for any other form.
func typeExprName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	default:
		return ""
	}
}

// hooksFieldAssigned reports whether lhs is a field of a hooks value, at any
// depth (x.hooks.F, x.Hooks.F, x.hooks.observe.F), and names it from the
// hooks field down.
func hooksFieldAssigned(lhs ast.Expr) (string, bool) {
	field, ok := lhs.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	path := field.Sel.Name
	for holder, ok := field.X.(*ast.SelectorExpr); ok; holder, ok = holder.X.(*ast.SelectorExpr) {
		path = holder.Sel.Name + "." + path
		for _, name := range hooksFieldNames() {
			if holder.Sel.Name == name {
				return path, true
			}
		}
	}

	return "", false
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
