package syncstore

import (
	"context"
	"database/sql"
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

// requireNoIndexIsMissing fails the test when a statement the store at dbPath ran
// makes SQLite build an index on a table of the schema.
func requireNoIndexIsMissing(tb testing.TB, dbPath string) {
	tb.Helper()

	db, err := sql.Open(SqliteDriverName, SqliteFileURI(dbPath, nil))
	require.NoError(tb, err)
	db.SetMaxOpenConns(1) // which has the temporary tables of a look
	defer func() { require.NoError(tb, db.Close()) }()
	_, err = db.ExecContext(context.Background(), sqlMakeLookTables)
	require.NoError(tb, err)
	for query, args := range syncfixture.FaultForPath(dbPath).Ran() {
		if _, known := explainedStatements.LoadOrStore(query, true); known || !readsOrWrites.MatchString(query) {
			continue
		}
		require.False(tb, indexesATable(tb, db, query, args), "an index is missing for %s", query)
	}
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
