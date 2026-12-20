package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	cfg.Database.AutoMigrate = true
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	a := fx.New(serverComponents(), fx.Supply(cfg, zap.NewNop(), db), fx.NopLogger)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}
