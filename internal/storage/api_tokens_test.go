package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"go.uber.org/zap"
)

func TestAPITokenBoundary(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkAPITokenBoundary(t, driver)
		})
	}
}

func TestAPITokenLastUsed(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkAPITokenLastUsed(t, driver)
		})
	}
}

func checkAPITokenBoundary(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	expiry := now.Add(time.Hour)
	token, raw, err := store.CreateAPIToken(t.Context(), " operator ", &expiry, now)
	if err != nil {
		t.Fatal(err)
	}
	if token.Label != "operator" {
		t.Fatalf("label not normalized: %q", token.Label)
	}
	p, err := store.AuthenticateAPI(t.Context(), raw, now)
	if err != nil || p.Kind != "api" || p.ID != token.ID {
		t.Fatalf("principal: %+v %v", p, err)
	}
	for _, at := range []time.Time{expiry, expiry.Add(time.Second)} {
		if _, err := store.AuthenticateAPI(t.Context(), raw, at); !errors.Is(err, access.ErrAPIRequired) {
			t.Fatalf("expired token accepted at %s: %v", at, err)
		}
	}
	if _, err := store.AuthenticateAPI(t.Context(), raw, expiry.Add(-time.Microsecond)); err != nil {
		t.Fatalf("token expired early: %v", err)
	}
	disabled := true
	if err := store.ChangeAPIToken(t.Context(), token.ID, &disabled, now); err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(t.Context(), roomInput("api-recheck"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ManagementReviewerLink(t.Context(), created.ID, p, raw, now); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("revocation not checked before write: %v", err)
	}
	var grants int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM reviewer_grants WHERE room_id=$1", created.ID).Scan(&grants); err != nil || grants != 1 {
		t.Fatalf("revoked actor wrote a grant: %d %v", grants, err)
	}
}

func checkAPITokenLastUsed(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_, raw, err := store.CreateAPIToken(t.Context(), "operator", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{0, 59 * time.Second, time.Minute} {
		if _, err := store.AuthenticateAPI(t.Context(), raw, now.Add(offset)); err != nil {
			t.Fatal(err)
		}
		tokens, err := store.ListAPITokens(t.Context(), "", 50)
		if err != nil {
			t.Fatal(err)
		}
		want := now
		if offset == time.Minute {
			want = now.Add(time.Minute)
		}
		if len(tokens) != 1 || tokens[0].LastUsedAt == nil || !tokens[0].LastUsedAt.Equal(want) {
			t.Fatalf("last_used at %s: %+v", offset, tokens)
		}
	}
	for _, label := range []string{"", " ", strings.Repeat("x", 201)} {
		if _, _, err := store.CreateAPIToken(t.Context(), label, nil, now); err == nil {
			t.Fatal("invalid label accepted")
		}
	}
}
