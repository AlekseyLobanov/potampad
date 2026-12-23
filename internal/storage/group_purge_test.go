package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestGroupRetention(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupRetention(t, driver) })
	}
}

func checkGroupRetention(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	group, err := s.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Retained"})
	if err != nil {
		t.Fatal(err)
	}
	policy := settings.DefaultPolicy()
	policy.TTL = time.Second
	room, err := s.CreateManagedRoom(ctx, actor, newUUID(now), ManagedRoomInput{GroupID: &group.ID, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := s.CreateManagedRoom(ctx, actor, newUUID(now), ManagedRoomInput{Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	n, err := s.PurgeExpired(ctx, now, nil)
	if err != nil || n != 1 {
		t.Fatalf("ordinary TTL removed=%d %v", n, err)
	}
	if _, err := s.GetManagedRoom(ctx, room.ID); err != nil {
		t.Fatalf("grouped room lost %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms WHERE id=$1", ordinary.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("ordinary remained %d %v", count, err)
	}
	expiry := now
	if _, err := s.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, s.timestamp(expiry)); err != nil {
		t.Fatal(err)
	}
	restarted := NewRooms(driver, zap.NewNop(), s.db)
	restarted.now = func() time.Time { return now }
	n, err = restarted.PurgeGroups(ctx, now, nil)
	if err != nil || n != 1 {
		t.Fatalf("group expiry removed=%d %v", n, err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms WHERE id=$1", room.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("group child remained %d %v", count, err)
	}
}

func TestGroupRetentionAllStatuses(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, status := range []string{"scheduled", "empty", "running", "closed"} {
			t.Run(driver+"/"+status, func(t *testing.T) { checkRetainedStatus(t, driver, status) })
		}
	}
}

func checkRetainedStatus(t *testing.T, driver, status string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	now := time.Now().UTC()
	f.store.now = func() time.Time { return now }
	policy := settings.DefaultPolicy()
	policy.TTL = time.Second
	in := ManagedRoomInput{GroupID: &f.group.ID, Policy: policy}
	if status == "scheduled" {
		begin, end := now.Add(time.Hour), now.Add(2*time.Hour)
		in.BeginAt = &begin
		in.EndAt = &end
	}
	room, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(now), in)
	if err != nil {
		t.Fatal(err)
	}
	if status == "running" {
		if _, err := f.store.Join(ctx, seatJoin(room, "Student")); err != nil {
			t.Fatal(err)
		}
	}
	if status == "closed" {
		if _, _, err := f.store.CloseManagedRoom(ctx, f.actor, room.ID); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(3 * time.Second)
	ids, err := f.store.purgeCandidates(ctx, initialClassroomCursor, 128)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id == room.ID {
			t.Fatal("grouped candidate reached TTL scan")
		}
	}
	if deleted, err := f.store.purgeIfExpired(ctx, room.ID, now, nil); err != nil || deleted {
		t.Fatalf("locked TTL deleted=%v %v", deleted, err)
	}
	if n, err := f.store.PurgeExpired(ctx, now, nil); err != nil || n != 0 {
		t.Fatalf("TTL count %d %v", n, err)
	}
}
