package syncstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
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
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic(fmt.Sprintf("syncstore: SQLite's driver is not registered: %v", err))
	}
	sql.Register(SqliteDriverName, keepingDriver{sqlite: db.Driver()}) // nothing was opened yet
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
	kept map[string]*keptStatement
	runs uint64
}

type keptStatement struct {
	sqliteStatement
	lastRun uint64
	// isRead says that rows of it are still being read: until they are closed it
	// cannot run again.
	isRead bool
}

func (c *keepingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !c.keeps(query) {
		return c.sqliteConn.ExecContext(ctx, query, args) //nolint:wrapcheck // as SQLite's driver says it
	}
	statement, err := c.statement(ctx, query)
	if err != nil {
		return nil, err
	}

	return statement.ExecContext(ctx, args) //nolint:wrapcheck // as SQLite's driver says it
}

func (c *keepingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !c.keeps(query) {
		return c.sqliteConn.QueryContext(ctx, query, args) //nolint:wrapcheck // as SQLite's driver says it
	}
	statement, err := c.statement(ctx, query)
	if err != nil {
		return nil, err
	}
	rows, err := statement.QueryContext(ctx, args)
	if err != nil {
		return nil, err //nolint:wrapcheck // as SQLite's driver says it
	}
	statement.isRead = true

	return &keptRows{Rows: rows, of: statement}, nil
}

// keeps reports whether query runs as a kept statement.
func (c *keepingConn) keeps(query string) bool {
	if kept := c.kept[query]; kept != nil {
		return !kept.isRead
	}

	return canBeKept.MatchString(query)
}

// statement is the kept statement of query, prepared when there is none.
func (c *keepingConn) statement(ctx context.Context, query string) (*keptStatement, error) {
	kept := c.kept[query]
	if kept == nil {
		if err := c.makeRoom(); err != nil {
			return nil, err
		}
		prepared, err := c.PrepareContext(ctx, query)
		if err != nil {
			return nil, err //nolint:wrapcheck // as SQLite's driver says it
		}
		statement, ok := prepared.(sqliteStatement)
		if !ok {
			return nil, errors.Join(fmt.Errorf("syncstore: SQLite's statement is a %T", prepared), prepared.Close())
		}
		kept = &keptStatement{sqliteStatement: statement}
		c.kept[query] = kept
	}
	c.runs++
	kept.lastRun = c.runs

	return kept, nil
}

// makeRoom closes the statement that has not run for the longest when there are as
// many as may be kept. One whose rows are being read stays.
func (c *keepingConn) makeRoom() error {
	if len(c.kept) < maxKeptStatements {
		return nil
	}
	oldest := ""
	for query, kept := range c.kept {
		if !kept.isRead && (oldest == "" || kept.lastRun < c.kept[oldest].lastRun) {
			oldest = query
		}
	}
	if oldest == "" {
		return nil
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
	of *keptStatement
}

func (r *keptRows) Close() error {
	r.of.isRead = false

	return r.Rows.Close() //nolint:wrapcheck // as SQLite's driver says it
}
