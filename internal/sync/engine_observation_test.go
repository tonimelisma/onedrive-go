package sync

import (
	"go/ast"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Every goroutine the watch starts for observation, and every callback an
// observer runs on its own goroutine, reaches the run through an observation
// and its send-only outputs: none of them names the runtime, whose
// scheduler, ledgers and timers belong to the loop goroutine.
func TestObservation_OffLoopGoroutinesNeverHoldTheRuntime(t *testing.T) {
	t.Parallel()

	checked := 0
	for _, source := range synctest.ProductSources(t, ".") {
		ast.Inspect(source.File, func(n ast.Node) bool {
			for _, arg := range offLoopCallbacks(n) {
				checked++
				ast.Inspect(arg, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok {
						assert.NotContains(t, []string{"rt", "flow"}, id.Name,
							"%s: an off-loop goroutine names %q", source.Fset.Position(id.Pos()), id.Name)
					}
					return true
				})
			}
			return true
		})
	}
	assert.GreaterOrEqual(t, checked, 6,
		"the observation goroutines, the watch's listing and its deadline, and the change mark were found")
}

// offLoopCallbacks are the expressions of n that run off the loop goroutine:
// the function of a goroutine start, and the observer callbacks the
// observers' inputs carry.
func offLoopCallbacks(n ast.Node) []ast.Expr {
	switch node := n.(type) {
	case *ast.CallExpr:
		if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "start" {
			return node.Args[len(node.Args)-1:]
		}
	case *ast.KeyValueExpr:
		if key, ok := node.Key.(*ast.Ident); ok &&
			(key.Name == "Observe" || key.Name == "UntilFullCheck" || key.Name == "Changed") {
			return []ast.Expr{node.Value}
		}
	}
	return nil
}
