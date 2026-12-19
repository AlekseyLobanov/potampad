package main

import (
	"context"
	"errors"
	"fmt"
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

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := newCommand().ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func newCommand() *cobra.Command {
	var path string
	root := &cobra.Command{Use: "potampad", Short: "PotamPad backend scaffold", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&path, "config", "", "TOML file (default optional config.toml)")
	root.AddCommand(&cobra.Command{Use: "serve", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return serve(c.Context(), path) }}, &cobra.Command{Use: "version", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		_, err := fmt.Fprintln(c.OutOrStdout(), "potampad 0.1.0-scaffold")
		return err
	}})
	conf := &cobra.Command{Use: "config"}
	conf.AddCommand(&cobra.Command{Use: "validate", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if _, err := config.Load(path); err != nil {
			return err
		}
		_, err := fmt.Fprintln(c.OutOrStdout(), "configuration valid")
		return err
	}})
	root.AddCommand(conf)
	migrate := &cobra.Command{Use: "migrate"}
	migrate.AddCommand(&cobra.Command{Use: "up", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return migrateUp(c.Context(), path) }})
	root.AddCommand(migrate)
	return root
}
func migrateUp(ctx context.Context, path string) (err error) {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return storage.Migrate(ctx, db, cfg.Database.Driver)
}
func serve(ctx context.Context, path string) (err error) {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	logger, cleanup, err := logging.New(cfg.Logging)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	start, cancel := context.WithTimeout(ctx, fx.DefaultTimeout)
	defer cancel()
	db, err := storage.Open(start, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	a := app.New(cfg, logger, db)
	if err := a.Start(start); err != nil {
		return err
	}
	var exitCode int
	select {
	case <-ctx.Done():
	case sig := <-a.Wait():
		exitCode = sig.ExitCode
	}
	stop, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stopCancel()
	err = a.Stop(stop)
	if exitCode != 0 {
		err = errors.Join(err, fmt.Errorf("server exit code %d", exitCode))
	}
	return err
}
