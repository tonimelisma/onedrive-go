package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

type txRollbacker interface {
	Rollback() error
}

// sqlTxRunner is what a store query runs on: the store's database or one of
// its transactions.
type sqlTxRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

// perfTx is a store transaction that records itself on the perf collector of
// the context it began with, once, when it ends: on Commit, whether or not the
// commit succeeded (database/sql marks the transaction done before it asks the
// driver to commit, and a commit refused for an ended context leaves the
// rollback to the context's watcher), or on the Rollback without one. After
// a Commit, the Rollback every store function defers returns sql.ErrTxDone and
// records nothing. A perfTx belongs to the goroutine that began it, like the
// function that defers its rollback.
type perfTx struct {
	*sql.Tx
	collector *perf.Collector
	startedAt time.Time
	recorded  bool
	// ended is the error of the context it began with, nil while that goes on.
	ended func() error
}

// beginPerfTx begins a transaction that writes. It has the store's write lock from
// here on (sqliteTxLockParam), after a wait for whoever has it that the end of ctx
// ends too.
func beginPerfTx(ctx context.Context, db *sql.DB) (*perfTx, error) {
	return beginPerfTxAs(ctx, db, nil)
}

// beginPerfReadTx begins a transaction that writes to temporary tables at most. It
// waits for no writer.
func beginPerfReadTx(ctx context.Context, db *sql.DB) (*perfTx, error) {
	return beginPerfTxAs(ctx, db, &sql.TxOptions{ReadOnly: true})
}

func beginPerfTxAs(ctx context.Context, db *sql.DB, opts *sql.TxOptions) (*perfTx, error) {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}

	return &perfTx{
		Tx:        tx,
		collector: perf.FromContext(ctx),
		startedAt: syncdomain.WallNow(),
		ended:     ctx.Err,
	}, nil
}

// Commit fails with the context's error when that has ended. database/sql says
// only that the transaction is done once its watcher has rolled it back, which
// would read as a failure of the store where the run was stopped.
func (tx *perfTx) Commit() error {
	if tx == nil || tx.Tx == nil {
		return nil
	}

	err := tx.Tx.Commit()
	tx.record()
	if ended := tx.ended(); ended != nil && errors.Is(err, sql.ErrTxDone) {
		err = ended
	}
	if err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// errTxStopped is a transaction that the end of its context ended first.
var errTxStopped = errors.New("transaction stopped")

// Rollback fails with errTxStopped and the context's error when that has ended
// the transaction first, for the same reason as Commit: a query on it said only
// that it is done.
func (tx *perfTx) Rollback() error {
	if tx == nil || tx.Tx == nil {
		return nil
	}

	committed := tx.recorded
	err := tx.Tx.Rollback()
	tx.record()
	if ended := tx.ended(); ended != nil && !committed && errors.Is(err, sql.ErrTxDone) {
		err = fmt.Errorf("%w: %w", errTxStopped, ended)
	}
	if err != nil {
		return fmt.Errorf("rollback transaction: %w", err)
	}

	return nil
}

// finalizeTxRollback reports rollback failures on the function's returned
// error while still allowing successful commits to suppress sql.ErrTxDone. That
// a stop ended the transaction is added only where nothing else is known: err
// that has a reason of its own is no stop.
func finalizeTxRollback(err error, tx txRollbacker, action string) error {
	if tx == nil {
		return err
	}

	rollbackErr := tx.Rollback()
	if rollbackErr == nil || errors.Is(rollbackErr, sql.ErrTxDone) {
		return err
	}

	if errors.Is(rollbackErr, errTxStopped) && err != nil && !errors.Is(err, sql.ErrTxDone) {
		return err
	}

	rollbackErr = fmt.Errorf("%s: %w", action, rollbackErr)
	if err == nil {
		return rollbackErr
	}

	return errors.Join(err, rollbackErr)
}

// changedRows is how many rows result changed, for a log record: a driver that
// cannot say reports none, and the write itself was checked by its caller.
func changedRows(result sql.Result) int64 {
	changed, err := result.RowsAffected()
	if err != nil {
		return 0
	}

	return changed
}

// record records the transaction's time from begin to now on its collector,
// the first time it is called.
func (tx *perfTx) record() {
	if tx.recorded {
		return
	}
	tx.recorded = true
	if tx.collector == nil {
		return
	}

	tx.collector.RecordDBTransaction(syncdomain.WallSince(tx.startedAt))
}
