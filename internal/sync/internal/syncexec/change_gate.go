package syncexec

import (
	"context"
	"fmt"
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ChangeGate keeps a look and a change of either side apart. A step that a
// worker has is taken to be changing its side, except while it is out: moving
// the bytes of a file to where they change neither side yet. While a look is
// made nobody comes back in, so a look meets of a transfer only what a kill
// would have left of it.
type ChangeGate struct {
	// mu guards everything below.
	mu stdsync.Mutex
	// out are the transfers that are out.
	out map[*StepWork]*outside
	// opened is closed when the look that is being made ends, nil when none is.
	opened chan struct{}
	// looks counts the looks.
	looks int
	left  chan struct{}
}

type outside struct {
	cancel context.CancelCauseFunc
	// looks is ChangeGate.looks when it went out.
	looks int
}

const errNoLongerWanted syncdomain.CancelCauseError = "sync: the transfer is no longer wanted"

// NewChangeGate is a gate with nobody out.
func NewChangeGate() *ChangeGate {
	return &ChangeGate{out: map[*StepWork]*outside{}, left: make(chan struct{}, 1)}
}

// Left has a value after a step has gone out.
func (g *ChangeGate) Left() <-chan struct{} { return g.left }

// BeginLook reports whether each of the running steps is out, and if so keeps
// them there until EndLook. One whose result the engine has not taken runs.
func (g *ChangeGate) BeginLook(running []*StepWork) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[*StepWork]*outside, len(running))
	for _, work := range running {
		if g.out[work] == nil {
			return false
		}
		out[work] = g.out[work]
	}
	g.out = out
	g.opened = make(chan struct{})
	g.looks++

	return true
}

// EndLook lets the steps come in again.
func (g *ChangeGate) EndLook() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.opened)
	g.opened = nil
}

// Drop ends a transfer that is out. It counts as in from here on: it may still
// take back what it has made on OneDrive.
func (g *ChangeGate) Drop(work *StepWork) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if o := g.out[work]; o != nil {
		o.cancel(errNoLongerWanted)
		delete(g.out, work)
	}
}

func (g *ChangeGate) goOut(work *StepWork) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.out[work] != nil {
		return
	}
	g.out[work] = &outside{cancel: work.cancel, looks: g.looks}
	select {
	case g.left <- struct{}{}:
	default:
	}
}

// comeIn waits for the end of a look. looked reports whether there was one since
// the step went out.
func (g *ChangeGate) comeIn(ctx context.Context, work *StepWork) (looked bool, err error) {
	for {
		g.mu.Lock()
		o, opened := g.out[work], g.opened
		switch {
		case ctx.Err() != nil:
			g.mu.Unlock()
			return false, fmt.Errorf("the step has been ended: %w", context.Cause(ctx))
		case o == nil:
			g.mu.Unlock()
			return false, nil
		case opened == nil:
			delete(g.out, work)
			looked = o.looks != g.looks
			g.mu.Unlock()
			return looked, nil
		}
		g.mu.Unlock()
		select {
		case <-opened:
		case <-ctx.Done():
			return false, fmt.Errorf("waiting for a look to end: %w", context.Cause(ctx))
		}
	}
}

// goOut says that the step changes neither side until it comes in.
func (e *Executor) goOut(work *StepWork) {
	if e.gate != nil {
		e.gate.goOut(work)
	}
}

// comeIn has to succeed before the step changes a side or its record. A look
// made meanwhile may have settled the step's note, which is then written again.
func (e *Executor) comeIn(ctx context.Context, work *StepWork) error {
	if e.gate == nil {
		return nil
	}
	looked, err := e.gate.comeIn(ctx, work)
	if err != nil || !looked {
		return err
	}

	return e.note(ctx, work, work.expected())
}
