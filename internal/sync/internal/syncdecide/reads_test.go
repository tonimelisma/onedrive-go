package syncdecide

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// Validates: R-2.4.20
//
// A listing from before a folder went still shows it and all that was in it.
func TestRecognize_ADeletedFolderCostsOneRead(t *testing.T) {
	t.Parallel()

	start := "d/x"
	for i := range 50 {
		start += fmt.Sprintf(" d/f%d", i)
	}
	p := newPlay(t, 1, start)
	old := p.w.sides[OneDrive].list()
	p.step("here: mv d e")
	p.settle()
	p.step("onedrive: rm e")
	p.sync.serve = &old
	require.NoError(t, p.sync.decide())
	require.Len(t, p.sync.reads, 1)
}
