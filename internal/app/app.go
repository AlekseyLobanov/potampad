package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/health"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

const (
	readHeaderTimeout     = 5 * time.Second
	idleTimeout           = time.Minute
	roomSweepInterval     = 250 * time.Millisecond
	historySweepInterval  = 100 * time.Millisecond
	historySweepTimeout   = time.Second
	historySweepLogEvery  = time.Minute
	presenceSweepInterval = time.Second
	retentionInterval     = time.Minute
	staleIntervals        = 2
	retentionTimeout      = 30 * time.Second
)

func serverComponents() fx.Option {
	return fx.Options(
		fx.Provide(newRoomStore, newRuntimeProvider,
			func(cfg config.Config, logger *zap.Logger, store *storage.Rooms, runtime *runtimeconfig.Provider) (*room.Service, error) {
				return newRoomService(cfg, logger, store, runtime)
			},
			func(cfg config.Config, store *storage.Rooms, runtime *runtimeconfig.Provider) *admin.Service {
				return newAdminService(cfg, store, runtime)
			}, newReadiness, presence.NewService, realtime.NewHub, newExportRouter, newClassroomStager, func(cfg config.Config, rooms *storage.Rooms, stage *export.ClassroomStager) *storage.ClassroomExports {
				return storage.NewClassroomExports(rooms, stage, cfg.HistorySigner())
			}, newHTTPServer),
		fx.Invoke(registerHTTP, registerOperations, registerDrain),
	)
}

// Fx stops hooks in reverse registration order. Register draining after
// operational workers so readiness changes before any dependency is stopped.
func registerDrain(lifecycle fx.Lifecycle, readiness *storage.Readiness) {
	lifecycle.Append(fx.Hook{OnStop: func(context.Context) error {
		readiness.Health.BeginDrain()
		return nil
	}})
}

func newRoomStore(cfg config.Config, logger *zap.Logger, db *sql.DB, hub *realtime.Hub) *storage.Rooms {
	var compression storage.SnapshotCompression
	if cfg.Archive.ActiveSnapshots {
		compression = storage.SnapshotCompression{
			MinBytes: cfg.Archive.SnapshotMinBytes, MinSavingsPercent: cfg.Archive.MinSavingsPercent,
		}
	}
	store := storage.NewRoomsWithSnapshotCompression(cfg.Database.Driver, logger, db, compression, hub.Notify)
	store.ConfigureAnalyticsCache(cfg.AnalyticsCache)
	return store
}

func newReadiness(cfg config.Config, logger *zap.Logger, db *sql.DB, runtime *runtimeconfig.Provider) *storage.Readiness {
	r := storage.NewReadiness(cfg.Database.Driver, db, logger.Named("database"))
	r.Health = health.New(r, runtime.Loaded, logger)
	r.Health.Register("runtime_refresh", staleIntervals*cfg.RuntimeConfig.RefreshInterval+cfg.RuntimeConfig.RefreshTimeout, true)
	runtime.Health = r.Health
	r.Health.Register("room_deadlines", staleIntervals*roomSweepInterval, true)
	r.Health.Register("history", staleIntervals*historySweepInterval+historySweepTimeout, true)
	r.Health.Register("retention", staleIntervals*retentionInterval+staleIntervals*retentionTimeout, true)
	r.Health.Register("group_retention", staleIntervals*retentionInterval+retentionTimeout, true)
	r.Health.Register("archive", staleIntervals*cfg.Archive.Interval+cfg.Archive.Timeout, cfg.Archive.ClosedEnabled())
	return r
}

func newRuntimeProvider(cfg config.Config, logger *zap.Logger, store *storage.Rooms) *runtimeconfig.Provider {
	return runtimeconfig.New(cfg, logger, store)
}

func newRoomService(cfg config.Config, logger *zap.Logger, store *storage.Rooms, providers ...*runtimeconfig.Provider) (*room.Service, error) {
	var runtime *runtimeconfig.Provider
	if len(providers) > 0 {
		runtime = providers[0]
	}
	service, err := room.NewService(room.Config{
		Runtime: runtime, Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings,
	}, logger, store)
	if err != nil {
		return nil, fmt.Errorf("initialize room service: %w", err)
	}
	return service, nil
}

