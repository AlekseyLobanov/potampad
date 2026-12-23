package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Resource action history is removed one operation per transaction. Creation
// responses become data-free tombstones; only accepted delete receipts remain
// linked for atomic finalization with physical group removal.
func (s *Rooms) cleanGroupOperations(ctx context.Context, id string) error {
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT id FROM operations WHERE group_id=$1 AND kind<>'group_delete' ORDER BY id LIMIT 128", id)
		if err != nil {
			return fmt.Errorf("list group resource operations: %w", err)
		}
		ids, err := readPurgeIDs(rows)
		if err != nil {
			return err
		}
		for _, operationID := range ids {
			if err := s.cleanGroupOperation(ctx, id, operationID); err != nil {
				return err
			}
		}
		if len(ids) < groupPurgePageSize {
			return nil
		}
	}
}

func (s *Rooms) cleanGroupOperation(ctx context.Context, groupID, id string) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	query := "SELECT kind,group_id FROM operations WHERE id=$1"
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	var kind string
	var actual *string
	if err := tx.QueryRowContext(ctx, query, id).Scan(&kind, &actual); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("lock resource operation: %w", err)
	}
	if actual == nil || *actual != groupID || kind == "group_delete" {
		return nil
	}
	_, deleting, err := s.lockPurgeGroup(ctx, tx, groupID)
	if errors.Is(err, ErrGroupNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if deleting == nil {
		return nil
	}
	statement := "DELETE FROM operations WHERE id=$1"
	if kind == "creation" {
		statement = "UPDATE operations SET result=NULL,gone=1,group_id=NULL WHERE id=$1"
	}
	if _, err := tx.ExecContext(ctx, statement, id); err != nil {
		return fmt.Errorf("clean group resource operation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit cleaned resource operation: %w", err)
	}
	return nil
}
