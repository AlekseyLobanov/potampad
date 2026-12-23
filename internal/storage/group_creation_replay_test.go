package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestGroupCreationReplayAvailability(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, state := range []string{"expired", "deleting"} {
			t.Run(driver+"/"+state, func(t *testing.T) { checkCreationReplayAvailability(t, driver, state) })
		}
	}
}

func checkCreationReplayAvailability(t *testing.T, driver, state string) {
	t.Helper()
	ctx := t.Context()
	s := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	groupKey, roomKey := newUUID(now), newUUID(now)
	groupInput := GroupInput{Title: "Cached group"}
	group, err := s.CreateRoomGroup(ctx, actor, groupKey, groupInput)
	if err != nil {
		t.Fatal(err)
	}
	roomInput := ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}
	room, err := s.CreateManagedRoom(ctx, actor, roomKey, roomInput)
	if err != nil {
		t.Fatal(err)
	}
	receipts := captureCreationReceipts(t, s, groupKey, roomKey)
	if replay, err := s.CreateRoomGroup(ctx, actor, groupKey, groupInput); err != nil || replay.ID != group.ID {
		t.Fatalf("available group replay %+v %v", replay, err)
	} else {
		assertCreationBytes(t, group, replay)
	}
	if replay, err := s.CreateManagedRoom(ctx, actor, roomKey, roomInput); err != nil || replay.ID != room.ID {
		t.Fatalf("available room replay %+v %v", replay, err)
	} else {
		assertCreationBytes(t, room, replay)
	}
	now = now.Add(time.Hour)
	if state == "expired" {
		if _, err := s.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, s.timestamp(now)); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := s.DeleteManagedGroup(ctx, actor, group.ID, newUUID(now), DeleteGroupInput{ConfirmID: group.ID}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("group-cached-201-denied", func(t *testing.T) {
		if _, err := s.CreateRoomGroup(ctx, actor, groupKey, groupInput); !errors.Is(err, ErrGroupNotFound) {
			t.Fatalf("unavailable group cached201 %v", err)
		}
	})
	t.Run("room-cached-201-denied", func(t *testing.T) {
		if _, err := s.CreateManagedRoom(ctx, actor, roomKey, roomInput); !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("unavailable room cached201 %v", err)
		}
	})
	if _, err := s.CreateRoomGroup(ctx, actor, groupKey, GroupInput{Title: "changed"}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("group conflict precedence %v", err)
	}
	changed := roomInput
	changed.Title = "changed"
	if _, err := s.CreateManagedRoom(ctx, actor, roomKey, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("room conflict precedence %v", err)
	}

	assertCreationResourcesUnchanged(t, s)
	assertCreationReceiptsUnchanged(t, s, receipts)
	if n, err := s.PurgeGroups(ctx, now, nil); err != nil || n != 1 {
		t.Fatalf("physical cleanup %d %v", n, err)
	}

	assertPhysicalCreationReceipts(t, s, receipts)
}

type creationReceiptSnapshot struct {
	result   string
	finished timestampValue
}

func captureCreationReceipts(t *testing.T, s *Rooms, keys ...string) map[string]creationReceiptSnapshot {
	t.Helper()
	values := make(map[string]creationReceiptSnapshot, len(keys))
	for _, key := range keys {
		var receipt creationReceiptSnapshot
		if err := s.db.QueryRowContext(t.Context(), "SELECT result,finished_at FROM operations WHERE request_id=$1", key).Scan(&receipt.result, &receipt.finished); err != nil {
			t.Fatal(err)
		}
		values[key] = receipt
	}
	return values
}

func assertCreationReceiptsUnchanged(t *testing.T, s *Rooms, previous map[string]creationReceiptSnapshot) {
	t.Helper()
	for key, want := range previous {
		var result string
		var finished timestampValue
		var gone int
		if err := s.db.QueryRowContext(t.Context(), "SELECT result,finished_at,gone FROM operations WHERE request_id=$1", key).Scan(&result, &finished, &gone); err != nil || gone != 0 || result != want.result || !finished.Equal(want.finished.Time) {
			t.Fatalf("guard mutated saved receipt gone%d result%q %v", gone, result, err)
		}
	}
}

func assertCreationBytes(t *testing.T, before, after any) {
	t.Helper()
	a, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("available saved201 bytes changed %s vs%s", a, b)
	}
}

func assertCreationResourcesUnchanged(t *testing.T, s *Rooms) {
	t.Helper()
	ctx := t.Context()
	var groups, rooms int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_groups").Scan(&groups); err != nil || groups != 1 {
		t.Fatalf("group resurrected %d %v", groups, err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms").Scan(&rooms); err != nil || rooms != 1 {
		t.Fatalf("room resurrected %d %v", rooms, err)
	}
}

func assertPhysicalCreationReceipts(t *testing.T, s *Rooms, receipts map[string]creationReceiptSnapshot) {
	t.Helper()
	ctx := t.Context()
	for key, receipt := range receipts {
		var gone int
		var result any
		var finished timestampValue
		if err := s.db.QueryRowContext(ctx, "SELECT gone,result,finished_at FROM operations WHERE request_id=$1", key).Scan(&gone, &result, &finished); err != nil || gone != 1 || result != nil || !finished.Equal(receipt.finished.Time) {
			t.Fatalf("physical tombstone %d %v %v", gone, result, err)
		}
	}
}
