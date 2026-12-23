package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

type AdminDefaults struct {
	Version   int64
	Overrides settings.Overrides
}

func (s *Rooms) AdminDefaults(ctx context.Context) (AdminDefaults, error) {
	return s.adminDefaults(ctx, s.db, false)
}

func (s *Rooms) adminDefaults(ctx context.Context, db queryer, lock bool) (AdminDefaults, error) {
	query := "SELECT version,overrides FROM admin_settings WHERE id=1"
	if lock && s.driver != sqliteDriver {
		query += " FOR UPDATE"
	}
	var result AdminDefaults
	var encoded []byte
	if err := db.QueryRowContext(ctx, query).Scan(&result.Version, &encoded); err != nil {
		return AdminDefaults{}, fmt.Errorf("read administrator settings version: %w", err)
	}
	if err := json.Unmarshal(encoded, &result.Overrides); err != nil {
		return AdminDefaults{}, fmt.Errorf("decode administrator settings: %w", err)
	}
	return result, nil
}

func (s *Rooms) PatchAdminDefaults(ctx context.Context, version int64, patch settings.Overrides, validate func(settings.Overrides) error) (AdminDefaults, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return AdminDefaults{}, err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := s.adminDefaults(ctx, tx, true)
	if err != nil {
		return AdminDefaults{}, err
	}
	if current.Version != version || version == collaboration.MaxSequence {
		return AdminDefaults{}, collaboration.ErrStateConflict
	}
	if current.Overrides == nil {
		current.Overrides = make(settings.Overrides)
	}
	// Retain resets through validation so an unknown reset key is rejected.
	maps.Copy(current.Overrides, patch)
	if err := validate(current.Overrides); err != nil {
		return AdminDefaults{}, fmt.Errorf("validate administrator settings: %w", err)
	}
	for key, value := range current.Overrides {
		if strings.TrimSpace(string(value)) == "null" {
			delete(current.Overrides, key)
		}
	}
	raw, err := json.Marshal(current.Overrides)
	if err != nil {
		return AdminDefaults{}, fmt.Errorf("encode administrator settings: %w", err)
	}
	current.Version++
	if _, err := tx.ExecContext(ctx, "UPDATE admin_settings SET version=$1,overrides=$2 WHERE id=1", current.Version, string(raw)); err != nil {
		return AdminDefaults{}, fmt.Errorf("persist administrator settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return AdminDefaults{}, fmt.Errorf("commit administrator settings: %w", err)
	}
	return current, nil
}

type RoomSummary struct {
	ID             string    `json:"id"`
	Alias          string    `json:"alias"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	LastActivityAt time.Time `json:"last_activity_at"`
	ClosedAt       time.Time `json:"-"`
	Revision       int64     `json:"revision"`
	Online         int       `json:"online"`
	DurationMS     int64     `json:"duration_ms"`
}

type nullableTimestamp struct{ timestampValue }

func (t *nullableTimestamp) Scan(src any) error {
	if src == nil {
		return nil
	}
	return t.timestampValue.Scan(src)
}

func (s *Rooms) ListAdminRooms(ctx context.Context, search, cursor string, limit int, order AdminRoomOrder) ([]RoomSummary, error) {
	boundary, err := order.boundary(s, cursor)
	if err != nil {
		return nil, err
	}
	filter := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(search)
	args := append([]any{"%" + filter + "%", limit}, boundary...)
	rows, err := s.db.QueryContext(ctx, order.query(len(boundary) != 0), args...)
	if err != nil {
		return nil, fmt.Errorf("list administrator rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := make([]RoomSummary, 0, limit)
	for rows.Next() {
		var room RoomSummary
		var created, active timestampValue
		var closed nullableTimestamp
		if err := rows.Scan(&room.ID, &room.Alias, &room.Status, &created, &active, &closed, &room.Revision); err != nil {
			return nil, fmt.Errorf("read administrator room summary: %w", err)
		}
		room.CreatedAt, room.LastActivityAt, room.ClosedAt = created.Time, active.Time, closed.Time
		result = append(result, room)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate administrator rooms: %w", err)
	}
	return result, nil
}

func (s *Rooms) DelegateReview(ctx context.Context, id string, digest access.Digest, expiry time.Time) (Joined, error) {
	if !validID(id) {
		return Joined{}, ErrRoomNotFound
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Joined{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return Joined{}, err
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		return Joined{}, err
	}
	var room Room
	var created timestampValue
	if err := tx.QueryRowContext(ctx, "SELECT id,alias,status,created_at FROM rooms WHERE id=$1", id).
		Scan(&room.ID, &room.Alias, &room.Status, &created); err != nil {
		return Joined{}, fmt.Errorf("read delegated review room: %w", err)
	}
	room.CreatedAt = created.Time
	state, err := s.closureState(ctx, tx, room)
	if err != nil {
		return Joined{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	changed, err := s.reconcileAllowedAt(ctx, tx, state, now)
	if err != nil {
		return Joined{}, err
	}
	if changed {
		room.Status = access.ClosedStatus
	}
	session := access.Session{
		ID: newUUID(now), ParticipantID: newUUID(now), Role: access.Delegated, DisplayName: "Administrator",
		ExpiresAt: expiry, Rights: access.Delegated.Rights(room.Status == access.OpenStatus),
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO participants(id,room_id,role,initial_display_name,display_name,joined_at,delegated_only)
VALUES($1,$2,'participant',$3,$3,$4,TRUE)`, session.ParticipantID, id, session.DisplayName, s.timestamp(now)); err != nil {
		return Joined{}, fmt.Errorf("insert delegated reviewer identity: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO sessions(id,room_id,participant_id,token_hash,created_at,expires_at,delegated)
VALUES($1,$2,$3,$4,$5,$6,TRUE)`, session.ID, id, session.ParticipantID, digest[:], s.timestamp(now), s.timestamp(expiry)); err != nil {
		return Joined{}, fmt.Errorf("insert delegated review session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Joined{}, fmt.Errorf("commit delegated review: %w", err)
	}
	s.notifyIf(room.Alias, changed)
	return Joined{Room: room, Session: session, Issued: true}, nil
}

func (s *Rooms) DeleteRoom(ctx context.Context, id string) (string, error) {
	return s.deleteRoom(ctx, id, nil)
}

// DeleteManagedRoom deletes one resource after current management authorization.
func (s *Rooms) DeleteManagedRoom(ctx context.Context, actor Principal, id string) (string, error) {
	return s.deleteRoom(ctx, id, &actor)
}

func (s *Rooms) deleteRoom(ctx context.Context, id string, actor *Principal) (string, error) {
	id = strings.ToLower(id)
	if !validID(id) {
		return "", collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockRoomReceipts(ctx, tx, id); err != nil {
		return "", err
	}
	if err := s.lockExamGroup(ctx, tx, id); err != nil {
		return "", err
	}
	lockErr := s.lockRoom(ctx, tx, id)
	if lockErr != nil && !errors.Is(lockErr, ErrRoomNotFound) {
		return "", lockErr
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if actor != nil {
		if err := s.authorizeManagement(ctx, tx, *actor, now); err != nil {
			return "", err
		}
	}
	if errors.Is(lockErr, ErrRoomNotFound) {
		return "", nil
	}
	e, err := readExam(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if err := s.checkExamGroup(ctx, tx, e, now); err != nil {
		return "", err
	}
	var alias string
	if err := tx.QueryRowContext(ctx, "SELECT alias FROM rooms WHERE id=$1", id).Scan(&alias); err != nil {
		return "", fmt.Errorf("read deleted room alias: %w", err)
	}
	if err := purgeRoom(ctx, tx, id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit administrative room deletion: %w", err)
	}
	return alias, nil
}
