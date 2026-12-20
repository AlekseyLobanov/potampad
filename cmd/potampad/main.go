package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/potampad/backend/internal/app"
	"example.com/potampad/backend/internal/config"
	"example.com/potampad/backend/internal/storage"
	"example.com/potampad/backend/logging"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
)

const shutdownTimeout = 10 * time.Second

var errServerExit = errors.New("HTTP server exited unsuccessfully")

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newCommand().ExecuteContext(ctx)
	cancel()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newCommand() *cobra.Command {
	var path string
	root := &cobra.Command{Use: "potampad", Short: "PotamPad collaboration server", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&path, "config", "", "TOML file (default optional config.toml)")
	root.AddCommand(&cobra.Command{Use: "serve", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return serve(c.Context(), path) }}, &cobra.Command{Use: "version", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		_, err := fmt.Fprintln(c.OutOrStdout(), "potampad 0.1.0-scaffold")
		if err != nil {
			return fmt.Errorf("write command output: %w", err)
		}
		return nil
	}})
	conf := &cobra.Command{Use: "config"}
	conf.AddCommand(&cobra.Command{Use: "validate", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if _, err := config.Load(path); err != nil {
			return fmt.Errorf("load configuration: %w", err)
		}
		_, err := fmt.Fprintln(c.OutOrStdout(), "configuration valid")
		if err != nil {
			return fmt.Errorf("write command output: %w", err)
		}
		return nil
	}})
	root.AddCommand(conf)
	migrate := &cobra.Command{Use: "migrate"}
	migrate.AddCommand(
		&cobra.Command{Use: "up", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return withMigrationDB(c.Context(), path, storage.Migrate)
		}},
		&cobra.Command{Use: "status", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return withMigrationDB(c.Context(), path, func(ctx context.Context, db *sql.DB, driver string) error {
				return printMigrationStatus(ctx, db, driver, c.OutOrStdout())
			})
		}},
	)
	root.AddCommand(migrate)
	return root
}

func withMigrationDB(ctx context.Context, path string, action func(context.Context, *sql.DB, string) error) (err error) {
	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("load migration configuration: %w", err)
	}
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		return fmt.Errorf("open migration database: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return action(ctx, db, cfg.Database.Driver)
}

func printMigrationStatus(ctx context.Context, db *sql.DB, driver string, out io.Writer) error {
	statuses, err := storage.MigrationStatuses(ctx, db, driver)
	if err != nil {
		return fmt.Errorf("read migration status: %w", err)
	}
	for _, migration := range statuses {
		state := "pending"
		if migration.Applied {
			state = "applied"
		}
		if _, err := fmt.Fprintf(out, "%05d %s\n", migration.Version, state); err != nil {
			return fmt.Errorf("write migration status: %w", err)
		}
	}
	return nil
}

func serve(ctx context.Context, path string) (err error) {
	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	logger, cleanup, err := logging.New(cfg.Logging)
	if err != nil {
		return fmt.Errorf("initialize server logs: %w", err)
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	start, cancel := context.WithTimeout(ctx, fx.DefaultTimeout)
	defer cancel()
	db, err := storage.Open(start, cfg.Database)
	if err != nil {
		return fmt.Errorf("open server database: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	a := app.New(cfg, logger, db)
	if err := a.Start(start); err != nil {
		return fmt.Errorf("start server: %w", err)
	}
	var exitCode int
	select {
	case <-ctx.Done():
	case sig := <-a.Wait():
		exitCode = sig.ExitCode
	}
	stop, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stopCancel()
	if stopErr := a.Stop(stop); stopErr != nil {
		err = fmt.Errorf("stop server: %w", stopErr)
	}
	if exitCode != 0 {
		err = errors.Join(err, fmt.Errorf("server exit code %d: %w", exitCode, errServerExit))
	}
	return err
}
