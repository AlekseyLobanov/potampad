package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type timestampValue struct{ time.Time }

func (t *timestampValue) Scan(value any) error {
	switch value := value.(type) {
	case time.Time:
		t.Time = value.UTC()
	case string:
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return fmt.Errorf("parse stored timestamp: %w", err)
		}
		t.Time = stamp.UTC()
	default:
		return fmt.Errorf("invalid stored timestamp type: %w", errDatabase)
	}
	return nil
}

type Document = collaboration.Document

type RoomAccess struct {
	Exam               *ExamState
	InterviewStartedAt *time.Time
	ClosedAt           *time.Time
	ReviewSeq          int64
	Execution          ExecutionState
	Room               Room
	Session            access.Session
	Document           Document
	Policy             settings.Policy
}

type JoinInput struct {
	ProtocolVersion    int
	issuedAt           time.Time
	Alias, DisplayName string
	Previous, Reviewer *access.Digest
	Token              access.Digest
}

type Joined struct {
	Room    Room
	Session access.Session
	Issued  bool
	Renewed bool
}

func (s *Rooms) Overrides(ctx context.Context) (settings.Overrides, error) {
	return s.loadOverrides(ctx, s.db, false)
}

func (s *Rooms) loadOverrides(ctx context.Context, db queryer, lock bool) (settings.Overrides, error) {
	query := "SELECT overrides FROM admin_settings WHERE id=1"
	if lock && s.driver != sqliteDriver {
		query += " FOR SHARE"
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, query).Scan(&raw); err != nil {
		return nil, fmt.Errorf("load administrative defaults: %w", err)
	}
	var overrides settings.Overrides
	if err := json.Unmarshal(raw, &overrides); err != nil {
		return nil, fmt.Errorf("decode administrative defaults: %w", err)
	}
	return overrides, nil
}

func (s *Rooms) roomForWrite(ctx context.Context, tx *sql.Tx, alias string) (Room, error) {
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM rooms WHERE alias=$1", alias).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Room{}, ErrRoomNotFound
		}
		return Room{}, fmt.Errorf("find room before lock: %w", err)
	}
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return Room{}, err
	}
	const selectRoom = "SELECT id,alias,status,created_at,admission_locked FROM rooms WHERE alias=$1"
	query := selectRoom + " FOR UPDATE"
	if s.driver == sqliteDriver {
		query = selectRoom
	}
	var room Room
	var created timestampValue
	if err := tx.QueryRowContext(ctx, query, alias).Scan(&room.ID, &room.Alias, &room.Status, &created, &room.AdmissionLocked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Room{}, ErrRoomNotFound
		}
		return Room{}, fmt.Errorf("lock room by alias: %w", err)
	}
	room.CreatedAt = created.Time
	return room, nil
}

func (s *Rooms) Account(ctx context.Context, alias string, token access.Digest) (RoomAccess, error) {
	return s.account(ctx, s.db, alias, token)
}

func (s *Rooms) account(ctx context.Context, db queryer, alias string, token access.Digest) (RoomAccess, error) {
	result, err := s.sessionAccount(ctx, db, alias, token)
	if err != nil {
		return RoomAccess{}, err
	}
	if err := s.checkExamAccess(ctx, db, result, s.now().UTC()); err != nil {
		return RoomAccess{}, err
	}
	return result, nil
}

func (s *Rooms) accountAt(ctx context.Context, db queryer, alias string, token access.Digest, now time.Time) (RoomAccess, error) {
	result, err := s.sessionAccount(ctx, db, alias, token)
	if err != nil {
		return RoomAccess{}, err
	}
	if err := s.checkExamAccess(ctx, db, result, now); err != nil {
		return RoomAccess{}, err
	}
	return result, nil
}

