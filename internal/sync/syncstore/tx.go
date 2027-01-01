package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

type txRollbacker interface {
	Rollback() error
}

// txBeginner is what a transaction begins on: the store's database or one connection
// of it.
type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// sqlTxRunner is what a store query runs on: the store's database or one of
// its transactions.
type sqlTxRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

// forEachRow calls take with every row of a query for what, which names the rows
// in an error.
func forEachRow(
	ctx context.Context, runner sqlTxRunner, what, query string, args []any, take func(*sql.Rows) error,
) error {
	rows, err := runner.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("syncstore: querying %s: %w", what, err)
	}
	defer rows.Close() //nolint:errcheck // what goes wrong before the last row is reported by rows.Err
	for rows.Next() {
		if err := take(rows); err != nil {
			return fmt.Errorf("syncstore: reading %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("syncstore: iterating %s: %w", what, err)
	}

	return nil
}

// collectRows is what scan makes of every row of a query (forEachRow).
func collectRows[T any](
	ctx context.Context, runner sqlTxRunner, what, query string, args []any, scan func(*sql.Rows) (T, error),
) (out []T, err error) {
	err = forEachRow(ctx, runner, what, query, args, func(rows *sql.Rows) error {
		one, scanErr := scan(rows)
		out = append(out, one)

		return scanErr
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// rowScanner is a row: the one of a *sql.Row, or the current one of a *sql.Rows.
type rowScanner interface {
	Scan(into ...any) error
}

func scanRow(row rowScanner, into ...any) error {
	if err := row.Scan(into...); err != nil {
		return fmt.Errorf("scanning a row: %w", err)
	}

	return nil
}

// scanOne reads a row of one column.
func scanOne[T any](rows *sql.Rows) (one T, err error) {
	err = scanRow(rows, &one)

	return one, err
}

// perfTx is a store transaction that records itself on the perf collector of
// the context it began with, once, when it ends: on Commit, whether or not the
// commit succeeded (database/sql marks the transaction done before it asks the
// driver to commit), or on the Rollback without one. After
// a Commit, the Rollback every store function defers returns sql.ErrTxDone and
// records nothing. A perfTx belongs to the goroutine that began it, like the
// function that defers its rollback.
type perfTx struct {
	*sql.Tx
	logger    *slog.Logger
	collector *perf.Collector
	startedAt time.Time
	recorded  bool
	// stopped is the error of the context it began with, nil while that goes on.
	stopped func() error
}

// beginPerfTx begins a transaction that writes. It has the store's write lock from
// here on (sqliteTxLockParam), after a wait for whoever has it that the end of ctx
// ends too.
func beginPerfTx(ctx context.Context, db txBeginner, logger *slog.Logger) (*perfTx, error) {
	return beginPerfTxAs(ctx, db, logger, nil)
}

// beginPerfReadTx begins a transaction that writes to temporary tables at most. It
// waits for no writer.
func beginPerfReadTx(ctx context.Context, db txBeginner, logger *slog.Logger) (*perfTx, error) {
	return beginPerfTxAs(ctx, db, logger, &sql.TxOptions{ReadOnly: true})
}

func beginPerfTxAs(ctx context.Context, db txBeginner, logger *slog.Logger, opts *sql.TxOptions) (*perfTx, error) {
	tx, err := beginTx(ctx, db, opts)
	if err != nil {
		return nil, err
	}

	return &perfTx{
		Tx:        tx,
		logger:    logger,
		collector: perf.FromContext(ctx),
		startedAt: syncdomain.WallNow(),
		stopped:   ctx.Err,
	}, nil
}

// beginTx begins a transaction that nobody but its caller ends. The end of ctx ends
// the wait for the connection and for the write lock, and every query run with ctx,
// which says so. It does not end the transaction: database/sql would roll that back
// beside the caller, between any two statements, and whatever ran next would say
// that the transaction is done, or its statement closed, as if the store had failed.
// No wait is unbounded for that: a commit waits for a lock as long as busy_timeout.
//
// A stop that comes after the transaction has begun and before begun() still has
// database/sql roll it back. That is harmless: ctx has ended by then, so each statement
// and the commit refuse for that, and the rollback finds the transaction done.
func beginTx(ctx context.Context, db txBeginner, opts *sql.TxOptions) (*sql.Tx, error) {
	begin, stop := context.WithCancel(context.WithoutCancel(ctx))
	begun := context.AfterFunc(ctx, func() {
		defer recoverBeginStop()
		stop()
	})
	tx, err := db.BeginTx(beginContext{Context: begin, stopped: ctx.Err}, opts) //nolint:contextcheck // ctx ends it, until begun
	begun()
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}

	return tx, nil
}

// recoverBeginStop is the panic boundary of the goroutine on which a stop ends a
// begin: the panic is a bug, logged with its stack in the default log.
func recoverBeginStop() {
	if r := recover(); r != nil {
		//nolint:errcheck // Recovered logs the panic at Error; the callback has no caller to return it to
		_ = panicguard.Recovered(nil, "while stopping the begin of a store transaction", r)
	}
}

// beginContext ends for the reason of the context that ended it, a deadline too.
type beginContext struct {
	context.Context //nolint:containedctx // it is that context, with another's error
	stopped         func() error
}

func (c beginContext) Err() error {
	if c.Context.Err() == nil {
		return nil
	}

	return c.stopped()
}

// Commit refuses to begin once the context has ended. A commit that has begun is
// finished, or fails for a reason of its own.
func (tx *perfTx) Commit() error {
	err := tx.stopped()
	if err == nil {
		err = tx.Tx.Commit()
		tx.record()
	}
	if err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// Rollback ends a transaction that was not committed. After a stop, a failure of it is
// noted and not returned: the stop is all the caller has to know. It fails too when
// SQLite interrupted a write, rolled back by itself and has no transaction any more.
func (tx *perfTx) Rollback() error {
	err := tx.Tx.Rollback()
	tx.record()
	if err != nil && tx.stopped() == nil {
		return fmt.Errorf("rollback transaction: %w", err)
	}
	if err != nil && !errors.Is(err, sql.ErrTxDone) {
		tx.logger.Debug("the rollback of a stopped transaction failed", slog.Any("error", err))
	}

	return nil
}

// finalizeTxRollback reports rollback failures on the function's returned
// error while still allowing successful commits to suppress sql.ErrTxDone.
func finalizeTxRollback(err error, tx txRollbacker, action string) error {
	rollbackErr := tx.Rollback()
	if rollbackErr == nil || errors.Is(rollbackErr, sql.ErrTxDone) {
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
