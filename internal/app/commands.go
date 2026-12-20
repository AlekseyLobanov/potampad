package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/logging"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/zap"
)

const shutdownTimeout = 10 * time.Second

var errServerExit = errors.New("HTTP server exited unsuccessfully")

// commandResources also closes providers acquired before a startup failure.
type commandResources struct {
	close []func() error
}

func (r *commandResources) release() error {
	var err error
	for _, close := range slices.Backward(r.close) {
		err = errors.Join(err, close())
	}
	return err
}

func openDatabase(ctx context.Context, resources *commandResources, cfg config.Config) (*sql.DB, error) {
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	resources.close = append(resources.close, db.Close)
	return db, nil
}

func newLogger(resources *commandResources, cfg config.Config) (*zap.Logger, error) {
	logger, cleanup, err := logging.New(cfg.Logging)
	if err != nil {
		return nil, fmt.Errorf("initialize logs: %w", err)
	}
	resources.close = append(resources.close, cleanup)
	return logger, nil
}

func fxLogger(logger *zap.Logger) fxevent.Logger {
	events := &fxevent.ZapLogger{Logger: logger.Named("fx")}
	events.UseLogLevel(zap.DebugLevel)
	return events
}

func Serve(ctx context.Context, path string) error {
	return run(ctx, path, true, serverComponents(), fx.Provide(openDatabase))
}

type commandAction func(context.Context) error

func Validate(ctx context.Context, path string, out io.Writer) error {
	return run(ctx, path, false, fx.NopLogger, fx.Provide(func(_ config.Config) commandAction {
		return func(context.Context) error {
			if _, err := fmt.Fprintln(out, "configuration valid"); err != nil {
				return fmt.Errorf("write command output: %w", err)
			}
			return nil
		}
	}))
}

func Migrate(ctx context.Context, path string) error {
	return runMigration(ctx, path, storage.Migrate)
}

func MigrateDown(ctx context.Context, path string) error {
	return runMigration(ctx, path, storage.MigrateDown)
}

func MigrateUpTo(ctx context.Context, path string, version int64) error {
	return runMigration(ctx, path, func(ctx context.Context, db *sql.DB, driver string) error {
		return storage.MigrateTo(ctx, db, driver, version, true)
	})
}

func MigrateDownTo(ctx context.Context, path string, version int64) error {
	return runMigration(ctx, path, func(ctx context.Context, db *sql.DB, driver string) error {
		return storage.MigrateTo(ctx, db, driver, version, false)
	})
}

func MigrationCheck(ctx context.Context, path string, out io.Writer) error {
	return run(ctx, path, false, fx.NopLogger, fx.Provide(func(cfg config.Config) commandAction {
		return func(ctx context.Context) error {
			report, err := storage.InspectMigrations(ctx, cfg.Database)
			if err != nil {
				return fmt.Errorf("inspect database migrations: %w", err)
			}
			if _, err := fmt.Fprintf(out, "driver: %s\ncurrent version: %05d\nstatus: %s\nmigrations:\n",
				cfg.Database.Driver, report.CurrentVersion, report.State); err != nil {
				return fmt.Errorf("write migration check: %w", err)
			}
			for _, migration := range report.Migrations {
				if _, err := fmt.Fprintf(out, "%05d %s %s\n", migration.Version, migrationState(migration), migration.File); err != nil {
					return fmt.Errorf("write migration check: %w", err)
				}
			}
			return nil
		}
	}))
}

func MigrationStatus(ctx context.Context, path string, out io.Writer) error {
	return runMigration(ctx, path, func(ctx context.Context, db *sql.DB, driver string) error {
		statuses, err := storage.MigrationStatuses(ctx, db, driver)
		if err != nil {
			return fmt.Errorf("read migration status: %w", err)
		}
		for _, migration := range statuses {
			if _, err := fmt.Fprintf(out, "%05d %s\n", migration.Version, migrationState(migration)); err != nil {
				return fmt.Errorf("write migration status: %w", err)
			}
		}
		return nil
	})
}

func migrationState(migration storage.MigrationStatus) string {
	if migration.Applied {
		return "applied"
	}
	return "pending"
}

func runMigration(ctx context.Context, path string, action func(context.Context, *sql.DB, string) error) error {
	return run(ctx, path, false, fx.NopLogger, fx.Provide(openDatabase, func(cfg config.Config, db *sql.DB) commandAction {
		return func(ctx context.Context) error { return action(ctx, db, cfg.Database.Driver) }
	}))
}

func run(ctx context.Context, path string, wait bool, options ...fx.Option) (err error) {
	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	resources := &commandResources{}
	defer func() { err = errors.Join(err, resources.release()) }()
	var action commandAction
	if wait {
		logger, err := newLogger(resources, cfg)
		if err != nil {
			return err
		}
		options = append(options, fx.Supply(logger), fx.WithLogger(fxLogger))
	} else {
		options = append(options, fx.Populate(&action))
	}

	start, cancel := context.WithCancel(ctx)
	if wait {
		cancel()
		start, cancel = context.WithTimeout(ctx, fx.DefaultTimeout)
	}
	defer cancel()
	graph := fx.New(fx.Supply(resources, cfg), fx.Provide(func() context.Context { return start }), fx.Options(options...))
	if err := graph.Start(start); err != nil {
		return fmt.Errorf("start command: %w", err)
	}
	cancel()
	var exitCode int
	if wait {
		select {
		case <-ctx.Done():
		case signal := <-graph.Wait():
			exitCode = signal.ExitCode
		}
	} else {
		// Wait for one-shot work to unwind before stopping Fx and closing its providers.
		err = action(ctx)
	}
	stop, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stopCancel()
	if stopErr := graph.Stop(stop); stopErr != nil {
		err = errors.Join(err, fmt.Errorf("stop command: %w", stopErr))
	}
	if exitCode != 0 {
		err = errors.Join(err, fmt.Errorf("server exit code %d: %w", exitCode, errServerExit))
	}
	return err
}
