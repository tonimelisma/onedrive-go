package syncstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// SQLite builds an index of its own for a statement that looks a table up by
// something no index of the schema holds: it reads the whole table each time the
// statement runs. Every store a test of this package opens is asked, when the test
// ends, how SQLite runs each statement it was sent, so a new statement is held to
// this by the test that covers it.

// explainedStatements are the statements already looked at, by any test.
//
//nolint:gochecknoglobals // one statement has one plan, whichever test sends it.
var explainedStatements stdsync.Map

var readsOrWrites = regexp.MustCompile(`(?i)^\s*(SELECT|INSERT|UPDATE|DELETE|WITH|REPLACE)\b`)

// ofATest is a statement on a table that a test added to its store.
var ofATest = regexp.MustCompile(`\btest_\w`)

// requireNoIndexIsMissing fails the test when a statement the store at dbPath ran
// makes SQLite build an index on a table of the schema. It asks an empty store of
// its own. The one at dbPath can be locked: database/sql closes the connection of
// an interrupted transaction in its own time, and SQLite takes the file for itself
// when its last connection closes.
func requireNoIndexIsMissing(tb testing.TB, dbPath string) {
	tb.Helper()

	db, err := sql.Open(SqliteDriverName, ":memory:")
	require.NoError(tb, err)
	db.SetMaxOpenConns(1) // each connection has a database of its own
	defer func() { require.NoError(tb, db.Close()) }()
	require.NoError(tb, createSchema(context.Background(), db))
	_, err = db.ExecContext(context.Background(), sqlMakeLookTables)
	require.NoError(tb, err)
	for query, args := range syncfixture.FaultForPath(dbPath).Ran() {
		if _, known := explainedStatements.LoadOrStore(query, true); known ||
			!readsOrWrites.MatchString(query) || ofATest.MatchString(query) {
			continue
		}
		require.False(tb, indexesATable(tb, db, query, args), "an index is missing for %s", query)
	}
}

func TestRequireNoIndexIsMissing_AsksWhileTheStoreIsLocked(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "test.db")
	store := openStoreAt(t, path)
	_, err := store.db.ExecContext(t.Context(), `DELETE FROM remote_tree WHERE 'asked by this test alone' = ''`)
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	db, err := sql.Open(SqliteDriverName, SqliteFileURI(path, nil))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	db.SetMaxOpenConns(1) // which holds the lock
	_, err = db.ExecContext(t.Context(), `PRAGMA locking_mode = EXCLUSIVE; BEGIN IMMEDIATE`)
	require.NoError(t, err)

	requireNoIndexIsMissing(t, path)
}

// indexesATable reports whether SQLite fills an index of its own from a table when
// it runs query. One it fills from rows that the statement itself puts together
// is no sign of a missing index: nothing else could find those.
func indexesATable(tb testing.TB, db *sql.DB, query string, args int) bool {
	tb.Helper()

	rows, err := db.QueryContext(context.Background(), "EXPLAIN "+query, make([]any, args)...)
	require.NoError(tb, err, query)
	defer func() { require.NoError(tb, rows.Close()) }()
	tables := map[int]bool{} // the cursors on tables that are stored
	filling := false         // an index was opened, and what fills it comes next
	for rows.Next() {
		var addr, p1, p2, p3 int
		var opcode string
		var p4, p5, comment any
		require.NoError(tb, rows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment))
		switch opcode {
		case "OpenRead", "OpenWrite":
			tables[p1] = true
		case "OpenAutoindex":
			filling = true
		case "Rewind": // it reads this from its beginning
			if filling && tables[p1] {
				return true
			}
			filling = false
		case "Yield": // it asks a part of the statement for a row
			filling = false
		}
	}
	require.NoError(tb, rows.Err())

	return false
}
