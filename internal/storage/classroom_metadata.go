package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func readRoomMetadata(ctx context.Context, db queryer, id string) (RoomMetadata, error) {
	var result RoomMetadata
	err := db.QueryRowContext(ctx, "SELECT COALESCE(e.title,''),COALESCE(e.notes,''),COALESCE(e.version,0) FROM rooms r LEFT JOIN room_extensions e ON e.room_id=r.id WHERE r.id=$1", id).Scan(&result.Title, &result.Notes, &result.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomMetadata{}, ErrRoomNotFound
	}
	if err != nil {
		return RoomMetadata{}, fmt.Errorf("read private room metadata: %w", err)
	}
	return result, nil
}

// ReviewerMetadata is kept outside bootstrap, events and public settings.
func (s *Rooms) ReviewerMetadata(ctx context.Context, actor collaboration.Actor) (RoomMetadata, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return RoomMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return RoomMetadata{}, err
	}
	if !state.Session.Rights.CanReview {
		return RoomMetadata{}, access.ErrReviewerRequired
	}
	return readRoomMetadata(ctx, tx, state.Room.ID)
}

func (s *Rooms) PatchReviewerMetadata(ctx context.Context, actor collaboration.Actor, patch MetadataPatch) (RoomMetadata, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	room, err := s.roomForWrite(ctx, tx, actor.Alias)
	if err != nil {
		return RoomMetadata{}, err
	}
	state, err := s.readAccount(ctx, tx, actor)
	if err != nil {
		return RoomMetadata{}, err
	}
	if state.Session.Role != access.Reviewer {
		return RoomMetadata{}, access.ErrReviewerRequired
	}
	changed, err := s.reconcileAllowedLocked(ctx, tx, state)
	if err != nil {
		return RoomMetadata{}, err
	}
	result, err := s.patchRoomMetadata(ctx, tx, room.ID, patch)
	if err != nil {
		return RoomMetadata{}, s.reconciledError(tx, room.Alias, changed, err)
	}
	if err := tx.Commit(); err != nil {
		return RoomMetadata{}, fmt.Errorf("commit reviewer metadata: %w", err)
	}
	s.notifyIf(room.Alias, changed)
	return result, nil
}

func (s *Rooms) PatchManagedMetadata(ctx context.Context, actor Principal, id string, patch MetadataPatch) (RoomMetadata, error) {
	id = strings.ToLower(id)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return RoomMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return RoomMetadata{}, err
	}
	if !validID(id) {
		return RoomMetadata{}, ErrRoomNotFound
	}
	// Follow group-before-room ordering used by admission, files and lifecycle.
	var groupID *string
	err = tx.QueryRowContext(ctx, "SELECT group_id FROM room_extensions WHERE room_id=$1", id).Scan(&groupID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return RoomMetadata{}, fmt.Errorf("read metadata group: %w", err)
	}
	if groupID != nil {
		if err := s.lockManagedGroup(ctx, tx, *groupID, now); err != nil {
			return RoomMetadata{}, err
		}
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		return RoomMetadata{}, err
	}
	now = s.now().UTC()
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return RoomMetadata{}, err
	}
	alias, changed, err := s.reconcileAllowedRoom(ctx, tx, id)
	if err != nil {
		return RoomMetadata{}, err
	}
	result, err := s.patchRoomMetadata(ctx, tx, id, patch)
	if err != nil {
		return RoomMetadata{}, s.reconciledError(tx, alias, changed, err)
	}
	if err := s.managementAudit(ctx, tx, actor, "room.metadata_changed", id, "", now); err != nil {
		return RoomMetadata{}, err
	}
	if err := tx.Commit(); err != nil {
		return RoomMetadata{}, fmt.Errorf("commit managed metadata: %w", err)
	}
	s.notifyIf(alias, changed)
	return result, nil
}

func (s *Rooms) patchRoomMetadata(ctx context.Context, tx *sql.Tx, id string, patch MetadataPatch) (RoomMetadata, error) {
	metadata, err := readRoomMetadata(ctx, tx, id)
	if err != nil {
		return RoomMetadata{}, err
	}
	if patch.ExpectedVersion < 0 || (patch.Title == nil && patch.Notes == nil) {
		return RoomMetadata{}, collaboration.ErrInvalidRequest
	}
	if patch.ExpectedVersion != metadata.Version {
		return RoomMetadata{}, ErrClassroomVersion
	}
	if patch.Title != nil {
		metadata.Title = *patch.Title
	}
	if patch.Notes != nil {
		metadata.Notes = *patch.Notes
	}
	if !validMetadata(metadata.Title, metadata.Notes) {
		return RoomMetadata{}, collaboration.ErrInvalidRequest
	}
	metadata.Version++
	if _, err := tx.ExecContext(ctx, `INSERT INTO room_extensions(room_id,title,notes,version) VALUES($1,$2,$3,$4) ON CONFLICT(room_id) DO UPDATE SET title=excluded.title,notes=excluded.notes,version=excluded.version`, id, metadata.Title, metadata.Notes, metadata.Version); err != nil {
		return RoomMetadata{}, fmt.Errorf("update private room metadata: %w", err)
	}
	return metadata, nil
}