// sessionAccount checks the current credential independently of participant exam access.
// A verified reviewer grant can promote its holder after the participant deadline.
func (s *Rooms) sessionAccount(ctx context.Context, db queryer, alias string, token access.Digest) (RoomAccess, error) {
	var result RoomAccess
	var created, expiry timestampValue
	var interviewStarted, closed *timestampValue
	var policy []byte
	const query = `
SELECT r.id,r.alias,r.status,r.created_at,r.admission_locked,r.interview_started_at,r.closed_at,r.review_seq,s.id,p.id,p.display_name,CASE WHEN s.delegated THEN 'delegated_reviewer' ELSE p.role END,s.expires_at,d.content,
       d.language,d.revision,d.event_seq,policy.policy_json
FROM rooms r JOIN sessions s ON s.room_id=r.id
JOIN participants p ON p.room_id=r.id AND p.id=s.participant_id
JOIN document_heads d ON d.room_id=r.id
JOIN room_settings policy ON policy.room_id=r.id
WHERE r.alias=$1 AND s.token_hash=$2 AND s.revoked_at IS NULL AND s.expires_at>$3`
	err := db.QueryRowContext(ctx, query, alias, token[:], s.timestamp(time.Now())).Scan(
		&result.Room.ID, &result.Room.Alias, &result.Room.Status, &created, &result.Room.AdmissionLocked, &interviewStarted, &closed, &result.ReviewSeq, &result.Session.ID,
		&result.Session.ParticipantID, &result.Session.DisplayName, &result.Session.Role, &expiry,
		&result.Document.Text, &result.Document.Language, &result.Document.Revision, &result.Document.EventSeq, &policy)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomAccess{}, access.ErrSessionRequired
	}
	if err != nil {
		return RoomAccess{}, fmt.Errorf("read session and room: %w", err)
	}
	if err := json.Unmarshal(policy, &result.Policy); err != nil {
		return RoomAccess{}, fmt.Errorf("decode room policy: %w", err)
	}
	result.Room.CreatedAt = created.Time
	if interviewStarted != nil {
		result.InterviewStartedAt = &interviewStarted.Time
	}
	if closed != nil {
		result.ClosedAt = &closed.Time
	}
	result.Room.Revision, result.Room.EventSeq = result.Document.Revision, result.Document.EventSeq
	result.Session.ExpiresAt = expiry.Time
	result.Session.Rights = result.Session.Role.Rights(result.Room.Status == access.OpenStatus)
	return result, nil
}

