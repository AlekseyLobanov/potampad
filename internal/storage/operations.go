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
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const maxTimestampYear = 9999

var (
	ErrDeadlineInPast = errors.New("deadline in past")
	ErrBeginLocked    = errors.New("room begin is locked")
)

// OptionalInt64 distinguishes an omitted limit from an explicit null.
type OptionalInt64 struct {
	Value *int64
	Set   bool
}

func (v *OptionalInt64) UnmarshalJSON(raw []byte) error {
	v.Set = true
	if err := json.Unmarshal(raw, &v.Value); err != nil {
		return fmt.Errorf("decode optional limit: %w", err)
	}
	return nil
}

// ManagedRoomPatch keeps temporal writes separate from reviewer metadata.
type ManagedRoomPatch struct {
	MetadataPatch
	BeginAt     OptionalTime  `json:"begin_at"`
	EndAt       OptionalTime  `json:"end_at"`
	TimeLimitMS OptionalInt64 `json:"time_limit_ms"`
}

func (p ManagedRoomPatch) temporal() bool { return p.BeginAt.Set || p.EndAt.Set || p.TimeLimitMS.Set }

// PatchManagedRoom applies metadata and temporal changes under one room lock.
func (s *Rooms) PatchManagedRoom(ctx context.Context, actor Principal, id string, p ManagedRoomPatch) (RoomMetadata, error) {
	if !p.temporal() {
		return s.PatchManagedMetadata(ctx, actor, id, p.MetadataPatch)
	}
	id = strings.ToLower(id)
	if !validID(id) {
		return RoomMetadata{}, ErrRoomNotFound
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.managedRoomForWrite(ctx, tx, id)
	if err != nil {
		return RoomMetadata{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return RoomMetadata{}, err
	}
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return RoomMetadata{}, err
	}
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return RoomMetadata{}, err
	}
	if room.Status == access.ClosedStatus {
		return RoomMetadata{}, access.ErrRoomClosed
	}
	if expiredExam(e, now) {
		if err := s.closeExpiredAction(ctx, tx, room, now); err != nil {
			return RoomMetadata{}, err
		}
		return RoomMetadata{}, s.reconciledError(tx, room.Alias, true, access.ErrRoomClosed)
	}
	metadata, err := s.patchTemporalLocked(ctx, tx, actor, room, e, p, now)
	if err != nil {
		return RoomMetadata{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomMetadata{}, fmt.Errorf("commit temporal room: %w", err)
	}
	s.notifyIf(room.Alias, true)
	return metadata, nil
}

func (s *Rooms) managedRoomForWrite(ctx context.Context, tx *sql.Tx, id string) (Room, error) {
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT alias FROM rooms WHERE id=$1", id).Scan(&alias); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Room{}, ErrRoomNotFound
		}
		return Room{}, fmt.Errorf("find managed room: %w", err)
	}
	return s.roomForWrite(ctx, tx, alias)
}

func expiredExam(e examConfig, now time.Time) bool {
	return e.deadline != nil && !now.Before(e.deadline.Time)
}

func (s *Rooms) closeExpiredAction(ctx context.Context, tx *sql.Tx, room Room, now time.Time) error {
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return err
	}
	_, err = s.closeLocked(ctx, tx, state, "time_limit", now)
	return err
}

func (s *Rooms) patchTemporalLocked(ctx context.Context, tx *sql.Tx, actor Principal, room Room, e examConfig, p ManagedRoomPatch, now time.Time) (RoomMetadata, error) {
	metadata, err := readRoomMetadata(ctx, tx, room.ID)
	if err != nil {
		return RoomMetadata{}, err
	}
	if p.ExpectedVersion < 0 {
		return RoomMetadata{}, collaboration.ErrInvalidRequest
	}
	if p.ExpectedVersion != metadata.Version {
		return RoomMetadata{}, ErrClassroomVersion
	}
	before := e
	if err := mergeTemporal(&e, p, now); err != nil {
		return RoomMetadata{}, err
	}
	if p.Title != nil {
		metadata.Title = *p.Title
	}
	if p.Notes != nil {
		metadata.Notes = *p.Notes
	}
	if !validMetadata(metadata.Title, metadata.Notes) {
		return RoomMetadata{}, collaboration.ErrInvalidRequest
	}
	metadata.Version++
	e.version = metadata.Version
	if _, err := tx.ExecContext(ctx, `INSERT INTO room_extensions(room_id,title,notes,version,begin_at,end_at,time_limit_ms,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(room_id) DO UPDATE SET title=excluded.title,notes=excluded.notes,version=excluded.version,begin_at=excluded.begin_at,end_at=excluded.end_at,time_limit_ms=excluded.time_limit_ms,deadline_at=excluded.deadline_at`, room.ID, metadata.Title, metadata.Notes, metadata.Version, s.optionalTimestamp(examTime(e.begin)), s.optionalTimestamp(examTime(e.end)), e.limit, s.optionalTimestamp(examTime(e.deadline))); err != nil {
		return RoomMetadata{}, fmt.Errorf("write temporal room: %w", err)
	}
	if !before.classroom {
		if err := s.backfillAdmissions(ctx, tx, room.ID); err != nil {
			return RoomMetadata{}, err
		}
	}
	if err := s.auditTemporal(ctx, tx, actor, room.ID, before, e, now); err != nil {
		return RoomMetadata{}, err
	}
	return metadata, nil
}

