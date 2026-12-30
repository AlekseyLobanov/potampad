package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func TestGroupReviewTTL(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkGroupReviewTTL(t, driver)
		})
	}
}

func checkGroupReviewTTL(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, _, group := seatRoom(t, driver, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	defaultLink, _, err := s.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: "default"})
	if err != nil || !defaultLink.ExpiresAt.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("default expiry: %v %v", defaultLink.ExpiresAt, err)
	}
	for _, ttl := range []time.Duration{24 * time.Hour, 30 * 24 * time.Hour} {
		expiry := now.Add(ttl)
		link, secret, err := s.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: "explicit", ExpiresAt: &expiry})
		if err != nil || !link.ExpiresAt.Equal(expiry) {
			t.Fatalf("explicit expiry: %v %v", link.ExpiresAt, err)
		}
		session, token, err := s.ExchangeGroupReviewLink(ctx, link.ID, secret)
		if err != nil || !session.ExpiresAt.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("session expiry: %v %v", session.ExpiresAt, err)
		}
		scope := GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}}
		if err := s.RevokeGroupReviewLink(ctx, group.ID, link.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReviewGroupOverview(ctx, scope, "15m"); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("revoked session: %v", err)
		}
		if _, _, err := s.ExchangeGroupReviewLink(ctx, link.ID, secret); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("revoked exchange: %v", err)
		}
	}
	tooLong := now.Add(30*24*time.Hour + time.Second)
	if _, _, err := s.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: "invalid", ExpiresAt: &tooLong}); !errors.Is(err, collaboration.ErrInvalidRequest) {
		t.Fatalf("over limit: %v", err)
	}
}

func TestGroupReviewSessionRenewal(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkGroupReviewSessionRenewal(t, driver)
		})
	}
}

func checkGroupReviewSessionRenewal(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, _, group := seatRoom(t, driver, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	expiry := now.Add(30 * 24 * time.Hour)
	link, secret, err := s.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: "month", ExpiresAt: &expiry})
	if err != nil {
		t.Fatal(err)
	}
	session, token, err := s.ExchangeGroupReviewLink(ctx, link.ID, secret)
	if err != nil {
		t.Fatal(err)
	}
	scope := GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}}
	now = session.ExpiresAt
	if _, err := s.ReviewGroupOverview(ctx, scope, "15m"); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("expired session accepted: %v", err)
	}
	if _, _, err := s.ExchangeGroupReviewLink(ctx, link.ID, secret); err != nil {
		t.Fatalf("valid link could not be exchanged again: %v", err)
	}
	now = expiry
	if _, _, err := s.ExchangeGroupReviewLink(ctx, link.ID, secret); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("expired link accepted: %v", err)
	}
	groupExpiry := now.Add(2 * time.Hour)
	short, err := s.CreateRoomGroup(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), GroupInput{Title: "short", ExpiresAt: &groupExpiry})
	if err != nil {
		t.Fatal(err)
	}
	requested := now.Add(30 * 24 * time.Hour)
	link, secret, err = s.CreateGroupReviewLink(ctx, short.ID, GroupReviewLinkInput{Label: "capped", ExpiresAt: &requested})
	if err != nil || !link.ExpiresAt.Equal(groupExpiry) {
		t.Fatalf("group cap: %v %v", link.ExpiresAt, err)
	}
	session, token, err = s.ExchangeGroupReviewLink(ctx, link.ID, secret)
	if err != nil || !session.ExpiresAt.Equal(groupExpiry) {
		t.Fatalf("session group cap: %v %v", session.ExpiresAt, err)
	}
	now = groupExpiry
	scope.Credential = &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}
	if _, err := s.ReviewGroupOverview(ctx, scope, "15m"); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("expired group session accepted: %v", err)
	}
}
