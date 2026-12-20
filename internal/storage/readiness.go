package storage

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/zap"
)

// Readiness checks the schema and logs changes in its availability.
type Readiness struct {
	driver string
	db     *sql.DB
	logger *zap.Logger

	mu      sync.Mutex
	last    time.Time
	ready   bool
	pending bool
}

func NewReadiness(driver string, db *sql.DB, logger *zap.Logger) *Readiness {
	return &Readiness{driver: driver, db: db, logger: logger.Named("readiness").With(zap.String("driver", driver))}
}

func (r *Readiness) Check(ctx context.Context) error {
	started := time.Now()
	err := CheckReady(ctx, r.db, r.driver)
	if !errors.Is(ctx.Err(), context.Canceled) {
		r.observe(started, err)
	}
	return err
}

func (r *Readiness) observe(started time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if started.Before(r.last) {
		return
	}

	ready, pending := err == nil, errors.Is(err, errMigrationRequired)
	changed := r.last.IsZero() || ready != r.ready || pending != r.pending
	r.last, r.ready, r.pending = started, ready, pending
	if !changed {
		return
	}
	switch {
	case ready:
		r.logger.Info("database ready")
	case pending:
		r.logger.Warn("database not ready", zap.String("reason", "migrations_pending"))
	default:
		r.logger.Warn("database not ready", logging.FailureFields(err)...)
	}
}
