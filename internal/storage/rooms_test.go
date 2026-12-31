package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/testdb"
	"go.uber.org/zap"
)

func TestRoomContract(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			t.Run("sessions and editor ownership", func(t *testing.T) { checkSessions(t, store, db) })
			t.Run("concurrent alias reservation", func(t *testing.T) {
				checkRoomCreate(t, store, db)
			})
			t.Run("roll back room and reservation", func(t *testing.T) {
				checkRoomRollback(t, store, db)
			})
			t.Run("foreign keys and write lock", func(t *testing.T) {
				checkRoomLock(t, store, db, driver)
			})
		})
	}
}

var roomDatabaseTemplate testdb.Template

func openRoomContractDB(tb testing.TB, driver string) *sql.DB {
	tb.Helper()
	if driver == "postgres" {
		return openCanonicalMigrationDB(tb, driver)
	}
	cfg := config.Database{Driver: driver, SQLitePath: filepath.Join(tb.TempDir(), "contract.db")}
	if err := roomDatabaseTemplate.Copy(tb.Context(), cfg.SQLitePath, func(ctx context.Context, path string) error {
		db, err := Open(ctx, config.Database{Driver: driver, SQLitePath: path})
		if err != nil {
			return err
		}
		return errors.Join(migrateRoomContract(ctx, db, driver), db.Close())
	}); err != nil {
		tb.Fatal(err)
	}
	return openContractDatabase(tb, cfg)
}

func openFreshRoomContractDB(tb testing.TB, driver string) *sql.DB {
	tb.Helper()
	if driver == "postgres" {
		return openCanonicalMigrationDB(tb, driver)
	}
	cfg := config.Database{Driver: driver, SQLitePath: filepath.Join(tb.TempDir(), "contract.db")}
	db := openContractDatabase(tb, cfg)
	if err := migrateRoomContract(tb.Context(), db, driver); err != nil {
		tb.Fatal(err)
	}
	return db
}

func openContractDatabase(tb testing.TB, cfg config.Database) *sql.DB {
	tb.Helper()
	db, err := Open(tb.Context(), cfg)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	return db
}

func migrateRoomContract(ctx context.Context, db *sql.DB, driver string) error {
	for range 2 {
		if err := Migrate(ctx, db, driver); err != nil {
			return err
		}
	}
	return nil
}

func roomInput(name string) CreateInput {
	return CreateInput{
		Alias: name, Language: "python", DisplayName: "Creator",
		Policy: settings.DefaultPolicy(), ReviewerDigest: sha256.Sum256([]byte("review-" + name)),
		SessionDigest: sha256.Sum256([]byte("session-" + name)), SessionTTL: time.Hour,
	}
}

func checkRoomCreate(t *testing.T, store *Rooms, db *sql.DB) {
	t.Helper()
	name := "race-" + newUUID(time.Now())
	if reserved, err := store.AliasReserved(t.Context(), name); err != nil || reserved {
		t.Fatalf("new alias reserved: %v, %v", reserved, err)
	}
	in := roomInput(name)
	in.Policy.Presence.CursorIdleTimeout = 3500 * time.Millisecond
	var race sync.WaitGroup
	errs := make(chan error, 2)
	created := make(chan Room, 2)
	for _, tag := range []string{"a", "b"} {
		race.Go(func() {
			input := in
			input.SessionDigest = sha256.Sum256([]byte(name + tag))
			room, err := store.Create(t.Context(), input)
			errs <- err
			if err == nil {
				created <- room
			}
		})
	}
	race.Wait()
	close(errs)
	var won, conflicts int
	for err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrAliasTaken):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if won != 1 || conflicts != 1 {
		t.Fatalf("create successes = %d, conflicts = %d", won, conflicts)
	}
	if reserved, err := store.AliasReserved(t.Context(), name); err != nil || !reserved {
		t.Fatalf("created alias reserved: %v, %v", reserved, err)
	}
	room := <-created
	if room.Alias != name || room.EventSeq != 1 || room.Revision != 0 || !isV7(room.ID) || !isV7(room.ReviewerID) || !isV7(room.SessionID) {
		t.Fatalf("invalid room: %+v", room)
	}
	in.Policy.AllowedLanguages[0] = "changed"
	verifyInitialState(t, db, room)
}

