package sync

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// detachedContextPackages are the packages whose shutdown paths the watch
// control plane bounds, the sync tree's and multisync: a store write detached from cancellation and left
// without a deadline is a wait nothing bounds, under a stop bound that
// assumes every such wait has one.
func detachedContextPackages() []string {
	return append(syncTreePackageDirs(), filepath.Join("..", "multisync"))
}

// syncTreePackageDirs are the directories of the sync tree's product
// packages, from this one: the engine's first.
func syncTreePackageDirs() []string {
	return []string{
		".", "syncdomain", "syncshortcut", "syncstore",
		filepath.Join("internal", "syncdecide"), filepath.Join("internal", "syncobserve"), filepath.Join("internal", "syncexec"),
		filepath.Join("internal", "syncsched"),
	}
}

// syncTreeTestSupportDirs are the sync tree's packages that only tests
// import: fixtures, which the source checks over product code leave out.
func syncTreeTestSupportDirs() []string {
	return []string{filepath.Join("internal", "syncfixture"), filepath.Join("internal", "syncstoretest")}
}

// The source checks over the sync tree's product code read every product
// package of it: a package the list leaves out is a package no check reads.
//
// Validates: R-6.3.10
func TestSyncTreePackageDirs_NameEveryProductPackage(t *testing.T) {
	t.Parallel()

	support := make(map[string]bool)
	for _, dir := range syncTreeTestSupportDirs() {
		support[dir] = true
	}
	var found []string
	for _, pattern := range []string{"*.go", filepath.Join("*", "*.go"), filepath.Join("internal", "*", "*.go")} {
		paths, err := filepath.Glob(pattern)
		require.NoError(t, err)
		for _, path := range paths {
			dir := filepath.Dir(path)
			if !strings.HasSuffix(path, "_test.go") && !support[dir] {
				found = append(found, dir)
			}
		}
	}

	assert.ElementsMatch(t, syncTreePackageDirs(), uniqueStrings(found))
}

// uniqueStrings is values without repeats, in first-seen order.
func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}

	return unique
}

// unboundedDetachedContexts returns the context.WithoutCancel calls in file
// that are not the first argument of a context.WithTimeout,
// context.WithTimeoutCause, context.WithDeadline or context.WithDeadlineCause
// call: the one form that detaches from cancellation and bounds the result in
// the same expression.
func unboundedDetachedContexts(file *ast.File) []token.Pos {
	bounded := make(map[*ast.CallExpr]bool)
	var detached []*ast.CallExpr
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isBoundingContextCall(call) && len(call.Args) > 0 {
			if inner, isCall := call.Args[0].(*ast.CallExpr); isCall && isContextCall(inner, "WithoutCancel") {
				bounded[inner] = true
			}
		}
		if isContextCall(call, "WithoutCancel") {
			detached = append(detached, call)
		}
		return true
	})

	var unbounded []token.Pos
	for _, call := range detached {
		if !bounded[call] {
			unbounded = append(unbounded, call.Pos())
		}
	}
	return unbounded
}

// isBoundingContextCall reports a call that gives its first argument a
// deadline.
func isBoundingContextCall(call *ast.CallExpr) bool {
	for _, name := range []string{"WithTimeout", "WithTimeoutCause", "WithDeadline", "WithDeadlineCause"} {
		if isContextCall(call, name) {
			return true
		}
	}

	return false
}

func isContextCall(call *ast.CallExpr, name string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "context"
}

// Every context the engine and the watch control plane detach from
// cancellation carries a deadline, so the bound on a drive's stop rests on
// waits that are themselves bounded.
//
// Validates: R-6.3.9
func TestDetachedContexts_AlwaysCarryADeadline(t *testing.T) {
	t.Parallel()

	for _, source := range synctest.ProductSources(t, detachedContextPackages()...) {
		for _, pos := range unboundedDetachedContexts(source.File) {
			if stopArmedDetaches()[source.Path+":"+enclosingFunction(source.File, pos)] {
				continue
			}
			assert.Failf(t, "detached context without a deadline",
				"%s: wrap context.WithoutCancel in context.WithTimeout or context.WithDeadline", source.Fset.Position(pos))
		}
	}
}

// stopArmedDetaches names, by file and function, the detaches whose deadline
// is armed when the run's context ends rather than in the same expression:
// the context a live completion is applied on, which the run's cancel does
// not cut and which ends at the stop's one deadline from that cancel on. The
// context a store transaction begins on has no deadline either: the caller's
// context ends it until the transaction has begun. After that each statement
// runs on the caller's context, and a commit waits for a lock no longer than
// SQLite's busy_timeout.
func stopArmedDetaches() map[string]bool {
	return map[string]bool{
		filepath.Join("internal", "syncexec", "worker.go") + ":DetachedAtStopContext": true,
		filepath.Join("syncstore", "tx.go") + ":beginTx":                              true,
	}
}

// enclosingFunction is the name of the function declaration of file that
// holds pos, or "" outside every one.
func enclosingFunction(file *ast.File, pos token.Pos) string {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos < fn.End() {
			return fn.Name.Name
		}
	}

	return ""
}

