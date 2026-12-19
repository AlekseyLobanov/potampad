package app

import (
	"context"
	"path/filepath"
	"testing"

	"example.com/potampad/backend/internal/config"
	"example.com/potampad/backend/internal/storage"
	"go.uber.org/zap"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	cfg := config.Config{Server: config.Server{Listen: "127.0.0.1:0"}, Database: config.Database{Driver: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "test.db"), AutoMigrate: true}}
	db, err := storage.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	a := New(cfg, zap.NewNop(), db)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}
