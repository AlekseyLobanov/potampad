package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/pressly/goose/v3"
)

var errMigrationRequired = errors.New("database schema is not at the required migration level")

type MigrationStatus struct {
	Version int64
	Applied bool
	File    string
}

type MigrationReport struct {
	CurrentVersion int64
	State          string
	Migrations     []MigrationStatus
}

func InspectMigrations(ctx context.Context, cfg config.Database) (_ MigrationReport, err error) {
	db, err := openDB(cfg, true)
	if err != nil {
		return MigrationReport{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	provider, err := migrationProvider(db, cfg.Driver)
	if err != nil {
		return MigrationReport{}, err
	}
	if cfg.Driver == sqliteDriver {
		if _, err := os.Stat(cfg.SQLitePath); errors.Is(err, os.ErrNotExist) {
			return migrationReport(provider.ListSources(), nil), nil
		} else if err != nil {
			return MigrationReport{}, fmt.Errorf("inspect sqlite file: %w", err)
		}
	}
	if err := db.PingContext(ctx); err != nil {
		return MigrationReport{}, errDatabase
	}
	options := sql.TxOptions{ReadOnly: true}
	if cfg.Driver != sqliteDriver {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, &options)
	if err != nil {
		return MigrationReport{}, fmt.Errorf("begin read-only migration check: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	applied, err := readAppliedVersions(ctx, tx, cfg.Driver)
	if err != nil {
		return MigrationReport{}, err
	}
	return migrationReport(provider.ListSources(), applied), nil
}

func MigrationStatuses(ctx context.Context, db *sql.DB, driver string) ([]MigrationStatus, error) {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return nil, err
	}
	applied, err := readAppliedVersions(ctx, db, driver)
	if err != nil {
		return nil, err
	}
	return migrationStatuses(provider.ListSources(), applied), nil
}

func migrationStatuses(sources []*goose.Source, applied map[int64]bool) []MigrationStatus {
	statuses := make([]MigrationStatus, 0, len(sources))
	for _, source := range sources {
		statuses = append(statuses, MigrationStatus{Version: source.Version, Applied: applied[source.Version], File: source.Path})
	}
	return statuses
}

func migrationReport(sources []*goose.Source, applied map[int64]bool) MigrationReport {
	report := MigrationReport{State: "up-to-date", Migrations: migrationStatuses(sources, applied)}
	var appliedCount, knownCount int
	for version, active := range applied {
		if active && version != 0 {
			report.CurrentVersion = max(report.CurrentVersion, version)
			appliedCount++
		}
	}
	for _, status := range report.Migrations {
		if status.Applied {
			knownCount++
		}
	}
	switch {
	case appliedCount != knownCount:
		report.State = "unknown-migrations"
	case appliedCount == 0:
		report.State = "uninitialized"
	case knownCount < len(report.Migrations):
		report.State = "pending"
	}
	return report
}

type migrationReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readAppliedVersions(ctx context.Context, db migrationReader, driver string) (map[int64]bool, error) {
	// The check is read-only, including before the first migration.
	query := "SELECT to_regclass('goose_db_version') IS NOT NULL"
	if driver == sqliteDriver {
		query = "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='goose_db_version' AND type='table')"
	}
	var hasTable bool
	if err := db.QueryRowContext(ctx, query).Scan(&hasTable); err != nil {
		return nil, fmt.Errorf("check migration version table: %w", err)
	}
	if !hasTable {
		return nil, nil
	}
	return appliedVersions(ctx, db)
}

func appliedVersions(ctx context.Context, db migrationReader) (map[int64]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT version_id,is_applied FROM goose_db_version ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make(map[int64]bool)
	for rows.Next() {
		var version int64
		var applied bool
		if err := rows.Scan(&version, &applied); err != nil {
			return nil, fmt.Errorf("scan migration version: %w", err)
		}
		result[version] = applied
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate migration versions: %w", err)
	}
	return result, nil
}

// CheckArchiveRestoreReady permits restore after later migrations were rolled back.
func CheckArchiveRestoreReady(ctx context.Context, db *sql.DB, driver string) error {
	const archiveVersion = 8
	applied, err := readAppliedVersions(ctx, db, driver)
	if err != nil {
		return err
	}
	if !applied[archiveVersion] {
		return errMigrationRequired
	}
	return nil
}

var errUnknownMigrations = errors.New("unknown active migrations")

func CheckReady(ctx context.Context, db *sql.DB, driver string) error {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return err
	}
	applied, err := readAppliedVersions(ctx, db, driver)
	if err != nil {
		return err
	}
	return migrationCompatibility(provider.ListSources(), applied)
}

func migrationCompatibility(sources []*goose.Source, applied map[int64]bool) error {
	switch migrationReport(sources, applied).State {
	case "up-to-date":
		return nil
	case "unknown-migrations":
		return errUnknownMigrations
	default:
		return errMigrationRequired
	}
}

// CheckArchiveCompactionReady preserves the offline compaction schema policy.
func CheckArchiveCompactionReady(ctx context.Context, db *sql.DB, driver string) error {
	statuses, err := MigrationStatuses(ctx, db, driver)
	if err != nil {
		return err
	}
	for _, status := range statuses {
		if !status.Applied {
			return errMigrationRequired
		}
	}
	return nil
}
