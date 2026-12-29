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

var (
	ErrAdmissionFull     = errors.New("lifetime admission limit reached")
	ErrAdmissionNotFound = errors.New("admission not found")
)

type WindowNotStartedError struct{ OpensAt time.Time }

func (e WindowNotStartedError) Error() string { return "room window has not opened" }

type Availability struct {
	ProtocolVersion int        `json:"protocol_version"`
	State           string     `json:"state"`
	ServerNow       time.Time  `json:"server_now"`
	OpensAt         *time.Time `json:"opens_at"`
	Runtime         any        `json:"runtime"`
}

type ExamState struct {
	ProtocolVersion int        `json:"protocol_version"`
	State           string     `json:"state"`
	ServerNow       time.Time  `json:"server_now"`
	OpensAt         *time.Time `json:"opens_at"`
	EndAt           *time.Time `json:"end_at"`
	FirstJoinAt     *time.Time `json:"first_join_at"`
	DeadlineAt      *time.Time `json:"deadline_at"`
	ClosedAt        *time.Time `json:"closed_at"`
	CloseReason     *string    `json:"close_reason"`
	Version         int64      `json:"version"`
	AdmissionLocked *bool      `json:"admission_locked,omitempty"`
	MaxUsers        any        `json:"max_users,omitempty"`
	ActiveSeats     *int       `json:"active_seats,omitempty"`
}

type examConfig struct {
	classroom                           bool
	groupID                             *string
	begin, end, start, deadline, closed *timestampValue
	limit                               *int64
	max                                 *int
	reason                              *string
	version                             int64
	status                              string
	locked                              bool
}

const classroomPredicate = `(e.group_id IS NOT NULL OR e.begin_at IS NOT NULL OR e.end_at IS NOT NULL OR e.time_limit_ms IS NOT NULL OR e.max_users IS NOT NULL OR e.profile_manifest IS NOT NULL OR COALESCE(e.prelude,'')<>'' OR COALESCE(e.postlude,'')<>'')`

func readExam(ctx context.Context, db queryer, id string) (examConfig, error) {
	var e examConfig
	err := db.QueryRowContext(ctx, `SELECT `+classroomPredicate+`,e.group_id,e.begin_at,e.end_at,r.interview_started_at,e.deadline_at,r.closed_at,e.time_limit_ms,e.max_users,e.close_reason,COALESCE(e.version,0),r.status,r.admission_locked FROM rooms r LEFT JOIN room_extensions e ON e.room_id=r.id WHERE r.id=$1`, id).Scan(&e.classroom, &e.groupID, &e.begin, &e.end, &e.start, &e.deadline, &e.closed, &e.limit, &e.max, &e.reason, &e.version, &e.status, &e.locked)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrRoomNotFound
	}
	if err != nil {
		return e, fmt.Errorf("read exam configuration: %w", err)
	}
	return e, nil
}

func examTime(t *timestampValue) *time.Time {
	if t == nil {
		return nil
	}
	return &t.Time
}

func (e examConfig) state(now time.Time) string {
	switch {
	case e.status == access.ClosedStatus || (e.deadline != nil && !now.Before(e.deadline.Time)):
		return ManagedClosed
	case e.start != nil:
		return "running"
	case e.begin != nil && now.Before(e.begin.Time):
		return "scheduled"
	default:
		return "waiting"
	}
}

func (s *Rooms) Availability(ctx context.Context, alias string) (Availability, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return Availability{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM rooms WHERE alias=$1", alias).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Availability{}, ErrRoomNotFound
		}
		return Availability{}, fmt.Errorf("find available room: %w", err)
	}
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return Availability{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return Availability{}, err
	}
	version := collaboration.LegacyProtocol
	if e.classroom {
		version = collaboration.ClassroomProtocol
	} else {
		var required bool
		err := tx.QueryRowContext(ctx, "SELECT requires_v2 FROM room_execution WHERE room_id=$1", id).Scan(&required)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Availability{}, fmt.Errorf("read available protocol: %w", err)
		}
		if required {
			version = collaboration.ExecutionProtocol
		}
	}
	// Public availability describes whether a new admission can enter. The
	// actual exam state remains running for already admitted participants.
	state := e.state(now)
	if state != ManagedClosed && e.begin != nil && now.Before(e.begin.Time) {
		state = ManagedScheduled
	}
	result := Availability{ProtocolVersion: version, State: state, ServerNow: now, OpensAt: examTime(e.begin)}
	if result.State != ManagedClosed {
		result.Runtime, err = s.publicPreload(ctx, tx, id)
		if err != nil {
			return Availability{}, err
		}
	}
	return result, nil
}

