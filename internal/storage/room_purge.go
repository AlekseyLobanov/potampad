package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// lockRoomReceipts precedes group and room locks, matching the operation worker.
// Creation receipts are immutable once their resource becomes visible.
func (s *Rooms) lockRoomReceipts(ctx context.Context, tx *sql.Tx, id string) error {
	query := "SELECT id FROM operations WHERE room_id=$1 AND kind='creation' ORDER BY id"
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("lock deleted room receipts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var receipt string
		if err := rows.Scan(&receipt); err != nil {
			return fmt.Errorf("read deleted room receipt: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate deleted room receipts: %w", err)
	}
	return nil
}
