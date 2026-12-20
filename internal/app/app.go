package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"example.com/potampad/backend/internal/admin"
	"example.com/potampad/backend/internal/config"
	"example.com/potampad/backend/internal/presence"
	"example.com/potampad/backend/internal/room"
	"example.com/potampad/backend/internal/storage"
	"example.com/potampad/backend/internal/transport"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/zap"
)

const (
	readHeaderTimeout    = 5 * time.Second
	idleTimeout          = time.Minute
	historySweepInterval = 100 * time.Millisecond
	historySweepTimeout  = time.Second
	retentionInterval    = time.Minute
	retentionTimeout     = 30 * time.Second
)

func New(cfg config.Config, logger *zap.Logger, db *sql.DB) *fx.App {
	return fx.New(fx.Supply(cfg, logger, db), fx.WithLogger(func(l *zap.Logger) fxevent.Logger {
		events := &fxevent.ZapLogger{Logger: l.Named("fx")}
		events.UseLogLevel(zap.DebugLevel)
		return events
	}), fx.Invoke(registerHTTP))
}

func registerHTTP(lc fx.Lifecycle, cfg config.Config, db *sql.DB, logger *zap.Logger, shutdowner fx.Shutdowner) error {
	logger = logger.Named("http")
	roomStore := storage.NewRooms(cfg.Database.Driver, logger, db)
	service, err := room.NewService(room.Config{
		Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings,
	}, logger, roomStore)
	if err != nil {
		return fmt.Errorf("initialize room service: %w", err)
	}
	live := presence.NewService()
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, roomStore)
	historyStop := make(chan struct{})
	retentionCtx, stopRetention := context.WithCancel(context.Background())
	retentionDone := make(chan struct{})
	historyDone := make(chan struct{})
	server := &http.Server{Addr: cfg.Server.Listen, Handler: transport.NewAppRouter(cfg, db, service, administrator, live), ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		if cfg.Database.AutoMigrate {
			if err := storage.Migrate(ctx, db, cfg.Database.Driver); err != nil {
				return fmt.Errorf("auto-migrate database: %w", err)
			}
		}
		var listen net.ListenConfig
		ln, err := listen.Listen(ctx, "tcp", server.Addr)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		go sweepHistory(context.WithoutCancel(ctx), roomStore, logger, historyStop, historyDone)
		go sweepRetention(retentionCtx, roomStore, live, logger, retentionDone)
		logger.Info("HTTP listening", zap.String("address", ln.Addr().String()))
		go func() {
			if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("HTTP server stopped", zap.Error(err))
				if e := shutdowner.Shutdown(fx.ExitCode(1)); e != nil {
					logger.Error("shutdown request failed", zap.Error(e))
				}
			}
		}()
		return nil
	}, OnStop: func(ctx context.Context) error {
		service.StopStreams()
		stopRetention()
		close(historyStop)
		select {
		case <-retentionDone:
		case <-ctx.Done():
		}
		select {
		case <-historyDone:
		case <-ctx.Done():
		}
		if err := server.Shutdown(ctx); err != nil {
			return fmt.Errorf("shutdown HTTP listener: %w", err)
		}
		return nil
	}})
	return nil
}

func sweepHistory(ctx context.Context, store *storage.Rooms, logger *zap.Logger, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(historySweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			if err := expireHistory(ctx, store, now); err != nil {
				logger.Warn("history group expiry failed", zap.Error(err))
			}
		}
	}
}

func expireHistory(ctx context.Context, store *storage.Rooms, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, historySweepTimeout)
	defer cancel()
	if err := store.ExpireHistory(ctx, now); err != nil {
		return fmt.Errorf("expire due history groups: %w", err)
	}
	return nil
}

func sweepRetention(ctx context.Context, store *storage.Rooms, live *presence.Service, logger *zap.Logger, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			run, cancel := context.WithTimeout(ctx, retentionTimeout)
			_, err := store.PurgeExpired(run, now, func(alias string) bool {
				return live.Snapshot(alias, time.Now()).ParticipantCount > 0
			})
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn("room retention sweep failed", zap.Error(err))
			}
		}
	}
}
