package logging

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	"modernc.org/sqlite"
)

// FailureFields describes a failure without including error text from drivers,
// network peers, or user input. Callers supply the operation that failed.
func FailureFields(err error) []zap.Field {
	switch {
	case errors.Is(err, context.Canceled):
		return []zap.Field{zap.String("reason", "canceled")}
	case errors.Is(err, context.DeadlineExceeded):
		return []zap.Field{zap.String("reason", "deadline_exceeded")}
	case errors.Is(err, sql.ErrConnDone), errors.Is(err, driver.ErrBadConn):
		return []zap.Field{zap.String("reason", "database_connection")}
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return []zap.Field{zap.String("reason", "unexpected_eof")}
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		fields := []zap.Field{zap.String("reason", "postgres_error")}
		if validSQLState(pgErr.Code) {
			fields = append(fields, zap.String("sqlstate", pgErr.Code))
		}
		return fields
	}
	if sqliteErr, ok := errors.AsType[*sqlite.Error](err); ok {
		return []zap.Field{zap.String("reason", "sqlite_error"), zap.Int("sqlite_code", sqliteErr.Code())}
	}
	if netErr, ok := errors.AsType[net.Error](err); ok {
		return []zap.Field{zap.String("reason", "network_error"), zap.Bool("timeout", netErr.Timeout())}
	}
	return []zap.Field{zap.String("reason", "unexpected_error")}
}

func validSQLState(code string) bool {
	const sqlStateLength = 5
	if len(code) != sqlStateLength {
		return false
	}
	for _, char := range code {
		if (char < '0' || char > '9') && (char < 'A' || char > 'Z') {
			return false
		}
	}
	return true
}
