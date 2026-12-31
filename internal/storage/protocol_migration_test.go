package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestClassroomProtocolMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkProtocolMigration(t, driver) })
	}
}

func checkProtocolMigration(t *testing.T, driver string) {
	t.Helper()
	db := openFreshRoomContractDB(t, driver)
	if err := MigrateTo(t.Context(), db, driver, 14, false); err != nil {
		t.Fatal(err)
	}
	store := NewRooms(driver, zap.NewNop(), db)
	in := roomInput("protocol-migration")
	r, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: r.Alias, Token: in.SessionDigest}
	for _, v := range []int{1, 2} {
		_, client, err := store.BootstrapVersion(t.Context(), r.Alias, in.SessionDigest, v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "UPDATE clients SET context_signal_seq=7,context_connection_at=$2 WHERE id=$1", client, store.timestamp(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	var first string
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM clients WHERE protocol_version=1").Scan(&first); err != nil {
		t.Fatal(err)
	}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(first, `[[0,"preserved"]]`)); err != nil {
		t.Fatal(err)
	}
	before := classroomFixtureRows(t, store)
	if err := Migrate(t.Context(), db, driver); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	_, v3, err := store.BootstrapVersion(t.Context(), r.Alias, in.SessionDigest, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateTo(t.Context(), db, driver, 14, false); err == nil {
		t.Fatal("downgrade accepted existing v3 client")
	}
	if _, err := store.CheckClient(t.Context(), r.Alias, v3, in.SessionDigest); err != nil {
		t.Fatalf("failed downgrade corrupted v3 client: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM clients WHERE id=$1", v3); err != nil {
		t.Fatal(err)
	}
	if err := MigrateTo(t.Context(), db, driver, 14, false); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	if err := Migrate(t.Context(), db, driver); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	if _, err := store.ReadDocument(t.Context(), actor); err != nil {
		t.Fatal(err)
	}
}
