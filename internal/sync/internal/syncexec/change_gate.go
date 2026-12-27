package syncexec

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ChangeGate keeps a look and a change of either side apart. A step that a
// worker has is taken to be changing its side, except while it is out: moving
// the bytes of a file to where they change neither side yet. While a look is
// made nobody comes back in, so a look meets of a transfer only what a kill
// would have left of it.
type ChangeGate struct {
	// mu guards opened and every try.
	mu stdsync.Mutex
	// opened is closed when the look that is being made ends, nil when none is.
	opened chan struct{}
	left   chan struct{}
}

// try is one run of a step by a worker. What asks in the name of a try asks for that one
// alone: a read of the file that the worker gave up can still ask when the next one runs.
type try struct {
	cancel context.CancelCauseFunc
	out    bool
	// answered says that OneDrive answered: the file's bytes move.
	answered bool
	// looked says that a look was made since it went out.
	looked bool
	// ended is why it may change nothing more, neither side nor its record.
	ended error
}

const errNoLongerWanted syncdomain.CancelCauseError = "sync: the transfer is no longer wanted"

// NewChangeGate is a gate with nobody out.
func NewChangeGate() *ChangeGate { return &ChangeGate{left: make(chan struct{}, 1)} }

// Left has a value after a step has gone out or been answered.
func (g *ChangeGate) Left() <-chan struct{} { return g.left }

// begin starts a try of the step, which is in. The worker ends it with end, however the
// step returned.
func (g *ChangeGate) begin(work *StepWork, cancel context.CancelCauseFunc) *try {
	g.mu.Lock()
	defer g.mu.Unlock()
	work.try = &try{cancel: cancel}

	return work.try
}

// end has the try stay in and change nothing more, because of err.
func (g *ChangeGate) end(t *try, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t.end(err)
}

func (t *try) end(err error) { t.out, t.ended = false, cmp.Or(t.ended, err) }

// BeginLook reports whether each of the running steps is out, and if so keeps
// them there until EndLook. One whose result the engine has not taken runs.
func (g *ChangeGate) BeginLook(running []*StepWork) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if slices.ContainsFunc(running, func(work *StepWork) bool { return work.try == nil || !work.try.out }) {
		return false
	}
	for _, work := range running {
		work.try.looked = true
	}
	g.opened = make(chan struct{})

	return true
}

// EndLook lets the steps come in again.
func (g *ChangeGate) EndLook() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.opened)
	g.opened = nil
}

// Drop ends the try of a transfer that this look has met. It counts as in from here on:
// it may still take back what it has made on OneDrive.
func (g *ChangeGate) Drop(work *StepWork) {
	g.mu.Lock()
	defer g.mu.Unlock()
	work.try.end(errNoLongerWanted)
	work.try.cancel(errNoLongerWanted)
}

func (g *ChangeGate) goOut(t *try) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t.out || t.ended != nil {
		return
	}
	t.out, t.looked = true, false
	g.signal()
}

func (g *ChangeGate) signal() {
	select {
	case g.left <- struct{}{}:
	default:
	}
}

// Answered reports whether OneDrive has answered the step's try.
func (g *ChangeGate) Answered(work *StepWork) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return work.try != nil && work.try.answered
}

func (g *ChangeGate) answer(t *try) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !t.answered {
		t.answered = true
		g.signal()
	}
}

// comeIn waits for the end of a look. looked reports whether there was one since
// the step went out. A stop of the run ends the wait and nothing else: what the step has
// done is still recorded.
func (g *ChangeGate) comeIn(ctx context.Context, t *try) (looked bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for t.out && g.opened != nil {
		opened := g.opened
		g.mu.Unlock()
		select {
		case <-opened:
		case <-ctx.Done():
			err = fmt.Errorf("waiting for a look to end: %w", context.Cause(ctx))
		}
		g.mu.Lock()
		if err != nil {
			return false, err
		}
	}
	looked = t.out && t.looked
	t.out = false

	return looked, t.ended
}

// goOut says that the step changes neither side until it comes in.
func (e *Executor) goOut() {
	if e.try != nil {
		e.gate.goOut(e.try)
	}
}

// answered says that OneDrive answered the step: its file's bytes move.
func (e *Executor) answered() {
	if e.try != nil {
		e.gate.answer(e.try)
	}
}

// comeIn has to succeed before the step changes a side or its record. A look
// made meanwhile may have settled the step's note, which is then written again.
func (e *Executor) comeIn(ctx context.Context, work *StepWork) error {
	if e.try == nil {
		return nil
	}
	looked, err := e.gate.comeIn(ctx, e.try)
	if err != nil || !looked {
		return err
	}
	if err = e.note(ctx, work, work.expected()); err != nil {
		e.gate.end(e.try, err)
	}

	return err
}
