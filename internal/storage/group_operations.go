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

const (
	operationClose       = "close"
	operationAdmission   = "admission"
	operationApplied     = "applied"
	deadlineName         = "deadline"
	operationExtend      = "extend"
	operationExtendBoth  = "extend_both"
	invalidOperationTime = "invalid_time"
	operationWriteLock   = " FOR UPDATE"
	operationSkipped     = "skipped"
	operationConflict    = "conflict"
	operationSucceeded   = "succeeded"
)

var ErrOperationNotFound = errors.New("operation not found")

type GroupAction struct {
	Action          string       `json:"action"`
	DeltaMS         *int64       `json:"delta_ms,omitempty"`
	BeginAt         OptionalTime `json:"-"`
	EndAt           OptionalTime `json:"-"`
	RoomID          string       `json:"room_id,omitempty"`
	DeadlineAt      *time.Time   `json:"deadline_at,omitempty"`
	Enabled         *bool        `json:"enabled,omitempty"`
	ReviewSessionID string       `json:"-"`
}

// Action serialization must preserve explicit null window boundaries in receipts.
func (a GroupAction) MarshalJSON() ([]byte, error) {
	var value any = struct {
		Action          string     `json:"action"`
		DeltaMS         *int64     `json:"delta_ms,omitempty"`
		RoomID          string     `json:"room_id,omitempty"`
		DeadlineAt      *time.Time `json:"deadline_at,omitempty"`
		Enabled         *bool      `json:"enabled,omitempty"`
		ReviewSessionID string     `json:"review_session_id,omitempty"`
	}{a.Action, a.DeltaMS, a.RoomID, a.DeadlineAt, a.Enabled, a.ReviewSessionID}
	if a.Action == "window" {
		var begin, end any
		if a.BeginAt.Set {
			begin = a.BeginAt.Value
		}
		if a.EndAt.Set {
			end = a.EndAt.Value
		}
		value = struct {
			Action          string `json:"action"`
			BeginAt         any    `json:"begin_at,omitempty"`
			EndAt           any    `json:"end_at,omitempty"`
			RoomID          string `json:"room_id,omitempty"`
			ReviewSessionID string `json:"review_session_id,omitempty"`
		}{a.Action, begin, end, a.RoomID, a.ReviewSessionID}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode group action: %w", err)
	}
	return raw, nil
}

func (a *GroupAction) UnmarshalJSON(raw []byte) error {
	var in struct {
		Action          string       `json:"action"`
		DeltaMS         *int64       `json:"delta_ms"`
		BeginAt         OptionalTime `json:"begin_at"`
		EndAt           OptionalTime `json:"end_at"`
		RoomID          string       `json:"room_id"`
		DeadlineAt      *time.Time   `json:"deadline_at"`
		Enabled         *bool        `json:"enabled"`
		ReviewSessionID string       `json:"review_session_id"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("decode group action: %w", err)
	}
	*a = GroupAction{Action: in.Action, DeltaMS: in.DeltaMS, BeginAt: in.BeginAt, EndAt: in.EndAt, RoomID: in.RoomID, DeadlineAt: in.DeadlineAt, Enabled: in.Enabled, ReviewSessionID: in.ReviewSessionID}
	return nil
}

type OperationItem struct {
	RoomID  string  `json:"room_id"`
	Title   *string `json:"title,omitempty"`
	Alias   *string `json:"alias,omitempty"`
	Status  string  `json:"status"`
	Code    *string `json:"code"`
	Version *int64  `json:"version"`
}
type OperationCounters struct {
	Total     int64 `json:"total"`
	Pending   int64 `json:"pending"`
	Succeeded int64 `json:"succeeded"`
	Skipped   int64 `json:"skipped"`
	Conflict  int64 `json:"conflict"`
	Stopped   int64 `json:"stopped"`
}
type Operation struct {
	ID         string            `json:"operation_id"`
	State      string            `json:"state"`
	CreatedAt  time.Time         `json:"created_at"`
	FinishedAt *time.Time        `json:"finished_at"`
	Counters   OperationCounters `json:"counters"`
	Items      []OperationItem   `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}

func validGroupAction(a GroupAction) bool {
	if a.RoomID != "" || a.DeadlineAt != nil || a.Enabled != nil || a.ReviewSessionID != "" {
		return false
	}
	switch a.Action {
	case operationClose:
		return a.DeltaMS == nil && !a.BeginAt.Set && !a.EndAt.Set
	case operationExtend, operationExtendBoth:
		return a.DeltaMS != nil && *a.DeltaMS > 0 && *a.DeltaMS <= maxTimeLimitMS && !a.BeginAt.Set && !a.EndAt.Set
	case "window":
		return a.DeltaMS == nil && (a.BeginAt.Set || a.EndAt.Set) && validWindowBounds(a.BeginAt.Value, a.EndAt.Value)
	default:
		return false
	}
}

// StartGroupAction accepts a stable receipt and freezes membership and versions.
func (s *Rooms) StartGroupAction(ctx context.Context, p Principal, groupID, key string, in GroupAction) (Operation, error) {
	groupID = strings.ToLower(groupID)
	if !validID(groupID) {
		return Operation{}, ErrGroupNotFound
	}
	in.BeginAt.Value = canonicalClassroomTime(in.BeginAt.Value)
	in.EndAt.Value = canonicalClassroomTime(in.EndAt.Value)
	if !validGroupAction(in) {
		return Operation{}, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, p, now); err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	var replay struct {
		ID string `json:"operation_id"`
	}
	id, found, err := s.claimManagementRequest(ctx, tx, p, "POST", "/api/v1/manage/groups/"+groupID+"/actions", key, in, &replay, now)
	if err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	if found {
		return Operation{ID: replay.ID}, nil
	}
	if err := s.lockManagedGroup(ctx, tx, groupID, now); err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	now = s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, p, now); err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	if _, err := s.readRoomGroup(ctx, tx, groupID, now); err != nil {
		return Operation{}, fmt.Errorf("start group action: %w", err)
	}
	if err := s.persistGroupAction(ctx, tx, id, p, groupID, in, now); err != nil {
		return Operation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Operation{}, fmt.Errorf("accept group action: %w", err)
	}
	return Operation{ID: id}, nil
}

