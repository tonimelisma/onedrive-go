package syncstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countedDriver counts what its connections ask SQLite to read.
type countedDriver struct {
	keepingDriver

	path  string
	conns []*countedConn
}

type countedConn struct {
	sqliteConn

	prepared map[string]int // what was prepared to be kept, by text
	open     int            // how many of these are not closed
}

type countedStatement struct {
	sqliteStatement

	on *countedConn
}

func (s *countedStatement) Close() error {
	s.on.open--

	return s.sqliteStatement.Close() //nolint:wrapcheck // the test sees SQLite's own error
}

func (c *countedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	prepared, err := c.sqliteConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err //nolint:wrapcheck // the test sees SQLite's own error
	}
	statement, ok := prepared.(sqliteStatement)
	if !ok {
		return nil, fmt.Errorf("no statement of SQLite: %T", prepared)
	}
	c.prepared[query]++
	c.open++

	return &countedStatement{sqliteStatement: statement, on: c}, nil
}

func (d *countedDriver) Connect(context.Context) (driver.Conn, error) {
	conn, err := d.Open(SqliteFileURI(d.path, nil))
	if err != nil {
		return nil, err
	}
	kept, ok := conn.(*keepingConn)
	if !ok {
		return nil, fmt.Errorf("a connection that keeps nothing: %T", conn)
	}
	counted := &countedConn{sqliteConn: kept.sqliteConn, prepared: map[string]int{}}
	kept.sqliteConn = counted
	d.conns = append(d.conns, counted)

	return kept, nil
}

func (d *countedDriver) Driver() driver.Driver { return d }

// openCounted opens an empty database with the table t(n) and one connection.
func openCounted(t *testing.T) (*sql.DB, *countedConn) {
	t.Helper()

	probe, err := sql.Open(SqliteDriverName, ":memory:")
	require.NoError(t, err)
	keeping, ok := probe.Driver().(keepingDriver)
	require.True(t, ok)
	require.NoError(t, probe.Close())
	counted := &countedDriver{keepingDriver: keeping, path: filepath.Join(t.TempDir(), "kept.db")}
	db := sql.OpenDB(counted)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(t.Context(), `CREATE TABLE t (n INTEGER)`)
	require.NoError(t, err)
	require.Len(t, counted.conns, 1)

	return db, counted.conns[0]
}

const (
	sqlAddN  = `INSERT INTO t VALUES (?)`
	sqlSumN  = `SELECT COALESCE(sum(n), 0) FROM t WHERE n >= ?`
	sqlListN = `SELECT * FROM t ORDER BY n`
)

func sumFrom(t *testing.T, on interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, least int,
) (sum int) {
	t.Helper()
	require.NoError(t, on.QueryRowContext(t.Context(), sqlSumN, least).Scan(&sum))

	return sum
}

// SQLite reads a statement once for a connection, however often it runs, in a
// transaction or not, and each run has its own values.
//
// Validates: R-6.7.40
func TestKeptStatements_AStatementIsReadOnce(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	for n := range 3 {
		tx, err := db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), sqlAddN, n+1)
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), sqlAddN, 10)
		require.NoError(t, err)
		sumFrom(t, tx, 0)
		require.NoError(t, tx.Commit())
	}

	assert.Equal(t, 36, sumFrom(t, db, 0))
	assert.Equal(t, 33, sumFrom(t, db, 3))
	assert.Equal(t, map[string]int{sqlAddN: 1, sqlSumN: 1}, conn.prepared)
}

// The same statement can run while its rows are being read, and is kept after.
//
// Validates: R-6.7.40
func TestKeptStatements_AStatementRunsWhileItsRowsAreRead(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	for n := range 3 {
		_, err = tx.ExecContext(t.Context(), sqlAddN, n)
		require.NoError(t, err)
	}
	list := func(each func()) (got []int) {
		rows, err := tx.QueryContext(t.Context(), sqlListN)
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()
		for rows.Next() {
			var n int
			require.NoError(t, rows.Scan(&n))
			got = append(got, n)
			require.LessOrEqual(t, len(got), 3, "the rows began again")
			each()
		}
		require.NoError(t, rows.Err())

		return got
	}
	want := []int{0, 1, 2}

	assert.Equal(t, want, list(func() { assert.Equal(t, want, list(func() {})) }))
	assert.Equal(t, want, list(func() {}))
	assert.Equal(t, 2, conn.prepared[sqlListN], "one that was being read, and one for those that ran meanwhile")
	assert.Equal(t, 2, conn.open, "one of them, and the one that adds")
}

