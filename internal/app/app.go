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
	"example.com/potampad/backend/internal/storage"
	"example.com/potampad/backend/internal/transport"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/zap"
)

func New(cfg config.Config, logger *zap.Logger, db *sql.DB) *fx.App {
	return fx.New(fx.Supply(cfg, logger, db), fx.WithLogger(func(l *zap.Logger) fxevent.Logger {
		events := &fxevent.ZapLogger{Logger: l.Named("fx")}
		events.UseLogLevel(zap.DebugLevel)
		return events
	}), fx.Invoke(registerHTTP))
}
func registerHTTP(lc fx.Lifecycle, cfg config.Config, db *sql.DB, logger *zap.Logger, shutdowner fx.Shutdowner) {
	server := &http.Server{Addr: cfg.Server.Listen, Handler: transport.NewRouter(cfg, db), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		if cfg.Database.AutoMigrate {
			if err := storage.Migrate(ctx, db, cfg.Database.Driver); err != nil {
				return err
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
	}, OnStop: server.Shutdown})
}