// Operations executes accepted grants. The authority callback carries no secret.
type Operations struct {
	store        *Rooms
	adminEnabled func() bool
}

func NewOperations(store *Rooms, adminEnabled func() bool) *Operations {
	return &Operations{store, adminEnabled}
}

func (w *Operations) authorize(ctx context.Context, tx *sql.Tx, p Principal, now time.Time) error {
	if p.Kind == PrincipalAdmin {
		if w.adminEnabled != nil && w.adminEnabled() {
			return nil
		}
		return access.ErrAPIRequired
	}
	if p.Kind != PrincipalAPI {
		return access.ErrAPIRequired
	}
	query := `SELECT id FROM api_tokens WHERE id=$1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>$2)`
	if w.store.driver != sqliteDriver {
		query += " FOR SHARE OF api_tokens"
	}
	var id string
	if err := tx.QueryRowContext(ctx, query, p.ID, w.store.timestamp(now)).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.ErrAPIRequired
		}
		return fmt.Errorf("recheck operation authority: %w", err)
	}
	return nil
}

// ApplyNext atomically records one outcome with its room mutation.
func (w *Operations) ApplyNext(ctx context.Context, id string) (bool, error) {
	s := w.store
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := `SELECT actor_kind,actor_id,group_id,action_json FROM operations WHERE id=$1 AND kind='group_action' AND state IN ('pending','running')`
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	var actor Principal
	var groupID, raw string
	if err := tx.QueryRowContext(ctx, query, id).Scan(&actor.Kind, &actor.ID, &groupID, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("lock operation: %w", err)
	}
	// Group lock is acquired even for expired/deleting rows, then state rechecked.
	groupQuery := "SELECT id FROM room_groups WHERE id=$1"
	if s.driver != sqliteDriver {
		groupQuery += operationWriteLock
	}
	var group string
	if err := tx.QueryRowContext(ctx, groupQuery, groupID).Scan(&group); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return w.stop(ctx, tx, id, "group_unavailable", s.now())
		}
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	var itemID string
	var expected int64
	if err := tx.QueryRowContext(ctx, `SELECT room_id,snapshot_version FROM operation_items WHERE operation_id=$1 AND status='pending' ORDER BY room_id LIMIT 1`, id).Scan(&itemID, &expected); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return w.finish(ctx, tx, id, s.now())
		}
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	room, deleted, err := s.operationRoomForWrite(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	alias := room.Alias

	now := s.now().UTC().Truncate(time.Microsecond)
	if err := w.authorizeGroupAction(ctx, tx, actor, groupID, raw, now); err != nil {
		if errors.Is(err, access.ErrAPIRequired) {
			return w.stop(ctx, tx, id, "authorization_revoked", now)
		}
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	if actor.Kind == principalGroupReview {
		now = s.now().UTC().Truncate(time.Microsecond)
	}
	if _, err := s.readRoomGroup(ctx, tx, groupID, now); err != nil {
		if errors.Is(err, ErrGroupNotFound) {
			return w.stop(ctx, tx, id, "group_unavailable", now)
		}
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	item := OperationItem{RoomID: itemID, Status: operationSkipped, Code: new("deleted")}
	changed := false
	if !deleted {
		item, changed, err = s.decideOperationRoom(ctx, tx, actor, room, groupID, id, expected, raw, now)
		if err != nil {
			return false, err
		}
	}

	if err := s.commitOperationOutcome(ctx, tx, id, item, now); err != nil {
		return false, err
	}
	s.notifyIf(alias, changed)
	return true, nil
}

func (s *Rooms) commitOperationOutcome(ctx context.Context, tx *sql.Tx, id string, item OperationItem, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE operation_items SET status=$3,code=$4,version=$5 WHERE operation_id=$1 AND room_id=$2`, id, item.RoomID, item.Status, item.Code, item.Version); err != nil {
		return fmt.Errorf("apply operation item: %w", err)
	}
	if err := s.advanceOperation(ctx, tx, id, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit operation outcome: %w", err)
	}
	return nil
}

func (w *Operations) stop(ctx context.Context, tx *sql.Tx, id, code string, now time.Time) (bool, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE operation_items SET status='stopped',code=$2 WHERE operation_id=$1 AND status='pending'`, id, code); err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET state='failed',finished_at=$2 WHERE id=$1`, id, w.store.timestamp(now)); err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	return true, nil
}

func (w *Operations) finish(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET state='completed',finished_at=$2 WHERE id=$1`, id, w.store.timestamp(now)); err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("apply operation item: %w", err)
	}
	return true, nil
}

