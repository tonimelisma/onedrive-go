package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-2.8.6
//
// New content goes into a file on OneDrive while that file is deleted there. It
// belongs in a new one now, so the running step cannot end well.
func TestWork_EndsAWriteIntoAFileThatIsGone(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "b")
	p.step("here: put b =two")
	require.NoError(t, p.sync.decide())
	steps := p.sync.work.Ready()
	require.Len(t, steps, 1)
	require.Equal(t, Write, steps[0].Kind)

	p.step("onedrive: rm b")
	require.NoError(t, p.sync.decide())
	assert.False(t, p.sync.work.Resume(&steps[0]), "the new content needs a new file there")
}

// Validates: R-2.8.6
//
// A new file comes down into a folder that is deleted here. The step has nowhere to put
// it, wherever the file belongs now.
func TestWork_EndsANewFileWhoseFolderIsGone(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/k")
	p.step("onedrive: put d/new =one")
	require.NoError(t, p.sync.decide())
	steps := p.sync.work.Ready()
	require.Len(t, steps, 1)
	require.Equal(t, Make, steps[0].Kind)

	p.step("here: rm d/k; rm d")
	require.NoError(t, p.sync.decide())
	assert.False(t, p.sync.work.Resume(&steps[0]))
}

// Validates: R-2.8.6
//
// A decision made while a file goes up is told of that step. The step goes on
// while its content is still what belongs there, also when the file has moved, and
// is not wanted once the file has other content or is gone.
func TestWork_ResumesTheStepThatIsStillWanted(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		meanwhile string
		wanted    bool
	}{
		{"put c =two", true}, {"mv b d/b2", true}, {"put b =three", false}, {"rm b", false},
	} {
		t.Run(c.meanwhile, func(t *testing.T) {
			t.Parallel()

			p := newPlay(t, 1, "d/k")
			p.step("here: put b =one")
			require.NoError(t, p.sync.decide())
			steps := p.sync.work.Ready()
			require.Len(t, steps, 1)
			running := &steps[0]

			p.step("here: " + c.meanwhile)
			require.NoError(t, p.sync.decide())
			w := p.sync.work
			assert.Equal(t, c.wanted, w.Resume(running))

			ready := w.Ready()
			assert.False(t, slices.ContainsFunc(ready, func(s Step) bool { return s.Item == running.Item }), "it is not begun again")
			assert.Equal(t, c.meanwhile == "put c =two", len(ready) == 1, "the rest goes on")
			if c.wanted {
				w.Done(running, &Result{Version: running.Version, Facts: Facts{ID: "new", Hash: running.Source.Facts.Hash}})
				after := w.Ready()
				assert.Equal(t, c.meanwhile == "mv b d/b2", len(after) == 1 && after[0].Kind == Move, "then it goes where it belongs")
			}
		})
	}
}

// Validates: R-2.8.6, R-2.17.6
//
// b moves here while it goes up, and another file is put at its name. The other
// one waits for the step that goes on, and has its turn when that is done.
func TestWork_AResumedStepFreesItsName(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/k")
	p.step("here: put b =one")
	require.NoError(t, p.sync.decide())
	running := p.sync.work.Ready()
	require.Len(t, running, 1)

	p.step("here: mv b d/b2; put b =two")
	require.NoError(t, p.sync.decide())
	w := p.sync.work
	require.True(t, w.Resume(&running[0]))
	for steps := append(w.Ready(), running...); len(steps) > 0; steps = w.Ready() {
		for i := range steps {
			w.Done(&steps[i], &Result{Version: steps[i].Version, Facts: Facts{ID: steps[i].To.Name, Hash: steps[i].Source.Facts.Hash}})
		}
	}
	assert.Empty(t, w.Left())
}
