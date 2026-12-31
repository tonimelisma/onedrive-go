package syncstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"

	"modernc.org/sqlite"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// SQLite reads and plans the text of a statement anew each time it runs, which
// costs more than most of the store's statements do. So each connection keeps the
// statements it has run, by their text, and every query of the store goes through
// here, in a transaction or not.

// SqliteDriverName is the database/sql driver the store opens its database
// with: SQLite's, with connections that keep their statements. Tests open through
// a fault-injecting wrapper of the same driver (Hooks.Driver) to reach the store's
// failure branches.
const SqliteDriverName = "sqlite-keeps-statements"

// maxKeptStatements bounds what a connection keeps: a text that is built, with as
// many placeholders as it has values, is another statement each time.
const maxKeptStatements = 128

// canBeKept matches what reads or writes rows. A script is read anew each time in
// any case, and a PRAGMA may do its work when it is read and not when it runs.
var canBeKept = regexp.MustCompile(`(?i)^\s*(SELECT|INSERT|UPDATE|DELETE|WITH|REPLACE)\b`)

//nolint:gochecknoinits // a database/sql driver is registered once per process, before anything opens a database
func init() {
	ours := &sqlite.Driver{}
	ours.MustRegisterDeterministicScalarFunction("name_key", 1, nameKey)
	sql.Register(SqliteDriverName, keepingDriver{sqlite: ours})
}

// nameKey is the SQL function name_key(path), namekey.OfPath: two paths have one key
// when OneDrive takes them for one name. SQLite's own lower() and NOCASE fold ASCII only.
func nameKey(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	path, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("syncstore: name_key takes a path, not %T", args[0])
	}

	return string(namekey.OfPath(path)), nil
}

type keepingDriver struct{ sqlite driver.Driver }

func (d keepingDriver) Open(name string) (driver.Conn, error) {
	opened, err := d.sqlite.Open(name)
	if err != nil {
		return nil, err //nolint:wrapcheck // as SQLite's driver says it
	}
	conn, ok := opened.(sqliteConn)
	if !ok {
		return nil, errors.Join(fmt.Errorf("syncstore: SQLite's connection is a %T", opened), opened.Close())
	}

	return &keepingConn{sqliteConn: conn, kept: map[string]*keptStatement{}}, nil
}

// sqliteConn is what SQLite's connection does for database/sql.
type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type sqliteStatement interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// keepingConn is a connection that keeps its statements until it closes.
// database/sql has one goroutine at a time use it.
type keepingConn struct {
	sqliteConn
	// kept has none that is running or whose rows are being read (take, giveBack), so
	// none of those is closed or runs a second time meanwhile.
	kept map[string]*keptStatement
	runs uint64
}

type keptStatement struct {
	sqliteStatement
	lastRun uint64
}

func (c *keepingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !canBeKept.MatchString(query) {
		return c.sqliteConn.ExecContext(ctx, query, args) //nolint:wrapcheck // as SQLite's driver says it
	}
	statement, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	result, err := statement.ExecContext(ctx, args)

	return result, errors.Join(err, c.giveBack(query, statement))
}

func (c *keepingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !canBeKept.MatchString(query) {
		return c.sqliteConn.QueryContext(ctx, query, args) //nolint:wrapcheck // as SQLite's driver says it
	}
	statement, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	rows, err := statement.QueryContext(ctx, args)
	if err != nil {
		return nil, errors.Join(err, c.giveBack(query, statement))
	}

	return &keptRows{Rows: rows, giveBack: func() error { return c.giveBack(query, statement) }}, nil
}

// take is the kept statement of query, or a new one when none is there.
func (c *keepingConn) take(ctx context.Context, query string) (*keptStatement, error) {
	if kept := c.kept[query]; kept != nil {
		delete(c.kept, query)

		return kept, nil
	}
	prepared, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err //nolint:wrapcheck // as SQLite's driver says it
	}
	statement, ok := prepared.(sqliteStatement)
	if !ok {
		return nil, errors.Join(fmt.Errorf("syncstore: SQLite's statement is a %T", prepared), prepared.Close())
	}

	return &keptStatement{sqliteStatement: statement}, nil
}

// giveBack keeps a statement that has run, unless another of the same text is kept,
// which ran while the rows of this one were read.
func (c *keepingConn) giveBack(query string, statement *keptStatement) error {
	if c.kept[query] != nil {
		return statement.Close() //nolint:wrapcheck // as SQLite's driver says it
	}
	err := c.makeRoom()
	c.runs++
	statement.lastRun = c.runs
	c.kept[query] = statement

	return err
}

// makeRoom closes the statement that has not run for the longest when there are as
// many as may be kept.
func (c *keepingConn) makeRoom() error {
	if len(c.kept) < maxKeptStatements {
		return nil
	}
	oldest := ""
	for query, kept := range c.kept {
		if oldest == "" || kept.lastRun < c.kept[oldest].lastRun {
			oldest = query
		}
	}
	statement := c.kept[oldest]
	delete(c.kept, oldest)

	return statement.Close() //nolint:wrapcheck // as SQLite's driver says it
}

func (c *keepingConn) Close() error {
	errs := make([]error, 0, len(c.kept)+1)
	for _, statement := range c.kept {
		errs = append(errs, statement.Close())
	}

	return errors.Join(append(errs, c.sqliteConn.Close())...)
}

// keptRows are the rows of a kept statement, which can run again once they are closed.
type keptRows struct {
	driver.Rows
	giveBack func() error
}

func (r *keptRows) Close() error {
	return errors.Join(r.Rows.Close(), r.giveBack())
}
