package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/config"
)

// ArchiveClosed performs bounded, resumable work. Each transaction processes
// at most one snapshot and one block, and serializes with purge and other workers.
func (s *Rooms) ArchiveClosed(ctx context.Context, cfg config.Archive) (int, error) {
	if !cfg.Enabled() {
		return 0, nil
	}
	for step := range cfg.StepsPerSweep {
		room, err := s.archiveCandidate(ctx, cfg)
		if err != nil || room == "" {
			return step, err
		}
		if err := s.archiveRoomStep(ctx, cfg, room); err != nil {
			return step, err
		}
	}
	return cfg.StepsPerSweep, nil
}

func (s *Rooms) archiveCandidate(ctx context.Context, cfg config.Archive) (string, error) {
	var room string
	err := s.db.QueryRowContext(ctx, `
SELECT r.id FROM rooms r LEFT JOIN room_archive_progress a ON r.id=a.room_id
WHERE r.status='closed' AND (($1 AND NOT COALESCE(a.events_done,FALSE)) OR
                            ($2 AND NOT COALESCE(a.snapshots_done,FALSE)))
ORDER BY r.closed_at,r.id LIMIT 1`, cfg.Events, cfg.Snapshots).Scan(&room)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("select closed archive candidate: %w", err)
	}
	return room, nil
}

type archiveProgress struct {
	event, snapshot           int64
	eventsDone, snapshotsDone bool
}

func (s *Rooms) archiveRoomStep(ctx context.Context, cfg config.Archive, room string) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockRoom(ctx, tx, room); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return nil
		}
		return err
	}
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM rooms WHERE id=$1", room).Scan(&status); err != nil {
		return fmt.Errorf("check archive room status: %w", err)
	}
	if status != access.ClosedStatus {
		return nil
	}
	progress := archiveProgress{snapshot: -1}
	err = tx.QueryRowContext(ctx, `
SELECT event_cursor,snapshot_cursor,events_done,snapshots_done FROM room_archive_progress WHERE room_id=$1`, room).
		Scan(&progress.event, &progress.snapshot, &progress.eventsDone, &progress.snapshotsDone)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read saved archive progress: %w", err)
	}
	if cfg.Snapshots && !progress.snapshotsDone {
		progress.snapshot, progress.snapshotsDone, err = archiveSnapshot(ctx, tx, cfg, room, progress.snapshot)
		if err != nil {
			return err
		}
	}
	if cfg.Events && !progress.eventsDone {
		progress.event, progress.eventsDone, err = archiveEvents(ctx, tx, cfg, room, progress.event)
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO room_archive_progress(room_id,event_cursor,snapshot_cursor,events_done,snapshots_done) VALUES($1,$2,$3,$4,$5)
ON CONFLICT(room_id) DO UPDATE SET event_cursor=excluded.event_cursor,snapshot_cursor=excluded.snapshot_cursor,
events_done=excluded.events_done,snapshots_done=excluded.snapshots_done`,
		room, progress.event, progress.snapshot, progress.eventsDone, progress.snapshotsDone); err != nil {
		return fmt.Errorf("save closed archive progress: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit archive step: %w", err)
	}
	return nil
}

func archiveSnapshot(ctx context.Context, tx *sql.Tx, cfg config.Archive, room string, after int64) (int64, bool, error) {
	var rev int64
	var content string
	err := tx.QueryRowContext(ctx, `
SELECT revision,content FROM snapshots WHERE room_id=$1 AND revision>$2 ORDER BY revision LIMIT 1`, room, after).Scan(&rev, &content)
	if errors.Is(err, sql.ErrNoRows) {
		return after, true, nil
	}
	if err != nil {
		return after, false, fmt.Errorf("read snapshot for archive: %w", err)
	}
	if len(content) < cfg.SnapshotMinBytes || len(content) > archiveLimit {
		return rev, false, nil
	}
	blob, err := archiveCompress([]byte(content))
	if err != nil {
		return after, false, err
	}
	if archiveSavings(len(content), len(blob)+snapshotArchiveOverhead, cfg.MinSavingsPercent) {
		if _, err := tx.ExecContext(ctx, `
UPDATE snapshots SET archived_size=$1,archived_content=$2,content='' WHERE room_id=$3 AND revision=$4`,
			len(content), blob, room, rev); err != nil {
			return after, false, fmt.Errorf("store compressed snapshot: %w", err)
		}
	}
	return rev, false, nil
}

const (
	// Estimated fixed bytes for archive metadata and references.
	snapshotArchiveOverhead = 8
	eventArchiveOverhead    = 12
	blockArchiveOverhead    = 64
	percentScale            = 100
)

func archiveSavings(raw, stored, percent int) bool {
	return stored*percentScale <= raw*(percentScale-percent)
}

type archiveBlock struct {
	first, last, base, revision int64
	data                        []byte
	count                       int
}

func buildArchiveBlock(ctx context.Context, tx *sql.Tx, cfg config.Archive, room string, after int64) (archiveBlock, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT e.seq,b.base_revision,b.last_revision,e.payload FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE e.room_id=$1 AND e.seq>$2 AND e.archive_first IS NULL ORDER BY e.seq LIMIT $3`, room, after, cfg.BlockEvents)
	if err != nil {
		return archiveBlock{}, fmt.Errorf("select event block candidate: %w", err)
	}
	defer func() { _ = rows.Close() }()
	block := archiveBlock{data: []byte{archiveFormat}}
	for rows.Next() {
		var seq, base, revision int64
		var payload []byte
		if err := rows.Scan(&seq, &base, &revision, &payload); err != nil {
			return archiveBlock{}, fmt.Errorf("scan archive event candidate: %w", err)
		}
		if len(block.data)+archiveHeader+len(payload) > cfg.BlockBytes {
			if block.count == 0 {
				block.last = seq // Oversized events remain readable inline.
			}
			break
		}
		if block.count == 0 {
			block.first, block.base = seq, base
		}
		block.last, block.revision = seq, revision
		block.data, err = appendArchiveEvent(block.data, seq, payload)
		if err != nil {
			return archiveBlock{}, err
		}
		block.count++
	}
	if err := rows.Err(); err != nil {
		return archiveBlock{}, fmt.Errorf("read archive event candidates: %w", err)
	}
	return block, nil
}

