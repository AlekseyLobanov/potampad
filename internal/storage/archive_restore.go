package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RestoreArchive restores the legacy data before downgrading the schema. Run
// with all archive writers disabled. An interruption leaves readable data and
// the next run continues from the first remaining block or snapshot.
func (s *Rooms) RestoreArchive(ctx context.Context) error {
	// Drain event archives first, then scan the snapshots that remain compressed.
	// Combining the queries can rescan ordinary snapshots for every event archive.
	queries := []string{
		"SELECT room_id FROM room_archive_progress WHERE room_id>$1 ORDER BY room_id LIMIT 1",
		"SELECT room_id FROM snapshots WHERE room_id>$1 AND archived_size IS NOT NULL ORDER BY room_id LIMIT 1",
	}
	for _, query := range queries {
		if err := s.restoreArchivePass(ctx, query); err != nil {
			return err
		}
	}
	return nil
}

func (s *Rooms) restoreArchivePass(ctx context.Context, query string) error {
	cursor := "00000000-0000-0000-0000-000000000000"
	for {
		var room string
		err := s.db.QueryRowContext(ctx, query, cursor).Scan(&room)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("select archive restore candidate: %w", err)
		}
		for {
			done, err := s.restoreArchiveStep(ctx, room)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
		cursor = room
	}
}

func (s *Rooms) restoreArchiveStep(ctx context.Context, room string) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockRoom(ctx, tx, room); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return true, nil
		}
		return false, err
	}
	block, err := restoreArchiveBlock(ctx, tx, room)
	if err != nil {
		return false, err
	}
	snapshot, err := restoreArchivedSnapshot(ctx, tx, room)
	if err != nil {
		return false, err
	}
	if !block && !snapshot {
		if _, err := tx.ExecContext(ctx, "DELETE FROM room_archive_progress WHERE room_id=$1", room); err != nil {
			return false, fmt.Errorf("clear restored archive progress: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit archive restore step: %w", err)
	}
	return !block && !snapshot, nil
}

func restoreArchiveBlock(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	var first, last int64
	var size int
	var blob []byte
	err := tx.QueryRowContext(ctx, `
SELECT first_seq,last_seq,raw_size,content FROM room_archive_blocks WHERE room_id=$1 ORDER BY first_seq LIMIT 1`,
		room).Scan(&first, &last, &size, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read next block to restore: %w", err)
	}
	events, err := decodeArchiveBlock(first, last, blob, size)
	if err != nil {
		return false, err
	}
	var references int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND archive_first=$2 AND seq BETWEEN $2 AND $3", room, first, last).Scan(&references); err != nil {
		return false, fmt.Errorf("count references to restored archive: %w", err)
	}
	if references != len(events) {
		return false, fmt.Errorf("incorrect archive reference count: %w", errDatabase)
	}
	for seq, payload := range events {
		result, err := tx.ExecContext(ctx, `
UPDATE room_events SET payload=$1,archive_first=NULL WHERE room_id=$2 AND seq=$3 AND archive_first=$4`, string(payload), room, seq, first)
		if err != nil {
			return false, fmt.Errorf("restore archived event: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("count restored event: %w", err)
		}
		if count != 1 {
			return false, fmt.Errorf("missing reference to archived event: %w", errDatabase)
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM room_archive_blocks WHERE room_id=$1 AND first_seq=$2", room, first); err != nil {
		return false, fmt.Errorf("remove restored event archive: %w", err)
	}
	return true, nil
}

func restoreArchivedSnapshot(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	var revision int64
	var size int
	var blob []byte
	err := tx.QueryRowContext(ctx, `
SELECT revision,archived_size,archived_content FROM snapshots
WHERE room_id=$1 AND archived_size IS NOT NULL ORDER BY revision LIMIT 1`, room).Scan(&revision, &size, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read snapshot to restore: %w", err)
	}
	data, err := archiveInflate(blob, size)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE snapshots SET content=$1,archived_size=NULL,archived_content=NULL WHERE room_id=$2 AND revision=$3`,
		string(data), room, revision); err != nil {
		return false, fmt.Errorf("restore archived snapshot: %w", err)
	}
	return true, nil
}
