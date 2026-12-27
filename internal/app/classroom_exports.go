package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/internal/transport"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

func newClassroomStager(lifecycle fx.Lifecycle, cfg config.Config, logger *zap.Logger) *export.ClassroomStager {
	directory, identityErr := classroomExportDirectory(cfg)
	stage := export.NewClassroomStager(directory)

	lifecycle.Append(fx.Hook{OnStart: func(context.Context) error {
		startExportStaging(stage, identityErr, logger)
		return nil
	}, OnStop: func(context.Context) error {
		if err := stage.Stop(); err != nil {
			return fmt.Errorf("stop classroom export staging: %w", err)
		}
		return nil
	}})
	return stage
}

type metricsWorker func(context.Context)

func (w metricsWorker) run(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	if w != nil {
		w(ctx)
	}
}

type routerComponents struct {
	fx.Out
	Router  *gin.Engine
	Metrics metricsWorker
}

func newExportRouter(cfg config.Config, db *sql.DB, service *room.Service, administrator *admin.Service, live *presence.Service, hub *realtime.Hub, ready *storage.Readiness, logger *zap.Logger, store *storage.Rooms, exports *storage.ClassroomExports) routerComponents {
	router, run := transport.NewManagedAppRouter(cfg, db, service, administrator, live, hub, ready, logger, store, exports)
	return routerComponents{Router: router, Metrics: run}
}

func classroomExportDirectory(cfg config.Config) (string, error) {
	databasePath := cfg.Database.SQLitePath
	if cfg.Database.Driver == "sqlite" {
		absolute, err := filepath.Abs(databasePath)
		if err != nil {
			return "", fmt.Errorf("invalid export SQLite identity: %w", errors.ErrUnsupported)
		}
		databasePath = absolute
	}
	identity := cfg.Database.Driver + "\n" + databasePath + "\n" + cfg.Server.Listen
	if cfg.Database.Driver == "postgres" {
		parsed, err := pgx.ParseConfig(cfg.Database.DSN)
		if err != nil {
			return "", fmt.Errorf("invalid export database identity: %w", errors.ErrUnsupported)
		}
		identity = cfg.Database.Driver + "\n" + parsed.Host + "\n" + strconv.Itoa(int(parsed.Port)) + "\n" + parsed.Database + "\n" + parsed.RuntimeParams["search_path"] + "\n" + cfg.Server.Listen
	}
	namespace := sha256.Sum256([]byte(identity))
	return filepath.Join(os.TempDir(), "potampad-exports-"+hex.EncodeToString(namespace[:8])), nil
}

func startExportStaging(stage *export.ClassroomStager, identityErr error, logger *zap.Logger) {
	if identityErr != nil {
		logger.Named("classroom_exports").Warn("export staging identity unavailable")
		return
	}
	if err := stage.Start(); err != nil {
		logger.Named("classroom_exports").Warn("export staging unavailable")
	}
}

func stopExportStaging(stage *export.ClassroomStager, logger *zap.Logger) {
	if stage != nil {
		if err := stage.Stop(); err != nil {
			logger.Named("classroom_exports").Warn("export cleanup failed")
		}
	}
}
