package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var errMigrationRequired = errors.New("database schema is not at the required migration level")

type MigrationStatus struct {
	Version int64
	Applied bool
}

func MigrationStatuses(ctx context.Context, db *sql.DB, driver string) ([]MigrationStatus, error) {
	provider, err := migrationProvider(db, driver)
	if err != nil {
		return nil, err
	}
	// The check is read-only, including before the first migration.
	query := "SELECT to_regclass('goose_db_version') IS NOT NULL"
	if driver == sqliteDriver {
		query = "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='goose_db_version' AND type='table')"
	}
	var hasTable bool
	if err := db.QueryRowContext(ctx, query).Scan(&hasTable); err != nil {
		return nil, fmt.Errorf("check migration version table: %w", err)
	}
	applied := make(map[int64]bool)
	if hasTable {
		applied, err = appliedVersions(ctx, db)
		if err != nil {
			return nil, err
		}
	}
	sources := provider.ListSources()
	statuses := make([]MigrationStatus, 0, len(sources))
	for _, source := range sources {
		statuses = append(statuses, MigrationStatus{Version: source.Version, Applied: applied[source.Version]})
	}
	return statuses, nil
}

func appliedVersions(ctx context.Context, db *sql.DB) (map[int64]bool, error) {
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

func CheckReady(ctx context.Context, db *sql.DB, driver string) error {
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
