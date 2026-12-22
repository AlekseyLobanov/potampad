package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"modernc.org/sqlite"
)

// A test-only SQL function holds SQLite inside the first statement step until
// the test has cancelled the query. Use a scoped key so each run owns its gate.
var sqliteTestGates sync.Map

var installSQLiteTestGate = sync.OnceValue(func() error {
	return sqlite.RegisterScalarFunction("potampad_query_gate", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		value, ok := sqliteTestGates.Load(args[0])
		if !ok {
			return nil, errors.New("unknown SQLite test gate")
		}
		gate := value.(sqliteTestGate)
		close(gate.ready)
		<-gate.release
		return int64(0), nil
	})
})

type sqliteTestGate struct {
	ready, release chan struct{}
}

func requireSQLiteTestGate(t *testing.T) {
	t.Helper()
	if err := installSQLiteTestGate(); err != nil {
		t.Fatal(err)
	}
}

func cancelSQLiteAtGate(t *testing.T, query func(context.Context, string) error, whileReading func(), mayComplete bool) {
	t.Helper()
	requireSQLiteTestGate(t)
	name := newUUID(time.Now())
	gate := sqliteTestGate{ready: make(chan struct{}), release: make(chan struct{})}
	sqliteTestGates.Store(name, gate)
	defer sqliteTestGates.Delete(name)
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- query(ctx, name) }()
	select {
	case <-gate.ready:
	case err := <-done:
		t.Fatalf("query did not reach the SQLite gate: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("SQLite query did not start")
	}
	if whileReading != nil {
		whileReading()
	}
	cancel()
	release()
	select {
	case err := <-done:
		// SQLite can complete a row at the handoff before its interrupt
		// watcher runs. A query still calculating its first row must stop.
		if !errors.Is(err, context.Canceled) && (!mayComplete || err != nil) {
			t.Fatalf("cancelled SQLite query returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("cancelled SQLite query did not release its connection")
	}
}

func TestSQLiteQueryHandoffCancellation(t *testing.T) {
	requireSQLiteTestGate(t)
	t.Run("returned-cursor", checkSQLiteReturnedCursor)
	const compute = `
WITH RECURSIVE n(i) AS (SELECT potampad_query_gate($1) UNION ALL SELECT i+1 FROM n WHERE i<100000000)
SELECT sum(i) FROM n`
	const handoff = "SELECT n+potampad_query_gate($1) FROM test_rows"
	for _, tc := range []struct {
		name, query string
		mayComplete bool
	}{
		{"before-first-row", compute, false},
		{"row-handoff", handoff, true},
	} {
		for _, prepared := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/prepared=%t", tc.name, prepared), func(t *testing.T) {
				checkSQLiteQueryCancellation(t, tc.query, prepared, tc.mayComplete)
			})
		}
	}
}

func checkSQLiteQueryCancellation(t *testing.T, query string, prepared, mayComplete bool) {
	t.Helper()
	db, err := Open(t.Context(), config.Database{Driver: sqliteDriver, SQLitePath: t.TempDir() + "/test.db"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE test_rows(n INT); INSERT INTO test_rows VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	if prepared {
		stmt, err := db.PrepareContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stmt.Close() }()
		cancelSQLiteAtGate(t, func(ctx context.Context, gate string) error {
			return scanSQLiteTestRow(stmt.QueryRowContext(ctx, gate))
		}, nil, mayComplete)
	} else {
		cancelSQLiteAtGate(t, func(ctx context.Context, gate string) error {
			return scanSQLiteTestRow(db.QueryRowContext(ctx, query, gate))
		}, nil, mayComplete)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, "INSERT INTO test_rows VALUES(2)"); err != nil {
		t.Fatalf("write after cancellation: %v", err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM test_rows").Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("expected the next query to see both writes: %d, %v", rows, err)
	}
}

func scanSQLiteTestRow(row *sql.Row) error {
	var value int64
	if err := row.Scan(&value); err != nil {
		return fmt.Errorf("scan SQLite test row: %w", err)
	}
	return nil
}

func checkSQLiteReturnedCursor(t *testing.T) {
	t.Helper()
	var closed atomic.Int32
	db := sql.OpenDB(countingSQLiteConnector{closed: &closed})
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows, err := db.QueryContext(ctx, "SELECT 1 UNION ALL SELECT 2")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatalf("no first row: %v", rows.Err())
	}
	cancel()
	probe, cancelProbe := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelProbe()
	if err := db.PingContext(probe); err != nil {
		t.Fatalf("cancelled cursor held the only connection: %v", err)
	}
	if count := closed.Load(); count != 1 {
		t.Fatalf("cancellation closed the underlying cursor %d times", count)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if count := closed.Load(); count != 1 {
		t.Fatalf("underlying cursor closed %d times", count)
	}
}

type countingSQLiteConnector struct {
	closed *atomic.Int32
}

func (c countingSQLiteConnector) Driver() driver.Driver { return new(sqlite.Driver) }

func (c countingSQLiteConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(":memory:")
	if err != nil {
		return nil, fmt.Errorf("open test SQLite connection: %w", err)
	}
	return countingSQLiteConn{Conn: conn, closed: c.closed}, nil
}

type countingSQLiteConn struct {
	driver.Conn
	closed *atomic.Int32
}

func (c countingSQLiteConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, fmt.Errorf("read counted SQLite rows: %w", err)
	}
	return countedSQLiteRows{Rows: rows, closed: c.closed}, nil
}

type countedSQLiteRows struct {
	driver.Rows
	closed *atomic.Int32
}

func (r countedSQLiteRows) Close() error {
	r.closed.Add(1)
	if err := r.Rows.Close(); err != nil {
		return fmt.Errorf("close counted SQLite rows: %w", err)
	}
	return nil
}
