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

const (
	defaultGroupReviewTTL    = 4 * time.Hour
	MaxGroupReviewTTL        = 30 * 24 * time.Hour
	maxGroupReviewSessionTTL = 24 * time.Hour
)

type GroupReviewLinkInput struct {
	Label     string     `json:"label"`
	ExpiresAt *time.Time `json:"expires_at"`
	CanClose  bool       `json:"can_close"`
}

type GroupReviewLink struct {
	ID         string     `json:"id"`
	GroupID    string     `json:"group_id"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	CanClose   bool       `json:"can_close"`
}

type GroupReviewCredential struct {
	LinkID string
	Token  access.Digest
}

type GroupReviewSession struct {
	ID        string    `json:"-"`
	LinkID    string    `json:"link_id"`
	GroupID   string    `json:"group_id"`
	ExpiresAt time.Time `json:"expires_at"`
	CanClose  bool      `json:"can_close"`
}

func (s *Rooms) CreateGroupReviewLink(ctx context.Context, groupID string, input GroupReviewLinkInput) (GroupReviewLink, string, error) {
	now := s.now().UTC().Truncate(time.Microsecond)
	input.Label = strings.TrimSpace(input.Label)
	expiry := now.Add(defaultGroupReviewTTL)
	if input.ExpiresAt != nil {
		expiry = input.ExpiresAt.UTC().Truncate(time.Microsecond)
	}
	if input.Label == "" || len(input.Label) > 200 || !expiry.After(now) || expiry.After(now.Add(MaxGroupReviewTTL)) {
		return GroupReviewLink{}, "", collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return GroupReviewLink{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockManagedGroup(ctx, tx, groupID, now); err != nil {
		return GroupReviewLink{}, "", err
	}
	now = s.now().UTC().Truncate(time.Microsecond)
	group, err := s.readRoomGroup(ctx, tx, strings.ToLower(groupID), now)
	if err != nil {
		return GroupReviewLink{}, "", err
	}
	if input.ExpiresAt == nil {
		expiry = now.Add(defaultGroupReviewTTL)
	}
	if group.ExpiresAt != nil && group.ExpiresAt.Before(expiry) {
		expiry = *group.ExpiresAt
	}
	if !expiry.After(now) {
		return GroupReviewLink{}, "", collaboration.ErrInvalidRequest
	}
	raw := access.SessionToken()
	digest := access.Hash(raw)
	link := GroupReviewLink{ID: newUUID(now), GroupID: groupID, Label: input.Label, CreatedAt: now, ExpiresAt: expiry, CanClose: input.CanClose}
	if _, err := tx.ExecContext(ctx, `INSERT INTO group_review_links(id,group_id,digest,label,created_at,expires_at,can_close) VALUES($1,$2,$3,$4,$5,$6,$7)`, link.ID, groupID, digest[:], link.Label, s.timestamp(now), s.timestamp(expiry), link.CanClose); err != nil {
		return GroupReviewLink{}, "", fmt.Errorf("create group review link: %w", err)
	}
	if err := s.groupReviewAudit(ctx, tx, groupID, link.ID, "", "group_review_link.created", now); err != nil {
		return GroupReviewLink{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return GroupReviewLink{}, "", fmt.Errorf("commit group review link: %w", err)
	}
	return link, raw, nil
}

func (s *Rooms) ListGroupReviewLinks(ctx context.Context, groupID string) ([]GroupReviewLink, error) {
	if _, err := s.GetRoomGroup(ctx, groupID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,group_id,label,created_at,expires_at,last_used_at,revoked_at,can_close FROM group_review_links WHERE group_id=$1 ORDER BY created_at,id`, groupID)
	if err != nil {
		return nil, fmt.Errorf("list group review links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []GroupReviewLink{}
	for rows.Next() {
		var link GroupReviewLink
		var created, expiry timestampValue
		var last, revoked *timestampValue
		if err := rows.Scan(&link.ID, &link.GroupID, &link.Label, &created, &expiry, &last, &revoked, &link.CanClose); err != nil {
			return nil, fmt.Errorf("decode group review link: %w", err)
		}
		link.CreatedAt, link.ExpiresAt = created.Time, expiry.Time
		link.LastUsedAt, link.RevokedAt = classroomTime(last), classroomTime(revoked)
		result = append(result, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate group review links: %w", err)
	}
	return result, nil
}

func (s *Rooms) RevokeGroupReviewLink(ctx context.Context, groupID, linkID string) error {
	if !validID(linkID) {
		return ErrGroupNotFound
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	if err := s.lockManagedGroup(ctx, tx, groupID, now); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE group_review_links SET revoked_at=COALESCE(revoked_at,$3) WHERE id=$1 AND group_id=$2`, linkID, groupID, s.timestamp(now))
	if err != nil {
		return fmt.Errorf("revoke group review link: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("check link revocation: %w", err)
	} else if n == 0 {
		return ErrGroupNotFound
	}
	if err := s.groupReviewAudit(ctx, tx, groupID, linkID, "", "group_review_link.revoked", now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group review revocation: %w", err)
	}
	return nil
}

func (s *Rooms) ExchangeGroupReviewLink(ctx context.Context, linkID, secret string) (GroupReviewSession, string, error) {
	if !validID(linkID) || secret == "" || len(secret) > 256 {
		return GroupReviewSession{}, "", access.ErrSessionRequired
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return GroupReviewSession{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC().Truncate(time.Microsecond)
	digest := access.Hash(secret)
	var session GroupReviewSession
	var expiry timestampValue
	var groupExpiry *timestampValue
	query := `SELECT l.group_id,l.expires_at,l.can_close,g.expires_at FROM group_review_links l JOIN room_groups g ON g.id=l.group_id WHERE l.id=$1 AND l.digest=$2 AND l.revoked_at IS NULL AND l.expires_at>$3 AND g.deleting_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>$3)`
	if s.driver != sqliteDriver {
		query += " FOR UPDATE OF l"
	}
	err = tx.QueryRowContext(ctx, query, linkID, digest[:], s.timestamp(now)).Scan(&session.GroupID, &expiry, &session.CanClose, &groupExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return GroupReviewSession{}, "", access.ErrSessionRequired
	}
	if err != nil {
		return GroupReviewSession{}, "", fmt.Errorf("exchange group review link: %w", err)
	}
	now = s.now().UTC().Truncate(time.Microsecond)
	if !expiry.After(now) || (groupExpiry != nil && !groupExpiry.After(now)) {
		return GroupReviewSession{}, "", access.ErrSessionRequired
	}
	session.ID, session.LinkID, session.ExpiresAt = newUUID(now), linkID, expiry.Time
	if maximum := now.Add(maxGroupReviewSessionTTL); maximum.Before(session.ExpiresAt) {
		session.ExpiresAt = maximum
	}
	if groupExpiry != nil && groupExpiry.Before(session.ExpiresAt) {
		session.ExpiresAt = groupExpiry.Time
	}
	raw := access.SessionToken()
	token := access.Hash(raw)
	if _, err := tx.ExecContext(ctx, `INSERT INTO group_review_sessions(id,link_id,digest,expires_at) VALUES($1,$2,$3,$4)`, session.ID, linkID, token[:], s.timestamp(session.ExpiresAt)); err != nil {
		return GroupReviewSession{}, "", fmt.Errorf("create group review session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE group_review_links SET last_used_at=$2 WHERE id=$1`, linkID, s.timestamp(now)); err != nil {
		return GroupReviewSession{}, "", fmt.Errorf("record link use: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return GroupReviewSession{}, "", fmt.Errorf("commit group review session: %w", err)
	}
	return session, raw, nil
}

func (s *Rooms) groupReviewSession(ctx context.Context, tx *sql.Tx, credential GroupReviewCredential, now time.Time, write bool) (GroupReviewSession, error) {
	if !validID(credential.LinkID) {
		return GroupReviewSession{}, access.ErrSessionRequired
	}
	query := `SELECT v.id,l.id,l.group_id,v.expires_at,l.can_close FROM group_review_sessions v JOIN group_review_links l ON l.id=v.link_id JOIN room_groups g ON g.id=l.group_id WHERE l.id=$1 AND v.digest=$2 AND v.expires_at>$3 AND l.expires_at>$3 AND l.revoked_at IS NULL AND g.deleting_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>$3)`
	if write && s.driver != sqliteDriver {
		query += " FOR SHARE OF l,v"
	}
	var session GroupReviewSession
	var expiry timestampValue
	err := tx.QueryRowContext(ctx, query, credential.LinkID, credential.Token[:], s.timestamp(now)).Scan(&session.ID, &session.LinkID, &session.GroupID, &expiry, &session.CanClose)
	if errors.Is(err, sql.ErrNoRows) {
		return GroupReviewSession{}, access.ErrSessionRequired
	}
	if err != nil {
		return GroupReviewSession{}, fmt.Errorf("authorize group review session: %w", err)
	}
	session.ExpiresAt = expiry.Time
	return session, nil
}

func (s *Rooms) LogoutGroupReview(ctx context.Context, credential GroupReviewCredential) error {
	if !validID(credential.LinkID) {
		return access.ErrSessionRequired
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM group_review_sessions WHERE link_id=$1 AND digest=$2`, credential.LinkID, credential.Token[:]); err != nil {
		return fmt.Errorf("logout group review session: %w", err)
	}
	return nil
}

func (s *Rooms) groupReviewAudit(ctx context.Context, tx *sql.Tx, groupID, linkID, sessionID, action string, now time.Time) error {
	actor := "admin"
	if sessionID != "" {
		actor = "group_review"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO management_audit(id,group_id,actor_kind,actor_id,action,at,after_state) VALUES($1,$2,$3,$4,$5,$6,$7)`, newUUID(now), groupID, actor, sessionID, action, s.timestamp(now), `{"link_id":"`+linkID+`"}`); err != nil {
		return fmt.Errorf("audit group review: %w", err)
	}
	return nil
}
