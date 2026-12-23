package storage

import (
	"bytes"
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

type managementCredentialKey struct{}

// WithManagementCredential binds the already authenticated bearer to repository
// writes without including credentials in DTOs, audit records or receipts.
func WithManagementCredential(ctx context.Context, raw string) context.Context {
	return context.WithValue(ctx, managementCredentialKey{}, raw)
}

func (s *Rooms) authorizeManagement(ctx context.Context, tx *sql.Tx, actor Principal, now time.Time) error {
	return s.authorizeManagementMode(ctx, tx, actor, now, true)
}

func (s *Rooms) authorizeManagementMode(ctx context.Context, tx *sql.Tx, actor Principal, now time.Time, lock bool) error {
	if actor.Kind == PrincipalAdmin {
		return nil
	}
	if actor.Kind != PrincipalAPI {
		return access.ErrAPIRequired
	}
	raw, _ := ctx.Value(managementCredentialKey{}).(string)
	if !access.ValidAPIToken(raw) {
		return access.ErrAPIRequired
	}
	actor.ID = strings.ToLower(actor.ID)
	digest := access.Hash(raw)
	query := "SELECT id FROM api_tokens WHERE id=$1 AND digest=$2 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>$3)"
	if lock && s.driver != sqliteDriver {
		query += " FOR SHARE OF api_tokens"
	}
	var id string
	if err := tx.QueryRowContext(ctx, query, actor.ID, digest[:], s.timestamp(now)).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.ErrAPIRequired
		}
		return fmt.Errorf("recheck management actor: %w", err)
	}
	return nil
}

// operations also stores synchronous creation receipts. The request namespace
// includes method and canonical path, independent of the UUID key itself.
func (s *Rooms) claimManagementRequest(ctx context.Context, tx *sql.Tx, actor Principal, method, path, key string, body, response any, now time.Time) (string, bool, error) {
	key = strings.ToLower(key)
	actor.ID = strings.ToLower(actor.ID)
	if !validID(key) {
		return "", false, collaboration.ErrInvalidRequest
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", false, fmt.Errorf("canonicalize management request: %w", err)
	}
	digest := access.Hash(string(raw))
	principal := actor.Kind + ":" + actor.ID + ":" + method + ":" + path
	request := key
	id := newUUID(now)
	result, err := tx.ExecContext(ctx, `INSERT INTO operations(id,principal,request_id,request_digest,state,created_at) VALUES($1,$2,$3,$4,'pending',$5) ON CONFLICT(principal,request_id) DO NOTHING`, id, principal, request, digest[:], s.timestamp(now))
	if err != nil {
		return "", false, fmt.Errorf("claim management request: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return "", false, fmt.Errorf("count management receipt: %w", err)
	}
	if count != 0 {
		return id, false, nil
	}
	var previous []byte
	var payload sql.NullString
	var gone int
	if err := tx.QueryRowContext(ctx, "SELECT id,request_digest,result,gone FROM operations WHERE principal=$1 AND request_id=$2", principal, request).Scan(&id, &previous, &payload, &gone); err != nil {
		return "", false, fmt.Errorf("read management receipt: %w", err)
	}
	if !bytes.Equal(previous, digest[:]) {
		return "", false, ErrIdempotencyConflict
	}
	if gone != 0 {
		if strings.Contains(path, "/groups") {
			return "", false, ErrGroupNotFound
		}
		return "", false, ErrRoomNotFound
	}
	if !payload.Valid {
		return "", false, fmt.Errorf("incomplete management receipt: %w", errDatabase)
	}
	if err := json.Unmarshal([]byte(payload.String), response); err != nil {
		return "", false, fmt.Errorf("decode management receipt: %w", err)
	}
	return id, true, nil
}

func (s *Rooms) finishManagementRequest(ctx context.Context, tx *sql.Tx, id string, response any, groupID, roomID string, now time.Time) error {
	raw, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("encode management response: %w", err)
	}
	var group, room any
	if groupID != "" {
		group = groupID
	}
	if roomID != "" {
		room = roomID
	}
	if _, err := tx.ExecContext(ctx, "UPDATE operations SET state='completed',finished_at=$2,result=$3,group_id=$4,room_id=$5 WHERE id=$1", id, s.timestamp(now), string(raw), group, room); err != nil {
		return fmt.Errorf("complete management receipt: %w", err)
	}
	return nil
}
