package storage

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

// Principal identifies an authenticated global actor, independently of room sessions.
type Principal struct{ Kind, ID string }

const (
	PrincipalAdmin = "admin"
	PrincipalAPI   = "api"
)

type APIToken struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	DisabledAt *time.Time `json:"disabled_at"`
}

func (s *Rooms) CreateAPIToken(ctx context.Context, label string, expires *time.Time, now time.Time) (APIToken, string, error) {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 200 {
		return APIToken{}, "", collaboration.ErrInvalidRequest
	}
	raw := access.APIToken()
	digest := access.Hash(raw)
	token := APIToken{ID: newUUID(now), Label: label, CreatedAt: now.UTC(), ExpiresAt: expires}
	var expiry any
	if expires != nil {
		token.ExpiresAt = new(expires.UTC())
		expiry = s.timestamp(*token.ExpiresAt)
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return APIToken{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens(id,label,digest,created_at,expires_at) VALUES($1,$2,$3,$4,$5)", token.ID, label, digest[:], s.timestamp(now), expiry); err != nil {
		return APIToken{}, "", fmt.Errorf("create API token: %w", err)
	}
	if err := s.managementAudit(ctx, tx, Principal{Kind: PrincipalAdmin}, "api_token.created", "", token.ID, now); err != nil {
		return APIToken{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return APIToken{}, "", fmt.Errorf("commit API token: %w", err)
	}
	return token, raw, nil
}

func (token APIToken) Cursor() string {
	return base64.RawURLEncoding.EncodeToString([]byte(token.CreatedAt.Format(time.RFC3339Nano) + "|" + token.ID))
}

func (s *Rooms) ListAPITokens(ctx context.Context, cursor string, limit int) ([]APIToken, error) {
	const maxLimit = 101
	if limit < 1 || limit > maxLimit {
		return nil, collaboration.ErrInvalidRequest
	}
	query := "SELECT id,label,created_at,last_used_at,expires_at,disabled_at FROM api_tokens"
	args := []any{limit}
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		const cursorParts = 2
		parts := strings.SplitN(string(raw), "|", cursorParts)
		if err != nil || len(parts) != cursorParts || !validID(parts[1]) {
			return nil, collaboration.ErrInvalidCursor
		}
		at, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, collaboration.ErrInvalidCursor
		}
		query += " WHERE (created_at>$2 OR (created_at=$2 AND id>$3))"
		args = append(args, s.timestamp(at), parts[1])
	}
	query += " ORDER BY created_at,id LIMIT $1"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list API tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []APIToken{}
	for rows.Next() {
		var token APIToken
		var created timestampValue
		var used, expiry, disabled *timestampValue
		if err := rows.Scan(&token.ID, &token.Label, &created, &used, &expiry, &disabled); err != nil {
			return nil, fmt.Errorf("read API token: %w", err)
		}
		token.CreatedAt = created.Time
		if used != nil {
			token.LastUsedAt = &used.Time
		}
		if expiry != nil {
			token.ExpiresAt = &expiry.Time
		}
		if disabled != nil {
			token.DisabledAt = &disabled.Time
		}
		result = append(result, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate API tokens: %w", err)
	}
	return result, nil
}

func (s *Rooms) ChangeAPIToken(ctx context.Context, id string, disabled *bool, now time.Time) error {
	if !validID(id) {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var result sql.Result
	action := "api_token.deleted"
	if disabled == nil {
		result, err = tx.ExecContext(ctx, "DELETE FROM api_tokens WHERE id=$1", id)
	} else {
		action = "api_token.enabled"
		var value any
		if *disabled {
			value = s.timestamp(now)
			action = "api_token.disabled"
		}
		result, err = tx.ExecContext(ctx, "UPDATE api_tokens SET disabled_at=$1 WHERE id=$2", value, id)
	}
	if err != nil {
		return fmt.Errorf("change API token: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count changed API tokens: %w", err)
	}
	if n == 0 {
		return ErrRoomNotFound
	}
	if err := s.managementAudit(ctx, tx, Principal{Kind: PrincipalAdmin}, action, "", id, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit API token change: %w", err)
	}
	return nil
}

func (s *Rooms) AuthenticateAPI(ctx context.Context, raw string, now time.Time) (Principal, error) {
	if !access.ValidAPIToken(raw) {
		return Principal{}, access.ErrAPIRequired
	}
	digest := access.Hash(raw)

	var id string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM api_tokens WHERE digest=$1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>$2)", digest[:], s.timestamp(now)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, access.ErrAPIRequired
	}
	if err != nil {
		return Principal{}, fmt.Errorf("authenticate API token: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE api_tokens SET last_used_at=$1 WHERE id=$2 AND (last_used_at IS NULL OR last_used_at<=$3)", s.timestamp(now), id, s.timestamp(now.Add(-time.Minute))); err != nil {
		return Principal{}, fmt.Errorf("record API token use: %w", err)
	}
	return Principal{Kind: PrincipalAPI, ID: id}, nil
}

func (s *Rooms) ManagementReviewerLink(ctx context.Context, id string, principal Principal, raw string, now time.Time) (string, string, error) {
	if !validID(id) {
		return "", "", ErrRoomNotFound
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback() }()
	if principal.Kind == PrincipalAPI {
		// Recheck state inside the write transaction, after any request preparation.
		query := "SELECT id FROM api_tokens WHERE digest=$1 AND id=$2 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at>$3)"
		if s.driver != sqliteDriver {
			query += " FOR SHARE"
		}
		digest := access.Hash(raw)
		var tokenID string
		if err := tx.QueryRowContext(ctx, query, digest[:], principal.ID, s.timestamp(now)).Scan(&tokenID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", "", access.ErrAPIRequired
			}
			return "", "", fmt.Errorf("recheck API token: %w", err)
		}
	} else if principal.Kind != PrincipalAdmin {
		return "", "", access.ErrAPIRequired
	}
	if err := s.lockRoom(ctx, tx, id); err != nil {
		return "", "", err
	}
	var alias string
	var policy []byte
	if err := tx.QueryRowContext(ctx, "SELECT r.alias,p.policy_json FROM rooms r JOIN room_settings p ON p.room_id=r.id WHERE r.id=$1", id).Scan(&alias, &policy); err != nil {
		return "", "", fmt.Errorf("read reviewer link room: %w", err)
	}
	var resolved settings.Policy
	if err := json.Unmarshal(policy, &resolved); err != nil {
		return "", "", fmt.Errorf("decode reviewer link policy: %w", err)
	}
	length := resolved.ReviewerSecretLength
	if length == 0 {
		length = access.MinReviewerLength
	}
	secret := access.ReviewerSecret(length)
	digest := access.Hash(secret)
	if _, err := tx.ExecContext(ctx, "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", id, digest[:], s.timestamp(now)); err != nil {
		return "", "", fmt.Errorf("create management reviewer grant: %w", err)
	}
	if err := s.managementAudit(ctx, tx, principal, "reviewer_link.created", id, "", now); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", fmt.Errorf("commit management reviewer grant: %w", err)
	}
	return secret, "/r/" + alias + "#reviewer=" + secret, nil
}

func (s *Rooms) managementAudit(ctx context.Context, tx *sql.Tx, p Principal, action, roomID, target string, now time.Time) error {
	var room, actor, after any
	if roomID != "" {
		room = roomID
	}
	if p.ID != "" {
		actor = p.ID
	}
	if target != "" {
		after = `{"token_id":"` + target + `"}`
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO management_audit(id,room_id,actor_kind,actor_id,action,at,after_state) VALUES($1,$2,$3,$4,$5,$6,$7)", newUUID(now), room, p.Kind, actor, action, s.timestamp(now), after); err != nil {
		return fmt.Errorf("write management audit: %w", err)
	}
	return nil
}