func verifyInitialState(t *testing.T, db *sql.DB, room Room) {
	t.Helper()
	var raw []byte
	err := db.QueryRowContext(t.Context(), "SELECT policy_json FROM room_settings WHERE room_id=$1", room.ID).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var policy settings.Policy
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	if policy.AllowedLanguages[0] != "plaintext" || policy.SchemaVersion != settings.SchemaVersion {
		t.Fatalf("wrong policy snapshot: %+v", policy)
	}
	if policy.Presence.CursorIdleTimeout != 3500*time.Millisecond {
		t.Fatalf("cursor idle timeout wasn't saved with the room policy: %v", policy.Presence.CursorIdleTimeout)
	}
	var snapshots, head, creation int
	err = db.QueryRowContext(t.Context(), `
SELECT (SELECT COUNT(*) FROM snapshots WHERE room_id=$1 AND revision=0),
       (SELECT COUNT(*) FROM document_heads WHERE room_id=$1 AND revision=0 AND event_seq=1),
       (SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND seq=1 AND event_type='room.created')`, room.ID).Scan(&snapshots, &head, &creation)
	if err != nil || snapshots != 1 || head != 1 || creation != 1 {
		t.Fatalf("initial state: snapshot=%d head=%d event=%d err=%v", snapshots, head, creation, err)
	}
}

func checkRoomRollback(t *testing.T, store *Rooms, db *sql.DB) {
	t.Helper()
	in := roomInput("rollback-" + newUUID(time.Now()))
	if _, err := store.Create(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	in.Alias += "-retry"
	if _, err := store.Create(t.Context(), in); err == nil || errors.Is(err, ErrAliasTaken) {
		t.Fatalf("expected session digest collision: %v", err)
	}
	var count int
	err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM rooms WHERE alias=$1", in.Alias).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("partially committed room: %d %v", count, err)
	}
	in.SessionDigest = sha256.Sum256([]byte(in.Alias))
	if _, err := store.Create(t.Context(), in); err != nil {
		t.Fatalf("rolled-back alias was reserved: %v", err)
	}
}

func checkRoomLock(t *testing.T, store *Rooms, db *sql.DB, driver string) {
	t.Helper()
	ctx := t.Context()
	room, err := store.Create(ctx, roomInput("lock-"+newUUID(time.Now())))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.lockRoom(ctx, tx, room.ID); err != nil {
		t.Fatal(err)
	}
	second, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if driver == "sqlite" {
		assertSQLiteLock(ctx, t, second)
	} else {
		assertPostgresLock(ctx, t, second, room.ID)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	unknownID := newUUID(time.Now())
	if _, err := second.ExecContext(ctx, `
INSERT INTO snapshots(room_id, revision, content, created_at) VALUES($1, 0, '', $2)`, unknownID, time.Now().UTC()); err == nil {
		t.Fatal("foreign key enforced only on initial connection, or not at all")
	}
}

func assertSQLiteLock(ctx context.Context, t *testing.T, conn *sql.Conn) {
	t.Helper()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err == nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		t.Fatal("first SQLite transaction did not reserve the writer lock")
	}
}

func assertPostgresLock(ctx context.Context, t *testing.T, conn *sql.Conn, id string) {
	t.Helper()
	var value string
	err := conn.QueryRowContext(ctx, "SELECT id FROM rooms WHERE id=$1 FOR UPDATE NOWAIT", id).Scan(&value)
	if err == nil || !strings.Contains(err.Error(), "55P03") {
		t.Fatalf("expected PostgreSQL lock contention: %v", err)
	}
}

func isV7(id string) bool {
	return len(id) == 36 && id[14] == '7' && strings.ContainsRune("89ab", rune(id[19]))
}

