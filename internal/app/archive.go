package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

var (
	errArchiveEnabled  = errors.New("disable archive writers before restoring legacy data")
	errArchiveDisabled = errors.New("enable snapshots or events in the archive configuration before compacting")
)

// Archive runs compaction to completion or restores the legacy format.
func Archive(ctx context.Context, path string, restore bool) error {
	return run(ctx, path, false, fx.NopLogger, fx.Provide(openDatabase, func(cfg config.Config, db *sql.DB) commandAction {
		return func(ctx context.Context) error {
			return runArchive(ctx, cfg, db, restore)
		}
	}))
}

func runArchive(ctx context.Context, cfg config.Config, db *sql.DB, restore bool) error {
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	if restore {
		if err := storage.CheckArchiveRestoreReady(ctx, db, cfg.Database.Driver); err != nil {
			return fmt.Errorf("check schema for archive restore: %w", err)
		}
		if cfg.Archive.ClosedEnabled() || cfg.Archive.ActiveSnapshots {
			return errArchiveEnabled
		}
		if err := store.RestoreArchive(ctx); err != nil {
			return fmt.Errorf("restore archived snapshots and events: %w", err)
		}
		return nil
	}
	if err := storage.CheckArchiveCompactionReady(ctx, db, cfg.Database.Driver); err != nil {
		return fmt.Errorf("check schema for archive compaction: %w", err)
	}
	if !cfg.Archive.ClosedEnabled() {
		return errArchiveDisabled
	}
	for {
		count, err := store.ArchiveClosed(ctx, cfg.Archive)
		if err != nil {
			return fmt.Errorf("compact closed rooms: %w", err)
		}
		if count == 0 {
			return nil
		}
	}
}

func sweepArchive(ctx context.Context, store *storage.Rooms, cfg config.Archive, logger *zap.Logger, done chan<- struct{}, diagnostics ...*health.Service) {
	defer close(done)
	if !cfg.ClosedEnabled() {
		return
	}
	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run, cancel := context.WithTimeout(ctx, cfg.Timeout)
			count, err := store.ArchiveClosed(run, cfg)
			cancel()
			if len(diagnostics) > 0 {
				diagnostics[0].Observe(ctx, "archive", err)
			}
			if err != nil && ctx.Err() == nil {
				logger.Warn("closed room archive sweep failed", logging.FailureFields(err)...)
			}
			if count > 0 {
				logger.Info("closed room archive sweep progressed", zap.Int("steps", count))
			}
		}
	}
}