func (s *Rooms) applyActionLocked(ctx context.Context, tx *sql.Tx, p Principal, room Room, e *examConfig, a GroupAction, now time.Time) (string, string, bool, error) {
	if a.Action == "execution" || a.Action == operationAdmission {
		return s.applyReviewToggle(ctx, tx, p, room, e, a, now)
	}
	if a.Action == operationClose {
		state, err := s.closureState(ctx, tx, room)
		if err != nil {
			return "", "", false, err
		}
		cause := CloseCause("admin_closed")
		if p.Kind == PrincipalAPI {
			cause = "api_closed"
		}
		result, err := s.closeLocked(ctx, tx, state, cause, now)
		if err != nil {
			return "", "", false, err
		}
		if err := s.auditClosure(ctx, tx, p, result, now); err != nil {
			return "", "", false, err
		}
		return operationSucceeded, operationApplied, true, nil
	}
	patch, status, code := groupTemporalPatch(e, a)
	if status != "" {
		return status, code, false, nil
	}
	before := *e
	if err := mergeGroupActionTemporal(e, patch, a, now); err != nil {
		if errors.Is(err, collaboration.ErrInvalidRequest) || errors.Is(err, ErrDeadlineInPast) {
			return operationConflict, invalidOperationTime, false, nil
		}
		return "", "", false, fmt.Errorf("merge temporal action: %w", err)
	}
	e.version++
	if _, err := tx.ExecContext(ctx, `UPDATE room_extensions SET begin_at=$2,end_at=$3,time_limit_ms=$4,deadline_at=$5,version=$6 WHERE room_id=$1`, room.ID, s.optionalTimestamp(examTime(e.begin)), s.optionalTimestamp(examTime(e.end)), e.limit, s.optionalTimestamp(examTime(e.deadline)), e.version); err != nil {
		return "", "", false, fmt.Errorf("apply temporal action: %w", err)
	}
	if err := s.auditTemporal(ctx, tx, p, room.ID, before, *e, now); err != nil {
		return "", "", false, fmt.Errorf("apply temporal action: %w", err)
	}
	code = operationApplied
	if a.Action == operationExtend && e.end != nil && e.start != nil && !e.start.Add(time.Duration(*e.limit)*time.Millisecond).Before(e.end.Time) {
		code = "capped_by_window"
	}
	return operationSucceeded, code, true, nil
}