func newAdminService(cfg config.Config, store *storage.Rooms, providers ...*runtimeconfig.Provider) *admin.Service {
	var runtime *runtimeconfig.Provider
	if len(providers) > 0 {
		runtime = providers[0]
	}
	return admin.NewService(admin.Config{Alias: cfg.Alias, Runtime: runtime, Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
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

	Lifecycle    fx.Lifecycle
	ExportStager *export.ClassroomStager `optional:"true"`
	Config       config.Config
	DB           *sql.DB
	Logger       *zap.Logger
	Shutdown     fx.Shutdowner
	Store        *storage.Rooms
	Readiness    *storage.Readiness
	Rooms        *room.Service
	Presence     *presence.Service
	Hub          *realtime.Hub
	Server       *http.Server
	Runtime      *runtimeconfig.Provider
	Metrics      metricsWorker `optional:"true"`
}

func registerHTTP(p serverLifecycle) {
	logger := p.Logger.Named("http")
	database := p.Logger.Named("database").With(zap.String("driver", p.Config.Database.Driver))
	historyStop := make(chan struct{})
	retentionCtx, stopRetention := context.WithCancel(context.Background())
	retentionDone := make(chan struct{})
	archiveDone := make(chan struct{})
	deadlinesDone := make(chan struct{})
	historyDone := make(chan struct{})
	metricsDone := make(chan struct{})
	p.Lifecycle.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		if p.Config.Server.AllowInsecureHTTP {
			logger.Warn("Insecure HTTP access is enabled; HTTP requests may expose credentials and session data", zap.String("public_url", p.Config.Server.PublicURL))
		}
		if err := prepareServerStorage(ctx, p, database); err != nil {
			return err
		}
		ln, err := listenWithRuntime(ctx, p)
		if err != nil {
			return err
		}
		p.Readiness.Health.MarkRunning()
		go sweepRoomDeadlines(retentionCtx, p.Store, p.Hub, p.Logger.Named("room_deadlines"), deadlinesDone, p.Readiness.Health)
		go sweepHistory(context.WithoutCancel(ctx), p.Store, p.Hub, p.Logger.Named("deadlines"), historyStop, historyDone, p.Readiness.Health)
		go sweepRetention(retentionCtx, p.Store, p.Presence, p.Hub, p.Logger.Named("retention"), retentionDone, p.Readiness.Health)
		go sweepArchive(retentionCtx, p.Store, p.Config.Archive, p.Logger.Named("archive"), archiveDone, p.Readiness.Health)
		go p.Metrics.run(retentionCtx, metricsDone)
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
		p.Readiness.Health.BeginDrain()
		logger.Info("HTTP shutdown started")
		stopExportStaging(p.ExportStager, p.Logger)
		runtimeErr := p.Runtime.Stop(ctx)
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
		select {
		case <-deadlinesDone:
		case <-ctx.Done():
		}
		select {
		case <-archiveDone:
		case <-ctx.Done():
		}
		select {
		case <-metricsDone:
		case <-ctx.Done():
		}
		if err := p.Server.Shutdown(ctx); err != nil {
			return errors.Join(fmt.Errorf("shutdown HTTP listener: %w", err), runtimeErr)
		}
		if runtimeErr != nil {
			return fmt.Errorf("stop runtime settings: %w", runtimeErr)
		}
		logger.Info("HTTP shutdown complete")
		return nil
	}})
}

