package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

// ExpireRooms scans using now, then decides each expiration using the clock
// sampled after the group and room locks. A failed room does not starve others.
func (s *Rooms) ExpireRooms(ctx context.Context, now time.Time, notify func(string)) (int, error) {
	const pageSize = 128
	cursor := initialClassroomCursor
	count := 0
	var failures []error
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.alias FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE r.status='open' AND e.deadline_at<=$1 AND r.id>$2 ORDER BY r.id LIMIT $3`, s.timestamp(now), cursor, pageSize)
		if err != nil {
			return count, errors.Join(append(failures, fmt.Errorf("scan room deadlines: %w", err))...)
		}
		type candidate struct{ id, alias string }
		ids := make([]candidate, 0, pageSize)
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.alias); err != nil {
				_ = rows.Close()
				return count, fmt.Errorf("read deadline candidate: %w", err)
			}
			ids = append(ids, c)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return count, err
		}
		for _, c := range ids {
			closed, err := s.expireRoom(ctx, c.alias)
			if err != nil {
				failures = append(failures, fmt.Errorf("expire room %s: %w", c.id, err))
			}
			if closed {
				count++
				if notify != nil {
					notify(c.alias)
				}
			}
			cursor = c.id
		}
		if len(ids) < pageSize {
			return count, errors.Join(failures...)
		}
	}
}

func (s *Rooms) expireRoom(ctx context.Context, alias string) (bool, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, alias)
	if errors.Is(err, ErrRoomNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	e, err := readExam(ctx, tx, room.ID)
	if err != nil {
		return false, err
	}
	if room.Status != access.OpenStatus || e.deadline == nil || now.Before(e.deadline.Time) {
		return false, nil
	}
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return false, err
	}
	if _, err := s.closeLocked(ctx, tx, state, "time_limit", now); err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return false, nil
		}
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit timer closure: %w", err)
	}
	return true, nil
}

func (s *Rooms) closureState(ctx context.Context, tx *sql.Tx, room Room) (RoomAccess, error) {
	state := RoomAccess{Room: room}
	var policy []byte
	err := tx.QueryRowContext(ctx, `SELECT d.content,d.language,d.revision,d.event_seq,p.policy_json FROM document_heads d JOIN room_settings p ON p.room_id=d.room_id WHERE d.room_id=$1`, room.ID).Scan(&state.Document.Text, &state.Document.Language, &state.Document.Revision, &state.Document.EventSeq, &policy)
	if err != nil {
		return RoomAccess{}, fmt.Errorf("read closure state: %w", err)
	}
	if err := json.Unmarshal(policy, &state.Policy); err != nil {
		return RoomAccess{}, fmt.Errorf("decode closure policy: %w", err)
	}
	return state, nil
}

// CloseManagedRoom authorizes management before finalizing the room under its lock.
func (s *Rooms) CloseManagedRoom(ctx context.Context, actor Principal, id string) (CloseResult, bool, error) {
	id = strings.ToLower(id)
	if !validID(id) {
		return CloseResult{}, false, ErrRoomNotFound
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return CloseResult{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT alias FROM rooms WHERE id=$1", id).Scan(&alias); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CloseResult{}, false, ErrRoomNotFound
		}
		return CloseResult{}, false, fmt.Errorf("find managed closure room: %w", err)
	}
	room, err := s.roomForWrite(ctx, tx, alias)
	if err != nil {
		return CloseResult{}, false, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return CloseResult{}, false, err
	}
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return CloseResult{}, false, err
	}
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return CloseResult{}, false, err
	}
	if room.Status == access.ClosedStatus {
		result, err := readFinalRoom(ctx, tx, id)
		return result, false, err
	}
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return CloseResult{}, false, err
	}
	cause := CloseCause("admin_closed")
	if actor.Kind == PrincipalAPI {
		cause = "api_closed"
	}
	result, err := s.closeLocked(ctx, tx, state, cause, now)
	if err != nil {
		return CloseResult{}, false, err
	}
	if err := s.auditClosure(ctx, tx, actor, result, now); err != nil {
		return CloseResult{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return CloseResult{}, false, fmt.Errorf("commit management closure: %w", err)
	}
	if s.notify != nil {
		s.notify(alias)
	}
	return result, true, nil
}

func (s *Rooms) notifyIf(alias string, changed bool) {
	if changed && s.notify != nil {
		s.notify(alias)
	}
}

func (s *Rooms) auditClosure(ctx context.Context, tx *sql.Tx, actor Principal, result CloseResult, now time.Time) error {
	after, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode closure audit: %w", err)
	}
	var actorID any
	if actor.ID != "" {
		actorID = actor.ID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO management_audit(id,room_id,actor_kind,actor_id,action,at,before_state,after_state) VALUES($1,$2,$3,$4,'room.closed',$5,$6,$7)`, newUUID(now), result.RoomID, actor.Kind, actorID, s.timestamp(now), `{"status":"open"}`, string(after)); err != nil {
		return fmt.Errorf("write closure audit: %w", err)
	}
	return nil
}

// reconcileAllowedLocked finalizes the exam while allowing independent review work.
func (s *Rooms) reconcileAllowedLocked(ctx context.Context, tx *sql.Tx, state RoomAccess) (bool, error) {
	return s.reconcileAllowedAt(ctx, tx, state, s.now().UTC().Truncate(time.Microsecond))
}

func (s *Rooms) reconcileAllowedAt(ctx context.Context, tx *sql.Tx, state RoomAccess, now time.Time) (bool, error) {
	e, err := readExam(ctx, tx, state.Room.ID)
	if err != nil {
		return false, err
	}
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return false, err
	}
	if state.Room.Status != access.OpenStatus || e.deadline == nil || now.Before(e.deadline.Time) {
		return false, nil
	}
	_, err = s.closeLocked(ctx, tx, state, "time_limit", now)
	return err == nil, err
}

func (s *Rooms) reconcileAllowedRoom(ctx context.Context, tx *sql.Tx, id string) (string, bool, error) {
	room := Room{ID: id}
	if err := tx.QueryRowContext(ctx, "SELECT alias,status FROM rooms WHERE id=$1", id).Scan(&room.Alias, &room.Status); err != nil {
		return "", false, fmt.Errorf("read allowed closure room: %w", err)
	}
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return "", false, err
	}
	changed, err := s.reconcileAllowedLocked(ctx, tx, state)
	return room.Alias, changed, err
}

func (s *Rooms) reconciledError(tx *sql.Tx, alias string, changed bool, cause error) error {
	if !changed {
		return cause
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(cause, fmt.Errorf("commit expiration on rejected review action: %w", err))
	}
	s.notifyIf(alias, true)
	return cause
}