// However many statements run meanwhile, one whose rows are being read stays as it
// is, and so do more of them than a connection keeps.
//
// Validates: R-6.7.40
func TestKeptStatements_WhatIsBeingReadIsNotClosed(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	for n := range 2 {
		_, err = tx.ExecContext(t.Context(), sqlAddN, n)
		require.NoError(t, err)
	}
	run := func(from int) {
		for i := range maxKeptStatements + 50 {
			var got int
			require.NoError(t, tx.QueryRowContext(t.Context(), fmt.Sprintf("SELECT %d", from+i)).Scan(&got))
			require.Equal(t, from+i, got)
		}
	}
	// One is read while many run.
	list, err := tx.QueryContext(t.Context(), sqlListN)
	require.NoError(t, err)
	defer func() { require.NoError(t, list.Close()) }()
	for n := range 2 {
		require.True(t, list.Next())
		var got int
		require.NoError(t, list.Scan(&got))
		require.Equal(t, n, got)
		run(1000 * n)
	}
	require.False(t, list.Next(), "which closes them")
	require.NoError(t, list.Err())

	// More are read at once than are kept.
	read := make([]*sql.Rows, maxKeptStatements+50)
	for i := range read {
		rows, err := tx.QueryContext(t.Context(), fmt.Sprintf("SELECT n, %d FROM t ORDER BY n", i)) //nolint:sqlclosecheck,rowserrcheck // both below
		require.NoError(t, err)
		require.True(t, rows.Next())
		read[i] = rows
	}
	for i, rows := range read {
		for n := range 2 {
			var gotN, gotI int
			require.NoError(t, rows.Scan(&gotN, &gotI))
			assert.Equal(t, []int{n, i}, []int{gotN, gotI})
			assert.Equal(t, n == 0, rows.Next())
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
	}
	require.NoError(t, tx.Commit())
	assert.Equal(t, maxKeptStatements, conn.open)
}

// A connection keeps so many statements, and those that ran last.
//
// Validates: R-6.7.40
func TestKeptStatements_WhatHasNotRunForLongGoes(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	built := func(i int) string { return fmt.Sprintf("SELECT %d", i) }
	run := func(query string) {
		var n int
		require.NoError(t, db.QueryRowContext(t.Context(), query).Scan(&n))
	}
	for i := range 3 * maxKeptStatements {
		run(built(i))
		sumFrom(t, db, 0)
	}
	assert.Equal(t, maxKeptStatements, conn.open)
	run(built(3*maxKeptStatements - 1))
	run(built(0))

	assert.Equal(t, 1, conn.prepared[sqlSumN], "it ran all the time")
	assert.Equal(t, 1, conn.prepared[built(3*maxKeptStatements-1)])
	assert.Equal(t, 2, conn.prepared[built(0)])
	require.NoError(t, db.Close())
	assert.Zero(t, conn.open, "they are closed with the connection")
}

// Making the driver leaves nothing running: what a package does before its tests
// runs on the first goroutine, and each test on one of its own.
//
// Validates: R-6.7.40
func TestKeptStatements_TheDriverLeavesNoGoroutine(t *testing.T) {
	t.Parallel()

	require.Eventually(t, func() bool {
		stacks := make([]byte, 8<<20)

		return !strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "created by database/sql.OpenDB in goroutine 1\n")
	}, 10*time.Second, 10*time.Millisecond)
}

// A kept statement sees the tables as they are when it runs, and one that fails
// can run again.
//
// Validates: R-6.7.40
func TestKeptStatements_AStatementRunsOnTheTablesAsTheyAre(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	columns := func() (names []string) {
		rows, err := db.QueryContext(t.Context(), sqlListN)
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()
		names, err = rows.Columns()
		require.NoError(t, err)
		require.NoError(t, rows.Err())

		return names
	}
	change := func(script string) {
		_, err := db.ExecContext(t.Context(), script)
		require.NoError(t, err)
	}
	require.Equal(t, []string{"n"}, columns())

	change(`ALTER TABLE t ADD COLUMN m INTEGER`)
	assert.Equal(t, []string{"n", "m"}, columns())
	change(`CREATE UNIQUE INDEX one ON t(n)`)
	_, err := db.ExecContext(t.Context(), `INSERT INTO t (n) VALUES (?)`, 1)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO t (n) VALUES (?)`, 1)
	require.ErrorContains(t, err, "UNIQUE")
	_, err = db.ExecContext(t.Context(), `INSERT INTO t (n) VALUES (?)`, 2)
	require.NoError(t, err)
	for range 2 {
		var n int
		require.ErrorContains(t, db.QueryRowContext(t.Context(), `INSERT INTO t (n) VALUES (?) RETURNING n`, 1).Scan(&n), "UNIQUE")
	}
	assert.Equal(t, 3, sumFrom(t, db, 0))
	assert.Len(t, conn.prepared, conn.open)
	for query, times := range conn.prepared {
		assert.Equal(t, 1, times, query)
	}
}

// A PRAGMA and a script run as they are: SQLite may do what a PRAGMA says when it
// reads it.
//
// Validates: R-6.7.40
func TestKeptStatements_OnlyWhatReadsOrWritesRowsIsKept(t *testing.T) {
	t.Parallel()

	db, conn := openCounted(t)
	for _, foreignKeys := range []int{1, 0, 1} {
		_, err := db.ExecContext(t.Context(), fmt.Sprintf(`PRAGMA foreign_keys = %d`, foreignKeys))
		require.NoError(t, err)
		var got int
		require.NoError(t, db.QueryRowContext(t.Context(), `PRAGMA foreign_keys`).Scan(&got))
		assert.Equal(t, foreignKeys, got)
	}
	assert.Empty(t, conn.prepared)
}

// The tables a look fills stay with the store's connection, empty: a table that is
// made has SQLite read every kept statement anew.
//
// Validates: R-6.7.40
func TestReadLook_LeavesItsTablesEmptyForTheNextLook(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	number := func(query string) (n int) {
		require.NoError(t, store.db.QueryRowContext(t.Context(), query).Scan(&n))

		return n
	}
	look := func() {
		_, _, err := store.ReadLook(t.Context(), &LookOptions{})
		require.NoError(t, err)
		assert.Zero(t, number(`SELECT (SELECT count(*) FROM settled) + (SELECT count(*) FROM answered) +
			(SELECT count(*) FROM named) + (SELECT count(*) FROM around) + (SELECT count(*) FROM apart)`))
	}
	look()
	made := number(`PRAGMA temp.schema_version`)
	require.NotZero(t, made)
	look()
	assert.Equal(t, made, number(`PRAGMA temp.schema_version`))
}
