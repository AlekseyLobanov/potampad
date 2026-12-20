package storage

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"example.com/potampad/backend/internal/config"
	_ "github.com/jackc/pgx/v5/stdlib" // Register the PostgreSQL database/sql driver.
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // Register the SQLite database/sql driver.
)

//go:embed migrations/*/*.sql
var migrationFiles embed.FS

const (
	sqliteDriver         = "sqlite"
	sqliteDirectoryMode  = 0o700
	sqliteMaxConnections = 4
)

var errDatabase = errors.New("database initialization failed")

// Open opens the selected DB and verifies connectivity without leaking its DSN.
func Open(ctx context.Context, cfg config.Database) (*sql.DB, error) {
	driver, dsn := "pgx", cfg.DSN
	if cfg.Driver == sqliteDriver {
		driver = sqliteDriver
		path, err := filepath.Abs(cfg.SQLitePath)
		if err != nil {
			return nil, fmt.Errorf("resolve sqlite path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), sqliteDirectoryMode); err != nil {
			return nil, fmt.Errorf("create sqlite directory: %w", err)
		}
		u := url.URL{Scheme: "file", Path: path}
		q := u.Query()
		q.Add("_pragma", "foreign_keys(1)")
		q.Add("_pragma", "busy_timeout(5000)")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Set("_txlock", "immediate")
		u.RawQuery = q.Encode()
		dsn = u.String()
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
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(errDatabase, db.Close())
	}
	return db, nil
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

func migrationProvider(db *sql.DB, driver string) (*goose.Provider, error) {
	dialect := goose.Dialect("postgres")
	if driver == sqliteDriver {
		dialect = goose.Dialect("sqlite3")
	}
	files, err := fs.Sub(migrationFiles, "migrations/"+driver)
	if err != nil {
		return nil, fmt.Errorf("migration files: %w", err)
	}
	provider, err := goose.NewProvider(dialect, db, files)
	if err != nil {
		return nil, fmt.Errorf("migration provider: %w", err)
	}
	return provider, nil
}
