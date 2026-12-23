package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupRetentionLifecycleStartup(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "groups.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	s := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	id := "019b3f00-0000-7000-8000-000000000001"
	group, err := s.CreateRoomGroup(t.Context(), actor, id, storage.GroupInput{Title: "Resume"})
	if err != nil {
		t.Fatal(err)
	}
	key := "019b3f00-0000-7000-8000-000000000002"
	in := storage.DeleteGroupInput{ConfirmID: group.ID}
	if err := s.DeleteManagedGroup(t.Context(), actor, group.ID, key, in); err != nil {
		t.Fatal(err)
	}
	restarted := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go sweepRetention(ctx, restarted, presence.NewService(), realtime.NewHub(), zap.NewNop(), done)
	wait, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var n int
		if err := db.QueryRowContext(wait, "SELECT COUNT(*) FROM room_groups").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		select {
		case <-wait.Done():
			t.Fatal("startup waited for minute tick")
		case <-tick.C:
		}
	}
	if err := restarted.DeleteManagedGroup(t.Context(), actor, group.ID, key, in); err != nil {
		t.Fatalf("receipt lost on startup %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-wait.Done():
		t.Fatal("retention did not stop")
	}
}