func (s *Rooms) Join(ctx context.Context, in JoinInput) (_ Joined, metricsErr error) {
	defer s.observeStorage("join", time.Now(), &metricsErr)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Joined{}, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, in.Alias)
	if err != nil {
		return Joined{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	e, err := readExam(ctx, tx, room.ID)
	if err != nil {
		return Joined{}, err
	}
	if in.ProtocolVersion == 0 {
		in.ProtocolVersion = collaboration.LegacyProtocol
	}
	if in.ProtocolVersion < collaboration.LegacyProtocol || in.ProtocolVersion > collaboration.ClassroomProtocol {
		return Joined{}, collaboration.ErrUpgradeRequired
	}
	in.issuedAt = now
	open := room.Status == access.OpenStatus
	role := access.Participant
	if in.Reviewer != nil {
		role = access.Reviewer
		if err := checkGrant(ctx, tx, room.ID, *in.Reviewer); err != nil {
			return Joined{}, err
		}
	}
	expired, err := s.expireJoinLocked(ctx, tx, room, in, role, e, now)
	if err != nil {
		return Joined{}, err
	}
	if expired {
		room.Status = access.ClosedStatus
		e.status = access.ClosedStatus
		open = false
	}
	if err := s.joinExam(ctx, tx, room, in, role, e, now); err != nil {
		return Joined{}, err
	}
	session, issued, renewed, err := s.joinSession(ctx, tx, room, in, role)
	if err != nil {
		return Joined{}, err
	}
	if err := s.finishExamJoin(ctx, tx, room, session, issued, renewed, e, now); err != nil {
		return Joined{}, err
	}
	if issued && role == access.Participant {
		if _, err := tx.ExecContext(ctx, `
UPDATE rooms SET interview_started_at=COALESCE(interview_started_at,
    (SELECT created_at FROM sessions WHERE id=$1)) WHERE id=$2`, session.ID, room.ID); err != nil {
			return Joined{}, fmt.Errorf("record first candidate arrival: %w", err)
		}
	}
	if open {
		if err := s.touchRoom(ctx, tx, room.ID); err != nil {
			return Joined{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Joined{}, fmt.Errorf("commit room entry: %w", err)
	}
	s.notifyIf(room.Alias, expired)
	return Joined{Room: room, Session: session, Issued: issued, Renewed: renewed}, nil
}

func checkGrant(ctx context.Context, tx *sql.Tx, roomID string, digest access.Digest) error {
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM reviewer_grants WHERE room_id=$1 AND secret_hash=$2", roomID, digest[:]).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return access.ErrInvalidReviewer
	}
	if err != nil {
		return fmt.Errorf("check reviewer grant: %w", err)
	}
	return nil
}

func (s *Rooms) joinSession(ctx context.Context, tx *sql.Tx, room Room, in JoinInput, role access.Role) (access.Session, bool, bool, error) {
	if in.Previous != nil {
		account, err := s.sessionAccount(ctx, tx, room.Alias, *in.Previous)
		if err == nil && role != access.Reviewer {
			err = s.checkExamAccess(ctx, tx, account, in.issuedAt)
		}
		switch {
		case err == nil:
			if role == access.Participant && room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
				return access.Session{}, false, false, access.ErrRoomClosed
			}
			if role != access.Reviewer || account.Session.Role != access.Participant {
				return account.Session, false, false, nil
			}
			session, err := s.promoteSession(ctx, tx, account)
			return session, false, true, err
		case !errors.Is(err, access.ErrSessionRequired):
			return access.Session{}, false, false, err
		}
	}
	if role == access.Participant {
		if room.Status == access.ClosedStatus {
			return access.Session{}, false, false, access.ErrRoomClosed
		}
		if room.AdmissionLocked {
			return access.Session{}, false, false, access.ErrAdmissionLocked
		}
	}
	if in.DisplayName == "" {
		return access.Session{}, false, false, access.ErrDisplayNameRequired
	}
	if role == access.Participant {
		e, err := readExam(ctx, tx, room.ID)
		if err != nil {
			return access.Session{}, false, false, err
		}
		if err := s.reserveSeat(ctx, tx, room, e); err != nil {
			return access.Session{}, false, false, err
		}
	}
	session, err := s.insertSession(ctx, tx, room, in, role)
	return session, true, false, err
}

func (s *Rooms) promoteSession(ctx context.Context, tx *sql.Tx, account RoomAccess) (access.Session, error) {
	session := account.Session
	if _, err := tx.ExecContext(ctx, "UPDATE participants SET role='reviewer' WHERE room_id=$1 AND id=$2", account.Room.ID, session.ParticipantID); err != nil {
		return access.Session{}, fmt.Errorf("promote participant: %w", err)
	}
	session.ExpiresAt = time.Now().UTC().Truncate(time.Microsecond).Add(account.Policy.EffectiveSessionTTL())
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET expires_at=$1 WHERE id=$2", s.timestamp(session.ExpiresAt), session.ID); err != nil {
		return access.Session{}, fmt.Errorf("renew reviewer session: %w", err)
	}
	session.Role = access.Reviewer
	session.Rights = session.Role.Rights(account.Room.Status == access.OpenStatus)
	return session, nil
}

func (s *Rooms) insertSession(ctx context.Context, tx *sql.Tx, room Room, in JoinInput, role access.Role) (access.Session, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT policy_json FROM room_settings WHERE room_id=$1", room.ID).Scan(&raw); err != nil {
		return access.Session{}, fmt.Errorf("read session lifetime policy: %w", err)
	}
	var policy settings.Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return access.Session{}, fmt.Errorf("decode session lifetime policy: %w", err)
	}
	now := in.issuedAt
	if now.IsZero() {
		now = time.Now().UTC().Truncate(time.Microsecond)
	}
	session := access.Session{
		ID: newUUID(now), ParticipantID: newUUID(now), DisplayName: in.DisplayName, Role: role,
		ExpiresAt: now.Add(policy.EffectiveSessionTTL()), Rights: role.Rights(room.Status == access.OpenStatus),
	}
	created := s.timestamp(now)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO participants(id,room_id,role,initial_display_name,display_name,joined_at)
