package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func purgeRoom(ctx context.Context, tx *sql.Tx, id string) error {
	// Drop the closed state before deleting its referenced participant. The
	// change and all dependent deletes remain invisible until transaction commit.
	statements := []string{
		"UPDATE rooms SET status='open',closed_at=NULL,closed_by=NULL,final_revision=NULL,final_event_seq=NULL WHERE id=$1",
		"UPDATE operations SET result=NULL,gone=1,room_id=NULL WHERE room_id=$1 AND kind='creation'",
		"DELETE FROM management_audit WHERE room_id=$1",
		"DELETE FROM room_admissions WHERE room_id=$1",
		"DELETE FROM room_files WHERE room_id=$1",
		"DELETE FROM history_groups WHERE room_id=$1",
		"DELETE FROM edit_batches WHERE room_id=$1",
		"DELETE FROM snapshots WHERE room_id=$1",
		"DELETE FROM execution_commands WHERE room_id=$1",
		"DELETE FROM execution_runs WHERE room_id=$1",
		"DELETE FROM room_execution WHERE room_id=$1",
		"DELETE FROM room_events WHERE room_id=$1",
		"DELETE FROM reviewer_grants WHERE room_id=$1",
		"DELETE FROM document_heads WHERE room_id=$1",
		"DELETE FROM room_settings WHERE room_id=$1",
		"DELETE FROM clients WHERE room_id=$1",
		"DELETE FROM sessions WHERE room_id=$1",
		"DELETE FROM participants WHERE room_id=$1",
		"DELETE FROM rooms WHERE id=$1",
	}
	for i, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement, id); err != nil {
			return fmt.Errorf("purge room step %d: %w", i+1, err)
		}
	}
	return pruneFileBlobs(ctx, tx)
}

func (s *Rooms) PurgeExpired(ctx context.Context, now time.Time, active func(alias string) bool) (int, error) {
	const pageSize = 128
	cursor := "00000000-0000-0000-0000-000000000000"
	var removed int
	for {
		ids, err := s.purgeCandidates(ctx, cursor, pageSize)
		if err != nil {
			return removed, err
		}
		for _, id := range ids {
			deleted, err := s.purgeIfExpired(ctx, id, now, active)
			if err != nil {
				return removed, err
			}
			if deleted {
				removed++
			}
			cursor = id
		}
		if len(ids) < pageSize {
			return removed, nil
		}
	}
}

func (s *Rooms) purgeCandidates(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM rooms WHERE id>$1 AND NOT EXISTS(SELECT 1 FROM room_extensions e WHERE e.room_id=rooms.id AND e.group_id IS NOT NULL) ORDER BY id LIMIT $2", after, limit)
	if err != nil {
		return nil, fmt.Errorf("list purge room candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read purge room ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate purge candidates: %w", err)
	}
	return ids, nil
}

func (s *Rooms) purgeIfExpired(ctx context.Context, id string, now time.Time, active func(alias string) bool) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockRoomReceipts(ctx, tx, id); err != nil {
		return false, err
	}
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return false, err
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return false, nil
		}
		return false, err
	}
	var grouped bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM room_extensions WHERE room_id=$1 AND group_id IS NOT NULL)", id).Scan(&grouped); err != nil {
		return false, fmt.Errorf("check retained group membership: %w", err)
	}
	if grouped {
		return false, nil
	}
	var alias, status string
	var reference timestampValue
	var raw []byte
	err = tx.QueryRowContext(ctx, `
SELECT r.alias,r.status,COALESCE(r.closed_at,r.last_activity_at),p.policy_json
FROM rooms r JOIN room_settings p ON p.room_id=r.id WHERE r.id=$1`, id).Scan(&alias, &status, &reference, &raw)
	if err != nil {
		return false, fmt.Errorf("read locked room expiry data: %w", err)
	}
	var policy settings.Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return false, fmt.Errorf("decode retained room policy: %w", err)
	}
	if now.Before(reference.Add(policy.TTL)) || (status == access.OpenStatus && active != nil && active(alias)) {
		return false, nil
	}
	if err := purgeRoom(ctx, tx, id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit expired room purge: %w", err)
	}
	return true, nil
}
