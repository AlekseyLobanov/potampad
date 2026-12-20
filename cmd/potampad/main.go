package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"example.com/potampad/backend/internal/app"
	"github.com/spf13/cobra"
)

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
	root.AddCommand(&cobra.Command{Use: "serve", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return app.Serve(c.Context(), path) }}, &cobra.Command{Use: "version", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		_, err := fmt.Fprintln(c.OutOrStdout(), "potampad 0.1.0-scaffold")
		if err != nil {
			return fmt.Errorf("write command output: %w", err)
		}
		return nil
	}})
	conf := &cobra.Command{Use: "config"}
	conf.AddCommand(&cobra.Command{Use: "validate", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return app.Validate(c.Context(), path, c.OutOrStdout())
	}})
	root.AddCommand(conf)
	migrate := &cobra.Command{Use: "migrate"}
	migrate.AddCommand(
		&cobra.Command{Use: "up", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.Migrate(c.Context(), path)
		}},
		&cobra.Command{Use: "status", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.MigrationStatus(c.Context(), path, c.OutOrStdout())
		}},
	)
	root.AddCommand(migrate)
	return root
}
