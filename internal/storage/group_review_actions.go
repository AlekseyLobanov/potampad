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

func validReviewAction(a GroupAction) bool {
	if a.ReviewSessionID != "" || (a.RoomID != "" && !validID(a.RoomID)) {
		return false
	}
	switch a.Action {
	case deadlineName:
		return a.DeadlineAt != nil && a.DeltaMS == nil && a.Enabled == nil && !a.BeginAt.Set && !a.EndAt.Set
	case "execution", operationAdmission:
		return a.Enabled != nil && a.DeltaMS == nil && a.DeadlineAt == nil && !a.BeginAt.Set && !a.EndAt.Set
	default:
		a.RoomID = ""
		return validGroupAction(a)
	}
}

// StartGroupReviewAction accepts a grant from the current credential. The grant
// belongs to the link and is rechecked by the worker before every item.
func (s *Rooms) StartGroupReviewAction(ctx context.Context, scope GroupReviewScope, key string, in GroupAction) (Operation, error) {
	in.RoomID = strings.ToLower(in.RoomID)
	in.BeginAt.Value = canonicalClassroomTime(in.BeginAt.Value)
	in.EndAt.Value = canonicalClassroomTime(in.EndAt.Value)
	in.DeadlineAt = canonicalClassroomTime(in.DeadlineAt)
	if !validReviewAction(in) {
		return Operation{}, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Operation{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	session, err := s.resolveGroupReview(ctx, tx, scope, now, false)
	if err != nil {
		return Operation{}, err
	}
	if in.Action == operationClose && !session.CanClose {
		return Operation{}, access.ErrReviewerRequired
	}
	actor := groupReviewActor(session)
	path := "/api/v1/admin/groups/" + session.GroupID + "/review-actions"
	if session.LinkID != "" {
		actor.ID = session.LinkID
		path = "/api/v1/group-review/" + session.LinkID + "/actions"
	}
	var replay struct {
		ID string `json:"operation_id"`
	}
	id, found, err := s.claimManagementRequest(ctx, tx, actor, "POST", path, key, in, &replay, now)
	if err != nil {
		return Operation{}, err
	}
	if err := s.lockManagedGroup(ctx, tx, session.GroupID, now); err != nil {
		return Operation{}, err
	}
	now = s.now().UTC().Truncate(time.Microsecond)
	if err := s.recheckGroupReviewAction(ctx, tx, scope, session.GroupID, in.Action, now); err != nil {
		return Operation{}, err
	}
	if found {
		return Operation{ID: replay.ID}, nil
	}
	if in.DeadlineAt != nil && (!in.DeadlineAt.After(now) || in.DeadlineAt.Year() > maxTimestampYear) {
		return Operation{}, collaboration.ErrInvalidRequest
	}
	if in.RoomID != "" {
		if _, err := s.authorizeGroupReviewRoom(ctx, tx, scope, in.RoomID, now, true); err != nil {
			return Operation{}, err
		}
	}
	in.ReviewSessionID = session.ID
	if err := s.persistReviewAction(ctx, tx, id, actor, session.GroupID, in, now); err != nil {
		return Operation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Operation{}, fmt.Errorf("accept group review action: %w", err)
	}
	return Operation{ID: id}, nil
}

func (s *Rooms) recheckGroupReviewAction(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, groupID, action string, now time.Time) error {
	checked, err := s.resolveGroupReview(ctx, tx, scope, now, true)
	if err != nil {
		return err
	}
	if scope.Credential != nil && !checked.ExpiresAt.After(s.now().UTC()) {
		return access.ErrSessionRequired
	}
	if checked.GroupID != groupID || (action == operationClose && !checked.CanClose) {
		return access.ErrReviewerRequired
	}
	return nil
}

func (s *Rooms) persistReviewAction(ctx context.Context, tx *sql.Tx, id string, actor Principal, groupID string, in GroupAction, now time.Time) error {
	if err := s.persistGroupAction(ctx, tx, id, actor, groupID, in, now); err != nil {
		return err
	}
	return s.auditGroupReviewOperation(ctx, tx, actor, groupID, "", id, in, "group_review_operation.accepted", now)
}

// The accepted action retains the initiating session even if that browser logs
// out or a second session retries its receipt. Old grants explicitly have no
// session attribution, but still identify their link.
func (s *Rooms) auditGroupReviewOperation(ctx context.Context, tx *sql.Tx, actor Principal, groupID, roomID, operationID string, in GroupAction, event string, now time.Time) error {
	var sessionID, linkID *string
	if in.ReviewSessionID != "" {
		sessionID = &in.ReviewSessionID
	}
	if actor.Kind == principalGroupReview {
		linkID = &actor.ID
	}
	var room any
	if roomID != "" {
		room = roomID
	}
	data, _ := json.Marshal(struct {
		OperationID string  `json:"operation_id"`
		LinkID      *string `json:"link_id"`
		SessionID   *string `json:"session_id"`
		Action      string  `json:"action"`
	}{operationID, linkID, sessionID, in.Action})
	if _, err := tx.ExecContext(ctx, `INSERT INTO management_audit(id,group_id,room_id,actor_kind,actor_id,action,at,after_state) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, newUUID(now), groupID, room, actor.Kind, sessionID, event, s.timestamp(now), string(data)); err != nil {
		return fmt.Errorf("audit group review operation: %w", err)
	}
	return nil
}

func (s *Rooms) persistGroupAction(ctx context.Context, tx *sql.Tx, id string, actor Principal, groupID string, in GroupAction, now time.Time) error {
	action, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode group action: %w", err)
	}
	response, _ := json.Marshal(struct {
		ID string `json:"operation_id"`
	}{id})
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET kind='group_action',actor_kind=$2,actor_id=$3,action_json=$4,result=$5,group_id=$6 WHERE id=$1`, id, actor.Kind, actor.ID, string(action), string(response), groupID); err != nil {
		return fmt.Errorf("persist group action: %w", err)
	}
	query := `INSERT INTO operation_items(operation_id,room_id,status,snapshot_version) SELECT $1,room_id,'pending',version FROM room_extensions WHERE group_id=$2`
	args := []any{id, groupID}
	if in.RoomID != "" {
		query += ` AND room_id=$3`
		args = append(args, in.RoomID)
	}
	if _, err := tx.ExecContext(ctx, query+` ORDER BY room_id`, args...); err != nil {
		return fmt.Errorf("snapshot group action: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET state='completed',finished_at=$2 WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM operation_items WHERE operation_id=$1)`, id, s.timestamp(now)); err != nil {
		return fmt.Errorf("complete empty group action: %w", err)
	}
	return nil
}

func (w *Operations) authorizeGroupAction(ctx context.Context, tx *sql.Tx, actor Principal, groupID, raw string, now time.Time) error {
	if actor.Kind != principalGroupReview {
		return w.authorize(ctx, tx, actor, now)
	}
	var action GroupAction
	if err := json.Unmarshal([]byte(raw), &action); err != nil {
		return fmt.Errorf("decode group review grant: %w", err)
	}
	query := `SELECT can_close,expires_at FROM group_review_links WHERE id=$1 AND group_id=$2 AND revoked_at IS NULL AND expires_at>$3`
	if w.store.driver != sqliteDriver {
		query += " FOR SHARE"
	}
	var canClose bool
	var expiry timestampValue
	if err := tx.QueryRowContext(ctx, query, actor.ID, groupID, w.store.timestamp(now)).Scan(&canClose, &expiry); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.ErrAPIRequired
		}
		return fmt.Errorf("recheck group review grant: %w", err)
	}
	if !expiry.After(w.store.now().UTC()) || (action.Action == operationClose && !canClose) {
		return access.ErrAPIRequired
	}
	return nil
}

func mergeGroupActionTemporal(e *examConfig, patch ManagedRoomPatch, a GroupAction, now time.Time) error {
	if a.Action != deadlineName {
		return mergeTemporal(e, patch, now)
	}
	if a.DeadlineAt == nil || !a.DeadlineAt.After(now) || a.DeadlineAt.Year() > maxTimestampYear {
		return collaboration.ErrInvalidRequest
	}
	// The schema requires paired window boundaries. Keep the existing begin;
	// for a formerly unbounded room use its actual start or the current time.
	if e.begin == nil || (e.start == nil && !e.begin.Before(*a.DeadlineAt)) {
		e.begin = e.start
		if e.begin == nil {
			e.begin = &timestampValue{now}
		}
	}
	e.end = examTimestamp(a.DeadlineAt)
	e.deadline = e.end
	e.limit = nil
	if !validTemporal(*e) {
		return collaboration.ErrInvalidRequest
	}
	return nil
}

func (s *Rooms) applyReviewToggle(ctx context.Context, tx *sql.Tx, actor Principal, room Room, e *examConfig, action GroupAction, now time.Time) (string, string, bool, error) {
	if action.Enabled == nil {
		return operationConflict, "invalid_action", false, nil
	}
	enabled := *action.Enabled
	if action.Action == operationAdmission {
		if e.locked == !enabled {
			return operationSucceeded, "unchanged", false, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms SET admission_locked=$2 WHERE id=$1`, room.ID, !enabled); err != nil {
			return "", "", false, fmt.Errorf("apply admission action: %w", err)
		}
	} else {
		state, err := s.closureState(ctx, tx, room)
		if err != nil {
			return "", "", false, err
		}
		if state.Policy.CodeExecution == nil || len(state.Policy.CodeExecution.AllowedLanguages) == 0 || (actor.Kind == principalGroupReview && !state.Policy.CodeExecution.ReviewerCanToggle) {
			return operationSkipped, "execution_unavailable", false, nil
		}
		current, err := executionEnabled(ctx, tx, room.ID)
		if err != nil {
			return "", "", false, err
		}
		if current == enabled {
			return operationSucceeded, "unchanged", false, nil
		}
		if _, err := s.changeExecutionEnabled(ctx, tx, state, enabled, now); err != nil {
			return "", "", false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE room_extensions SET version=version+1 WHERE room_id=$1`, room.ID); err != nil {
		return "", "", false, fmt.Errorf("version room action: %w", err)
	}
	if err := s.managementAudit(ctx, tx, actor, "room.group_review_"+action.Action+fmt.Sprintf("_%t", enabled), room.ID, "", now); err != nil {
		return "", "", false, err
	}
	return operationSucceeded, operationApplied, true, nil
}
