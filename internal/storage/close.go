package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

type CloseResult struct {
	CloseReason   string    `json:"close_reason,omitempty"`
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
	state, err := s.sessionAccount(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return CloseResult{}, false, err
	}
	if err := s.checkExamAccess(ctx, tx, state, s.now()); err != nil {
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
	result, err := s.closeLocked(ctx, tx, state, CloseCause(closeReviewer), s.now().UTC().Truncate(time.Microsecond))
	if err != nil {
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
	err := tx.QueryRowContext(ctx, "SELECT closed_at,closed_by,final_revision,final_event_seq,COALESCE((SELECT close_reason FROM room_extensions WHERE room_id=rooms.id),CASE WHEN closed_by IS NOT NULL THEN 'reviewer_closed' ELSE '' END) FROM rooms WHERE id=$1", id).
		Scan(&closed, &closedBy, &result.FinalRevision, &result.FinalEventSeq, &result.CloseReason)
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
		result.RoomID, s.timestamp(result.ClosedAt), nullableCloseActor(result.ClosedBy), result.FinalRevision, result.FinalEventSeq); err != nil {
		return fmt.Errorf("close room row: %w", err)
	}
	return nil
}

// CloseCause identifies the authorized initiator or authoritative time boundary.
const closeReviewer = "reviewer_closed"

type CloseCause string

func nullableCloseActor(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// MarshalJSON preserves the internal comparable identity while emitting a nullable actor.
func (r CloseResult) MarshalJSON() ([]byte, error) {
	type plain CloseResult
	data, err := json.Marshal(struct {
		plain
		ClosedBy any `json:"closed_by"`
	}{plain(r), nullableCloseActor(r.ClosedBy)})
	if err != nil {
		return nil, fmt.Errorf("encode room closure: %w", err)
	}
	return data, nil
}

func (s *Rooms) closeLocked(ctx context.Context, tx *sql.Tx, state RoomAccess, cause CloseCause, now time.Time) (CloseResult, error) {
	if state.Room.Status == access.ClosedStatus {
		return readFinalRoom(ctx, tx, state.Room.ID)
	}
	e, err := readExam(ctx, tx, state.Room.ID)
	if err != nil {
		return CloseResult{}, err
	}
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return CloseResult{}, err
	}
	if e.deadline != nil && !now.Before(e.deadline.Time) {
		cause = "time_limit"
		if e.end != nil && !e.end.After(e.deadline.Time) {
			cause = "window_end"
		}
	}
	if cause != closeReviewer {
		state.Session = access.Session{}
	}
	if err := s.interruptRun(ctx, tx, &state, now); err != nil {
		return CloseResult{}, err
	}
	if state.Document.EventSeq == collaboration.MaxSequence {
		return CloseResult{}, collaboration.ErrInvalidRequest
	}
	result := CloseResult{RoomID: state.Room.ID, Status: access.ClosedStatus, ClosedAt: now, ClosedBy: state.Session.ParticipantID, CloseReason: string(cause), FinalRevision: state.Document.Revision, FinalEventSeq: state.Document.EventSeq + 1}
	if err := s.closeRoomData(ctx, tx, state, result); err != nil {
		return CloseResult{}, err
	}
	query := "UPDATE room_extensions SET close_reason=$2 WHERE room_id=$1"
	if cause != closeReviewer {
		query = "INSERT INTO room_extensions(room_id,close_reason,version) VALUES($1,$2,0) ON CONFLICT(room_id) DO UPDATE SET close_reason=excluded.close_reason"
	}
	if _, err := tx.ExecContext(ctx, query, state.Room.ID, result.CloseReason); err != nil {
		return CloseResult{}, fmt.Errorf("save close cause: %w", err)
	}

	if e.groupID != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET files_frozen_at=COALESCE(files_frozen_at,$2) WHERE id=$1", *e.groupID, s.timestamp(now)); err != nil {
			return CloseResult{}, fmt.Errorf("freeze closed group: %w", err)
		}
	}
	return result, nil
}

// closeExpiredLocked commits the final boundary before returning a late-write rejection.
func (s *Rooms) closeExpiredLocked(ctx context.Context, tx *sql.Tx, state RoomAccess) error {
	return s.commitExpiredLocked(ctx, tx, state, s.notify, s.now().UTC().Truncate(time.Microsecond))
}

func (s *Rooms) commitExpiredLocked(ctx context.Context, tx *sql.Tx, state RoomAccess, notify func(string), now time.Time) error {
	e, err := readExam(ctx, tx, state.Room.ID)
	if err != nil {
		return err
	}
	if state.Room.Status != access.OpenStatus || e.deadline == nil || now.Before(e.deadline.Time) {
		return nil
	}
	if _, err := s.closeLocked(ctx, tx, state, "time_limit", now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit authoritative expiration: %w", err)
	}
	if notify != nil {
		notify(state.Room.Alias)
	}
	return access.ErrRoomClosed
}

// lockedAccountAccess uses a single post-lock instant for closure and admission.
func (s *Rooms) lockedAccountAccess(ctx context.Context, tx *sql.Tx, state RoomAccess) error {
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.commitExpiredLocked(ctx, tx, state, s.notify, now); err != nil {
		return err
	}
	return s.checkExamAccess(ctx, tx, state, now)
}