VALUES($1,$2,$3,$4,$4,$5)`, session.ParticipantID, room.ID, role, in.DisplayName, created); err != nil {
		return access.Session{}, fmt.Errorf("insert room participant: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO sessions(id,room_id,participant_id,token_hash,created_at,expires_at)
VALUES($1,$2,$3,$4,$5,$6)`, session.ID, room.ID, session.ParticipantID, in.Token[:], created,
		s.timestamp(session.ExpiresAt)); err != nil {
		return access.Session{}, fmt.Errorf("insert room session: %w", err)
	}
	return session, nil
}

func (s *Rooms) SetAdmission(ctx context.Context, actor collaboration.Actor, locked bool) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	account, err := s.writeAccount(ctx, tx, actor)
	if err != nil {
		return err
	}
	if account.Session.Role != access.Reviewer {
		return access.ErrReviewerRequired
	}
	if _, err := tx.ExecContext(ctx, "UPDATE rooms SET admission_locked=$1 WHERE id=$2", locked, account.Room.ID); err != nil {
		return fmt.Errorf("set room admission: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit room admission: %w", err)
	}
	return nil
}

func (s *Rooms) touchRoom(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE rooms SET last_activity_at=$2 WHERE id=$1", id, s.timestamp(time.Now())); err != nil {
		return fmt.Errorf("touch room activity: %w", err)
	}
	return nil
}

func (s *Rooms) Logout(ctx context.Context, alias string, token access.Digest) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, alias)
	if errors.Is(err, ErrRoomNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := s.sessionAccount(ctx, tx, alias, token)
	if errors.Is(err, access.ErrSessionRequired) {
		return nil
	}
	if err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	changed, err := s.reconcileAllowedAt(ctx, tx, state, now)
	if err != nil && !errors.Is(err, ErrRoomNotFound) {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET revoked_at=$2 WHERE id=$1 AND revoked_at IS NULL", state.Session.ID, s.timestamp(now)); err != nil {
		return fmt.Errorf("revoke room session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit room logout: %w", err)
	}
	s.notifyIf(room.Alias, changed)
	return nil
}

func (s *Rooms) IssueReviewerGrant(ctx context.Context, alias string, token, grant access.Digest) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, alias)
	if err != nil {
		return err
	}
	account, err := s.account(ctx, tx, alias, token)
	if err != nil {
		return err
	}
	if account.Session.Role != access.Reviewer {
		return access.ErrReviewerRequired
	}
	changed, err := s.reconcileAllowedLocked(ctx, tx, account)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)",
		room.ID, grant[:], s.timestamp(time.Now())); err != nil {
		return fmt.Errorf("issue reviewer grant: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reviewer grant: %w", err)
	}
	s.notifyIf(alias, changed)
	return nil
}

func (s *Rooms) Bootstrap(ctx context.Context, alias string, token access.Digest) (RoomAccess, string, error) {
	return s.BootstrapVersion(ctx, alias, token, collaboration.LegacyProtocol)
}

