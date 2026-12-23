package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestIndividualRoomPurge(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkIndividualRoomPurge(t, driver) })
	}
}

func checkIndividualRoomPurge(t *testing.T, driver string) {
	t.Helper()

	ctx := t.Context()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC()
	key := newUUID(now)
	in := ManagedRoomInput{Policy: settings.DefaultPolicy()}
	room, err := store.CreateManagedRoom(ctx, actor, key, in)
	if err != nil {
		t.Fatal(err)
	}
	participant := newUUID(now)
	if _, err = store.db.ExecContext(ctx, "INSERT INTO participants(id,room_id,role,initial_display_name,display_name,joined_at) VALUES($1,$2,'participant','Student','Student',$3)", participant, room.ID, store.timestamp(now)); err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, "INSERT INTO room_admissions(room_id,participant_id,admitted_at) VALUES($1,$2,$3)", room.ID, participant, store.timestamp(now)); err != nil {
		t.Fatal(err)
	}
	group, err := store.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Neighbor"})
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range []FileOwner{{Scope: "room", ID: room.ID, Principal: actor}, {Scope: "group", ID: group.ID, Principal: actor}} {
		if _, err = store.PutFile(ctx, owner, "shared.csv", strings.NewReader("shared"), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.PutFile(ctx, FileOwner{Scope: "room", ID: room.ID, Principal: actor}, "private.csv", strings.NewReader("private"), ""); err != nil {
		t.Fatal(err)
	}
	if alias, err := store.DeleteRoom(ctx, room.ID); err != nil || alias != room.Alias {
		t.Fatalf("delete %q %v", alias, err)
	}
	for _, table := range []string{"room_admissions", "participants", "room_files", "management_audit"} {
		var n int
		if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE room_id=$1", room.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s=%d %v", table, n, err)
		}
	}
	var blobs int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM file_blobs").Scan(&blobs); err != nil || blobs != 1 {
		t.Fatalf("blobs %d %v", blobs, err)
	}
	checkDeletedCreationReceipt(t, store, actor, key, in)
	var reserved bool
	if err := store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reserved_aliases WHERE alias=$1)", room.Alias).Scan(&reserved); err != nil || !reserved {
		t.Fatalf("alias %v %v", reserved, err)
	}
}

func TestIndividualRoomPurgeGroupHistory(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			ctx := t.Context()
			limit := int64(10000)
			room := f.room(t, &limit)
			sibling := f.room(t, &limit)
			op := f.start(t, GroupAction{Action: "close"})
			if _, err := f.store.DeleteManagedRoom(ctx, f.actor, room.ID); err != nil {
				t.Fatal(err)
			}
			got := f.drain(t, op.ID)
			if got.Counters.Total != 2 || got.Counters.Skipped != 1 || got.Counters.Succeeded != 1 {
				t.Fatalf("history counters %+v", got.Counters)
			}
			found := false
			for _, item := range got.Items {
				if item.RoomID == room.ID {
					found = item.Code != nil && *item.Code == "deleted" && item.Status == "skipped"
				}
			}
			if !found {
				t.Fatalf("deleted historical ID missing %+v", got.Items)
			}
			if _, err := f.store.GetManagedRoom(ctx, sibling.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.db.ExecContext(ctx, "UPDATE room_groups SET deleting_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(time.Now())); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.DeleteManagedRoom(ctx, f.actor, sibling.ID); !errors.Is(err, ErrRoomNotFound) {
				t.Fatalf("deleting parent %v", err)
			}
		})
	}
}

func checkDeletedCreationReceipt(t *testing.T, store *Rooms, actor Principal, key string, in ManagedRoomInput) {
	t.Helper()
	ctx := t.Context()

	var gone int
	var payload any
	if err := store.db.QueryRowContext(ctx, "SELECT gone,result FROM operations WHERE request_id=$1", key).Scan(&gone, &payload); err != nil || gone != 1 || payload != nil {
		t.Fatalf("receipt gone=%d payload=%v err=%v", gone, payload, err)
	}
	if _, err := store.CreateManagedRoom(ctx, actor, key, in); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("replay %v", err)
	}
	in.Title = "changed"
	if _, err := store.CreateManagedRoom(ctx, actor, key, in); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed replay %v", err)
	}
}

func TestIndividualRoomPurgeAbsentAuthorization(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, state := range []string{"expired", "revoked"} {
			t.Run(driver+"/"+state, func(t *testing.T) {
				checkAbsentDeletionAuthorization(t, driver, state)
			})
		}
	}
}

func checkAbsentDeletionAuthorization(t *testing.T, driver, state string) {
	t.Helper()

	ctx := t.Context()
	s := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	now := time.Now().UTC().Truncate(time.Microsecond)
	expiry := now.Add(time.Hour)
	token, raw, err := s.CreateAPIToken(ctx, "deletion", &expiry, now)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := s.AuthenticateAPI(ctx, raw, now)
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithManagementCredential(ctx, raw)
	id := newUUID(now)
	s.now = func() time.Time { return now }
	for range 2 {
		if _, err := s.DeleteManagedRoom(ctx, actor, id); err != nil {
			t.Fatalf("authorized absence %v", err)
		}
	}
	if state == "expired" {
		now = expiry
	} else {
		if _, err := s.db.ExecContext(ctx, "UPDATE api_tokens SET disabled_at=$2 WHERE id=$1", token.ID, s.timestamp(now)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DeleteManagedRoom(ctx, actor, id); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("%s absent authorization: %v", state, err)
	}
	if _, err := s.DeleteRoom(ctx, id); err != nil {
		t.Fatalf("legacy admin absence %v", err)
	}
}
