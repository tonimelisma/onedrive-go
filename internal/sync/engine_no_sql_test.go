package sync

import (
	"go/ast"
	"go/token"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The store owns the schema and every read the engine plans from
// (sync-store.md, ReadPlanningSnapshot): no production file of the engine
// package carries SQL text, so a read the engine needs is a store method, not
// a query the engine runs.
//
// Validates: R-2.1.3
func TestEngineSources_CarryNoSQL(t *testing.T) {
	t.Parallel()

	// A string literal holds SQL when it carries an upper-case keyword of a
	// statement or of its table clause.
	sqlPattern := regexp.MustCompile(`\b(SELECT|FROM|WHERE|INSERT\s+INTO|DELETE\s+FROM|UPDATE\s+\w+\s+SET|CREATE\s+(TEMP\s+)?TABLE)\b`)
	for _, source := range synctest.ProductSources(t, ".") {
		ast.Inspect(source.File, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if ok && lit.Kind == token.STRING && sqlPattern.MatchString(lit.Value) {
				assert.Fail(t, "SQL in the engine", "%s: %s", source.Fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
}
