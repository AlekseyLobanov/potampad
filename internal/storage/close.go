package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

type CloseResult struct {
	RoomID        string    `json:"room_id"`
	Status        string    `json:"status"`
	ClosedAt      time.Time `json:"closed_at"`
	ClosedBy      string    `json:"closed_by"`
	FinalRevision int64     `json:"final_revision"`
	FinalEventSeq int64     `json:"final_event_seq"`
}

func (s *Rooms) CloseRoom(ctx context.Context, actor collaboration.Actor) (CloseResult, bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return CloseResult{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, actor.Alias)
	if err != nil {
		return CloseResult{}, false, err
	}
	state, err := s.account(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return CloseResult{}, false, err
	}
	if state.Session.Role != access.Reviewer {
		if room.Status == access.ClosedStatus {
			return CloseResult{}, false, access.ErrRoomClosed
		}
		return CloseResult{}, false, access.ErrReviewerRequired
	}
	if room.Status == access.ClosedStatus {
		result, err := readFinalRoom(ctx, tx, room.ID)
		return result, false, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.interruptRun(ctx, tx, &state, now); err != nil {
		return CloseResult{}, false, err
	}
	if state.Document.EventSeq == collaboration.MaxSequence {
		return CloseResult{}, false, collaboration.ErrInvalidRequest
	}
	result := CloseResult{
		RoomID: room.ID, Status: access.ClosedStatus, ClosedAt: now,
		ClosedBy: state.Session.ParticipantID, FinalRevision: state.Document.Revision, FinalEventSeq: state.Document.EventSeq + 1,
	}
	if err := s.closeRoomData(ctx, tx, state, result); err != nil {
		return CloseResult{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return CloseResult{}, false, fmt.Errorf("commit room closure: %w", err)
	}
	return result, true, nil
}

func readFinalRoom(ctx context.Context, tx *sql.Tx, id string) (CloseResult, error) {
	result := CloseResult{RoomID: id, Status: access.ClosedStatus}
	var closed timestampValue
	var closedBy sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT closed_at,closed_by,final_revision,final_event_seq FROM rooms WHERE id=$1", id).
		Scan(&closed, &closedBy, &result.FinalRevision, &result.FinalEventSeq)
	if err != nil {
		return CloseResult{}, fmt.Errorf("read final room boundary: %w", err)
	}
	result.ClosedAt = closed.Time
	result.ClosedBy = closedBy.String
	return result, nil
}

func (s *Rooms) closeRoomData(ctx context.Context, tx *sql.Tx, state RoomAccess, result CloseResult) error {
	if state.Policy.ContextTrackingEnabled {
		if err := s.closeReviewIntervals(ctx, tx, result.RoomID, result.ClosedAt); err != nil {
			return err
		}
	}
	if err := s.sealGroup(ctx, tx, result.RoomID, "room_closed"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO snapshots(room_id,revision,content,created_at) VALUES($1,$2,$3,$4)
ON CONFLICT(room_id,revision) DO NOTHING`, result.RoomID, result.FinalRevision, state.Document.Text, s.timestamp(result.ClosedAt)); err != nil {
		return fmt.Errorf("save final snapshot: %w", err)
	}
	if err := s.appendEvent(ctx, tx, state, result.FinalEventSeq, "room.closed", result, result.ClosedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE document_heads SET event_seq=$2 WHERE room_id=$1", result.RoomID, result.FinalEventSeq); err != nil {
		return fmt.Errorf("advance final head event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE rooms SET status='closed',closed_at=$2,closed_by=$3,final_revision=$4,final_event_seq=$5 WHERE id=$1`,
		result.RoomID, s.timestamp(result.ClosedAt), result.ClosedBy, result.FinalRevision, result.FinalEventSeq); err != nil {
		return fmt.Errorf("close room row: %w", err)
	}
	return nil
}
