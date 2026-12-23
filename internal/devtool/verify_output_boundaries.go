package devtool

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path"
	"strconv"
	"strings"
)

const slogImportPath = "log/slog"

// runOutputBoundaries refuses an "error" log attribute flattened to text in
// product code. The other output boundaries (package-level slog, os.Stdout
// and os.Stderr, log.Print) are lint rules: forbidigo in .golangci.yml, with
// an exclusion for the files outputBoundaryFileAllowed allows here too.
func runOutputBoundaries(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "output boundaries", "output boundary check failed",
		func() ([]checkViolation, error) {
			violations, err := findOutputBoundaryViolations(repoRoot)
			if err != nil {
				return nil, err
			}
			prefixes, err := findErrorPrefixViolations(repoRoot)
			if err != nil {
				return nil, err
			}

			return append(violations, prefixes...), nil
		})
}

func findOutputBoundaryViolations(repoRoot string) ([]checkViolation, error) {
	var violations []checkViolation
	fset := token.NewFileSet()

	err := walkRepositoryFiles(repoRoot, func(path, rel string) error {
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		if outputBoundaryFileAllowed(rel) {
			return nil
		}

		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}

		imports := importedPackageNames(file)
		ast.Inspect(file, func(node ast.Node) bool {
			if call, isCall := node.(*ast.CallExpr); isCall && isFlattenedErrorAttr(imports, call) {
				violations = append(violations, checkViolation{
					Location: sourceLocation(fset, rel, call.Pos()),
					Detail:   flattenedErrorAttrMessage,
				})
			}

			return true
		})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk output boundary sources: %w", err)
	}

	return violations, nil
}

func outputBoundaryFileAllowed(rel string) bool {
	if strings.HasSuffix(rel, "_test.go") {
		return true
	}

	if strings.HasPrefix(rel, "cmd/devtool/") ||
		strings.HasPrefix(rel, "internal/devtool/") ||
		strings.HasPrefix(rel, "e2e/") ||
		strings.HasPrefix(rel, "testutil/") {
		return true
	}

	return rel == "internal/cli/root.go" || rel == "internal/cli/format.go"
}

// importedPackageNames is the import path behind each package name file uses:
// an alias where one is given, and nothing for a blank or dot import.
func importedPackageNames(file *ast.File) map[string]string {
	imports := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}

		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "." || name == "_" {
			continue
		}

		imports[name] = importPath
	}

	return imports
}

// flattenedErrorAttrMessage explains the "error" attribute rule. The console
// renders an error value as its plain reason and the log file keeps the full
// chain; a pre-flattened string is shown as given, which printed whole wrap
// chains (delta URLs and cursors included) on the default console.
const flattenedErrorAttrMessage = `slog.String("error", err.Error()) flattens the error; log it as slog.Any("error", err) ` +
	`so the console can show its plain reason`

// isFlattenedErrorAttr matches slog.String("error", x.Error()): an error value
// turned into text at the call. A stored message (a result's ErrMsg) has no
// error value left to log and is allowed.
func isFlattenedErrorAttr(imports map[string]string, call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "String" || len(call.Args) != 2 {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	if !ok || imports[ident.Name] != slogImportPath {
		return false
	}
	key, ok := call.Args[0].(*ast.BasicLit)
	if !ok || key.Kind != token.STRING || key.Value != `"error"` {
		return false
	}
	value, ok := call.Args[1].(*ast.CallExpr)
	if !ok || len(value.Args) != 0 {
		return false
	}
	method, ok := value.Fun.(*ast.SelectorExpr)

	return ok && method.Sel.Name == "Error"
}
