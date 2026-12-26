package admin

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestAPITokenLifecycleAndGlobalExport(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "admin-api.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service := NewService(Config{Token: "test-admin", ResolveSettings: cfg.ResolveSettings}, repo)
	created, err := repo.Create(t.Context(), storage.CreateInput{Alias: "api-service-export", DisplayName: "Owner", Language: "python", Policy: cfg.RoomDefaults, SessionTTL: time.Hour, SessionDigest: access.Hash("owner"), ReviewerDigest: access.Hash("review-secret")})
	if err != nil {
		t.Fatal(err)
	}
	token, raw, err := service.CreateAPIToken(t.Context(), "automation", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	principal, err := service.AuthenticateAPI(t.Context(), raw, time.Now())
	if err != nil || principal.ID != token.ID {
		t.Fatal(err)
	}
	tokens, err := service.ListAPITokens(t.Context(), "", 10)
	if err != nil || len(tokens) != 1 {
		t.Fatal("list", err)
	}
	secret, url, err := service.ManagementReviewerLink(t.Context(), created.ID, principal, raw, time.Now())
	if err != nil || secret == "" || !strings.Contains(url, "#reviewer=") {
		t.Fatal("review grant", err)
	}
	cut, err := service.ExportAsPrincipal(t.Context(), created.ID, principal, raw, time.Now())
	if err != nil || cut.RoomID != created.ID {
		t.Fatal("export", err)
	}
	disabled := true
	if err := service.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AuthenticateAPI(t.Context(), raw, time.Now()); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatal("revoked authentication", err)
	}
	if _, err := service.ExportAsPrincipal(t.Context(), created.ID, principal, raw, time.Now()); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatal("revoked export", err)
	}
	if _, _, err := service.ManagementReviewerLink(t.Context(), created.ID, principal, raw, time.Now()); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatal("revoked grant", err)
	}
	if err := service.ChangeAPIToken(t.Context(), token.ID, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkInvalidAPIInputs(t, service)
}

func checkInvalidAPIInputs(t *testing.T, service *Service) {
	t.Helper()
	if _, _, err := service.CreateAPIToken(t.Context(), "", nil, time.Now()); err == nil {
		t.Fatal("empty label accepted")
	}
	if _, err := service.ListAPITokens(t.Context(), "bad cursor", 10); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	if err := service.ChangeAPIToken(t.Context(), "invalid", nil, time.Now()); err == nil {
		t.Fatal("invalid id accepted")
	}
}
