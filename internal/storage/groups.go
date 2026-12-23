package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

type openGroup struct {
	group        history.Group
	cutoff       timestampValue
	cutoffReason string
}

func readOpenGroup(ctx context.Context, tx *sql.Tx, roomID string) (openGroup, error) {
	const query = `
SELECT first_revision,last_revision,participant_id,client_id,group_type,started_at,last_edit_at,added_chars,deleted_chars,
       op_count,anchor,direction,cutoff_at,cutoff_reason
FROM history_groups WHERE room_id=$1 AND ended_at IS NULL`
	var result openGroup
	var start, last timestampValue
	g := &result.group
	err := tx.QueryRowContext(ctx, query, roomID).Scan(
		&g.FirstRevision, &g.LastRevision, &g.Author, &g.Client, &g.Type, &start, &last, &g.Added, &g.Deleted,
		&g.Count, &g.Anchor, &g.Direction, &result.cutoff, &result.cutoffReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return openGroup{}, nil
	}
	if err != nil {
		return openGroup{}, fmt.Errorf("read open history group: %w", err)
	}
	g.StartedAt, g.LastEditAt = start.Time, last.Time
	return result, nil
}

func (s *Rooms) persistGroup(ctx context.Context, tx *sql.Tx, roomID string, g history.Group, p history.Policy) error {
	var ended, reason, cutoff, cutoffReason, sealedReview any
	if g.Open() {
		deadline, cause := g.Deadline(p)
		cutoff, cutoffReason = s.timestamp(deadline), cause
	} else {
		seq, err := nextReviewSeq(ctx, tx, roomID)
		if err != nil {
			return err
		}
		ended, reason, sealedReview = s.timestamp(g.EndedAt), g.EndReason, seq
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO history_groups(room_id,first_revision,last_revision,participant_id,client_id,group_type,started_at,
last_edit_at,ended_at,end_reason,added_chars,deleted_chars,op_count,anchor,direction,cutoff_at,cutoff_reason,sealed_review_seq)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
ON CONFLICT(room_id,first_revision) DO UPDATE SET last_revision=excluded.last_revision,last_edit_at=excluded.last_edit_at,
ended_at=excluded.ended_at,end_reason=excluded.end_reason,added_chars=excluded.added_chars,deleted_chars=excluded.deleted_chars,
op_count=excluded.op_count,anchor=excluded.anchor,direction=excluded.direction,cutoff_at=excluded.cutoff_at,cutoff_reason=excluded.cutoff_reason,
sealed_review_seq=excluded.sealed_review_seq`,
		roomID, g.FirstRevision, g.LastRevision, g.Author, g.Client, g.Type, s.timestamp(g.StartedAt),
		s.timestamp(g.LastEditAt), ended, reason, g.Added, g.Deleted, g.Count, g.Anchor, g.Direction, cutoff, cutoffReason, sealedReview)
	if err != nil {
		return fmt.Errorf("persist history group: %w", err)
	}
	return nil
}

func historyPolicy(p settings.Policy) history.Policy {
	return history.Policy{Pause: p.History.GroupPause, MaxAge: p.History.GroupMaxAge}
}

func (s *Rooms) persistHistory(ctx context.Context, tx *sql.Tx, roomID string, policy settings.Policy, edits []history.Edit) error {
	initial, err := readOpenGroup(ctx, tx, roomID)
	if err != nil {
		return err
	}
	open, p := initial.group, historyPolicy(policy)
	for _, edit := range edits {
		next, closed := history.Advance(open, edit, p)
		for _, group := range closed {
			if err := s.persistGroup(ctx, tx, roomID, group, p); err != nil {
				return err
			}
		}
		open = next
	}
	if open.Open() {
		return s.persistGroup(ctx, tx, roomID, open, p)
	}
	return nil
}

func (s *Rooms) sealGroup(ctx context.Context, tx *sql.Tx, roomID, reason string) error {
	pending, err := readOpenGroup(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if pending.group.Open() {
		return s.persistGroup(ctx, tx, roomID, history.Seal(pending.group, reason), history.Policy{})
	}
	return nil
}

type HistoryBoundary struct {
	ClientID        string `json:"client_id"`
	ThroughRevision int64  `json:"through_revision"`
	Reason          string `json:"reason"`
}

func (s *Rooms) MarkHistoryBoundary(ctx context.Context, actor collaboration.Actor, boundary HistoryBoundary) error {
	switch boundary.Reason {
	case "pause", "cursor_move", "disconnect":
	default:
		return collaboration.ErrInvalidRequest
	}
	if boundary.ThroughRevision < 0 {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return err
	}
	floor, err := readClientFloor(ctx, tx, state, boundary.ClientID)
	if err != nil {
		return err
	}
	if boundary.ThroughRevision < floor.revision || boundary.ThroughRevision > state.Document.Revision {
		return collaboration.ErrInvalidCursor
	}
	open, err := readOpenGroup(ctx, tx, state.Room.ID)
	if err != nil {
		return err
	}
	sealed, ok := history.Boundary(open.group, boundary.ClientID, boundary.ThroughRevision, boundary.Reason)
	if !ok {
		return nil
	}
	if err := s.persistGroup(ctx, tx, state.Room.ID, sealed, historyPolicy(state.Policy)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit history boundary: %w", err)
	}
	return nil
}

func (s *Rooms) ExpireHistory(ctx context.Context, now time.Time) error {
	const pageSize = 64
	rows, err := s.db.QueryContext(ctx, `
SELECT room_id FROM history_groups WHERE ended_at IS NULL AND cutoff_at<=$1 ORDER BY cutoff_at LIMIT $2`, s.timestamp(now), pageSize)
	if err != nil {
		return fmt.Errorf("read due history groups: %w", err)
	}
	defer func() { _ = rows.Close() }()
	ids := make([]string, 0, pageSize)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("decode due room identifier: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate due history groups: %w", err)
	}
	for _, id := range ids {
		if err := s.expireGroup(ctx, id, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Rooms) expireGroup(ctx context.Context, id string, now time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return err
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return nil
		}
		return err
	}
	alias, changed, err := s.reconcileAllowedRoom(ctx, tx, id)
	if err != nil {
		return err
	}
	if changed {
		return s.reconciledError(tx, alias, changed, nil)
	}
	pending, err := readOpenGroup(ctx, tx, id)
	if err != nil {
		return err
	}
	if !pending.group.Open() || now.Before(pending.cutoff.Time) {
		return nil
	}
	if err := s.persistGroup(ctx, tx, id, history.Seal(pending.group, pending.cutoffReason), history.Policy{}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit expired history group: %w", err)
	}
	return nil
}

func (s *Rooms) DisconnectHistory(ctx context.Context, actor collaboration.Actor, client string, through int64) error {
	// New edits after this check have revisions beyond the caller's cursor.
	// Recheck the candidate under the write lock before sealing it.
	var pending bool
	if err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
    SELECT 1 FROM history_groups g JOIN rooms r ON r.id=g.room_id
    WHERE r.alias=$1 AND g.client_id=$2 AND g.ended_at IS NULL AND g.last_revision<=$3
)`, actor.Alias, client, through).Scan(&pending); err != nil {
		return fmt.Errorf("check pending disconnect boundary: %w", err)
	}
	if !pending {
		return nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.writeAccount(ctx, tx, actor)
	if errors.Is(err, access.ErrRoomClosed) || errors.Is(err, access.ErrSessionRequired) || errors.Is(err, ErrRoomNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	open, err := readOpenGroup(ctx, tx, state.Room.ID)
	if err != nil {
		return err
	}
	if open.group.Client != client || !open.group.Open() || open.group.LastRevision > through {
		return nil
	}
	if err := s.persistGroup(ctx, tx, state.Room.ID, history.Seal(open.group, "disconnect"), history.Policy{}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit disconnect boundary: %w", err)
	}
	return nil
}
