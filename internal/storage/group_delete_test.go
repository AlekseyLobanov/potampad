package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestGroupDeletion(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupDeletion(t, driver) })
	}
}

func checkGroupDeletion(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	createKey := newUUID(now)
	group, err := s.CreateRoomGroup(ctx, actor, createKey, GroupInput{Title: "Private group"})
	if err != nil {
		t.Fatal(err)
	}
	roomKey := newUUID(now)
	roomInput := ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}
	room, err := s.CreateManagedRoom(ctx, actor, roomKey, roomInput)
	if err != nil {
		t.Fatal(err)
	}
	neighbor, err := s.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Neighbor"})
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range []FileOwner{{Scope: "group", ID: group.ID, Principal: actor}, {Scope: "room", ID: room.ID, Principal: actor}, {Scope: "group", ID: neighbor.ID, Principal: actor}} {
		name := "shared.csv"
		if owner.Scope == "room" {
			name = "personal.csv"
		}
		if _, err := s.PutFile(ctx, owner, name, strings.NewReader("same dataset"), ""); err != nil {
			t.Fatal(err)
		}
	}
	op, err := s.StartGroupAction(ctx, actor, group.ID, newUUID(now), GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	key := newUUID(now)
	confirmation := DeleteGroupInput{ConfirmID: group.ID}
	if err := s.DeleteManagedGroup(ctx, actor, group.ID, key, confirmation); err != nil {
		t.Fatal(err)
	}
	var finished any
	if err := s.db.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE request_id=$1", key).Scan(&finished); err != nil || finished != nil {
		t.Fatalf("pending receipt %v %v", finished, err)
	}
	restarted := NewRooms(driver, zap.NewNop(), s.db)
	restarted.now = func() time.Time { return now }
	if n, err := restarted.PurgeGroups(ctx, now, nil); err != nil || n != 1 {
		t.Fatalf("resume %d %v", n, err)
	}
	if err := s.DeleteManagedGroup(ctx, actor, strings.ToUpper(group.ID), strings.ToUpper(key), DeleteGroupInput{ConfirmID: strings.ToUpper(group.ID)}); err != nil {
		t.Fatalf("post-purge replay %v", err)
	}
	if err := s.DeleteManagedGroup(ctx, actor, group.ID, key, DeleteGroupInput{ConfirmID: neighbor.ID}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed replay %v", err)
	}
	checkDeletedGroupResults(t, s, actor, group, op, key, createKey, roomKey, roomInput, now)
}

func TestGroupDeletionValidation(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			ctx := t.Context()
			key := newUUID(time.Now())
			for _, in := range []DeleteGroupInput{{}, {ConfirmID: "bad"}, {ConfirmID: newUUID(time.Now())}} {
				if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); !errors.Is(err, collaboration.ErrInvalidRequest) {
					t.Fatalf("confirmation %+v %v", in, err)
				}
			}
			if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, "bad", DeleteGroupInput{ConfirmID: f.group.ID}); !errors.Is(err, collaboration.ErrInvalidRequest) {
				t.Fatalf("key %v", err)
			}
			absent := newUUID(time.Now())
			if err := f.store.DeleteManagedGroup(ctx, f.actor, absent, key, DeleteGroupInput{ConfirmID: absent}); !errors.Is(err, ErrGroupNotFound) {
				t.Fatalf("unknown %v", err)
			}
			now := time.Now().UTC().Truncate(time.Microsecond)
			expiry := now.Add(time.Hour)
			_, raw, err := f.store.CreateAPIToken(ctx, "delete", &expiry, now)
			if err != nil {
				t.Fatal(err)
			}
			actor, err := f.store.AuthenticateAPI(ctx, raw, now)
			if err != nil {
				t.Fatal(err)
			}
			f.store.now = func() time.Time { return expiry }
			if err := f.store.DeleteManagedGroup(WithManagementCredential(ctx, raw), actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID}); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatalf("expired %v", err)
			}
		})
	}
}

func TestGroupPendingReceiptRetention(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			ctx := t.Context()
			now := time.Now()
			key := newUUID(now)
			in := DeleteGroupInput{ConfirmID: f.group.ID}
			if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.PruneTerminalOperations(ctx, now.Add(48*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
				t.Fatalf("pending receipt pruned %v", err)
			}
			if _, err := f.store.PurgeGroups(ctx, time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			var finalized timestampValue
			if err := f.store.db.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE request_id=$1", key).Scan(&finalized); err != nil {
				t.Fatal(err)
			}
			f.store.now = func() time.Time { return finalized.Add(10 * time.Hour) }
			if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); err != nil {
				t.Fatal(err)
			}
			var replayed timestampValue
			if err := f.store.db.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE request_id=$1", key).Scan(&replayed); err != nil || !replayed.Equal(finalized.Time) {
				t.Fatalf("replay extended expiry %v %v", replayed, err)
			}
			if _, err := f.store.PruneTerminalOperations(ctx, finalized.Add(24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, in); !errors.Is(err, ErrGroupNotFound) {
				t.Fatalf("finalized receipt after24h %v", err)
			}
		})
	}
}

func checkDeletedGroupResults(t *testing.T, s *Rooms, actor Principal, group RoomGroup, op Operation, key, createKey, roomKey string, roomInput ManagedRoomInput, now time.Time) {
	t.Helper()
	ctx := t.Context()
	confirmation := DeleteGroupInput{ConfirmID: group.ID}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM file_blobs").Scan(&n); err != nil || n != 1 {
		t.Fatalf("neighbor blob %d %v", n, err)
	}
	if _, err := s.ReadOperation(ctx, op.ID, 100, ""); !errors.Is(err, ErrOperationNotFound) {
		t.Fatalf("resource operation leaked %v", err)
	}

	if _, err := s.CreateRoomGroup(ctx, actor, createKey, GroupInput{Title: "Private group"}); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("group creation tombstone %v", err)
	}
	if _, err := s.CreateManagedRoom(ctx, actor, roomKey, roomInput); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("room creation tombstone %v", err)
	}
	for _, receipt := range []string{createKey, roomKey} {
		var gone int
		var result any
		if err := s.db.QueryRowContext(ctx, "SELECT gone,result FROM operations WHERE request_id=$1", receipt).Scan(&gone, &result); err != nil || gone != 1 || result != nil {
			t.Fatalf("private creation result gone=%d result=%v %v", gone, result, err)
		}
	}
	if _, err := s.PruneTerminalOperations(ctx, now.Add(24*time.Hour-time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteManagedGroup(ctx, actor, group.ID, key, confirmation); err != nil {
		t.Fatalf("receipt early expiry %v", err)
	}
	if _, err := s.PruneTerminalOperations(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteManagedGroup(ctx, actor, group.ID, key, confirmation); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("receipt after equality %v", err)
	}
}
