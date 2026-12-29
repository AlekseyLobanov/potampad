package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

// ReadOperation reads counters and the requested stable snapshot page together.
func (s *Rooms) ReadOperation(ctx context.Context, id string, limit int, cursor string) (Operation, error) {
	id = strings.ToLower(id)
	if !validID(id) {
		return Operation{}, ErrOperationNotFound
	}
	if limit < 1 || limit > 100 {
		return Operation{}, collaboration.ErrInvalidRequest
	}
	after, err := operationCursor(id, cursor)
	if err != nil {
		return Operation{}, err
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return Operation{}, err
	}
	defer func() { _ = tx.Rollback() }()
	return readOperation(ctx, tx, id, after, limit, "")
}

// ReadGroupReviewOperation checks access and operation ownership in the same cut.
func (s *Rooms) ReadGroupReviewOperation(ctx context.Context, scope GroupReviewScope, id string, limit int, cursor string) (Operation, error) {
	id = strings.ToLower(id)
	if !validID(id) {
		return Operation{}, ErrOperationNotFound
	}
	if limit < 1 || limit > 100 {
		return Operation{}, collaboration.ErrInvalidRequest
	}
	after, err := operationCursor(id, cursor)
	if err != nil {
		return Operation{}, err
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return Operation{}, err
	}
	defer func() { _ = tx.Rollback() }()
	session, err := s.resolveGroupReview(ctx, tx, scope, s.now().UTC(), false)
	if err != nil {
		return Operation{}, err
	}
	query := `SELECT id FROM operations WHERE id=$1 AND kind='group_action' AND group_id=$2`
	args := []any{id, session.GroupID}
	if scope.Credential != nil {
		query += ` AND actor_kind=$3 AND actor_id=$4`
		args = append(args, principalGroupReview, session.LinkID)
	}
	var found string
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Operation{}, ErrOperationNotFound
		}
		return Operation{}, fmt.Errorf("read group review operation: %w", err)
	}
	return readOperation(ctx, tx, id, after, limit, session.GroupID)
}

func readOperation(ctx context.Context, tx *sql.Tx, id, after string, limit int, groupID string) (Operation, error) {
	var err error
	var op Operation
	var created timestampValue
	var finished *timestampValue
	if err := tx.QueryRowContext(ctx, `SELECT id,state,created_at,finished_at FROM operations WHERE id=$1 AND kind='group_action'`, id).Scan(&op.ID, &op.State, &created, &finished); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Operation{}, ErrOperationNotFound
		}
		return Operation{}, fmt.Errorf("read operation: %w", err)
	}
	op.CreatedAt = created.Time
	op.FinishedAt = examTime(finished)
	op.Counters, err = readOperationCounters(ctx, tx, id)
	if err != nil {
		return Operation{}, err
	}
	op.Items, err = readOperationItems(ctx, tx, id, after, limit, groupID)
	if err != nil {
		return Operation{}, err
	}
	if len(op.Items) > limit {
		next := id + ":" + op.Items[limit-1].RoomID
		op.NextCursor = &next
		op.Items = op.Items[:limit]
	}
	return op, nil
}

func operationCursor(id, cursor string) (string, error) {
	if cursor == "" {
		return initialClassroomCursor, nil
	}
	parts := strings.Split(cursor, ":")
	if len(parts) != 2 || parts[0] != id || !validID(parts[1]) {
		return "", collaboration.ErrInvalidRequest
	}
	return parts[1], nil
}

func readOperationCounters(ctx context.Context, tx *sql.Tx, id string) (OperationCounters, error) {
	rows, err := tx.QueryContext(ctx, `SELECT status,COUNT(*) FROM operation_items WHERE operation_id=$1 GROUP BY status`, id)
	if err != nil {
		return OperationCounters{}, fmt.Errorf("read operation counters: %w", err)
	}
	var result OperationCounters
	for rows.Next() {
		var status string
		var count int64
		if err := rows.Scan(&status, &count); err != nil {
			_ = rows.Close()
			return OperationCounters{}, fmt.Errorf("read operation count: %w", err)
		}
		result.add(status, count)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return OperationCounters{}, fmt.Errorf("read operation counters: %w", err)
	}
	return result, nil
}

func (c *OperationCounters) add(status string, count int64) {
	c.Total += count
	switch status {
	case "pending":
		c.Pending = count
	case operationSucceeded:
		c.Succeeded = count
	case operationSkipped:
		c.Skipped = count
	case operationConflict:
		c.Conflict = count
	case "stopped":
		c.Stopped = count
	}
}

func readOperationItems(ctx context.Context, tx *sql.Tx, id, after string, limit int, groupID string) ([]OperationItem, error) {
	query := `SELECT i.room_id,i.status,i.code,i.version,NULL,NULL FROM operation_items i WHERE i.operation_id=$1 AND i.room_id>$2 ORDER BY i.room_id LIMIT $3`
	args := []any{id, after, limit + 1}
	if groupID != "" {
		query = `SELECT i.room_id,i.status,i.code,i.version,e.title,r.alias FROM operation_items i LEFT JOIN room_extensions e ON e.room_id=i.room_id AND e.group_id=$4 LEFT JOIN rooms r ON r.id=e.room_id WHERE i.operation_id=$1 AND i.room_id>$2 ORDER BY i.room_id LIMIT $3`
		args = append(args, groupID)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read operation items: %w", err)
	}
	items := make([]OperationItem, 0, limit)
	for rows.Next() {
		var item OperationItem
		if err := rows.Scan(&item.RoomID, &item.Status, &item.Code, &item.Version, &item.Title, &item.Alias); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read operation item: %w", err)
		}
		items = append(items, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("read operation items: %w", err)
	}
	return items, nil
}

// PendingOperations selects only resumable action jobs, excluding other receipts.
func (s *Rooms) PendingOperations(ctx context.Context) ([]string, error) {
	return s.PendingOperationsAfter(ctx, "")
}

// PendingOperationsAfter bounds each scan while a sweep advances past failures.
func (s *Rooms) PendingOperationsAfter(ctx context.Context, after string) ([]string, error) {
	if after == "" {
		after = initialClassroomCursor
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM operations WHERE kind='group_action' AND state IN ('pending','running') AND id>$1 ORDER BY id LIMIT 128`, after)
	if err != nil {
		return nil, fmt.Errorf("scan pending operations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read pending operation: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan pending operations: %w", err)
	}
	return ids, nil
}

// PruneTerminalOperations is shared with retention; unfinished jobs never expire.
func (s *Rooms) PruneTerminalOperations(ctx context.Context, now time.Time) (int, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM operations WHERE finished_at IS NOT NULL AND finished_at<=$1 AND state IN ('completed','failed')`, s.timestamp(now.UTC().Add(-24*time.Hour)))
	if err != nil {
		return 0, fmt.Errorf("prune terminal operations: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned operations: %w", err)
	}
	return int(count), nil
}
