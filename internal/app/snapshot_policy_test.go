package app

import (
	"crypto/rand"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestRoomPolicyDefaultsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	database := filepath.Join(t.TempDir(), "policy.db")
	load := func(t *testing.T, interval, window int) config.Config {
		t.Helper()
		value := fmt.Sprintf(`
[server]
listen = '127.0.0.1:0'
public_url = 'http://localhost'
[database]
driver = 'sqlite'
sqlite_path = %q
[archive]
active_snapshots = true
[room_defaults.sync]
batch_interval = '%dms'
[room_defaults.history]
snapshot_every_revisions = %d
`, database, window, interval)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			old := load(t, 3, 350)
			newer := load(t, 5, 400)
			old.Database.Driver, newer.Database.Driver = driver, driver
			db := openPolicyDatabase(t, old)
			if err := storage.Migrate(t.Context(), db, driver); err != nil {
				t.Fatal(err)
			}
			checkRoomPolicyRestart(t, db, old, newer)
		})
	}
}

func openPolicyDatabase(t *testing.T, cfg config.Config) *sql.DB {
	t.Helper()
	if cfg.Database.Driver == "sqlite" {
		return openTestDatabase(t, cfg)
	}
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
	return createTestPostgresDB(t, control, driverConfig, "potam_policy_"+strings.ToLower(rand.Text()), "")
}

func checkRoomPolicyRestart(t *testing.T, db *sql.DB, cfg, next config.Config) {
	t.Helper()
	address, stop := startTestApp(t, cfg, db)
	older := newSnapshotPolicyRoom(t, address, "snapshots-older")
	checkSnapshotPolicy(t, address, older, 3, 350)
	pushPolicyEdits(t, address, older, 0, 6)
	stop()

	address, stop = startTestApp(t, next, db)
	defer stop()
	checkSnapshotPolicy(t, address, older, 3, 350)
	newer := newSnapshotPolicyRoom(t, address, "snapshots-newer")
	checkSnapshotPolicy(t, address, newer, 5, 400)
	pushPolicyEdits(t, address, older, 6, 11)
	pushPolicyEdits(t, address, newer, 0, 11)
	checkSnapshotPolicyHistory(t, db, address, older, []int{0, 3, 6, 9, 11})
	checkSnapshotPolicyHistory(t, db, address, newer, []int{0, 5, 10, 11})
}

type snapshotPolicyRoom struct {
	path, id, token, client string
}

func newSnapshotPolicyRoom(t *testing.T, address, alias string) snapshotPolicyRoom {
	t.Helper()
	const rooms = "/api/v1/rooms"
	var created struct {
		Room    struct{ ID string }
		Session struct{ Token string }
	}
	testRequest(t, address, http.MethodPost, rooms,
		fmt.Sprintf(`{"alias":%q,"display_name":"Owner","session_mode":"bearer"}`, alias), "", http.StatusCreated, &created)
	var client struct {
		ID string `json:"client_id"`
	}
	path := rooms + "/" + alias
	testRequest(t, address, http.MethodPost, path+"/clients", "", created.Session.Token, http.StatusCreated, &client)
	return snapshotPolicyRoom{path: path, id: created.Room.ID, token: created.Session.Token, client: client.ID}
}

func checkSnapshotPolicy(t *testing.T, address string, room snapshotPolicyRoom, interval, window int) {
	t.Helper()
	var policy struct {
		History struct {
			Interval int `json:"snapshot_every_revisions"`
		}
		Sync struct {
			Window int `json:"batch_interval_ms"`
		}
	}
	testRequest(t, address, http.MethodGet, room.path+"/settings", "", room.token, http.StatusOK, &policy)
	if policy.History.Interval != interval || policy.Sync.Window != window {
		t.Fatalf("effective room policy: got K=%d and window=%d; want K=%d and window=%d",
			policy.History.Interval, policy.Sync.Window, interval, window)
	}
}

const policySnapshotPrefixSize = 4096

func pushPolicyEdits(t *testing.T, address string, room snapshotPolicyRoom, from, to int) {
	t.Helper()
	updates := make([]string, 0, to-from)
	for revision := from; revision < to; revision++ {
		if revision == 0 {
			updates = append(updates, fmt.Sprintf(`{"changes":[[0,%q]]}`, strings.Repeat("x", policySnapshotPrefixSize)+"a"))
		} else {
			updates = append(updates, fmt.Sprintf(`{"changes":[%d,[0,"a"]]}`, policySnapshotPrefixSize+revision))
		}
	}
	body := fmt.Sprintf(`{"protocol_version":1,"base_revision":%d,"batch_id":"019b3f00-0000-7000-8000-%012d","client_id":%q,"updates":[%s]}`,
		from, from+1, room.client, strings.Join(updates, ","))
	testRequest(t, address, http.MethodPost, room.path+"/updates", body, room.token, http.StatusOK, nil)
}

func checkSnapshotPolicyHistory(t *testing.T, db *sql.DB, address string, room snapshotPolicyRoom, expected []int) {
	t.Helper()
	testRequest(t, address, http.MethodPost, room.path+"/close", "", room.token, http.StatusOK, nil)
	rows, err := db.QueryContext(t.Context(), "SELECT revision,archived_size FROM snapshots WHERE room_id=$1 ORDER BY revision", room.id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var revisions []int
	for rows.Next() {
		var revision int
		var archived sql.NullInt64
		if err := rows.Scan(&revision, &archived); err != nil {
			t.Fatal(err)
		}
		intermediate := revision > 0 && revision < 11
		if archived.Valid != intermediate || (intermediate && archived.Int64 != int64(policySnapshotPrefixSize+revision)) {
			t.Fatalf("snapshot %d: unexpected archive size %+v", revision, archived)
		}
		revisions = append(revisions, revision)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(revisions, expected) {
		t.Fatalf("snapshot revisions %v; want %v", revisions, expected)
	}
	for revision := range 12 {
		var doc struct {
			Text     string
			Revision int
		}
		testRequest(t, address, http.MethodGet, fmt.Sprintf("%s/history/revisions/%d", room.path, revision), "", room.token, http.StatusOK, &doc)
		var text string
		if revision > 0 {
			text = strings.Repeat("x", policySnapshotPrefixSize) + strings.Repeat("a", revision)
		}
		if doc.Revision != revision || doc.Text != text {
			t.Fatalf("wrong replay for revision %d: %+v", revision, doc)
		}
	}
	var exported struct {
		Final export.Document `json:"final_document"`
	}
	testRequest(t, address, http.MethodGet, room.path+"/history/export", "", room.token, http.StatusOK, &exported)
	if exported.Final.Revision != 11 || exported.Final.Text != strings.Repeat("x", policySnapshotPrefixSize)+strings.Repeat("a", 11) {
		t.Fatalf("wrong exported final document: %+v", exported.Final)
	}
}
