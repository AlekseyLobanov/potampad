package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

func registerOperations(lifecycle fx.Lifecycle, cfg config.Config, store *storage.Rooms, logger *zap.Logger) {
	worker := storage.NewOperations(store, func() bool { return strings.TrimSpace(cfg.Admin.Token) != "" })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lifecycle.Append(fx.Hook{OnStart: func(context.Context) error {
		go runOperations(ctx, store, worker, logger.Named("operations"), done)
		return nil
	}, OnStop: func(ctx context.Context) error {
		cancel()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
}

const operationItemBudget = 32

func runOperations(ctx context.Context, store *storage.Rooms, worker *storage.Operations, logger *zap.Logger, done chan<- struct{}) {
	defer close(done)
	timer := time.NewTimer(roomSweepInterval)
	defer timer.Stop()
	var lastWarning time.Time
	for {
		progress, err := drainOperationCycle(ctx, store, worker)
		if err != nil && ctx.Err() == nil && (lastWarning.IsZero() || time.Since(lastWarning) >= time.Minute) {
			logger.Warn("operation sweep failed", zap.Error(err))
			lastWarning = time.Now()
		}
		if ctx.Err() != nil {
			return
		}
		if progress && err == nil {
			continue
		}
		timer.Reset(roomSweepInterval)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func applyPendingOperations(ctx context.Context, store *storage.Rooms, worker *storage.Operations) error {
	_, err := drainOperationCycle(ctx, store, worker)
	return err
}

func drainOperationCycle(ctx context.Context, store *storage.Rooms, worker *storage.Operations) (bool, error) {
	after := ""
	progress := false
	failures := 0
	var firstError error
	for {
		if err := ctx.Err(); err != nil {
			return progress, fmt.Errorf("cancel operation sweep: %w", err)
		}
		ids, err := store.PendingOperationsAfter(ctx, after)
		if err != nil {
			return progress, fmt.Errorf("scan pending operations: %w", err)
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return progress, fmt.Errorf("cancel operation sweep: %w", err)
			}
			applied, err := drainOperationJob(ctx, worker, id)
			progress = progress || applied
			if err != nil {
				failures++
				if firstError == nil {
					firstError = fmt.Errorf("operation %s: %w", id, err)
				}
			}
			after = id
		}
	}
	if firstError != nil {
		return progress, fmt.Errorf("%d operation failures; first: %w", failures, firstError)
	}
	return progress, nil
}

func drainOperationJob(ctx context.Context, worker *storage.Operations, id string) (bool, error) {
	progress := false
	for range operationItemBudget {
		if err := ctx.Err(); err != nil {
			return progress, fmt.Errorf("cancel operation job: %w", err)
		}
		applied, err := worker.ApplyNext(ctx, id)
		if err != nil {
			return progress, fmt.Errorf("apply operation job: %w", err)
		}
		if !applied {
			return progress, nil
		}
		progress = true
	}
	return progress, nil
}
