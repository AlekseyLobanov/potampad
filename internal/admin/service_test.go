package admin

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestAdminScopes(t *testing.T) {
	now := time.Now()
	cfg := Config{Token: "test-configured-admin-secret"}
	svc := NewService(cfg, nil)
	if _, _, err := svc.Login("wrong", "browser", now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("invalid token authenticated: %v", err)
	}
	session, token, err := svc.Login(cfg.Token, "browser", now)
	if err != nil || token == "" || strings.Contains(token, cfg.Token) || !session.ExpiresAt.After(now) {
		t.Fatalf("invalid admin login: %v", err)
	}
	if _, err := svc.Session(token, now); err != nil {
		t.Fatal(err)
	}
	if _, err := NewService(cfg, nil).Session(token, now); !errors.Is(err, ErrSessionRequired) {
		t.Fatalf("session survived process restart: %v", err)
	}
	if _, err := svc.Session(token, session.ExpiresAt); !errors.Is(err, ErrSessionRequired) {
		t.Fatalf("expired admin session accepted: %v", err)
	}
	_, token, err = svc.Login(cfg.Token, "browser", now)
	if err != nil {
		t.Fatal(err)
	}
	svc.Logout(token)
	if _, err := svc.Session(token, now); !errors.Is(err, ErrSessionRequired) {
		t.Fatalf("admin logout did not revoke session: %v", err)
	}
	if _, _, err := NewService(Config{}, nil).Login(cfg.Token, "browser", now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("disabled admin session accepted: %v", err)
	}
}

func TestRoomAndDefaults(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Admin.Token = "test-configured-admin-secret"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "admin.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service := NewService(Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	checkDefaults(t, service)
	checkRoomAccess(t, store, service)
}

func checkDefaults(t *testing.T, service *Service) {
	t.Helper()
	ctx := t.Context()
	const interval = "room_defaults.sync.batch_interval"
	const secretLength = "reviewer.secret_length"
	actual, err := service.Settings(ctx)
	if err != nil || actual.Values[interval] != int64(250) || actual.BaseValues[interval] != int64(250) || actual.BaseSources[interval] != "toml" {
		t.Fatalf("read administrator settings: %+v %v", actual, err)
	}
	updated, err := service.PatchSettings(ctx, actual.Version, settings.Overrides{
		secretLength: json.RawMessage("30"),
		interval:     json.RawMessage("250"),
	})
	if err != nil || updated.Values[secretLength] != 30 || updated.Sources[secretLength] != "admin" ||
		updated.BaseValues[secretLength] != actual.Values[secretLength] || updated.BaseSources[secretLength] != actual.Sources[secretLength] ||
		updated.Values[interval] != updated.BaseValues[interval] || updated.Sources[interval] != "admin" {
		t.Fatalf("patch administrator settings: %+v %v", updated, err)
	}
	if _, err := service.PatchSettings(ctx, actual.Version, settings.Overrides{}); !errors.Is(err, collaboration.ErrStateConflict) {
		t.Fatalf("concurrent settings patch: %v", err)
	}
	if _, err := service.PatchSettings(ctx, updated.Version, settings.Overrides{secretLength: json.RawMessage("10")}); !errors.Is(err, ErrInvalidSettings) {
		t.Fatalf("invalid settings patch: %v", err)
	}
	reset, err := service.PatchSettings(ctx, updated.Version, settings.Overrides{secretLength: json.RawMessage("null")})
	if err != nil || reset.Values[secretLength] != reset.BaseValues[secretLength] || reset.Sources[secretLength] != reset.BaseSources[secretLength] {
		t.Fatalf("reset administrator settings: %+v %v", reset, err)
	}
}

func checkRoomAccess(t *testing.T, store *storage.Rooms, service *Service) {
	t.Helper()
	ctx := t.Context()
	for _, alias := range []string{"demo-one", "demo-two"} {
		if _, err := store.Create(ctx, storage.CreateInput{
			Alias: alias, DisplayName: "Creator", SessionTTL: time.Hour,
			SessionDigest: access.Hash(alias), Policy: settings.DefaultPolicy(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	live := presence.NewService()
	page, err := service.Rooms(ctx, "demo-", "", 1, storage.AdminRoomOrder{}, live, now)
	if err != nil || len(page.Rooms) != 1 || page.NextCursor == nil {
		t.Fatalf("room listing: %+v %v", page, err)
	}
	second, err := service.Rooms(ctx, "", *page.NextCursor, 1, storage.AdminRoomOrder{}, live, now)
	if err != nil || len(second.Rooms) != 1 || second.NextCursor != nil || page.Rooms[0].ID == second.Rooms[0].ID {
		t.Fatalf("room listing next page: %+v %v", second, err)
	}
	id := page.Rooms[0].ID
	grant, token, err := service.Review(ctx, id, Session{ExpiresAt: now.Add(time.Minute)})
	if err != nil || grant.Session.Rights.CanEdit || !grant.Session.Rights.CanReview || token == "" {
		t.Fatalf("delegate review: %+v %v", grant, err)
	}
	if removed, err := service.DeleteRoom(ctx, id); err != nil || removed != grant.Room.Alias {
		t.Fatalf("remove room: %q %v", removed, err)
	}
}
