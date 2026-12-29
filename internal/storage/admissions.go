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

const PrincipalReviewer = "reviewer"

type reviewerCredentialKey struct{}

func WithReviewerCredential(ctx context.Context, digest access.Digest) context.Context {
	return context.WithValue(ctx, reviewerCredentialKey{}, digest)
}

type Admission struct {
	ParticipantID string     `json:"participant_id"`
	DisplayName   string     `json:"display_name"`
	AdmittedAt    time.Time  `json:"admitted_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
}

func (s *Rooms) joinExam(ctx context.Context, tx *sql.Tx, room Room, in JoinInput, role access.Role, e examConfig, now time.Time) error {
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return err
	}
	if !e.classroom {
		return nil
	}
	if in.ProtocolVersion != collaboration.ClassroomProtocol {
		return collaboration.ErrUpgradeRequired
	}
	if role == access.Reviewer {
		return nil
	}
	if in.Previous != nil {
		// A currently admitted session can resume even if new admissions have
		// been rescheduled. Expired or revoked sessions still need fresh entry.
		_, err := s.accountAt(ctx, tx, room.Alias, *in.Previous, now)
		if err == nil {
			return nil
		}
		if err != nil && !errors.Is(err, access.ErrSessionRequired) {
			return err
		}
	}
	return e.participantWindow(now)
}

func (s *Rooms) reserveSeat(ctx context.Context, tx *sql.Tx, room Room, e examConfig) error {
	if !e.classroom {
		return nil
	}
	limit := e.max
	if limit == nil {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND revoked_at IS NULL", room.ID).Scan(&count); err != nil {
		return fmt.Errorf("count lifetime seats: %w", err)
	}
	if count >= *limit {
		return ErrAdmissionFull
	}
	return nil
}

func (s *Rooms) finishExamJoin(ctx context.Context, tx *sql.Tx, room Room, session access.Session, issued, renewed bool, e examConfig, now time.Time) error {
	if !e.classroom {
		return nil
	}
	if renewed && session.Role == access.Reviewer {
		if _, err := tx.ExecContext(ctx, "UPDATE room_admissions SET revoked_at=$3 WHERE room_id=$1 AND participant_id=$2 AND revoked_at IS NULL", room.ID, session.ParticipantID, s.timestamp(now)); err != nil {
			return fmt.Errorf("release upgraded seat: %w", err)
		}
	}
	if !issued || session.Role != access.Participant {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO room_admissions(room_id,participant_id,admitted_at) VALUES($1,$2,$3)", room.ID, session.ParticipantID, s.timestamp(now)); err != nil {
		return fmt.Errorf("admit participant: %w", err)
	}
	start := e.start
	if start == nil {
		start = &timestampValue{now}
	}
	deadline := e.end
	if e.limit != nil {
		candidate := start.Add(time.Duration(*e.limit) * time.Millisecond)
		if deadline == nil || candidate.Before(deadline.Time) {
			deadline = &timestampValue{candidate}
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, s.optionalTimestamp(examTime(deadline))); err != nil {
		return fmt.Errorf("save exam deadline: %w", err)
	}
	if e.groupID != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET files_frozen_at=COALESCE(files_frozen_at,$2) WHERE id=$1", *e.groupID, s.timestamp(now)); err != nil {
			return fmt.Errorf("freeze group files: %w", err)
		}
	}
	return nil
}

func (s *Rooms) admissionActor(ctx context.Context, tx *sql.Tx, actor Principal, roomID string, write bool, now time.Time) error {
	if actor.Kind == principalGroupReview {
		scope, ok := ctx.Value(groupReviewScopeKey{}).(GroupReviewScope)
		if !ok {
			return access.ErrSessionRequired
		}
		_, err := s.authorizeGroupReviewRoom(ctx, tx, scope, roomID, now, write)
		return err
	}
	if actor.Kind != PrincipalReviewer {
		return s.authorizeManagementMode(ctx, tx, actor, now, write)
	}
	digest, ok := ctx.Value(reviewerCredentialKey{}).(access.Digest)
	if !ok || !validID(actor.ID) {
		return access.ErrSessionRequired
	}
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT alias FROM rooms WHERE id=$1", roomID).Scan(&alias); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRoomNotFound
		}
		return fmt.Errorf("read reviewer admission room: %w", err)
	}
	account, err := s.account(ctx, tx, alias, digest)
	if err != nil {
		return err
	}
	if account.Session.ID != actor.ID {
		return access.ErrSessionRequired
	}
	if !account.Session.Rights.CanReview || (write && account.Session.Role != access.Reviewer) {
		return access.ErrReviewerRequired
	}
	return nil
}

func (s *Rooms) RevokeAdmission(ctx context.Context, actor Principal, roomID, participantID string) error {
	roomID, participantID = strings.ToLower(roomID), strings.ToLower(participantID)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if !validID(roomID) {
		return ErrRoomNotFound
	}
	if err := s.lockExamGroup(ctx, tx, roomID); err != nil {
		return err
	}
	if err := s.lockRoom(ctx, tx, roomID); err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.admissionActor(ctx, tx, actor, roomID, true, now); err != nil {
		return err
	}
	groupReview := actor.Kind == principalGroupReview
	var reviewSession GroupReviewSession
	if groupReview {
		scope, _ := ctx.Value(groupReviewScopeKey{}).(GroupReviewScope)
		reviewSession, err = s.authorizeGroupReviewRoom(ctx, tx, scope, roomID, now, true)
		if err != nil {
			return err
		}
		actor = groupReviewActor(reviewSession)
	}
	if !validID(participantID) {
		return ErrAdmissionNotFound
	}
	var revoked *timestampValue
	if err := tx.QueryRowContext(ctx, "SELECT a.revoked_at FROM room_admissions a JOIN participants p ON p.room_id=a.room_id AND p.id=a.participant_id WHERE a.room_id=$1 AND a.participant_id=$2 AND p.role='participant'", roomID, participantID).Scan(&revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAdmissionNotFound
		}
		return fmt.Errorf("find revoked admission: %w", err)
	}
	alias, changed, err := s.reconcileAllowedRoom(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if revoked != nil {
		return s.reconciledError(tx, alias, changed, nil)
	}
	if groupReview {
		if err := checkGroupReviewAdmissionOpen(ctx, tx, roomID); err != nil {
			return s.reconciledError(tx, alias, changed, err)
		}
		if err := s.managementAudit(ctx, tx, actor, "room.group_review_admission", roomID, reviewSession.LinkID, now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE room_admissions SET revoked_at=$3 WHERE room_id=$1 AND participant_id=$2", roomID, participantID, s.timestamp(now)); err != nil {
		return fmt.Errorf("revoke admission: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET revoked_at=$3 WHERE room_id=$1 AND participant_id=$2 AND revoked_at IS NULL", roomID, participantID, s.timestamp(now)); err != nil {
		return fmt.Errorf("revoke admitted sessions: %w", err)
	}
	if err := s.admissionAudit(ctx, tx, actor, roomID, participantID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit admission reset: %w", err)
	}
	s.notifyIf(alias, changed)
	return nil
}

func checkGroupReviewAdmissionOpen(ctx context.Context, tx *sql.Tx, roomID string) error {
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM rooms WHERE id=$1", roomID).Scan(&status); err != nil {
		return fmt.Errorf("read group review admission room: %w", err)
	}
	if status == access.ClosedStatus {
		return access.ErrRoomClosed
	}
	return nil
}

func (s *Rooms) ListAdmissions(ctx context.Context, actor Principal, roomID string, page ClassroomPage) ([]Admission, error) {
	roomID = strings.ToLower(roomID)
	tx, err := s.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if !validID(roomID) {
		return nil, ErrRoomNotFound
	}
	if err := s.admissionActor(ctx, tx, actor, roomID, false, time.Now().UTC()); err != nil {
		return nil, err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM rooms WHERE id=$1", roomID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRoomNotFound
		}
		return nil, fmt.Errorf("find admission list room: %w", err)
	}
	at, id, err := s.classroomCursor(page)
	if err != nil {
		return nil, err
	}
	const selectAdmissions = `SELECT a.participant_id,p.display_name,a.admitted_at,a.revoked_at FROM room_admissions a JOIN participants p ON p.room_id=a.room_id AND p.id=a.participant_id WHERE a.room_id=$1`
	query := selectAdmissions + " ORDER BY a.admitted_at,a.participant_id LIMIT $2"
	args := []any{roomID, page.Limit}
	if page.Cursor != "" {
		query = selectAdmissions + " AND (a.admitted_at>$2 OR (a.admitted_at=$2 AND a.participant_id>$3)) ORDER BY a.admitted_at,a.participant_id LIMIT $4"
		args = []any{roomID, at, id, page.Limit}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list lifetime admissions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make([]Admission, 0)
	for rows.Next() {
		var item Admission
		var at timestampValue
		var revoked *timestampValue
		if err := rows.Scan(&item.ParticipantID, &item.DisplayName, &at, &revoked); err != nil {
			return nil, fmt.Errorf("read admission list item: %w", err)
		}
		item.AdmittedAt = at.Time
		item.RevokedAt = examTime(revoked)
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate admissions: %w", err)
	}
	return result, nil
}

func (s *Rooms) admissionAudit(ctx context.Context, tx *sql.Tx, actor Principal, roomID, participantID string, now time.Time) error {
	type state struct {
		ParticipantID string     `json:"participant_id"`
		RevokedAt     *time.Time `json:"revoked_at"`
	}
	before, err := json.Marshal(state{ParticipantID: participantID})
	if err != nil {
		return fmt.Errorf("encode admission before audit: %w", err)
	}
	after, err := json.Marshal(state{ParticipantID: participantID, RevokedAt: &now})
	if err != nil {
		return fmt.Errorf("encode admission after audit: %w", err)
	}
	var actorID any
	if actor.ID != "" {
		actorID = actor.ID
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO management_audit(id,room_id,actor_kind,actor_id,action,at,before_state,after_state) VALUES($1,$2,$3,$4,'room.admission_revoked',$5,$6,$7)", newUUID(now), roomID, actor.Kind, actorID, s.timestamp(now), string(before), string(after)); err != nil {
		return fmt.Errorf("audit admission reset: %w", err)
	}
	return nil
}
