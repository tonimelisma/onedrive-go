package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-6.2.13
func TestPathRelations(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		p, dir                      string
		below, atOrBelow, scopeHold bool
	}{
		{p: "Docs", dir: "Docs", atOrBelow: true, scopeHold: true},
		{p: "Docs/a.txt", dir: "Docs", below: true, atOrBelow: true, scopeHold: true},
		{p: "Docs2/a.txt", dir: "Docs"},
		{p: "Docs", dir: "Docs/a.txt"},
		// No folder is not the root: only a scope covers everything there.
		{p: "Docs/a.txt", dir: "", scopeHold: true},
		{p: "Docs/a.txt", dir: ".", scopeHold: true},
	} {
		assert.Equal(t, tc.below, IsAncestorPath(tc.dir, tc.p), "%q below %q", tc.p, tc.dir)
		assert.Equal(t, tc.atOrBelow, PathAtOrBelow(tc.p, tc.dir), "%q at or below %q", tc.p, tc.dir)
		assert.Equal(t, tc.scopeHold, PathInScope(tc.p, tc.dir), "scope %q covers %q", tc.dir, tc.p)
	}
}
