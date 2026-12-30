package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/AlekseyLobanov/potampad/internal/app"
	"github.com/AlekseyLobanov/potampad/internal/buildinfo"
	"github.com/AlekseyLobanov/potampad/logging"
	"github.com/spf13/cobra"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newCommand().ExecuteContext(ctx)
	cancel()
	if err != nil {
		logging.ReportCommandError(err)
		os.Exit(1)
	}
}

func newCommand() *cobra.Command {
	var path string
	root := &cobra.Command{Use: "potampad", Short: "PotamPad collaboration server", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&path, "config", "", "TOML file (default optional config.toml)")
	root.AddCommand(&cobra.Command{Use: "serve", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return app.Serve(c.Context(), path) }})
	var jsonOutput bool
	version := &cobra.Command{Use: "version", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		info := buildinfo.Current()
		var err error
		if jsonOutput {
			err = json.NewEncoder(c.OutOrStdout()).Encode(info)
		} else {
			_, err = fmt.Fprintln(c.OutOrStdout(), info.Label())
		}
		if err != nil {
			return fmt.Errorf("write command output: %w", err)
		}
		return nil
	}}
	version.Flags().BoolVar(&jsonOutput, "json", false, "Output JSON build metadata")
	root.AddCommand(version)
	root.AddCommand(healthcheckCommand())
	conf := &cobra.Command{Use: "config"}
	conf.AddCommand(&cobra.Command{Use: "validate", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return app.Validate(c.Context(), path, c.OutOrStdout())
	}})
	root.AddCommand(conf)
	migrate := &cobra.Command{Use: "migrate"}
	migrate.AddCommand(
		migrationCommand("up [version]", "Apply migrations through version (default: latest)", &path, app.Migrate, app.MigrateUpTo),
		migrationCommand("down [version]", "Roll back to version (default: one step, 0: all)", &path, app.MigrateDown, app.MigrateDownTo),
		&cobra.Command{Use: "check", Short: "Inspect the database and available migrations", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.MigrationCheck(c.Context(), path, c.OutOrStdout())
		}},
		&cobra.Command{Use: "status", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.MigrationStatus(c.Context(), path, c.OutOrStdout())
		}},
	)
	root.AddCommand(migrate)
	archive := &cobra.Command{Use: "archive", Short: "Maintain packed closed-room history"}
	archive.AddCommand(
		&cobra.Command{Use: "compact", Short: "Pack existing closed rooms with the configured archive formats", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.Archive(c.Context(), path, false)
		}},
		&cobra.Command{Use: "restore", Short: "Restore legacy rows before a schema downgrade", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			return app.Archive(c.Context(), path, true)
		}},
	)
	root.AddCommand(archive)
	return root
}

var errNegativeVersion = errors.New("migration version must be non-negative")

func migrationCommand(
	use, short string, path *string,
	withoutTarget func(context.Context, string) error,
	withTarget func(context.Context, string, int64) error,
) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		if len(args) == 0 {
			return withoutTarget(c.Context(), *path)
		}
		version, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("parse migration version: %w", err)
		}
		if version < 0 {
			return errNegativeVersion
		}
		return withTarget(c.Context(), *path, version)
	}}
}
