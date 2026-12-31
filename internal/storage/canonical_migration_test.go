package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"
)

func TestCanonicalEditMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openCanonicalMigrationDB(t, driver)
			ctx := t.Context()
			store := NewRooms(driver, zap.NewNop(), db)
			svc := collaboration.NewService(store)
			in := roomInput("migration-" + newUUID(time.Now()))
			room, err := store.Create(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			owner := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			guest := collaboration.Actor{Alias: in.Alias, Token: access.Hash("migration-guest")}
			if _, err := store.Join(ctx, JoinInput{Alias: in.Alias, DisplayName: "Guest", Token: guest.Token}); err != nil {
				t.Fatal(err)
			}
			_, ownerClient, err := store.Bootstrap(ctx, owner.Alias, owner.Token)
			if err != nil {
				t.Fatal(err)
			}
			_, guestClient, err := store.Bootstrap(ctx, guest.Alias, guest.Token)
			if err != nil {
				t.Fatal(err)
			}
			request := editRequest(ownerClient, `[[0,"A😀"]]`)
			request.DeliveryHint = "backlog"
			first, err := svc.PushBatch(ctx, owner, request)
			if err != nil {
				t.Fatal(err)
			}

			checkEditMigrationRoundTrip(t, db, driver, room.ID, first.EventSeq)
			if duplicate, err := svc.PushBatch(ctx, owner, request); err != nil || duplicate != first {
				t.Fatalf("retry after migration: %+v, %v", duplicate, err)
			}
			checkMigratedHistory(t, store, svc, owner, guest, guestClient, first.EventSeq)
		})
	}
}

func checkMigratedHistory(t *testing.T, store *Rooms, svc *collaboration.Service, owner, guest collaboration.Actor, guestClient string, firstSeq int64) {
	t.Helper()
	ctx := t.Context()
	second, err := svc.PushBatch(ctx, guest, editRequest(guestClient, `[[0,"b"]]`))
	if err != nil || second.OriginalBaseRevision != 0 || second.BaseRevision != 1 || second.LastRevision != 2 {
		t.Fatalf("rebase across migration: %+v, %v", second, err)
	}
	result, err := store.ReviewHistory(ctx, owner, history.Query{View: history.RevisionsView, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	page, ok := result.(history.RevisionsPage)
	if !ok || len(page.Revisions) != 2 || page.Revisions[0].EventSeq != firstSeq || page.Revisions[1].EventSeq != second.EventSeq {
		t.Fatalf("review after migration: %+v", result)
	}
	cut, err := store.ReadExport(ctx, owner)
	if err != nil || cut.Final.Text != "A😀b" || cut.Final.Revision != 2 {
		t.Fatalf("export after migration: %+v, %v", cut.Final, err)
	}
}

func checkEditMigrationRoundTrip(t *testing.T, db *sql.DB, driver, roomID string, seq int64) {
	t.Helper()
	ctx := t.Context()
	const previousVersion = 6
	if err := MigrateTo(ctx, db, driver, previousVersion, false); err != nil {
		t.Fatal(err)
	}
	var restored, canonical string
	if err := db.QueryRowContext(ctx, `
SELECT b.updates, e.payload->'updates' FROM edit_batches b
JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
WHERE b.room_id=$1 AND b.event_seq=$2`, roomID, seq).Scan(&restored, &canonical); err != nil {
		t.Fatal(err)
	}
	var edits []collaboration.Edit
	if err := json.Unmarshal([]byte(restored), &edits); err != nil || len(edits) != 1 || edits[0].InputKind != "typing" || restored != canonical {
		t.Fatalf("rollback restored %s, expected %s: %v", restored, canonical, err)
	}
	const legacyUpdate = "UPDATE edit_batches SET updates=$1 WHERE room_id=$2 AND event_seq=$3"
	if _, err := db.ExecContext(ctx, legacyUpdate, "[]", roomID, seq); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db, driver); err == nil || !strings.Contains(err.Error(), "matching_edit_updates") {
		t.Fatalf("migration must reject divergent copies: %v", err)
	}
	if err := CheckReady(ctx, db, driver); !errors.Is(err, errMigrationRequired) {
		t.Fatalf("failed migration advanced readiness: %v", err)
	}
	if _, err := db.ExecContext(ctx, legacyUpdate, restored, roomID, seq); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db, driver); err != nil {
		t.Fatal(err)
	}
	if err := CheckReady(ctx, db, driver); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT updates FROM edit_batches WHERE 1=0")
	if err == nil {
		_ = rows.Close()
		t.Fatal("duplicate updates column survived migration")
	}
}

func openCanonicalMigrationDB(tb testing.TB, driver string) *sql.DB {
	tb.Helper()
	if driver == "sqlite" {
		return openFreshRoomContractDB(tb, driver)
	}
	dsn := os.Getenv("POTAMPAD_TEST_POSTGRES_DSN")
	if dsn == "" {
		tb.Skip("POTAMPAD_TEST_POSTGRES_DSN requires a disposable PostgreSQL database")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		tb.Fatal(err)
	}
	admin, err := Open(tb.Context(), config.Database{Driver: driver, DSN: dsn})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = admin.Close() })
	schema := pgx.Identifier{"migration_" + newUUID(time.Now())}.Sanitize()
	if _, err := admin.ExecContext(tb.Context(), "CREATE SCHEMA "+schema); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			tb.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	tb.Cleanup(func() { _ = db.Close() })
	for range 2 {
		if err := Migrate(tb.Context(), db, driver); err != nil {
			tb.Fatal(err)
		}
	}
	return db
}