func sweepHistory(ctx context.Context, store *storage.Rooms, hub *realtime.Hub, logger *zap.Logger, stop <-chan struct{}, done chan<- struct{}, diagnostics ...*health.Service) {
	defer close(done)
	var diagnostic *health.Service
	if len(diagnostics) > 0 {
		diagnostic = diagnostics[0]
	}
	ticker := time.NewTicker(historySweepInterval)
	defer ticker.Stop()
	var lastWarning time.Time
	var warned bool
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			err := expireHistory(ctx, store, hub, now)
			diagnostic.Observe(ctx, "history", err)
			if err != nil {
				if lastWarning.IsZero() || now.Sub(lastWarning) >= historySweepLogEvery {
					logger.Warn("room deadline sweep failed", logging.FailureFields(err)...)
					lastWarning = now
					warned = true
				}
			} else if warned {
				logger.Info("room deadline sweep recovered")
				warned = false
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

func sweepRetention(ctx context.Context, store *storage.Rooms, live *presence.Service, hub *realtime.Hub, logger *zap.Logger, done chan<- struct{}, diagnostics ...*health.Service) {
	defer close(done)
	var diagnostic *health.Service
	if len(diagnostics) > 0 {
		diagnostic = diagnostics[0]
	}
	_ = sweepGroupRetention(ctx, store, hub, logger, diagnostic)
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	presenceTicker := time.NewTicker(presenceSweepInterval)
	defer presenceTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-presenceTicker.C:
			var losses []struct{ alias, client string }
			live.SweepAll(now, func(alias string, notice presence.Notice) {
				hub.Publish(alias, notice)
				if notice.Type == "presence.left" {
					if ids, ok := notice.Payload.(map[string]string); ok {
						losses = append(losses, struct{ alias, client string }{alias, ids["client_id"]})
					}
				}
			})
			for _, loss := range losses {
				if err := store.ObserveRoomConnection(ctx, loss.alias, loss.client, false, now); err != nil {
					logger.Warn("observe expired room connection", zap.String("room_alias", loss.alias), zap.Error(err))
				}
			}
			if err := store.ConfirmReviewDisconnects(ctx, now); err != nil {
				logger.Warn("confirm room disconnections", zap.Error(err))
			}
		case now := <-ticker.C:
			store.ExpireAnalyticsCache(now)
			groupErr := sweepGroupRetention(ctx, store, hub, logger, diagnostic)
			run, cancel := context.WithTimeout(ctx, retentionTimeout)
			count, err := store.PurgeExpired(run, now, func(alias string) bool {
				return live.Snapshot(alias, time.Now()).ParticipantCount > 0
			})
			_, pruneErr := store.PruneTerminalOperations(run, now)
			err = errors.Join(err, groupErr, pruneErr, store.PruneGroupReviewOrders(run, now))
			cancel()
			diagnostic.Observe(ctx, "retention", err)
			if err != nil && ctx.Err() == nil {
				logger.Warn("room retention sweep failed", logging.FailureFields(err)...)
			}
			if count > 0 {
				logger.Info("expired rooms purged", zap.Int("count", count))
			}
		}
	}
}

func sweepRoomDeadlines(ctx context.Context, store *storage.Rooms, hub *realtime.Hub, logger *zap.Logger, done chan<- struct{}, diagnostics ...*health.Service) {
	defer close(done)
	var diagnostic *health.Service
	if len(diagnostics) > 0 {
		diagnostic = diagnostics[0]
	}
	ticker := time.NewTicker(roomSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			_, err := store.ExpireRooms(ctx, now, hub.Notify)
			diagnostic.Observe(ctx, "room_deadlines", err)
			if err != nil && ctx.Err() == nil {
				logger.Warn("room deadline sweep failed", zap.Error(err))
			}
		}
	}
}

func listenWithRuntime(ctx context.Context, p serverLifecycle) (net.Listener, error) {
	var listen net.ListenConfig
	ln, err := listen.Listen(ctx, "tcp", p.Server.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if err := p.Runtime.Start(ctx); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("start runtime configuration: %w", err)
	}
	return ln, nil
}

func prepareServerStorage(ctx context.Context, p serverLifecycle, database *zap.Logger) error {
	if p.Config.Database.AutoMigrate {
		database.Info("applying database migrations")
		if err := storage.Migrate(ctx, p.DB, p.Config.Database.Driver); err != nil {
			return fmt.Errorf("auto-migrate database: %w", err)
		}
		database.Info("database migrations complete")
	}
	if p.Readiness.Check(ctx) == nil {
		if _, err := p.Store.ExpireRooms(ctx, time.Now(), p.Hub.Notify); err != nil {
			database.Warn("room deadline startup reconciliation failed", zap.Error(err))
		}
		count, err := p.Store.ExpireRuns(ctx, time.Now())
		if err != nil {
			return fmt.Errorf("reconcile saved run deadlines: %w", err)
		}
		database.Info("saved run deadlines reconciled", zap.Int("expired_runs", count))
	} else {
		database.Info("saved run deadline reconciliation skipped", zap.String("reason", "database_not_ready"))
	}
	return nil
}

func sweepGroupRetention(ctx context.Context, store *storage.Rooms, hub *realtime.Hub, logger *zap.Logger, diagnostic *health.Service) error {
	run, cancel := context.WithTimeout(ctx, retentionTimeout)
	defer cancel()
	count, err := store.PurgeGroups(run, time.Now().UTC(), hub.Notify)
	diagnostic.Observe(ctx, "group_retention", err)
	if err != nil && ctx.Err() == nil {
		logger.Warn("group retention sweep failed", logging.FailureFields(err)...)
	}
	if count > 0 {
		logger.Info("expired groups purged", zap.Int("count", count))
	}
	if err != nil {
		return fmt.Errorf("purge groups: %w", err)
	}
	return nil
}
