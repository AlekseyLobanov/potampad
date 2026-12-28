package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

const principalGroupReview = "group_review"

type groupReviewScopeKey struct{}

func groupReviewActor(session GroupReviewSession) Principal {
	if session.ID == "" {
		return Principal{Kind: PrincipalAdmin}
	}
	return Principal{Kind: principalGroupReview, ID: session.ID}
}

func (s *Rooms) authorizeGroupReviewRoom(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, roomID string, now time.Time, write bool) (GroupReviewSession, error) {
	session, err := s.resolveGroupReview(ctx, tx, scope, now, write)
	if err != nil {
		return GroupReviewSession{}, err
	}
	if !validID(roomID) {
		return GroupReviewSession{}, ErrRoomNotFound
	}
	var found string
	err = tx.QueryRowContext(ctx, "SELECT room_id FROM room_extensions WHERE room_id=$1 AND group_id=$2", roomID, session.GroupID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return GroupReviewSession{}, ErrRoomNotFound
	}
	if err != nil {
		return GroupReviewSession{}, fmt.Errorf("check group review membership: %w", err)
	}
	return session, nil
}

func (s *Rooms) groupReviewWriteRoom(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, roomID string) (Room, GroupReviewSession, error) {
	if _, err := s.authorizeGroupReviewRoom(ctx, tx, scope, roomID, s.now().UTC(), false); err != nil {
		return Room{}, GroupReviewSession{}, err
	}
	room, err := s.managedRoomForWrite(ctx, tx, roomID)
	if err != nil {
		return Room{}, GroupReviewSession{}, err
	}
	session, err := s.authorizeGroupReviewRoom(ctx, tx, scope, roomID, s.now().UTC(), true)
	return room, session, err
}

type GroupReviewPatch struct {
	ManagedRoomPatch
	MaxUsers OptionalInt64 `json:"max_users"`
}

func (s *Rooms) PatchGroupReviewRoom(ctx context.Context, scope GroupReviewScope, roomID string, patch GroupReviewPatch) (RoomMetadata, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	room, session, err := s.groupReviewWriteRoom(ctx, tx, scope, roomID)
	if err != nil {
		return RoomMetadata{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	exam, err := readExam(ctx, tx, roomID)
	if err != nil {
		return RoomMetadata{}, err
	}
	if room.Status == access.ClosedStatus || expiredExam(exam, now) {
		return RoomMetadata{}, access.ErrRoomClosed
	}
	actor := groupReviewActor(session)
	result, err := s.applyGroupReviewPatch(ctx, tx, actor, room, exam, patch, now)
	if err != nil {
		return RoomMetadata{}, err
	}
	if err := s.managementAudit(ctx, tx, actor, "room.group_review_updated", roomID, session.LinkID, now); err != nil {
		return RoomMetadata{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomMetadata{}, fmt.Errorf("commit group review room: %w", err)
	}
	s.notifyIf(room.Alias, true)
	return result, nil
}

func (s *Rooms) applyGroupReviewPatch(ctx context.Context, tx *sql.Tx, actor Principal, room Room, exam examConfig, patch GroupReviewPatch, now time.Time) (RoomMetadata, error) {
	roomID := room.ID
	var err error
	var result RoomMetadata
	if patch.MaxUsers.Set {
		state, err := s.closureState(ctx, tx, room)
		if err != nil {
			return RoomMetadata{}, err
		}
		if patch.MaxUsers.Value != nil && (*patch.MaxUsers.Value < 1 || *patch.MaxUsers.Value > int64(state.Policy.MaxParticipants)) {
			return RoomMetadata{}, collaboration.ErrInvalidRequest
		}
	}
	switch {
	case patch.temporal():
		result, err = s.patchTemporalLocked(ctx, tx, actor, room, exam, patch.ManagedRoomPatch, now)
	case patch.Title != nil || patch.Notes != nil:
		result, err = s.patchRoomMetadata(ctx, tx, roomID, patch.MetadataPatch)
	case patch.MaxUsers.Set:
		result, err = readRoomMetadata(ctx, tx, roomID)
		if err == nil {
			if result.Version != patch.ExpectedVersion {
				return RoomMetadata{}, ErrClassroomVersion
			}
			result.Version++
			_, err = tx.ExecContext(ctx, "UPDATE room_extensions SET version=$2 WHERE room_id=$1", roomID, result.Version)
		}
	default:
		return RoomMetadata{}, collaboration.ErrInvalidRequest
	}
	if err != nil {
		return RoomMetadata{}, fmt.Errorf("patch group review room: %w", err)
	}
	if patch.MaxUsers.Set {
		if _, err := tx.ExecContext(ctx, "UPDATE room_extensions SET max_users=$2 WHERE room_id=$1", roomID, patch.MaxUsers.Value); err != nil {
			return RoomMetadata{}, fmt.Errorf("patch group review max users: %w", err)
		}
	}
	return result, nil
}

func (s *Rooms) CloseGroupReviewRoom(ctx context.Context, scope GroupReviewScope, roomID string) (CloseResult, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return CloseResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	room, session, err := s.groupReviewWriteRoom(ctx, tx, scope, roomID)
	if err != nil {
		return CloseResult{}, err
	}
	if !session.CanClose {
		return CloseResult{}, access.ErrReviewerRequired
	}
	if room.Status == access.ClosedStatus {
		return readFinalRoom(ctx, tx, roomID)
	}
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return CloseResult{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	result, err := s.closeLocked(ctx, tx, state, "admin_closed", now)
	if err != nil {
		return CloseResult{}, err
	}
	if err := s.managementAudit(ctx, tx, groupReviewActor(session), "room.group_review_closed", roomID, session.LinkID, now); err != nil {
		return CloseResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CloseResult{}, fmt.Errorf("commit group review closure: %w", err)
	}
	s.notifyIf(room.Alias, true)
	return result, nil
}

func (s *Rooms) GroupReviewAdmissions(ctx context.Context, scope GroupReviewScope, roomID string, page ClassroomPage) ([]Admission, error) {
	return s.ListAdmissions(context.WithValue(ctx, groupReviewScopeKey{}, scope), Principal{Kind: principalGroupReview}, roomID, page)
}

func (s *Rooms) RevokeGroupReviewAdmission(ctx context.Context, scope GroupReviewScope, roomID, participantID string) error {
	// The admission transaction rechecks the credential after locking the room.
	return s.RevokeAdmission(context.WithValue(ctx, groupReviewScopeKey{}, scope), Principal{Kind: principalGroupReview}, roomID, participantID)
}
