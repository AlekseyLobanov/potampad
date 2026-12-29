package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

// GroupReviewScope identifies an admin-authorized group or a group-link credential.
// A credential always determines its own group independently of the caller.
type GroupReviewScope struct {
	GroupID    string
	Credential *GroupReviewCredential
}

func (s *Rooms) resolveGroupReview(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, now time.Time, write bool) (GroupReviewSession, error) {
	if scope.Credential != nil {
		return s.groupReviewSession(ctx, tx, *scope.Credential, now, write)
	}
	group, err := s.readRoomGroup(ctx, tx, scope.GroupID, now)
	if err != nil {
		return GroupReviewSession{}, err
	}
	return GroupReviewSession{GroupID: group.ID, CanClose: true}, nil
}

func (s *Rooms) groupReviewRoomState(ctx context.Context, tx *sql.Tx, scope GroupReviewScope, roomID string) (RoomAccess, error) {
	session, err := s.resolveGroupReview(ctx, tx, scope, s.now().UTC(), false)
	if err != nil {
		return RoomAccess{}, err
	}
	if !validID(roomID) {
		return RoomAccess{}, ErrRoomNotFound
	}
	var state RoomAccess
	var created timestampValue
	var started, closed *timestampValue
	var policy []byte
	err = tx.QueryRowContext(ctx, `SELECT r.id,r.alias,r.status,r.created_at,r.admission_locked,r.interview_started_at,r.closed_at,r.review_seq,d.content,d.language,d.revision,d.event_seq,p.policy_json FROM rooms r JOIN room_extensions e ON e.room_id=r.id JOIN document_heads d ON d.room_id=r.id JOIN room_settings p ON p.room_id=r.id WHERE r.id=$1 AND e.group_id=$2`, roomID, session.GroupID).Scan(&state.Room.ID, &state.Room.Alias, &state.Room.Status, &created, &state.Room.AdmissionLocked, &started, &closed, &state.ReviewSeq, &state.Document.Text, &state.Document.Language, &state.Document.Revision, &state.Document.EventSeq, &policy)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomAccess{}, ErrRoomNotFound
	}
	if err != nil {
		return RoomAccess{}, fmt.Errorf("read group review room: %w", err)
	}
	if err := json.Unmarshal(policy, &state.Policy); err != nil {
		return RoomAccess{}, fmt.Errorf("decode group review policy: %w", err)
	}
	state.Room.CreatedAt = created.Time
	state.InterviewStartedAt, state.ClosedAt = classroomTime(started), classroomTime(closed)
	state.Room.Revision, state.Room.EventSeq = state.Document.Revision, state.Document.EventSeq
	state.Session.Rights = access.Rights{CanReview: true, CanClose: session.CanClose && state.Room.Status == access.OpenStatus}
	return state, nil
}

func (s *Rooms) GroupReviewHistory(ctx context.Context, scope GroupReviewScope, roomID string, q history.Query) (any, error) {
	return s.readHistoryWithCut(ctx, q, func(tx *sql.Tx) (historyCut, error) {
		state, err := s.groupReviewRoomState(ctx, tx, scope, roomID)
		if err != nil {
			return historyCut{}, err
		}
		return resolveHistoryCut(ctx, tx, state, q.Through)
	})
}

type GroupReviewRoomDetail struct {
	Room      ManagedRoom     `json:"room"`
	Document  Document        `json:"document"`
	ReviewSeq int64           `json:"through_review_seq"`
	CanClose  bool            `json:"can_close"`
	Metrics   *GroupReviewRow `json:"metrics,omitempty"`
	AsOf      time.Time       `json:"as_of"`
	ServerNow time.Time       `json:"server_now"`
}

func (s *Rooms) GetGroupReviewRoom(ctx context.Context, scope GroupReviewScope, roomID string) (GroupReviewRoomDetail, error) {
	return s.GetGroupReviewRoomWindow(ctx, scope, roomID, "")
}

func (s *Rooms) GetGroupReviewRoomWindow(ctx context.Context, scope GroupReviewScope, roomID, window string) (GroupReviewRoomDetail, error) {
	length, err := reviewWindowLength(window)
	if err != nil {
		return GroupReviewRoomDetail{}, err
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return GroupReviewRoomDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.groupReviewRoomState(ctx, tx, scope, roomID)
	if err != nil {
		return GroupReviewRoomDetail{}, err
	}
	now := s.now().UTC()
	room, err := scanManagedRoom(tx.QueryRowContext(ctx, managedRoomColumns+" WHERE "+managedRoomVisible+" AND r.id=$2", s.timestamp(now), roomID), now)
	if err != nil {
		return GroupReviewRoomDetail{}, err
	}
	detail := GroupReviewRoomDetail{Room: room, Document: state.Document, ReviewSeq: state.ReviewSeq, CanClose: state.Session.Rights.CanClose, AsOf: now, ServerNow: s.now().UTC()}
	if window == "" {
		return detail, nil
	}
	overview := GroupReviewOverview{AsOf: now, Group: RoomGroup{ID: *room.GroupID}, roomID: roomID}
	if err := s.readGroupReviewRows(ctx, tx, &overview, length); err != nil {
		return GroupReviewRoomDetail{}, err
	}
	if len(overview.Rows) != 1 {
		return GroupReviewRoomDetail{}, ErrRoomNotFound
	}
	if err := s.readGroupReviewFacts(ctx, tx, &overview); err != nil {
		return GroupReviewRoomDetail{}, err
	}
	updateGroupReviewTotals(&overview, now)
	detail.Metrics = &overview.Rows[0]
	detail.ServerNow = s.now().UTC()
	return detail, nil
}

// GroupReviewRevisionAtTime resolves the last accepted revision at a context
// event's server timestamp, without relying on downsampled timeline points.
func (s *Rooms) GroupReviewRevisionAtTime(ctx context.Context, scope GroupReviewScope, roomID string, through *int64, at time.Time) (Document, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return Document{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.groupReviewRoomState(ctx, tx, scope, roomID)
	if err != nil {
		return Document{}, err
	}
	cut, err := resolveHistoryCut(ctx, tx, state, through)
	if err != nil {
		return Document{}, err
	}
	var event int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),1) FROM room_events WHERE room_id=$1 AND seq<=$2 AND recorded_at<=$3`, roomID, cut.event, s.timestamp(at.UTC())).Scan(&event); err != nil {
		return Document{}, fmt.Errorf("resolve group review event time: %w", err)
	}
	revision, err := revisionAt(ctx, tx, roomID, event)
	if err != nil {
		return Document{}, err
	}
	return reviewRevision(ctx, tx, cut, revision, &event)
}