func groupTemporalPatch(e *examConfig, a GroupAction) (ManagedRoomPatch, string, string) {
	patch := ManagedRoomPatch{}
	if a.Action == operationExtend || a.Action == operationExtendBoth {
		if e.limit == nil && (a.Action == operationExtend || e.end == nil) {
			return patch, operationSkipped, "no_time_limit"
		}
		if e.limit != nil {
			if *a.DeltaMS > maxTimeLimitMS-*e.limit {
				return patch, operationConflict, invalidOperationTime
			}
			next := *e.limit + *a.DeltaMS
			patch.TimeLimitMS = OptionalInt64{&next, true}
		}
		if a.Action == operationExtendBoth && e.end != nil {
			next := e.end.Add(time.Duration(*a.DeltaMS) * time.Millisecond)
			if next.Year() > maxTimestampYear {
				return patch, operationConflict, invalidOperationTime
			}
			patch.EndAt = OptionalTime{&next, true}
		}
	} else {
		patch.BeginAt = a.BeginAt
		patch.EndAt = a.EndAt
	}
	return patch, "", ""
}

func (s *Rooms) advanceOperation(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	var pending int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM operation_items WHERE operation_id=$1 AND status='pending'", id).Scan(&pending); err != nil {
		return fmt.Errorf("count pending operation items: %w", err)
	}
	state := "running"
	var finished any
	if pending == 0 {
		state = "completed"
		finished = s.timestamp(now)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE operations SET state=$2,finished_at=$3 WHERE id=$1", id, state, finished); err != nil {
		return fmt.Errorf("advance operation: %w", err)
	}
	return nil
}

func (s *Rooms) decideOperationRoom(ctx context.Context, tx *sql.Tx, actor Principal, room Room, groupID, operationID string, expected int64, raw string, now time.Time) (OperationItem, bool, error) {
	var currentGroup string
	if err := tx.QueryRowContext(ctx, `SELECT group_id FROM room_extensions WHERE room_id=$1 AND group_id=$2`, room.ID, groupID).Scan(&currentGroup); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return OperationItem{RoomID: room.ID, Status: operationSkipped, Code: new("out_of_scope")}, false, nil
		}
		return OperationItem{}, false, fmt.Errorf("recheck operation room membership: %w", err)
	}
	e, err := readExam(ctx, tx, room.ID)
	if err != nil {
		return OperationItem{}, false, err
	}
	item := OperationItem{RoomID: room.ID, Status: operationSkipped, Code: new("closed"), Version: &e.version}
	if room.Status == access.ClosedStatus {
		return item, false, nil
	}
	if expiredExam(e, now) {
		if err := s.closeExpiredAction(ctx, tx, room, now); err != nil {
			return OperationItem{}, false, err
		}
		after, err := readExam(ctx, tx, room.ID)
		if err != nil {
			return OperationItem{}, false, err
		}
		item.Version = &after.version
		return item, true, nil
	}
	if e.version != expected {
		item.Status = operationConflict
		item.Code = new("version_conflict")
		return item, false, nil
	}
	var action GroupAction
	if err := json.Unmarshal([]byte(raw), &action); err != nil {
		return OperationItem{}, false, fmt.Errorf("decode accepted action: %w", err)
	}
	status, code, changed, err := s.applyActionLocked(ctx, tx, actor, room, &e, action, now)
	if err != nil {
		return OperationItem{}, false, err
	}
	if changed {
		e, err = readExam(ctx, tx, room.ID)
		if err != nil {
			return OperationItem{}, false, err
		}
		if actor.Kind == principalGroupReview && status == operationSucceeded {
			if err := s.auditGroupReviewOperation(ctx, tx, actor, groupID, room.ID, operationID, action, "room.group_review_operation_applied", now); err != nil {
				return OperationItem{}, false, err
			}
		}
	}
	item.Status = status
	item.Code = &code
	item.Version = &e.version
	return item, changed, nil
}

func (s *Rooms) operationRoomForWrite(ctx context.Context, tx *sql.Tx, id string) (Room, bool, error) {
	room, err := s.managedRoomForWrite(ctx, tx, id)
	if errors.Is(err, ErrRoomNotFound) {
		return Room{}, true, nil
	}
	return room, false, err
}
