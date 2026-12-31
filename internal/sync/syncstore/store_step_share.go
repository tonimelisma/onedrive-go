package syncstore

import (
	"context"
	"errors"
	"fmt"
	stdsync "sync"
)

// stepWrites gives the notes and results of steps that come together one
// transaction: every step has two or three, and the disk is asked to keep each
// transaction before the step goes on. Whoever comes while one is being written
// waits for the next, which the first of them writes for all.
type stepWrites struct {
	mu stdsync.Mutex // guards waiting and writing
	// waiting are the writes of the next transaction, in the order they came.
	waiting []*stepWrite
	writing bool
}

// stepWrite is what one caller has to write.
type stepWrite struct {
	ctx   context.Context //nolint:containedctx // it is written in another caller's transaction, or alone in its own
	write func(ctx context.Context, tx sqlTxRunner) error
	// crash is reached with the write done and not committed.
	crash func() error
	// turn says that the write is done, or that the caller has to write the
	// next transaction.
	turn chan stepTurn
	err  error
}

type stepTurn bool

const (
	stepWritten stepTurn = false
	stepLeads   stepTurn = true
)

// errCrashed marks what a crash point returned: nothing is tried again after it.
var errCrashed = errors.New("syncstore: stopped at a crash point")

// errNotBegun marks why a transaction could not begin though nobody stopped it: the
// store is held or broken, and that is so for whoever else wants to write now.
var errNotBegun = errors.New("syncstore: the store cannot be written to")

// shareTx writes w in one transaction with whatever else is waiting, and
// returns when that is on the disk. Writes that fail together are tried again
// one by one, so that each fails for its own reason alone. When no transaction can
// begin, that is the reason of all, those that came meanwhile included: each would
// wait as long for nothing.
func (s *SyncStore) shareTx(w *stepWrite) error {
	w.turn, w.err = make(chan stepTurn, 1), errNotWritten
	if !s.stepWrites.lead(w) {
		select {
		case turn := <-w.turn:
			if turn == stepWritten {
				return w.err
			}
		case <-w.ctx.Done():
			if s.stepWrites.withdraw(w) {
				return fmt.Errorf("syncstore: waiting to write a step: %w", w.ctx.Err())
			}
			if <-w.turn == stepWritten {
				return w.err
			}
		}
	}
	batch := append([]*stepWrite{w}, s.stepWrites.take()...)
	defer func() { s.stepWrites.handOver(batch) }()
	err := s.writeTogether(w.ctx, batch)
	for _, one := range batch {
		one.err = err
	}
	if err != nil && len(batch) > 1 && !errors.Is(err, errCrashed) {
		for _, one := range batch {
			if !errors.Is(err, errNotBegun) {
				err = s.writeTogether(one.ctx, []*stepWrite{one})
			}
			one.err = err
		}
	}
	if errors.Is(err, errNotBegun) {
		for _, late := range s.stepWrites.take() {
			late.err = err
			batch = append(batch, late)
		}
	}

	return w.err
}

// lead reports whether the caller writes now; otherwise w waits.
func (q *stepWrites) lead(w *stepWrite) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.writing {
		q.writing = true

		return true
	}
	q.waiting = append(q.waiting, w)

	return false
}

// withdraw takes back a write that nobody has begun.
func (q *stepWrites) withdraw(w *stepWrite) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.waiting {
		if q.waiting[i] == w {
			q.waiting = append(q.waiting[:i:i], q.waiting[i+1:]...)

			return true
		}
	}

	return false
}

// take takes over all that wait.
func (q *stepWrites) take() []*stepWrite {
	q.mu.Lock()
	defer q.mu.Unlock()
	taken := q.waiting
	q.waiting = nil

	return taken
}

var errNotWritten = errors.New("syncstore: the step was not written")

// handOver tells the others of a batch, the first of which called, that their
// writes ended, and the first one waiting that it is its turn.
func (q *stepWrites) handOver(batch []*stepWrite) {
	for _, w := range batch[1:] {
		w.turn <- stepWritten
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		q.writing = false

		return
	}
	next := q.waiting[0]
	q.waiting = q.waiting[1:]
	next.turn <- stepLeads
}

func (s *SyncStore) writeTogether(ctx context.Context, batch []*stepWrite) (err error) {
	perf, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		if ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", errNotBegun, err)
		}

		return fmt.Errorf("syncstore: beginning to write steps: %w", err)
	}
	defer func() { err = finalizeTxRollback(err, perf, "syncstore: rollback steps") }()
	err = writeAll(ctx, perf, batch)
	if err != nil {
		return err
	}
	if err = perf.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing steps: %w", err)
	}

	return nil
}

func writeAll(ctx context.Context, tx sqlTxRunner, batch []*stepWrite) error {
	for _, w := range batch {
		if err := w.write(ctx, tx); err != nil {
			return err
		}
	}
	for _, w := range batch {
		if w.crash == nil {
			continue
		}
		if err := w.crash(); err != nil {
			return errors.Join(errCrashed, err)
		}
	}

	return nil
}
