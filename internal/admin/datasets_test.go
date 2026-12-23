package admin

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestDatasetManagementAuthorizationAndVersions(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "datasets.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service := NewService(Config{}, store)
	room, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000033", storage.ManagedRoomInput{Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	owner := storage.FileOwner{Scope: "room", ID: room.ID, Principal: storage.Principal{Kind: storage.PrincipalAdmin}}
	denied := owner
	denied.Principal.Kind = "reviewer"
	if _, err := service.PutFile(t.Context(), denied, "data", strings.NewReader("x"), ""); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("room reviewer mutated files %v", err)
	}
	info, err := service.PutFile(t.Context(), owner, "data", strings.NewReader("x"), "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := service.ListFiles(t.Context(), owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("list %+v %v", items, err)
	}
	got, body, err := service.GetFile(t.Context(), owner, "data")
	if err != nil || string(body) != "x" || got.Version != info.Version {
		t.Fatalf("read %+v %q %v", got, body, err)
	}
	if _, err := service.PutFile(t.Context(), owner, "data", strings.NewReader("changed"), ""); !errors.Is(err, storage.ErrFileVersion) {
		t.Fatalf("unconditional replacement %v", err)
	}
	if err := service.DeleteFile(t.Context(), owner, "data", ""); !errors.Is(err, storage.ErrFileVersion) {
		t.Fatalf("unconditional deletion %v", err)
	}
	if err := service.DeleteFile(t.Context(), owner, "data", info.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.GetFile(t.Context(), owner, "data"); !errors.Is(err, storage.ErrFileNotFound) {
		t.Fatalf("deleted data readable %v", err)
	}
	owner.ID = "bad-id"
	if _, err := service.ListFiles(t.Context(), owner); !errors.Is(err, storage.ErrRoomNotFound) {
		t.Fatalf("malformed owner %v", err)
	}
}
