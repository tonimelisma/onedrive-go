package sync

import (
	"go/ast"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.3.10
//
// The engine's clock is the sync tree's scheduler as well as its time: every
// goroutine the sync tree's product code starts is started by SyncClock.Go,
// so a test that owns the clock owns when the watch's goroutines, the
// workers, the scan's hash workers, the debounce loop and the socket.io
// reader run. The one go statement is the real clock's own; a goroutine
// group's Go is no way around it, since depguard admits no errgroup.
func TestSyncTree_StartsGoroutinesOnlyThroughTheClock(t *testing.T) {
	t.Parallel()

	var statements []string
	for _, source := range synctest.ProductSources(t, syncTreePackageDirs()...) {
		ast.Inspect(source.File, func(node ast.Node) bool {
			if _, ok := node.(*ast.GoStmt); ok {
				statements = append(statements, filepath.ToSlash(source.Path))
			}
			return true
		})
	}

	assert.Equal(t, []string{"syncdomain/domain_clock.go"}, statements,
		"start a goroutine through the engine's SyncClock.Go, not a go statement")
}
