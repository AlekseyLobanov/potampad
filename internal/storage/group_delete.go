package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

// DeleteGroupInput is the explicit destructive-action confirmation.
type DeleteGroupInput struct {
	ConfirmID string `json:"confirm_id"`
}

// DeleteManagedGroup accepts deletion; a nil error means stable empty202, not cleanup completion.
func (s *Rooms) DeleteManagedGroup(ctx context.Context, actor Principal, id, key string, in DeleteGroupInput) error {
	id = strings.ToLower(id)
	in.ConfirmID = strings.ToLower(in.ConfirmID)
	if !validID(id) {
		return ErrGroupNotFound
	}
	if !validID(in.ConfirmID) {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return err
	}
	var replay struct{}
	receipt, found, claimErr := s.claimManagementRequest(ctx, tx, actor, "DELETE", "/api/v1/manage/groups/"+id, key, in, &replay, now)
	if claimErr != nil {
		if err := s.authorizeManagement(ctx, tx, actor, s.now().UTC().Truncate(time.Microsecond)); err != nil {
			return err
		}
		return claimErr
	}
	query := "SELECT id FROM operations WHERE id=$1"
	if s.driver != sqliteDriver {
		query += operationWriteLock
	}
	var locked string
	if err := tx.QueryRowContext(ctx, query, receipt).Scan(&locked); err != nil {
		return fmt.Errorf("lock group deletion receipt: %w", err)
	}
	if found {
		return s.authorizeManagement(ctx, tx, actor, s.now().UTC().Truncate(time.Microsecond))
	}
	if in.ConfirmID != id {
		return collaboration.ErrInvalidRequest
	}
	_, _, groupErr := s.lockPurgeGroup(ctx, tx, id)
	now = s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return err
	}
	if groupErr != nil {
		return groupErr
	}
	if _, err := tx.ExecContext(ctx, "UPDATE room_groups SET deleting_at=COALESCE(deleting_at,$2) WHERE id=$1", id, s.timestamp(now)); err != nil {
		return fmt.Errorf("mark managed group deletion: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE operations SET kind='group_delete',state='pending',result='{}',group_id=$2 WHERE id=$1", receipt, id); err != nil {
		return fmt.Errorf("accept group deletion receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit accepted group deletion: %w", err)
	}
	// Acceptance is durable even if notification scanning fails. Requests already
	// deny access; the lifecycle retry notifies remaining aliases after restart.
	if err := s.notifyGroup(ctx, id, s.notify); err != nil && !errors.Is(err, context.Canceled) {
		s.logger.Warn("notify accepted group deletion", zap.String("group_id", id), zap.Error(err))
	}
	return nil
}

func (s *Rooms) lockManagedCreationGroup(ctx context.Context, tx *sql.Tx, actor Principal, id string) error {
	_, err := s.lockManagedGroupAs(ctx, tx, actor, id)
	return err
}

func (s *Rooms) lockManagedGroupAs(ctx context.Context, tx *sql.Tx, actor Principal, id string) (time.Time, error) {
	if !validID(id) {
		return time.Time{}, ErrGroupNotFound
	}
	expires, deleting, groupErr := s.lockPurgeGroup(ctx, tx, id)
	// Credential authorization may wait behind a token update after the group
	// lock. Hold its row lock before sampling the final decision instant.
	if actor.Kind == PrincipalAPI {
		if err := s.authorizeManagement(ctx, tx, actor, s.now().UTC().Truncate(time.Microsecond)); err != nil {
			return time.Time{}, err
		}
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.authorizeManagement(ctx, tx, actor, now); err != nil {
		return now, err
	}
	if groupErr != nil {
		return now, groupErr
	}
	if deleting != nil || (expires != nil && !now.Before(expires.Time)) {
		return now, ErrGroupNotFound
	}
	return now, nil
}
