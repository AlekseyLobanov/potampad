package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// authorizeCreationReplay guards cached responses without rewriting payloads or
// receipt expiry. Current group unavailability wins over a saved successful201;
// the caller checks the canonical digest first, preserving conflict precedence.
func (s *Rooms) authorizeCreationReplay(ctx context.Context, tx *sql.Tx, actor Principal, groupID string, room bool) error {
	if groupID == "" {
		return s.authorizeManagement(ctx, tx, actor, s.now().UTC().Truncate(time.Microsecond))
	}
	_, err := s.lockManagedGroupAs(ctx, tx, actor, groupID)
	if room && errors.Is(err, ErrGroupNotFound) {
		return ErrRoomNotFound
	}
	return err
}

func (s *Rooms) replayManagedRoom(ctx context.Context, tx *sql.Tx, actor Principal, room ManagedRoom) (ManagedRoom, error) {
	groupID := ""
	if room.GroupID != nil {
		groupID = *room.GroupID
	}
	if err := s.authorizeCreationReplay(ctx, tx, actor, groupID, true); err != nil {
		return ManagedRoom{}, err
	}
	return room, nil
}
