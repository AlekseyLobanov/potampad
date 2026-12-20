package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestArchiveMaintenance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	database := filepath.Join(t.TempDir(), "archive.db")
	writeConfig := func(events, activeSnapshots bool) {
		t.Helper()
		content := fmt.Sprintf("[database]\ndriver='sqlite'\nsqlite_path=%q\n[archive]\nevents=%t\nactive_snapshots=%t\n", database, events, activeSnapshots)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(false, false)
	if err := Archive(t.Context(), path, false); err == nil {
		t.Fatal("maintenance must check migrations")
	}
	if err := Migrate(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if err := Archive(t.Context(), path, false); !errors.Is(err, errArchiveDisabled) {
		t.Fatalf("compact without formats: %v", err)
	}
	writeConfig(true, false)
	if err := Archive(t.Context(), path, true); !errors.Is(err, errArchiveEnabled) {
		t.Fatalf("restore with an enabled writer: %v", err)
	}
	if err := Archive(t.Context(), path, false); err != nil {
		t.Fatal(err)
	}
	writeConfig(false, true)
	if err := Archive(t.Context(), path, true); !errors.Is(err, errArchiveEnabled) {
		t.Fatalf("restore with active snapshot writer: %v", err)
	}
	if err := Archive(t.Context(), path, false); !errors.Is(err, errArchiveDisabled) {
		t.Fatalf("compact with only active snapshots enabled: %v", err)
	}
	writeConfig(false, false)
	if err := Archive(t.Context(), path, true); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveWorker(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.PublicURL = "http://localhost"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "archive.db")
	db := openTestDatabase(t, cfg)
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	url, stop := startTestApp(t, cfg, db)
	defer stop()
	token := writeInitialDocument(t, url)
	testRequest(t, url, http.MethodPost, "/api/v1/rooms/restore-demo/close", "", token, http.StatusOK, nil)
	cfg.Archive.Events = true
	cfg.Archive.Interval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go sweepArchive(ctx, storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db), cfg.Archive, zap.NewNop(), done)
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var archived int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_archive_progress WHERE events_done").Scan(&archived); err != nil {
			t.Fatal(err)
		}
		if archived == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("archive worker did not report completed work")
}
