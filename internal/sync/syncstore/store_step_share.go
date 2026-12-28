package syncstore

import (
	"context"
	"database/sql"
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
	// prepared are the statements steps use, by their text. They live as long
	// as the store's connection and belong to whoever writes.
	prepared map[string]*sql.Stmt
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
	tx := &preparedTx{sqlTxRunner: perf, inTx: perf.StmtContext, prepared: s.stepWrites.prepared}
	err = writeAll(ctx, tx, batch)
	if err != nil {
		return err
	}
	if err = perf.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing steps: %w", err)
	}

	s.prepareSteps(ctx, tx.missing)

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

// preparedTx runs the statements the store has prepared as such, and notes the
// others: the transaction has the store's one connection, so they can only be
// prepared after it.
type preparedTx struct {
	sqlTxRunner

	inTx     func(context.Context, *sql.Stmt) *sql.Stmt
	prepared map[string]*sql.Stmt
	missing  []string
}

func (tx *preparedTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if prepared := tx.prepared[query]; prepared != nil {
		return tx.inTx(ctx, prepared).ExecContext(ctx, args...) //nolint:wrapcheck,sqlclosecheck // as Tx.ExecContext; the transaction closes it
	}
	tx.missing = append(tx.missing, query)

	return tx.sqlTxRunner.ExecContext(ctx, query, args...) //nolint:wrapcheck // as Tx.ExecContext
}

func (tx *preparedTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if prepared := tx.prepared[query]; prepared != nil {
		return tx.inTx(ctx, prepared).QueryRowContext(ctx, args...) //nolint:sqlclosecheck // the transaction closes it
	}
	tx.missing = append(tx.missing, query)

	return tx.sqlTxRunner.QueryRowContext(ctx, query, args...)
}

// prepareSteps prepares what steps have used. The statements are constants, so
// there are few. One that cannot be prepared runs as it is.
func (s *SyncStore) prepareSteps(ctx context.Context, queries []string) {
	for _, query := range queries {
		if s.stepWrites.prepared[query] != nil {
			continue
		}
		statement, err := s.db.PrepareContext(ctx, query) //nolint:sqlclosecheck // it lives as long as the store's database, which closes it
		if err != nil {
			s.logger.Debug("could not prepare a statement of the steps", "error", err)

			return
		}
		s.stepWrites.prepared[query] = statement
	}
}
