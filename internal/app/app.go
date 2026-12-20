package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"example.com/potampad/backend/internal/config"
	"example.com/potampad/backend/internal/room"
	"example.com/potampad/backend/internal/storage"
	"example.com/potampad/backend/internal/transport"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/zap"
)

const (
	readHeaderTimeout = 5 * time.Second
	idleTimeout       = time.Minute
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
		Alias: cfg.Alias, ReviewerSecretLength: cfg.Reviewer.SecretLength, ResolveSettings: cfg.ResolveSettings,
	}, logger, roomStore)
	if err != nil {
		return fmt.Errorf("initialize room service: %w", err)
	}
	server := &http.Server{Addr: cfg.Server.Listen, Handler: transport.NewRouter(cfg, db, service), ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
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
		if err := server.Shutdown(ctx); err != nil {
			return fmt.Errorf("shutdown HTTP listener: %w", err)
		}
		return nil
	}})
	return nil
}
