package syncdecide

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.1.1
//
// A first sync has an item for every file of the drive. Each is forgotten when
// both sides have it, so that what is in memory shrinks with what is left; the
// folders stay, because paths go through them.
func TestWork_ForgetsAFileThatIsAsDecided(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "")
	p.step("here: " + editMakeFolder + " d; put d/a =one; put b =two")
	d, err := p.sync.workOut()
	require.NoError(t, err)
	w := OpenWork(d, syncdomain.SyncBidirectional)
	for steps := w.Ready(); len(steps) > 0; steps = w.Ready() {
		for i := range steps {
			require.NotNil(t, w.Item(steps[i].Item))
			w.Done(&steps[i], &Result{Version: steps[i].Version, Facts: Facts{ID: "new", Hash: steps[i].Source.Facts.Hash}})
			known := w.Item(steps[i].Item) != nil
			assert.Equal(t, steps[i].Type == syncdomain.ItemTypeFolder, known, steps[i].To.Name)
		}
	}
	assert.Empty(t, w.Left())
	assert.Len(t, w.by, 1)
}
