package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"github.com/AlekseyLobanov/potampad/deploy/migrations"
	"github.com/AlekseyLobanov/potampad/internal/config"
	_ "github.com/jackc/pgx/v5/stdlib" // Register the PostgreSQL database/sql driver.
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // Register the SQLite database/sql driver.
)

const (
	sqliteDriver         = "sqlite"
	sqliteDirectoryMode  = 0o700
	sqliteMaxConnections = 4
)

var errDatabase = errors.New("database initialization failed")

// Open opens the selected DB and verifies connectivity without leaking its DSN.
func Open(ctx context.Context, cfg config.Database) (*sql.DB, error) {
	db, err := openDB(cfg, false)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(errDatabase, db.Close())
	}
	return db, nil
}

func openDB(cfg config.Database, readOnly bool) (*sql.DB, error) {
	driver, dsn := "pgx", cfg.DSN
	if cfg.Driver == sqliteDriver {
		driver = sqliteDriver
		var err error
		dsn, err = sqliteDSN(cfg.SQLitePath, readOnly)
		if err != nil {
			return nil, err
		}
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, errDatabase
	}
	if cfg.Driver == sqliteDriver {
		db.SetMaxOpenConns(sqliteMaxConnections)
	} else {
		limit := cfg.PostgresMaxConnections
		if limit == 0 {
			limit = config.DefaultPostgresMaxConnections
		}
		db.SetMaxOpenConns(limit)
		db.SetMaxIdleConns(limit)
	}
	return db, nil
}

func sqliteDSN(filename string, readOnly bool) (string, error) {
	path, err := filepath.Abs(filename)
	if err != nil {
		return "", fmt.Errorf("resolve sqlite path: %w", err)
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	if readOnly {
		q.Set("mode", "ro")
	} else {
		if err := os.MkdirAll(filepath.Dir(path), sqliteDirectoryMode); err != nil {
			return "", fmt.Errorf("create sqlite directory: %w", err)
		}
		q.Add("_pragma", "foreign_keys(1)")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Set("_txlock", "immediate")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Migrate applies the embedded migrations for the selected database.
func Migrate(ctx context.Context, db *sql.DB, driver string) error {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

func MigrateDown(ctx context.Context, db *sql.DB, driver string) error {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return err
	}
	if _, err := provider.Down(ctx); err != nil {
		return fmt.Errorf("roll back migration: %w", err)
	}
	return nil
}

func MigrateTo(ctx context.Context, db *sql.DB, driver string, version int64, up bool) error {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return err
	}
	if (version != 0 || up) && !slices.ContainsFunc(provider.ListSources(), func(source *goose.Source) bool {
		return source.Version == version
	}) {
		return fmt.Errorf("target migration %d: %w", version, goose.ErrVersionNotFound)
	}
	if up {
		if _, err := provider.UpTo(ctx, version); err != nil {
			return fmt.Errorf("apply migrations through %d: %w", version, err)
		}
	} else if _, err := provider.DownTo(ctx, version); err != nil {
		return fmt.Errorf("roll back migrations to %d: %w", version, err)
	}
	return nil
}

func migrationProvider(db *sql.DB, driver string) (*goose.Provider, error) {
	dialect := goose.Dialect("postgres")
	if driver == sqliteDriver {
		dialect = goose.Dialect("sqlite3")
	}
	files, err := migrations.ForDriver(driver)
	if err != nil {
		return nil, fmt.Errorf("migration files: %w", err)
	}
	provider, err := goose.NewProvider(dialect, db, files)
	if err != nil {
		return nil, fmt.Errorf("migration provider: %w", err)
	}
	return provider, nil
}