func checkSessions(t *testing.T, store *Rooms, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	in := roomInput("session-" + newUUID(time.Now()))
	in.ResolvePolicy = func(overrides settings.Overrides) (settings.Policy, error) {
		return settings.Resolve(in.Policy, overrides)
	}
	room, err := store.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	guestToken := access.Hash("guest-" + room.ID)
	join := JoinInput{Alias: room.Alias, DisplayName: "Guest", Token: guestToken}
	guest, err := store.Join(ctx, join)
	if err != nil || !guest.Issued || guest.Session.Role != access.Participant {
		t.Fatalf("guest join: %v", err)
	}
	state, client, err := store.Bootstrap(ctx, room.Alias, guestToken)
	if err != nil || state.Document.EventSeq != 1 || client == "" {
		t.Fatalf("guest bootstrap: %v", err)
	}
	if _, err := store.CheckClient(ctx, room.Alias, client, guestToken); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CheckClient(ctx, room.Alias, client, in.SessionDigest); !errors.Is(err, access.ErrClientForbidden) {
		t.Fatalf("foreign editor client: %v", err)
	}
	checkSessionGrants(t, store, db, room, in, guest, join)
}

func checkSessionGrants(t *testing.T, store *Rooms, db *sql.DB, room Room, in CreateInput, guest Joined, join JoinInput) {
	t.Helper()
	ctx := t.Context()
	grant := access.Hash("grant-" + room.ID)
	if err := store.IssueReviewerGrant(ctx, room.Alias, join.Token, grant); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("guest reviewer issuance: %v", err)
	}
	if err := store.IssueReviewerGrant(ctx, room.Alias, in.SessionDigest, grant); err != nil {
		t.Fatal(err)
	}
	join.Previous, join.Reviewer = &join.Token, &grant
	promoted, err := store.Join(ctx, join)
	if err != nil || promoted.Issued || promoted.Session.Role != access.Reviewer || promoted.Session.ParticipantID != guest.Session.ParticipantID {
		t.Fatalf("promotion: %v", err)
	}
	if err := store.Logout(ctx, room.Alias, join.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Account(ctx, room.Alias, join.Token); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked session still resolves: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE sessions SET expires_at=created_at WHERE id=$1", room.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Account(ctx, room.Alias, in.SessionDigest); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("expired session still resolves: %v", err)
	}
}

func TestAdmissionKeepsPreviouslyAdmittedSession(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("admission-" + newUUID(time.Now()))
			if _, err := store.Create(ctx, input); err != nil {
				t.Fatal(err)
			}
			known := JoinInput{Alias: input.Alias, DisplayName: "Known", Token: access.Hash("known-" + input.Alias)}
			first, err := store.Join(ctx, known)
			if err != nil {
				t.Fatal(err)
			}
			reviewer := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			if err := store.SetAdmission(ctx, reviewer, true); err != nil {
				t.Fatal(err)
			}
			previous := known.Token
			known.Previous = &previous
			known.Token = access.Hash("next-" + input.Alias)
			next, err := store.Join(ctx, known)
			if err != nil || next.Session.ParticipantID != first.Session.ParticipantID {
				t.Fatalf("previously admitted participant could not return: %+v, %v", next, err)
			}
			newcomer := JoinInput{Alias: input.Alias, DisplayName: "New", Token: access.Hash("new-" + input.Alias)}
			if _, err := store.Join(ctx, newcomer); !errors.Is(err, access.ErrAdmissionLocked) {
				t.Fatalf("newcomer should be denied: %v", err)
			}
			digest := access.Digest(input.ReviewerDigest)
			newcomer.Reviewer = &digest
			if joined, err := store.Join(ctx, newcomer); err != nil || joined.Session.Role != access.Reviewer {
				t.Fatalf("reviewer should be admitted: %+v, %v", joined, err)
			}
			if _, _, err := store.CloseRoom(ctx, reviewer); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Join(ctx, known); !errors.Is(err, access.ErrRoomClosed) {
				t.Fatalf("closed room should deny even known participant: %v", err)
			}
		})
	}
}