func archiveEvents(ctx context.Context, tx *sql.Tx, cfg config.Archive, room string, after int64) (int64, bool, error) {
	block, err := buildArchiveBlock(ctx, tx, cfg, room, after)
	if err != nil {
		return after, false, err
	}
	if block.count == 0 {
		return max(after, block.last), block.last == 0, nil
	}
	blob, err := archiveCompress(block.data)
	if err != nil {
		return after, false, err
	}
	if !archiveSavings(len(block.data), len(blob)+block.count*eventArchiveOverhead+blockArchiveOverhead, cfg.MinSavingsPercent) {
		return block.last, false, nil
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO room_archive_blocks(room_id,first_seq,last_seq,base_revision,last_revision,raw_size,content)
VALUES($1,$2,$3,$4,$5,$6,$7)`, room, block.first, block.last, block.base, block.revision, len(block.data), blob); err != nil {
		return after, false, fmt.Errorf("store archived event block: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE room_events SET payload='{}',archive_first=$1
WHERE room_id=$2 AND seq BETWEEN $1 AND $3 AND event_type='edit.accepted' AND archive_first IS NULL`,
		block.first, room, block.last)
	if err != nil {
		return after, false, fmt.Errorf("link archived event block: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return after, false, fmt.Errorf("count archived event links: %w", err)
	}
	if n != int64(block.count) {
		return after, false, fmt.Errorf("archive event link count mismatch: %w", errDatabase)
	}
	return block.last, false, nil
}
