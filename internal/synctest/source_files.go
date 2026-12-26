package synctest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// SourceFile is one Go file of the product, parsed for a test that holds the
// source to a rule.
type SourceFile struct {
	Path string
	Fset *token.FileSet
	File *ast.File
}

// ProductSources parses the product's Go files in the folders dirs, in name
// order, without their test files and subfolders. A folder without one fails
// the test: a rule checked over no file would pass whatever the code does.
func ProductSources(t *testing.T, dirs ...string) []SourceFile {
	t.Helper()

	fset := token.NewFileSet()
	var sources []SourceFile
	for _, dir := range dirs {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		require.NoError(t, err)
		before := len(sources)
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			require.NoError(t, parseErr)
			sources = append(sources, SourceFile{Path: path, Fset: fset, File: file})
		}
		require.Greater(t, len(sources), before, "no product file in %s", dir)
	}

	return sources
}

// WalkModuleGoFiles calls visit with every Go file of the module, test files
// included (its path, and its slash-separated path relative to the module
// root), skipping hidden directories, vendor and testdata, and returns how
// many it visited.
func WalkModuleGoFiles(t *testing.T, visit func(path, rel string) error) int {
	t.Helper()

	moduleRoot := ModuleRoot(t)
	files := 0
	walkErr := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != moduleRoot && (strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, relErr := filepath.Rel(moduleRoot, path)
		if relErr != nil {
			return fmt.Errorf("relative path of %s: %w", path, relErr)
		}
		files++
		return visit(path, filepath.ToSlash(rel))
	})
	require.NoError(t, walkErr)

	return files
}

// WalkModuleProductFiles is WalkModuleGoFiles without the test code: it
// calls visit with every non-test Go file of the module outside the test-helper
// packages, and returns how many it visited.
func WalkModuleProductFiles(t *testing.T, visit func(path, rel string) error) int {
	t.Helper()

	files := 0
	WalkModuleGoFiles(t, func(path, rel string) error {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(rel, "internal/synctest/") ||
			strings.HasPrefix(rel, "internal/sync/internal/syncfixture/") ||
			strings.HasPrefix(rel, "internal/sync/internal/syncstoretest/") {
			return nil
		}
		files++
		return visit(path, rel)
	})

	return files
}

// ModuleRoot is the module's root directory: the nearest directory above the
// test's working directory, its package's directory, that holds go.mod.
func ModuleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the test's directory")
		dir = parent
	}
}

// StringConstantsOfType maps the name of every constant of the string type
// typeName that file declares to its value, read from the source, so a test
// that must cover every one is checked against the declarations and not
// against a second hand-kept list. file is a path from the module root.
func StringConstantsOfType(t *testing.T, file, typeName string) map[string]string {
	t.Helper()

	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(ModuleRoot(t), file), nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	constants := make(map[string]string)
	for _, decl := range parsed.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			declaredType, ok := value.Type.(*ast.Ident)
			if !ok || declaredType.Name != typeName {
				continue
			}
			for i := range value.Values {
				lit, ok := value.Values[i].(*ast.BasicLit)
				require.True(t, ok, "%s constant %s is not a string literal", typeName, value.Names[i].Name)
				unquoted, unquoteErr := strconv.Unquote(lit.Value)
				require.NoError(t, unquoteErr)
				constants[value.Names[i].Name] = unquoted
			}
		}
	}
	require.NotEmpty(t, constants, "%s declares no %s constant", file, typeName)

	return constants
}
