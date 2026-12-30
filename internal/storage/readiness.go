package storage

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"
	"github.com/pressly/goose/v3"

	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/zap"
)

// Readiness checks the schema and logs changes in its availability.
type Readiness struct {
	Health *health.Service
	driver string
	db     *sql.DB
	logger *zap.Logger

	sources     []*goose.Source
	sourceErr   error
	mu          sync.Mutex
	last        time.Time
	reason      string
	transitions logging.TransitionQueue
}

func NewReadiness(driver string, db *sql.DB, logger *zap.Logger) *Readiness {
	provider, err := migrationProvider(db, driver)
	r := &Readiness{sourceErr: err, driver: driver, db: db, logger: logger.Named("readiness").With(zap.String("driver", driver))}
	if err == nil {
		r.sources = provider.ListSources()
	}
	return r
}

func (r *Readiness) Check(ctx context.Context) error {
	started := time.Now()
	err := CheckReady(ctx, r.db, r.driver)
	if !errors.Is(ctx.Err(), context.Canceled) {
		r.observe(started, migrationReason(err))
	}
	return err
}

func migrationReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errMigrationRequired):
		return "migrations_pending"
	case errors.Is(err, errUnknownMigrations):
		return "unknown_migrations"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "migration_check_failed"
	}
}

func (r *Readiness) observe(started time.Time, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if started.Before(r.last) {
		return
	}

	changed := r.last.IsZero() || reason != r.reason
	r.last, r.reason = started, reason
	if !changed {
		return
	}
	r.transitions.Enqueue(func() {
		if reason == "" {
			r.logger.Info("database ready")
		} else {
			r.logger.Warn("database not ready", zap.String("reason", reason))
		}
	})
}

func (r *Readiness) Diagnose(ctx context.Context) (result health.StorageResult) {
	started := time.Now()
	// The connection's later defer runs first, before any log is queued.
	defer func(probeStarted time.Time) {
		reason := result.Database.Reason
		if result.Database.Status == "ok" {
			reason = result.Migrations.Reason
		}
		r.observe(probeStarted, reason)
	}(started)
	conn, err := r.db.Conn(ctx)
	if err == nil {
		defer func() { _ = conn.Close() }()
		var one int
		err = conn.QueryRowContext(ctx, "SELECT 1").Scan(&one)
	}
	result.Database = timedCheck(ctx, started, err, "database_unavailable")
	if result.Database.Status != "ok" {
		result.Migrations = health.Check{Status: "skipped", Reason: "database_unavailable"}
		result.Writable = result.Migrations
		return result
	}
	started = time.Now()
	err = r.sourceErr
	if err == nil {
		var applied map[int64]bool
		applied, err = readAppliedVersions(ctx, conn, r.driver)
		if err == nil {
			err = migrationCompatibility(r.sources, applied)
		}
	}
	result.Migrations = timedCheck(ctx, started, err, migrationReason(err))
	if r.driver == sqliteDriver {
		result.Writable = health.Check{Status: "skipped", Reason: "unsupported"}
	} else {
		started = time.Now()
		var mode string
		err = conn.QueryRowContext(ctx, "SHOW transaction_read_only").Scan(&mode)
		result.Writable = timedCheck(ctx, started, err, "write_check_failed")
		if err == nil && mode == "on" {
			result.Writable.Status = "failed"
			result.Writable.Reason = "database_read_only"
		}
	}
	return result
}

func timedCheck(ctx context.Context, start time.Time, err error, reason string) health.Check {
	now := time.Now()
	ms := max(0, now.Sub(start).Milliseconds())
	checkedAt := now.UTC()
	c := health.Check{Status: "ok", DurationMS: &ms, CheckedAt: &checkedAt}
	if err != nil {
		c.Status = "failed"
		c.Reason = reason
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			c.Reason = "timeout"
		}
	}
	return c
}