// The rule above accepts only the bounded form.
//
// Validates: R-6.3.9
func TestUnboundedDetachedContexts_FlagsOnlyTheUnboundedForm(t *testing.T) {
	t.Parallel()

	const source = `package p

import (
	"context"
	"time"
)

func f(ctx context.Context) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = bounded
	byDeadline, stop := context.WithDeadline(context.WithoutCancel(ctx), time.Now())
	defer stop()
	_ = byDeadline
	withCause, end := context.WithTimeoutCause(context.WithoutCancel(ctx), time.Second, errFixture)
	defer end()
	_ = withCause
	unbounded := context.WithoutCancel(ctx)
	_ = unbounded
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	require.NoError(t, err)

	unbounded := unboundedDetachedContexts(file)

	require.Len(t, unbounded, 1)
	assert.Equal(t, 18, fset.Position(unbounded[0]).Line)
}

// detachSiteAllowed names, by file and function, the places in the sync
// tree's product code that may detach from cancellation by hand: the one
// helper every store wait after a run's context ended goes through
// (syncexec.DetachedStoreContext, under RunDetachedStoreAccess and
// RunDetachedStoreAccessUntil), the store's own close, which runs after
// every run is over and checkpoints under its own bound, and the begin of a
// store transaction, which only the store ends: the caller's context ends the
// wait to begin and each statement, but not the transaction. Every other detach
// takes the helper, so a stopping run's waits share the stop's one deadline.
func detachSiteAllowed() map[string]bool {
	return map[string]bool{
		filepath.Join("internal", "syncexec", "worker.go") + ":DetachedStoreContext":  true,
		filepath.Join("internal", "syncexec", "worker.go") + ":DetachedAtStopContext": true,
		filepath.Join("syncstore", "store.go") + ":Close":                             true,
		filepath.Join("syncstore", "tx.go") + ":beginTx":                              true,
	}
}

// handMadeDetaches returns, as "<function>", the functions of file that call
// context.WithoutCancel, once per call.
func handMadeDetaches(file *ast.File) []string {
	var sites []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, isCall := node.(*ast.CallExpr)
			if isCall && isContextCall(call, "WithoutCancel") {
				sites = append(sites, fn.Name.Name)
			}
			return true
		})
	}

	return sites
}

// contextsFromNothing returns the context.Background and context.TODO calls in
// file: each is detached from every caller, and no list allows one.
func contextsFromNothing(file *ast.File) []token.Pos {
	var made []token.Pos
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if ok && (isContextCall(call, "Background") || isContextCall(call, "TODO")) {
			made = append(made, call.Pos())
		}
		return true
	})

	return made
}

// Every store wait the sync tree detaches from cancellation goes through the
// one helper, so once a run's context ended its waits share the stop's one
// deadline instead of each taking a bound of its own. A context made from
// nothing is a detach that names no caller, so there is none.
//
// Validates: R-6.3.9
func TestDetachedContexts_TheSyncTreeDetachesOnlyThroughTheOneHelper(t *testing.T) {
	t.Parallel()

	allowed := detachSiteAllowed()
	seen := make(map[string]bool, len(allowed))
	for _, source := range synctest.ProductSources(t, syncTreePackageDirs()...) {
		for _, pos := range contextsFromNothing(source.File) {
			assert.Failf(t, "context made from nothing",
				"%s: take the caller's context, or detach from it with context.WithoutCancel", source.Fset.Position(pos))
		}
		for _, function := range handMadeDetaches(source.File) {
			site := source.Path + ":" + function
			seen[site] = true
			assert.True(t, allowed[site],
				"%s detaches by hand: run the store wait through syncexec.RunDetachedStoreAccess or, after the run's context ended, the stop's deadline (runStoppedStoreAccess)", site)
		}
	}
	for site := range allowed {
		assert.True(t, seen[site], "the allowed site %s no longer detaches: remove it from the list", site)
	}
}

// The scan above finds a hand-made detach in the function that makes it.
//
// Validates: R-6.3.9
func TestHandMadeDetaches_NamesTheFunctionOfEachDetach(t *testing.T) {
	t.Parallel()

	const source = `package p

import (
	"context"
	"time"
)

func helper(ctx context.Context) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = bounded
}

func clean(ctx context.Context) {
	_ = ctx
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	require.NoError(t, err)

	assert.Equal(t, []string{"helper"}, handMadeDetaches(file))
}

// The scan finds a context made from nothing wherever it stands.
//
// Validates: R-6.3.9
func TestContextsFromNothing_FindsBothForms(t *testing.T) {
	t.Parallel()

	const source = `package p

import "context"

var root = context.Background()

func f(ctx context.Context) {
	_, cancel := context.WithCancel(context.TODO())
	defer cancel()
	_ = context.WithoutCancel(ctx)
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	require.NoError(t, err)

	var lines []int
	for _, pos := range contextsFromNothing(file) {
		lines = append(lines, fset.Position(pos).Line)
	}
	assert.Equal(t, []int{5, 8}, lines)
}