func (s *Rooms) checkExamGroup(ctx context.Context, db queryer, e examConfig, now time.Time) error {
	if e.groupID == nil {
		return nil
	}
	var expires, deleting *timestampValue
	if err := db.QueryRowContext(ctx, "SELECT expires_at,deleting_at FROM room_groups WHERE id=$1", *e.groupID).Scan(&expires, &deleting); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRoomNotFound
		}
		return fmt.Errorf("read admission group: %w", err)
	}
	if deleting != nil || (expires != nil && !now.Before(expires.Time)) {
		return ErrRoomNotFound
	}
	return nil
}

func (s *Rooms) checkExamAccess(ctx context.Context, db queryer, state RoomAccess, now time.Time) error {
	e, err := readExam(ctx, db, state.Room.ID)
	if err != nil {
		return err
	}
	if err := s.checkExamGroup(ctx, db, e, now); err != nil {
		return err
	}
	if !e.classroom || state.Session.Role != access.Participant {
		return nil
	}
	var admitted int
	err = db.QueryRowContext(ctx, "SELECT 1 FROM room_admissions WHERE room_id=$1 AND participant_id=$2 AND revoked_at IS NULL", state.Room.ID, state.Session.ParticipantID).Scan(&admitted)
	if errors.Is(err, sql.ErrNoRows) {
		return access.ErrSessionRequired
	}
	if err != nil {
		return fmt.Errorf("check current admission: %w", err)
	}
	if e.state(now) == ManagedClosed {
		return access.ErrRoomClosed
	}
	return nil
}

func (e examConfig) participantWindow(now time.Time) error {
	if e.state(now) == ManagedClosed {
		return access.ErrRoomClosed
	}
	if e.begin != nil && now.Before(e.begin.Time) {
		return WindowNotStartedError{e.begin.Time}
	}
	return nil
}

func (s *Rooms) ExamState(ctx context.Context, actor collaboration.Actor) (ExamState, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return ExamState{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return ExamState{}, err
	}
	e, err := readExam(ctx, tx, state.Room.ID)
	if err != nil {
		return ExamState{}, err
	}
	return s.projectExamState(ctx, tx, state, e)
}

func (s *Rooms) projectExamState(ctx context.Context, db queryer, state RoomAccess, e examConfig) (ExamState, error) {
	now := s.now().UTC().Truncate(time.Microsecond)
	result := ExamState{ProtocolVersion: collaboration.ClassroomProtocol, State: e.state(now), ServerNow: now, OpensAt: examTime(e.begin), EndAt: examTime(e.end), FirstJoinAt: examTime(e.start), DeadlineAt: examTime(e.deadline), ClosedAt: examTime(e.closed), CloseReason: e.reason, Version: e.version}
	if state.Session.Rights.CanReview {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND revoked_at IS NULL", state.Room.ID).Scan(&count); err != nil {
			return ExamState{}, fmt.Errorf("count active seats: %w", err)
		}
		result.AdmissionLocked = &e.locked
		result.MaxUsers = e.max
		result.ActiveSeats = &count
	}
	return result, nil
}

// lockExamGroup precedes every room write lock. Group membership is immutable.
// Independent rooms may share the PostgreSQL group lock; whole-group changes
// take FOR UPDATE explicitly and cannot pass this fence. Freezing group files
// updates a non-key column and remains compatible with KEY SHARE.
func (s *Rooms) lockExamGroup(ctx context.Context, tx *sql.Tx, id string) error {
	var groupID *string
	err := tx.QueryRowContext(ctx, "SELECT group_id FROM room_extensions WHERE room_id=$1", id).Scan(&groupID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find room lock group: %w", err)
	}
	if groupID == nil {
		return nil
	}
	query := "SELECT id FROM room_groups WHERE id=$1"
	if s.driver != sqliteDriver {
		query = "SELECT id FROM room_groups WHERE id=$1 FOR KEY SHARE"
	}
	var found string
	if err := tx.QueryRowContext(ctx, query, *groupID).Scan(&found); err != nil {
		return fmt.Errorf("lock admission group: %w", err)
	}
	return nil
}