func (s *Rooms) BootstrapVersion(ctx context.Context, alias string, token access.Digest, version int) (_ RoomAccess, _ string, metricsErr error) {
	if s.metricsObserver != nil {
		defer s.observeStorage("bootstrap", time.Now(), &metricsErr)
	}
	if version < collaboration.LegacyProtocol || version > collaboration.ClassroomProtocol {
		return RoomAccess{}, "", collaboration.ErrUpgradeRequired
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomAccess{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, alias)
	if err != nil {
		return RoomAccess{}, "", err
	}
	account, err := s.sessionAccount(ctx, tx, alias, token)
	if err != nil {
		return RoomAccess{}, "", err
	}
	if err := s.lockedAccountAccess(ctx, tx, account); err != nil {
		return RoomAccess{}, "", err
	}
	if room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
		return RoomAccess{}, "", access.ErrRoomClosed
	}
	if err := verifyProtocol(ctx, tx, room.ID, version); err != nil {
		return RoomAccess{}, "", err
	}
	if room.Status == access.OpenStatus && account.Policy.CodeExecution != nil {
		account.Execution, err = executionState(ctx, tx, room.ID)
		if err != nil {
			return RoomAccess{}, "", err
		}
	}
	if err := s.bootstrapRuntime(ctx, tx, &account, version); err != nil {
		return RoomAccess{}, "", err
	}
	if version == collaboration.ClassroomProtocol {
		e, err := readExam(ctx, tx, room.ID)
		if err != nil {
			return RoomAccess{}, "", err
		}
		exam, err := s.projectExamState(ctx, tx, account, e)
		if err != nil {
			return RoomAccess{}, "", err
		}
		account.Exam = &exam
	}
	id := newUUID(time.Now())
	if _, err := tx.ExecContext(ctx, `
INSERT INTO clients(id,room_id,participant_id,initial_revision,initial_event_seq,created_at,protocol_version)
VALUES($1,$2,$3,$4,$5,$6,$7)`, id, room.ID, account.Session.ParticipantID, account.Document.Revision,
		account.Document.EventSeq, s.timestamp(time.Now()), version); err != nil {
		return RoomAccess{}, "", fmt.Errorf("insert editor client: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RoomAccess{}, "", fmt.Errorf("commit editor bootstrap: %w", err)
	}
	return account, id, nil
}

func (s *Rooms) CheckClient(ctx context.Context, alias, clientID string, token access.Digest) (string, error) {
	if !validID(clientID) {
		return "", access.ErrClientForbidden
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	account, err := s.readAccount(ctx, tx, collaboration.Actor{Alias: alias, Token: token})
	if err != nil {
		return "", err
	}
	if account.Room.Status == access.ClosedStatus && !account.Session.Rights.CanReview {
		return "", access.ErrRoomClosed
	}
	var version int
	err = tx.QueryRowContext(ctx, `
SELECT protocol_version FROM clients WHERE room_id=$1 AND id=$2 AND participant_id=$3`,
		account.Room.ID, clientID, account.Session.ParticipantID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", access.ErrClientForbidden
	}
	if err != nil {
		return "", fmt.Errorf("verify editor client: %w", err)
	}
	if err := verifyProtocol(ctx, tx, account.Room.ID, version); err != nil {
		return "", err
	}
	return account.Room.ID, nil
}

func (s *Rooms) expireJoinLocked(ctx context.Context, tx *sql.Tx, room Room, in JoinInput, role access.Role, e examConfig, now time.Time) (bool, error) {
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return false, err
	}
	if e.classroom && in.ProtocolVersion != collaboration.ClassroomProtocol {
		return false, collaboration.ErrUpgradeRequired
	}
	if role == access.Participant && in.Previous != nil {
		previous, err := s.sessionAccount(ctx, tx, room.Alias, *in.Previous)
		if err == nil && previous.Session.Rights.CanReview {
			role = previous.Session.Role
		} else if err != nil && !errors.Is(err, access.ErrSessionRequired) {
			return false, err
		}
	}
	expired := room.Status == access.OpenStatus && e.deadline != nil && !now.Before(e.deadline.Time)
	if expired {
		state, err := s.closureState(ctx, tx, room)
		if err != nil {
			return false, err
		}
		if _, err := s.closeLocked(ctx, tx, state, "time_limit", now); err != nil {
			return false, err
		}

		if role == access.Participant {
			if err := tx.Commit(); err != nil {
				return false, fmt.Errorf("commit expiration on join: %w", err)
			}
			if s.notify != nil {
				s.notify(room.Alias)
			}
			return false, access.ErrRoomClosed
		}
	}
	return expired, nil
}
