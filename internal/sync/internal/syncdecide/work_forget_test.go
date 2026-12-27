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

// Validates: R-6.1.1
//
// One decision is played through for the forecast and carried out after: the
// first changes nothing for the second.
func TestOpenWork_LeavesTheDecisionAsItIs(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "")
	p.step("here: " + editMakeFolder + " d; put d/a =one; put b =two")
	d, err := p.sync.workOut()
	require.NoError(t, err)
	var runs [2][]Step
	for run := range runs {
		w := OpenWork(d, syncdomain.SyncBidirectional)
		for steps := w.Ready(); len(steps) > 0; steps = w.Ready() {
			runs[run] = append(runs[run], steps...)
			for i := range steps {
				w.Done(&steps[i], &Result{Version: steps[i].Version, Facts: Facts{ID: "new", Hash: steps[i].Source.Facts.Hash}})
			}
		}
		assert.Empty(t, w.Left())
	}
	assert.Len(t, runs[0], 3)
	assert.Equal(t, runs[0], runs[1])
}

// Validates: R-2.17.6
//
// b was moved here to c, the name OneDrive gave a. b gets a conflict name on
// both sides, and its move here ends first, so the step on OneDrive knows b by
// the new name when it ends. The name c is free all the same, and a gets it.
func TestWork_AStepFreesTheNameItStartedWith(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "a b")
	p.step("onedrive: mv a c")
	p.step("here: mv b c")
	d, err := p.sync.workOut()
	require.NoError(t, err)
	w := OpenWork(d, syncdomain.SyncBidirectional)
	var done []Step
	for steps := w.Ready(); len(steps) > 0; steps = w.Ready() {
		for i := range steps {
			step := &steps[i]
			x := w.Item(step.Item)
			step.Before, step.Source = x.Sides[step.Side], x.Sides[step.Side.Other()]
			w.Done(step, &Result{Version: step.Version, Facts: step.Before.Facts})
			done = append(done, *step)
		}
	}
	assert.Empty(t, w.Left())
	require.Len(t, done, 3)
	assert.Equal(t, []Side{Here, OneDrive, Here}, []Side{done[0].Side, done[1].Side, done[2].Side})
	assert.Equal(t, "a", done[2].Before.Place.Name)
	assert.Equal(t, "c", done[2].To.Name)
}
