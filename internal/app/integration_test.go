package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestRestartAndRestore(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.PublicURL = "http://localhost"
	t.Run("sqlite", func(t *testing.T) {
		cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "primary.db")
		db := openTestDatabase(t, cfg)
		token := checkRestart(t, cfg, db)
		cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "restored.db")
		if _, err := db.ExecContext(t.Context(), "VACUUM INTO ?", cfg.Database.SQLitePath); err != nil {
			t.Fatal(err)
		}
		verifyRestoredApp(t, cfg, openTestDatabase(t, cfg), token)
	})
	t.Run("postgres", func(t *testing.T) {
		cfg.Database.Driver = "postgres"
		checkPostgresRestore(t, cfg)
	})
}

func checkRestart(t *testing.T, cfg config.Config, db *sql.DB) string {
	t.Helper()
	// Runtime security policy must load before HTTP starts; an uninitialized
	// database is migrated explicitly before this restart/restore exercise.
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	url, stop := startTestApp(t, cfg, db)
	testRequest(t, url, http.MethodGet, "/healthz", "", "", http.StatusOK, nil)
	testRequest(t, url, http.MethodGet, "/readyz", "", "", http.StatusOK, nil)
	token := writeInitialDocument(t, url)
	stop()
	verifyRestoredApp(t, cfg, db, token)
	return token
}

func verifyRestoredApp(t *testing.T, cfg config.Config, db *sql.DB, token string) {
	t.Helper()
	url, stop := startTestApp(t, cfg, db)
	defer stop()
	checkRestoredDocument(t, url, token)
}

func checkPostgresRestore(t *testing.T, cfg config.Config) {
	t.Helper()
	dsn := os.Getenv("POTAMPAD_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POTAMPAD_TEST_POSTGRES_DSN requires a disposable PostgreSQL server")
	}
	driverConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL DSN")
	}
	control := stdlib.OpenDB(*driverConfig)
	t.Cleanup(func() { _ = control.Close() })
	name := "potam_restore_" + strings.ToLower(rand.Text())
	primary := createTestPostgresDB(t, control, driverConfig, name, "")
	token := checkRestart(t, cfg, primary)
	if err := primary.Close(); err != nil {
		t.Fatal(err)
	}
	restored := createTestPostgresDB(t, control, driverConfig, name+"_copy", name)
	verifyRestoredApp(t, cfg, restored, token)
}

func createTestPostgresDB(t *testing.T, control *sql.DB, base *pgx.ConnConfig, name, template string) *sql.DB {
	t.Helper()
	identifier := pgx.Identifier{name}.Sanitize()
	query := strings.Join([]string{"CREATE DATABASE", identifier}, " ")
	if template != "" {
		query += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	if _, err := control.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
	cfg := base.Copy()
	cfg.Database = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		_ = db.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := control.ExecContext(ctx, "DROP DATABASE "+identifier); err != nil {
			t.Error(err)
		}
	})
	return db
}

func openTestDatabase(t *testing.T, cfg config.Config) *sql.DB {
	t.Helper()
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func startTestApp(t *testing.T, cfg config.Config, db *sql.DB) (string, func()) {
	t.Helper()
	core, observed := observer.New(zap.InfoLevel)
	a := fx.New(serverComponents(), fx.Supply(cfg, zap.New(core), db), fx.NopLogger)
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	stop := syncTestStop(t, a.Stop)
	messages := observed.FilterMessage("HTTP listening").All()
	if len(messages) != 1 {
		t.Fatal("server did not report its listening address")
	}
	host, ok := messages[0].ContextMap()["address"].(string)
	if !ok {
		t.Fatal("invalid listening address")
	}
	return "http://" + host, stop
}

func writeInitialDocument(t *testing.T, url string) string {
	t.Helper()
	var created struct{ Session struct{ Token string } }
	testRequest(t, url, http.MethodPost, "/api/v1/rooms",
		`{"alias":"restore-demo","display_name":"Alex","session_mode":"bearer"}`, "", http.StatusCreated, &created)
	const roomPath = "/api/v1/rooms/restore-demo"
	var client struct {
		ID string `json:"client_id"`
	}
	testRequest(t, url, http.MethodPost, roomPath+"/clients", "", created.Session.Token, http.StatusCreated, &client)
	update := fmt.Sprintf(`{"protocol_version":1,"base_revision":0,"batch_id":"019b3f00-0000-7000-8000-000000000033","client_id":%q,"updates":[{"changes":[[0,"persisted"]]}]}`, client.ID)
	testRequest(t, url, http.MethodPost, roomPath+"/updates", update, created.Session.Token, http.StatusOK, nil)
	return created.Session.Token
}

func checkRestoredDocument(t *testing.T, url, token string) {
	t.Helper()
	var doc struct {
		Text     string
		Revision int
		EventSeq int `json:"event_seq"`
	}
	testRequest(t, url, http.MethodGet, "/readyz", "", "", http.StatusOK, nil)
	testRequest(t, url, http.MethodGet, "/api/v1/rooms/restore-demo/document",
		"", token, http.StatusOK, &doc)
	if doc.Text != "persisted" || doc.Revision != 1 || doc.EventSeq != 2 {
		t.Fatalf("restore lost document head: %+v", doc)
	}
}

func testRequest(t *testing.T, url, method, path, body, token string, want int, dst any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Close = true
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		t.Fatalf("%s %s: got %d want %d", method, path, resp.StatusCode, want)
	}
	if dst == nil {
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		t.Fatal(err)
	}
}

func syncTestStop(t *testing.T, stop func(context.Context) error) func() {
	t.Helper()
	shutdown := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := stop(ctx); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(shutdown)
	return shutdown
}
