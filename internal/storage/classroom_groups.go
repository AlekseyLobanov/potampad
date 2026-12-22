package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

type GroupInput struct {
	Title     string     `json:"title"`
	Notes     string     `json:"notes"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type RoomGroup struct {
	RoomMetadata
	ID        string     `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// OptionalTime distinguishes omitted PATCH fields from explicit JSON null.
type OptionalTime struct {
	Value *time.Time
	Set   bool
}

func (value *OptionalTime) UnmarshalJSON(raw []byte) error {
	value.Set = true
	if err := json.Unmarshal(raw, &value.Value); err != nil {
		return fmt.Errorf("decode optional timestamp: %w", err)
	}
	return nil
}

type GroupPatch struct {
	MetadataPatch
	ExpiresAt OptionalTime `json:"expires_at"`
}

func (s *Rooms) CreateRoomGroup(ctx context.Context, actor Principal, key string, in GroupInput) (RoomGroup, error) {
	in.ExpiresAt = canonicalClassroomTime(in.ExpiresAt)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomGroup{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return RoomGroup{}, err
	}
	var replay RoomGroup
	receipt, found, err := s.claimManagementRequest(ctx, tx, actor, "POST", "/api/v1/manage/groups", key, in, &replay, now)
	if err != nil {
		return RoomGroup{}, err
	}
	if found {
		return replay, nil
	}
	if (!validMetadata(in.Title, in.Notes) || strings.TrimSpace(in.Title) == "") || (in.ExpiresAt != nil && !in.ExpiresAt.After(now)) {
		return RoomGroup{}, collaboration.ErrInvalidRequest
	}
	metadata := RoomMetadata{Title: in.Title, Notes: in.Notes, Version: 1}
	group := RoomGroup{RoomMetadata: metadata, ID: newUUID(now), CreatedAt: now, ExpiresAt: in.ExpiresAt}
	if _, err := tx.ExecContext(ctx, "INSERT INTO room_groups(id,title,notes,created_at,expires_at) VALUES($1,$2,$3,$4,$5)", group.ID, group.Title, group.Notes, s.timestamp(now), s.optionalTimestamp(group.ExpiresAt)); err != nil {
		return RoomGroup{}, fmt.Errorf("insert room group: %w", err)
	}
	if err := s.groupAudit(ctx, tx, actor, group.ID, "group.created", now); err != nil {
		return RoomGroup{}, err
	}
	if err := s.finishManagementRequest(ctx, tx, receipt, group, group.ID, "", now); err != nil {
		return RoomGroup{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomGroup{}, fmt.Errorf("commit room group: %w", err)
	}
	return group, nil
}

func (s *Rooms) lockManagedGroup(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	id = strings.ToLower(id)
	if !validID(id) {
		return ErrGroupNotFound
	}
	query := "SELECT id FROM room_groups WHERE id=$1 AND deleting_at IS NULL AND (expires_at IS NULL OR expires_at>$2)"
	if s.driver != sqliteDriver {
		query += " FOR UPDATE"
	}
	var found string
	if err := tx.QueryRowContext(ctx, query, id, s.timestamp(now)).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		return fmt.Errorf("lock room group: %w", err)
	}
	return nil
}

func (s *Rooms) groupAudit(ctx context.Context, tx *sql.Tx, actor Principal, id, action string, now time.Time) error {
	var actorID any
	if actor.ID != "" {
		actorID = actor.ID
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO management_audit(id,group_id,actor_kind,actor_id,action,at) VALUES($1,$2,$3,$4,$5,$6)", newUUID(now), id, actor.Kind, actorID, action, s.timestamp(now)); err != nil {
		return fmt.Errorf("write group audit: %w", err)
	}
	return nil
}

func (s *Rooms) GetRoomGroup(ctx context.Context, id string) (RoomGroup, error) {
	return s.readRoomGroup(ctx, s.db, strings.ToLower(id), time.Now())
}

func (s *Rooms) readRoomGroup(ctx context.Context, db queryer, id string, now time.Time) (RoomGroup, error) {
	if !validID(id) {
		return RoomGroup{}, ErrGroupNotFound
	}
	var group RoomGroup
	var created timestampValue
	var expires *timestampValue
	err := db.QueryRowContext(ctx, "SELECT id,title,notes,version,created_at,expires_at FROM room_groups WHERE id=$1 AND deleting_at IS NULL AND (expires_at IS NULL OR expires_at>$2)", id, s.timestamp(now)).Scan(&group.ID, &group.Title, &group.Notes, &group.Version, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomGroup{}, ErrGroupNotFound
	}
	if err != nil {
		return RoomGroup{}, fmt.Errorf("read room group: %w", err)
	}
	group.CreatedAt = created.Time
	if expires != nil {
		group.ExpiresAt = &expires.Time
	}
	return group, nil
}

func (s *Rooms) PatchRoomGroup(ctx context.Context, actor Principal, id string, patch GroupPatch) (RoomGroup, error) {
	id = strings.ToLower(id)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomGroup{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return RoomGroup{}, err
	}
	if err := s.lockManagedGroup(ctx, tx, id, now); err != nil {
		return RoomGroup{}, err
	}
	group, err := s.readRoomGroup(ctx, tx, id, now)
	if err != nil {
		return RoomGroup{}, err
	}
	if patch.ExpectedVersion != group.Version {
		return RoomGroup{}, ErrClassroomVersion
	}
	if patch.Title != nil {
		group.Title = *patch.Title
	}
	if patch.Notes != nil {
		group.Notes = *patch.Notes
	}
	if patch.ExpiresAt.Set {
		group.ExpiresAt = canonicalClassroomTime(patch.ExpiresAt.Value)
	}
	if (!validMetadata(group.Title, group.Notes) || strings.TrimSpace(group.Title) == "") || (group.ExpiresAt != nil && !group.ExpiresAt.After(now)) {
		return RoomGroup{}, collaboration.ErrInvalidRequest
	}
	group.Version++
	if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET title=$2,notes=$3,version=$4,expires_at=$5 WHERE id=$1", id, group.Title, group.Notes, group.Version, s.optionalTimestamp(group.ExpiresAt)); err != nil {
		return RoomGroup{}, fmt.Errorf("patch room group: %w", err)
	}
	if err := s.groupAudit(ctx, tx, actor, id, "group.metadata_changed", now); err != nil {
		return RoomGroup{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomGroup{}, fmt.Errorf("commit group patch: %w", err)
	}
	return group, nil
}
