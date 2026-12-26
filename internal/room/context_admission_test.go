package room_test

import (
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/runtimeconfig"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestContextBudgetRequiresClientOwnership(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "context-admission.db")
	cfg.ContextTrackingEnabled = true
	cfg.RoomDefaults.ContextTrackingEnabled = true
	cfg.Protection.Limits.Telemetry = config.Rate{PerMinute: 0.01, Burst: 1}
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	runtime := runtimeconfig.New(cfg, zap.NewNop(), repo)
	if err := runtime.Refresh(t.Context(), "startup"); err != nil {
		t.Fatal(err)
	}
	service, err := room.NewService(room.Config{Runtime: runtime, Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	const alias = "protected-context"
	_, owner, err := service.Create(t.Context(), room.CreateRequest{Alias: alias, DisplayName: "Owner"}, "owner-ip")
	if err != nil {
		t.Fatal(err)
	}
	_, guest, err := service.Enter(t.Context(), alias, "", "guest-ip", room.JoinRequest{DisplayName: "Guest"}, false)
	if err != nil {
		t.Fatal(err)
	}
	client, err := service.Bootstrap(t.Context(), alias, guest)
	if err != nil {
		t.Fatal(err)
	}
	signal := history.ContextSignal{ClientID: client.ClientID, Sequence: 1, Initial: true}
	for _, credential := range []string{"invalid-session", owner} {
		if err := service.RecordContext(t.Context(), collaboration.Actor{Alias: alias, Token: access.Hash(credential)}, signal); err == nil {
			t.Fatal("foreign context accepted")
		}
	}
	if err := service.RecordContext(t.Context(), collaboration.Actor{Alias: alias, Token: access.Hash(guest)}, signal); err != nil {
		t.Fatalf("spoofed requests consumed rightful client's budget: %v", err)
	}
}
