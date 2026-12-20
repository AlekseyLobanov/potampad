package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/internal/transport"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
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

func serverComponents() fx.Option {
	return fx.Options(
		fx.Provide(newRoomStore, newRoomService, newAdminService, presence.NewService, realtime.NewHub, transport.NewAppRouter, newHTTPServer),
		fx.Invoke(registerHTTP),
	)
}

func newRoomStore(cfg config.Config, logger *zap.Logger, db *sql.DB) *storage.Rooms {
	return storage.NewRooms(cfg.Database.Driver, logger, db)
}

func newRoomService(cfg config.Config, logger *zap.Logger, store *storage.Rooms) (*room.Service, error) {
	service, err := room.NewService(room.Config{
		Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings,
	}, logger, store)
	if err != nil {
		return nil, fmt.Errorf("initialize room service: %w", err)
	}
	return service, nil
}

func newAdminService(cfg config.Config, store *storage.Rooms) *admin.Service {
	return admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
}

func newHTTPServer(cfg config.Config, router *gin.Engine, logger *zap.Logger) (*http.Server, error) {
	errorLog, err := zap.NewStdLogAt(logger.Named("http"), zap.ErrorLevel)
	if err != nil {
		return nil, fmt.Errorf("initialize HTTP error logger: %w", err)
	}
	return &http.Server{
		Addr: cfg.Server.Listen, Handler: router, ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout: idleTimeout, ErrorLog: errorLog,
	}, nil
}

type serverLifecycle struct {
	fx.In

	Lifecycle fx.Lifecycle
	Config    config.Config
	DB        *sql.DB
	Logger    *zap.Logger
	Shutdown  fx.Shutdowner
	Store     *storage.Rooms
	Rooms     *room.Service
	Presence  *presence.Service
	Hub       *realtime.Hub
	Server    *http.Server
}

func registerHTTP(p serverLifecycle) {
	logger := p.Logger.Named("http")
	historyStop := make(chan struct{})
	retentionCtx, stopRetention := context.WithCancel(context.Background())
	retentionDone := make(chan struct{})
	historyDone := make(chan struct{})
	p.Lifecycle.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		if p.Config.Database.AutoMigrate {
			if err := storage.Migrate(ctx, p.DB, p.Config.Database.Driver); err != nil {
				return fmt.Errorf("auto-migrate database: %w", err)
			}
		}
		if storage.CheckReady(ctx, p.DB, p.Config.Database.Driver) == nil {
			if _, err := p.Store.ExpireRuns(ctx, time.Now()); err != nil {
				return fmt.Errorf("reconcile saved run deadlines: %w", err)
			}
		}
		var listen net.ListenConfig
		ln, err := listen.Listen(ctx, "tcp", p.Server.Addr)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		go sweepHistory(context.WithoutCancel(ctx), p.Store, p.Hub, logger, historyStop, historyDone)
		go sweepRetention(retentionCtx, p.Store, p.Presence, logger, retentionDone)
		logger.Info("HTTP listening", zap.String("address", ln.Addr().String()))
		go func() {
			if err := p.Server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("HTTP server stopped", zap.Error(err))
				if e := p.Shutdown.Shutdown(fx.ExitCode(1)); e != nil {
					logger.Error("shutdown request failed", zap.Error(e))
				}
			}
		}()
		return nil
	}, OnStop: func(ctx context.Context) error {
		p.Rooms.StopStreams()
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
		if err := p.Server.Shutdown(ctx); err != nil {
			return fmt.Errorf("shutdown HTTP listener: %w", err)
		}
		return nil
	}})
}

func sweepHistory(ctx context.Context, store *storage.Rooms, hub *realtime.Hub, logger *zap.Logger, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(historySweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			if err := expireHistory(ctx, store, hub, now); err != nil {
				logger.Warn("room deadline sweep failed", zap.Error(err))
			}
		}
	}
}

func expireHistory(ctx context.Context, store *storage.Rooms, hub *realtime.Hub, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, historySweepTimeout)
	defer cancel()
	_, executionErr := store.ExpireRuns(ctx, now, hub.Notify)
	return errors.Join(store.ExpireHistory(ctx, now), executionErr)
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
