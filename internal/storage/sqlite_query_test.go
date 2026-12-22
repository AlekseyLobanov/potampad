package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"modernc.org/sqlite"
)

func TestSQLiteQueryHandoffCancellation(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		t.Run(fmt.Sprintf("prepared=%t", prepared), func(t *testing.T) {
			gate := &sqliteQueryGate{ready: make(chan struct{}), release: make(chan struct{})}
			db := sql.OpenDB(sqliteConnector{dsn: ":memory:", base: sqliteGatedDriver{
				Driver: new(sqlite.Driver), gate: gate,
			}})
			defer func() { _ = db.Close() }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			query := func() error {
				var value int
				if !prepared {
					return db.QueryRowContext(ctx, "SELECT 1").Scan(&value)
				}
				stmt, err := db.PrepareContext(t.Context(), "SELECT 1")
				if err != nil {
					return fmt.Errorf("prepare handoff query: %w", err)
				}
				defer func() { _ = stmt.Close() }()
				return stmt.QueryRowContext(ctx).Scan(&value)
			}
			done := make(chan error, 1)
			go func() { done <- query() }()
			select {
			case <-gate.ready:
			case err := <-done:
				t.Fatalf("query did not reach the row handoff: %v", err)
			}
			cancel()
			close(gate.release)
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled query returned %v", err)
			}
			if !gate.closed {
				_ = gate.rows.Close()
				t.Fatal("SQLite rows were left open after cancellation")
			}
		})
	}
}

type sqliteQueryGate struct {
	ready, release chan struct{}
	rows           driver.Rows
	closed         bool
}

type sqliteGatedDriver struct {
	driver.Driver
	gate *sqliteQueryGate
}

func (d sqliteGatedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.Driver.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open gated SQLite driver: %w", err)
	}
	return sqliteGatedConnection{conn.(sqliteConnection), d.gate}, nil
}

type sqliteGatedConnection struct {
	sqliteConnection
	gate *sqliteQueryGate
}

func (c sqliteGatedConnection) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sqliteConnection.QueryContext(context.WithoutCancel(ctx), query, args)
	return c.gate.handoff(ctx, rows, err)
}

func (c sqliteGatedConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.sqliteConnection.PrepareContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("prepare gated SQLite statement: %w", err)
	}
	return sqliteGatedStatement{stmt.(sqliteStatement), c.gate}, nil
}

type sqliteGatedStatement struct {
	sqliteStatement
	gate *sqliteQueryGate
}

func (s sqliteGatedStatement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.sqliteStatement.QueryContext(context.WithoutCancel(ctx), args)
	return s.gate.handoff(ctx, rows, err)
}

func (g *sqliteQueryGate) handoff(ctx context.Context, rows driver.Rows, err error) (driver.Rows, error) {
	if err != nil {
		return nil, err
	}
	g.rows = rows
	close(g.ready)
	<-g.release
	// Model the driver's cancellation branch that discards materialized rows.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("cancel interrupted handoff: %w", err)
	}
	return sqliteGatedRows{rows, g}, nil
}

type sqliteGatedRows struct {
	driver.Rows
	gate *sqliteQueryGate
}

func (r sqliteGatedRows) Close() error {
	r.gate.closed = true
	if err := r.Rows.Close(); err != nil {
		return fmt.Errorf("close gated SQLite rows: %w", err)
	}
	return nil
}
