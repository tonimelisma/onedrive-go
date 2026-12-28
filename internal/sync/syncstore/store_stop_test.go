package syncstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	eventtest "github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A stop at any moment of a write of many rows reads as the stop.
//
// Validates: R-2.8.3
func TestSyncStore_AStopWhileManyRowsAreWrittenSaysSo(t *testing.T) {
	t.Parallel()

	const (
		rows  = 300
		stops = 150
	)
	var issues syncdomain.ObservationFindingsBatch
	issues.ManagedIssueTypes = []syncdomain.IssueType{syncdomain.IssueLocalReadDenied}
	var decision syncdecide.Decision
	for i := range rows {
		issues.Issues = append(issues.Issues, syncdomain.ObservationIssue{
			Path: fmt.Sprintf("file-%d", i), IssueType: syncdomain.IssueLocalReadDenied,
		})
		decision.Items = append(decision.Items, &syncdecide.Item{Key: syncdecide.Key(i + 1)})
	}
	for name, write := range map[string]func(ctx context.Context, store *SyncStore) error{
		"issues": func(ctx context.Context, store *SyncStore) error {
			return store.ReconcileObservationFindings(ctx, &issues)
		},
		"a decision": func(ctx context.Context, store *SyncStore) error {
			return store.SaveDecision(ctx, &decision)
		},
		"steps": func(ctx context.Context, store *SyncStore) error {
			return store.shareTx(&stepWrite{ctx: ctx, write: func(ctx context.Context, tx sqlTxRunner) error {
				for range rows {
					if _, err := tx.ExecContext(ctx, sqlForgetNothing); err != nil {
						return err //nolint:wrapcheck // the test looks at the error itself
					}
				}

				return nil
			}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The first write also has the store prepare the statements of the steps.
			store := newTestStore(t)
			start := time.Now()
			require.NoError(t, write(t.Context(), store))
			whole := time.Since(start)
			for i := range stops {
				ctx, cancel := context.WithTimeout(t.Context(), whole*time.Duration(i)/stops)
				err := write(ctx, store)
				cancel()
				if err != nil {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				}
			}
		})
	}
}

const (
	sqlForgetNothing = `DELETE FROM observation_issues WHERE path = 'none'`
	sqlNoteIssue     = `INSERT INTO observation_issues (path, issue_type) VALUES ('a', 'local_read_denied')`
	sqlCountIssues   = `SELECT count(*) FROM observation_issues`
	// sqlNoteWithoutEnd is a write that only a stop ends.
	sqlNoteWithoutEnd = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n)
INSERT INTO observation_issues (path, issue_type) SELECT 'p' || i, 'local_read_denied' FROM n`
)

// Between two statements a stop ends nothing by itself: the transaction is there until
// the store ends it, and whatever runs on it says that it was stopped, a statement
// prepared on it and one the store keeps included. The one the store keeps goes on
// working.
//
// Validates: R-2.8.3
func TestPerfTx_AStopLeavesTheEndOfTheTransactionToItsOwner(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newTestStore(t)
		kept, err := store.db.PrepareContext(t.Context(), sqlForgetNothing)
		require.NoError(t, err)
		defer func() { require.NoError(t, kept.Close()) }()
		ctx, stop := context.WithCancel(t.Context())
		tx, err := beginPerfTx(ctx, store.db, store.logger)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, sqlNoteIssue)
		require.NoError(t, err)
		prepared, err := tx.PrepareContext(ctx, sqlForgetNothing)
		require.NoError(t, err)
		defer func() { require.NoError(t, prepared.Close()) }()
		// The stop comes where a step has its statement and has not run it.
		steps := &preparedTx{
			sqlTxRunner: tx,
			prepared:    map[string]*sql.Stmt{sqlForgetNothing: kept},
			inTx: func(ctx context.Context, kept *sql.Stmt) *sql.Stmt {
				inTx := tx.StmtContext(ctx, kept)
				stop()
				synctest.Wait()

				return inTx
			},
		}

		_, err = steps.ExecContext(ctx, sqlForgetNothing)
		require.ErrorIs(t, err, context.Canceled)
		_, err = prepared.ExecContext(ctx)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, store.db.Stats().InUse)
		require.NoError(t, tx.Rollback())
		assert.Zero(t, store.db.Stats().InUse)
		_, err = kept.ExecContext(t.Context())
		require.NoError(t, err)
		assert.Zero(t, countIssues(t, store.db))
	})
}

// A stop interrupts a write that runs. SQLite rolls the transaction back by itself then,
// so the store's rollback finds none, which is no failure; the connection and the
// statements the store keeps work as before.
//
// Validates: R-2.8.3
func TestPerfTx_AStopInterruptsAWrite(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	kept, err := store.db.PrepareContext(t.Context(), sqlForgetNothing)
	require.NoError(t, err)
	defer func() { require.NoError(t, kept.Close()) }()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tx, err := beginPerfTx(ctx, store.db, store.logger)
	require.NoError(t, err)
	_, err = tx.StmtContext(ctx, kept).ExecContext(ctx) //nolint:sqlclosecheck // the transaction closes it
	require.NoError(t, err)
	time.AfterFunc(20*time.Millisecond, stop)

	_, err = tx.ExecContext(ctx, sqlNoteWithoutEnd)

	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, err, finalizeTxRollback(err, tx, "rollback test tx"))
	assert.Zero(t, countIssues(t, store.db))
	next, err := beginPerfTx(t.Context(), store.db, store.logger)
	require.NoError(t, err)
	_, err = next.StmtContext(t.Context(), kept).ExecContext(t.Context()) //nolint:sqlclosecheck // the transaction closes it
	require.NoError(t, err)
	_, err = next.ExecContext(t.Context(), sqlNoteIssue)
	require.NoError(t, err)
	require.NoError(t, next.Commit())
	assert.Equal(t, 1, countIssues(t, store.db))
}

// A rollback that fails is reported beside what the write failed for. After a stop it
// is a line in the log, since the stop is all the caller has to know, also when SQLite
// says that it had rolled back by itself, and none after a commit.
//
// Validates: R-2.8.3
func TestPerfTx_AFailedRollbackIsReported(t *testing.T) {
	t.Parallel()

	const line = "the rollback of a stopped transaction failed"
	store, fault := newFaultStore(t)
	begin := func(ctx context.Context) (*perfTx, *bytes.Buffer) {
		var log bytes.Buffer
		tx, err := beginPerfTx(ctx, store.db, slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
		require.NoError(t, err)

		return tx, &log
	}
	errWrite := errors.New("a write failed")

	tx, log := begin(t.Context())
	fault.Arm(syncfixture.FaultRollback, syncfixture.ErrInjectedFault)
	err := finalizeTxRollback(errWrite, tx, "rollback test tx")
	require.ErrorIs(t, err, errWrite)
	require.ErrorIs(t, err, syncfixture.ErrInjectedFault)
	assert.Empty(t, log.String())

	ctx, stop := context.WithCancel(t.Context())
	tx, log = begin(ctx)
	stop()
	fault.Arm(syncfixture.FaultRollback, syncfixture.ErrInjectedFault)
	require.NoError(t, tx.Rollback())
	assert.Contains(t, log.String(), line)
	assert.Contains(t, log.String(), syncfixture.ErrInjectedFault.Error())

	ctx, stop = context.WithCancel(t.Context())
	tx, log = begin(ctx)
	_, err = tx.ExecContext(ctx, `ROLLBACK`)
	require.NoError(t, err)
	stop()
	require.NoError(t, tx.Rollback())
	assert.Contains(t, log.String(), line, "SQLite had rolled back")

	ctx, stop = context.WithCancel(t.Context())
	tx, log = begin(ctx)
	require.NoError(t, tx.Commit())
	stop()
	require.NoError(t, tx.Rollback())
	assert.Empty(t, log.String(), "it was committed")
	assert.Zero(t, store.db.Stats().InUse)
}

// A stop ends the wait to begin, for the store's one connection and for the write lock
// another process has, with its own error. Nothing is left open.
//
// Validates: R-2.8.3
func TestPerfTx_AStopEndsTheWaitToBegin(t *testing.T) {
	t.Parallel()

	for name, other := range map[string]func(t *testing.T, store *SyncStore, path string) *sql.DB{
		"for the connection": func(_ *testing.T, store *SyncStore, _ string) *sql.DB { return store.db },
		"for the write lock": func(t *testing.T, _ *SyncStore, path string) *sql.DB {
			t.Helper()

			return openTestStoreDB(t, path, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "state.db")
			store, err := NewSyncStore(t.Context(), path, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			defer func() { require.NoError(t, store.Close(t.Context())) }()
			holder, err := beginPerfTx(t.Context(), other(t, store, path), store.logger)
			require.NoError(t, err)

			ctx, stop := context.WithCancel(t.Context())
			time.AfterFunc(20*time.Millisecond, stop)
			_, err = beginPerfTx(ctx, store.db, store.logger)
			require.ErrorIs(t, err, context.Canceled)
			late, end := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer end()
			_, err = beginPerfTx(late, store.db, store.logger)
			require.ErrorIs(t, err, context.DeadlineExceeded)

			require.NoError(t, holder.Rollback())
			next, err := beginPerfTx(t.Context(), store.db, store.logger)
			require.NoError(t, err)
			require.NoError(t, next.Rollback())
		})
	}
}

// A commit that has begun is finished though a stop comes, here while it waits for a
// reader.
//
// Validates: R-2.8.3
func TestPerfTx_AStopDuringACommitLetsItFinish(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rollback-journal.db")
	db := openTestStoreDB(t, path, []string{"journal_mode(DELETE)"})
	_, err := db.ExecContext(t.Context(), `CREATE TABLE notes (note TEXT)`)
	require.NoError(t, err)
	reader, err := openTestStoreDB(t, path, nil).QueryContext(t.Context(), `SELECT 1 FROM sqlite_schema UNION ALL SELECT 2 FROM sqlite_schema`)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	require.True(t, reader.Next())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tx, err := beginPerfTx(ctx, db, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO notes VALUES ('a')`)
	require.NoError(t, err)

	committed := make(chan error, 1)
	go func() { committed <- tx.Commit() }()
	select {
	case err = <-committed:
		require.FailNow(t, "the commit did not wait for the reader", "%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	stop()
	select {
	case err = <-committed:
		require.FailNow(t, "the stop ended the commit", "%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	for reader.Next() { //nolint:revive // to its end, where the read lock goes
	}
	require.NoError(t, reader.Err())

	select {
	case err = <-committed:
		require.NoError(t, err)
	case <-time.After(eventtest.EventWait):
		require.FailNow(t, "the commit did not end")
	}
	var notes int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM notes`).Scan(&notes))
	assert.Equal(t, 1, notes)
}

// A panic between two statements leaves no transaction open.
//
// Validates: R-2.8.3
func TestSyncStore_APanicInAStepLeavesNoTransactionOpen(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.Panics(t, func() {
		//nolint:errcheck // it panics
		_ = store.shareTx(&stepWrite{ctx: t.Context(), write: func(ctx context.Context, tx sqlTxRunner) error {
			_, err := tx.ExecContext(ctx, sqlNoteIssue)
			require.NoError(t, err)
			panic(errors.New("a step"))
		}})
	})

	assert.Zero(t, store.db.Stats().InUse)
	assert.Zero(t, countIssues(t, store.db))
}

func countIssues(t *testing.T, db *sql.DB) (count int) {
	t.Helper()
	require.NoError(t, db.QueryRowContext(t.Context(), sqlCountIssues).Scan(&count))

	return count
}

// openTestStoreDB opens the database at path a second time, as another process does,
// with a store's lock and patience.
func openTestStoreDB(t *testing.T, path string, pragmas []string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", SqliteFileURI(path, url.Values{
		sqliteTxLockParam: {"immediate"}, SqlitePragmaParam: append(pragmas, "busy_timeout(30000)"),
	}))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	return db
}
