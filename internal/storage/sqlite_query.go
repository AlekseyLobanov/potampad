package storage

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
)

// sqliteConnector preserves the driver interfaces used by database/sql and
// keeps ownership of SQLite result rows clear during a cancelled query.
type sqliteConnector struct {
	dsn  string
	base driver.Driver
}

func (c sqliteConnector) Driver() driver.Driver { return c.base }

func (c sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("connect to SQLite: %w", err)
	}
	raw, err := c.Driver().Open(c.dsn)
	if err != nil {
		return nil, fmt.Errorf("open SQLite connection: %w", err)
	}
	conn, ok := raw.(sqliteConnection)
	if !ok {
		return nil, errors.Join(errDatabase, raw.Close())
	}
	return sqliteQueryConnection{conn}, nil
}

type sqliteConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.Pinger
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
}

type sqliteQueryConnection struct {
	sqliteConnection
}

func (c sqliteQueryConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return sqliteQueryRows(ctx, func(queryCtx context.Context) (driver.Rows, error) {
		return c.sqliteConnection.QueryContext(queryCtx, query, args)
	})
}

func (c sqliteQueryConnection) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c sqliteQueryConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.sqliteConnection.PrepareContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("prepare SQLite statement: %w", err)
	}
	return sqliteQueryStatement{stmt.(sqliteStatement)}, nil
}

type sqliteStatement interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type sqliteQueryStatement struct {
	sqliteStatement
}

func (s sqliteQueryStatement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return sqliteQueryRows(ctx, func(queryCtx context.Context) (driver.Rows, error) {
		return s.sqliteStatement.QueryContext(queryCtx, args)
	})
}

func sqliteQueryRows(ctx context.Context, query func(context.Context) (driver.Rows, error)) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("query SQLite: %w", err)
	}
	// modernc.org/sqlite v1.37.1 can discard already opened rows if its
	// cancellation callback wins just before QueryContext returns. The open
	// statement keeps a WAL read snapshot on the pooled connection, which
	// can make later BEGIN IMMEDIATE calls fail with SQLITE_BUSY_SNAPSHOT.
	// Keep the initial step free of interrupts so we always receive the rows.
	// database/sql still owns the original context for row iteration and the
	// transaction. SQLite's configured busy timeout still limits lock waits.
	rows, err := query(context.WithoutCancel(ctx))
	if cancelled := ctx.Err(); cancelled != nil {
		if rows != nil {
			cancelled = errors.Join(cancelled, rows.Close())
		}
		return nil, cancelled
	}
	return rows, err
}
