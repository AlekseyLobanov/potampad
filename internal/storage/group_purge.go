package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	groupPurgePageSize    = 128
	maxGroupPurgeFailures = 16
)

// PurgeGroups marks expired groups and resumes committed deletion, one room per transaction.
// The return value counts physically finalized groups, not marks or deleted rooms.
func (s *Rooms) PurgeGroups(ctx context.Context, now time.Time, notify func(string)) (int, error) {
	cursor := initialClassroomCursor
	removed := 0
	var failures []error
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT id FROM room_groups WHERE id>$1 AND (deleting_at IS NOT NULL OR expires_at<=$2) ORDER BY id LIMIT 128", cursor, s.timestamp(now))
		if err != nil {
			return removed, errors.Join(append(failures, fmt.Errorf("scan retained groups: %w", err))...)
		}
		ids, err := readPurgeIDs(rows)
		if err != nil {
			return removed, errors.Join(append(failures, err)...)
		}
		for _, id := range ids {
			done, err := s.purgeGroup(ctx, id, notify)
			if err != nil && len(failures) < maxGroupPurgeFailures {
				failures = append(failures, fmt.Errorf("purge group %s: %w", id, err))
			}
			if done {
				removed++
			}
			cursor = id
		}
		if len(ids) < groupPurgePageSize {
			return removed, errors.Join(failures...)
		}
	}
}

func readPurgeIDs(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read purge identity: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate purge identities: %w", err)
	}
	return ids, nil
}

func (s *Rooms) lockPurgeGroup(ctx context.Context, tx *sql.Tx, id string) (*timestampValue, *timestampValue, error) {
	query := "SELECT expires_at,deleting_at FROM room_groups WHERE id=$1"
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	var expires, deleting *timestampValue
	if err := tx.QueryRowContext(ctx, query, id).Scan(&expires, &deleting); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrGroupNotFound
		}
		return nil, nil, fmt.Errorf("lock retained group: %w", err)
	}
	return expires, deleting, nil
}

func (s *Rooms) markExpiredGroup(ctx context.Context, id string) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	expires, deleting, err := s.lockPurgeGroup(ctx, tx, id)
	if errors.Is(err, ErrGroupNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if deleting == nil && (expires == nil || now.Before(expires.Time)) {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET deleting_at=COALESCE(deleting_at,$2) WHERE id=$1", id, s.timestamp(now)); err != nil {
		return false, fmt.Errorf("mark expired group: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit group deletion mark: %w", err)
	}
	return true, nil
}

func (s *Rooms) notifyGroup(ctx context.Context, id string, notify func(string)) error {
	if notify == nil {
		return nil
	}
	cursor := initialClassroomCursor
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT r.id,r.alias FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE e.group_id=$1 AND r.id>$2 ORDER BY r.id LIMIT 128", id, cursor)
		if err != nil {
			return fmt.Errorf("list deletion notifications: %w", err)
		}
		type member struct{ id, alias string }
		var members []member
		for rows.Next() {
			var m member
			if err := rows.Scan(&m.id, &m.alias); err != nil {
				_ = rows.Close()
				return fmt.Errorf("read deletion notification: %w", err)
			}
			members = append(members, m)
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return fmt.Errorf("iterate deletion notifications: %w", err)
		}
		for _, m := range members {
			notify(m.alias)
			cursor = m.id
		}
		if len(members) < groupPurgePageSize {
			return nil
		}
	}
}

func (s *Rooms) purgeGroup(ctx context.Context, id string, notify func(string)) (bool, error) {
	marked, err := s.markExpiredGroup(ctx, id)
	if err != nil || !marked {
		return false, err
	}
	if err := s.notifyGroup(ctx, id, notify); err != nil {
		return false, err
	}
	for {
		rows, err := s.db.QueryContext(ctx, "SELECT room_id FROM room_extensions WHERE group_id=$1 ORDER BY room_id LIMIT 128", id)
		if err != nil {
			return false, fmt.Errorf("list group purge rooms: %w", err)
		}
		ids, err := readPurgeIDs(rows)
		if err != nil {
			return false, err
		}
		for _, roomID := range ids {
			alias, err := s.purgeGroupRoom(ctx, id, roomID)
			if err != nil {
				return false, err
			}
			if alias != "" && notify != nil {
				notify(alias)
			}
		}
		if len(ids) < groupPurgePageSize {
			break
		}
	}
	if err := s.cleanGroupOperations(ctx, id); err != nil {
		return false, err
	}
	return s.finishGroupPurge(ctx, id)
}

func (s *Rooms) purgeGroupRoom(ctx context.Context, groupID, id string) (string, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockRoomReceipts(ctx, tx, id); err != nil {
		return "", err
	}
	_, deleting, err := s.lockPurgeGroup(ctx, tx, groupID)
	if errors.Is(err, ErrGroupNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if deleting == nil {
		return "", nil
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return "", nil
		}
		return "", err
	}
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT r.alias FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE r.id=$1 AND e.group_id=$2", id, groupID).Scan(&alias); err != nil {
		return "", fmt.Errorf("read purged member: %w", err)
	}
	if err := purgeRoom(ctx, tx, id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit purged member: %w", err)
	}
	return alias, nil
}

func (s *Rooms) finishGroupPurge(ctx context.Context, id string) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// Every operation lock precedes the group. Recheck the membership after locking
	// the group: concurrent accepted deletion receipts may have joined the set.
	query := "SELECT id FROM operations WHERE group_id=$1 ORDER BY id"
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return false, fmt.Errorf("lock group purge receipts: %w", err)
	}
	locked, err := readPurgeIDs(rows)
	if err != nil {
		return false, err
	}
	_, deleting, err := s.lockPurgeGroup(ctx, tx, id)
	if errors.Is(err, ErrGroupNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if deleting == nil {
		return false, nil
	}
	rows, err = tx.QueryContext(ctx, "SELECT id FROM operations WHERE group_id=$1 ORDER BY id", id)
	if err != nil {
		return false, fmt.Errorf("recheck purge receipts: %w", err)
	}
	current, err := readPurgeIDs(rows)
	if err != nil {
		return false, err
	}
	if !slices.Equal(locked, current) {
		return false, nil
	}
	var resources bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM operations WHERE group_id=$1 AND kind<>'group_delete')", id).Scan(&resources); err != nil {
		return false, fmt.Errorf("check cleaned resource operations: %w", err)
	}
	if resources {
		return false, nil
	}

	var remaining bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM room_extensions WHERE group_id=$1)", id).Scan(&remaining); err != nil {
		return false, fmt.Errorf("recheck purged members: %w", err)
	}
	if remaining {
		return false, nil
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if _, err := tx.ExecContext(ctx, "UPDATE operations SET state='completed',finished_at=COALESCE(finished_at,$2),result='{}',group_id=NULL WHERE group_id=$1 AND kind='group_delete'", id, s.timestamp(now)); err != nil {
		return false, fmt.Errorf("finalize deletion receipts: %w", err)
	}
	statements := []string{
		"DELETE FROM management_audit WHERE group_id=$1",
		"DELETE FROM group_files WHERE group_id=$1",
		"DELETE FROM room_groups WHERE id=$1",
	}
	for i, q := range statements {
		args := []any{id}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return false, fmt.Errorf("finalize group purge step %d: %w", i+1, err)
		}
	}
	if err := pruneFileBlobs(ctx, tx); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit finalized group purge: %w", err)
	}
	return true, nil
}

func (s *Rooms) checkMaintenanceGroup(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return err
	}
	return s.checkExamGroup(ctx, tx, e, now)
}
