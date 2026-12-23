package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupPurgeSharedBlobs(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, codec := range []string{"identity", "gzip"} {
			t.Run(driver+"/"+codec, func(t *testing.T) { checkPurgeSharedBlob(t, driver, codec) })
		}
	}
}

func checkPurgeSharedBlob(t *testing.T, driver, codec string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	target := f.room(t, nil)
	neighbor, err := f.store.CreateRoomGroup(ctx, f.actor, newUUID(time.Now()), GroupInput{Title: "Neighbor"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &neighbor.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Repeat("x", 4096)
	if codec == "identity" {
		b := make([]byte, 128)
		for i := range b {
			b[i] = byte(i)
		}
		raw = string(b)
	}
	owners := []FileOwner{{Scope: "group", ID: f.group.ID, Principal: f.actor}, {Scope: "room", ID: target.ID, Principal: f.actor}, {Scope: "group", ID: neighbor.ID, Principal: f.actor}, {Scope: "room", ID: other.ID, Principal: f.actor}}
	for _, owner := range owners {
		name := "shared-group.dat"
		if owner.Scope == "room" {
			name = "shared-personal.dat"
		}
		if _, err := f.store.PutFile(ctx, owner, name, strings.NewReader(raw), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.PutFile(ctx, owners[1], "target-only.dat", strings.NewReader("target-only"), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, newUUID(time.Now()), DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PurgeGroups(ctx, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	for _, owner := range owners[2:] {
		name := "shared-group.dat"
		if owner.Scope == "room" {
			name = "shared-personal.dat"
		}
		_, body, err := f.store.GetFile(ctx, owner, name)
		if err != nil || string(body) != raw {
			t.Fatalf("adjacent %s blob changed %v", owner.Scope, err)
		}
	}
	var count int
	var actual string
	if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*),MIN(codec) FROM file_blobs").Scan(&count, &actual); err != nil || count != 1 || actual != codec {
		t.Fatalf("unreferenced/shared codecs %d %s %v", count, actual, err)
	}
}