func (s *Rooms) backfillAdmissions(ctx context.Context, tx *sql.Tx, id string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,joined_at FROM participants WHERE room_id=$1 AND role='participant' AND delegated_only=FALSE`, id)
	if err != nil {
		return fmt.Errorf("read historical admissions: %w", err)
	}
	type historical struct {
		id string
		at timestampValue
	}
	var seats []historical
	for rows.Next() {
		var seat historical
		if err := rows.Scan(&seat.id, &seat.at); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read historical admission timestamp: %w", err)
		}
		if seat.at.IsZero() {
			_ = rows.Close()
			return fmt.Errorf("historical admission has no timestamp: %w", errDatabase)
		}
		seats = append(seats, seat)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("read historical admission list: %w", err)
	}
	for _, seat := range seats {
		if _, err := tx.ExecContext(ctx, `INSERT INTO room_admissions(room_id,participant_id,admitted_at) VALUES($1,$2,$3) ON CONFLICT(room_id,participant_id) DO NOTHING`, id, seat.id, s.timestamp(seat.at.Time)); err != nil {
			return fmt.Errorf("preserve historical admission: %w", err)
		}
	}
	return nil
}

func temporalAudit(e examConfig) (string, error) {
	raw, err := json.Marshal(struct {
		BeginAt  *time.Time `json:"begin_at"`
		EndAt    *time.Time `json:"end_at"`
		Limit    *int64     `json:"time_limit_ms"`
		Deadline *time.Time `json:"deadline_at"`
		Version  int64      `json:"version"`
	}{examTime(e.begin), examTime(e.end), e.limit, examTime(e.deadline), e.version})
	if err != nil {
		return "", fmt.Errorf("encode temporal audit: %w", err)
	}
	return string(raw), nil
}

func (s *Rooms) auditTemporal(ctx context.Context, tx *sql.Tx, actor Principal, id string, before, after examConfig, now time.Time) error {
	previous, err := temporalAudit(before)
	if err != nil {
		return err
	}
	next, err := temporalAudit(after)
	if err != nil {
		return err
	}
	var actorID any
	if actor.ID != "" {
		actorID = actor.ID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO management_audit(id,room_id,actor_kind,actor_id,action,at,before_state,after_state) VALUES($1,$2,$3,$4,'room.time_changed',$5,$6,$7)`, newUUID(now), id, actor.Kind, actorID, s.timestamp(now), previous, next); err != nil {
		return fmt.Errorf("audit temporal room: %w", err)
	}
	return nil
}

func mergeTemporal(e *examConfig, p ManagedRoomPatch, now time.Time) error {
	if p.BeginAt.Set {
		next := canonicalClassroomTime(p.BeginAt.Value)
		if e.start != nil && !equalExamTime(e.begin, next) {
			return ErrBeginLocked
		}
		e.begin = examTimestamp(next)
	}
	if p.EndAt.Set {
		e.end = examTimestamp(canonicalClassroomTime(p.EndAt.Value))
	}
	if p.TimeLimitMS.Set {
		e.limit = p.TimeLimitMS.Value
	}
	if !validTemporal(*e) {
		return collaboration.ErrInvalidRequest
	}
	if e.end != nil && !e.end.After(now) {
		return ErrDeadlineInPast
	}
	e.deadline = e.end
	if e.start != nil && e.limit != nil {
		candidate := e.start.Add(time.Duration(*e.limit) * time.Millisecond)
		if candidate.Year() > maxTimestampYear {
			return collaboration.ErrInvalidRequest
		}
		if e.deadline == nil || candidate.Before(e.deadline.Time) {
			e.deadline = &timestampValue{candidate}
		}
	}
	if expiredExam(*e, now) {
		return ErrDeadlineInPast
	}
	return nil
}

func validTemporal(e examConfig) bool {
	if (e.begin == nil) != (e.end == nil) {
		return false
	}
	if e.begin != nil && !e.begin.Before(e.end.Time) {
		return false
	}
	return e.limit == nil || (*e.limit > 0 && *e.limit <= maxTimeLimitMS)
}

func examTimestamp(value *time.Time) *timestampValue {
	if value == nil {
		return nil
	}
	return &timestampValue{*value}
}

func equalExamTime(old *timestampValue, next *time.Time) bool {
	if old == nil || next == nil {
		return old == nil && next == nil
	}
	return old.Equal(*next)
}
