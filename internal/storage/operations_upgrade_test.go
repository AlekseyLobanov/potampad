package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomOperationsUpgrade(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkOperationsUpgrade(t, driver) })
	}
}

func checkOperationsUpgrade(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openFreshRoomContractDB(t, driver))
	now := time.Now().UTC().Truncate(time.Microsecond)
	store.now = func() time.Time { return now }
	room, err := store.Create(t.Context(), roomInput("temporal-upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	first := JoinInput{Alias: room.Alias, DisplayName: "First", ProtocolVersion: 2, Token: access.Hash("first-synthetic")}
	second := JoinInput{Alias: room.Alias, DisplayName: "Lost", ProtocolVersion: 2, Token: access.Hash("lost-synthetic")}
	joined, err := store.Join(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	lost, err := store.Join(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Logout(t.Context(), room.Alias, second.Token); err != nil {
		t.Fatal(err)
	}
	_, oldClient, err := store.BootstrapVersion(t.Context(), room.Alias, first.Token, 2)
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(time.Hour / time.Millisecond)
	if _, err := store.PatchManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, ManagedRoomPatch{ExpectedVersion: 0, TimeLimitMS: OptionalInt64{Set: true, Value: &limit}}); err != nil {
		t.Fatal(err)
	}
	checkUpgradeAdmissions(t, store, room, joined, lost, now)
	if _, err := store.CheckClient(t.Context(), room.Alias, oldClient, first.Token); !errors.Is(err, collaboration.ErrUpgradeRequired) {
		t.Fatalf("old stream client accepted: %v", err)
	}

	if _, _, err := store.BootstrapVersion(t.Context(), room.Alias, first.Token, 2); !errors.Is(err, collaboration.ErrUpgradeRequired) {
		t.Fatalf("v2 upgraded room: %v", err)
	}
	state, _, err := store.BootstrapVersion(t.Context(), room.Alias, first.Token, 3)
	if err != nil || state.Session.ParticipantID != joined.Session.ParticipantID {
		t.Fatalf("identity %+v %v", state, err)
	}
	now = now.Add(time.Second)
	limit += 1000
	if _, err := store.PatchManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, ManagedRoomPatch{ExpectedVersion: 1, TimeLimitMS: OptionalInt64{Set: true, Value: &limit}}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1", room.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("duplicate admission %d %v", count, err)
	}
}

func checkUpgradeAdmissions(t *testing.T, store *Rooms, room Room, joined, lost Joined, at time.Time) {
	t.Helper()
	for _, id := range []string{joined.Session.ParticipantID, lost.Session.ParticipantID} {
		var admitted timestampValue
		if err := store.db.QueryRowContext(t.Context(), "SELECT admitted_at FROM room_admissions WHERE room_id=$1 AND participant_id=$2", room.ID, id).Scan(&admitted); err != nil || !admitted.Equal(at) {
			t.Fatalf("historical seat %s %+v %v", id, admitted, err)
		}
	}
	var started timestampValue
	if err := store.db.QueryRowContext(t.Context(), "SELECT interview_started_at FROM rooms WHERE id=$1", room.ID).Scan(&started); err != nil || !started.Equal(at) {
		t.Fatalf("first start changed %+v %v", started, err)
	}
}

func TestClassroomOperationsCorruptAdmission(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openFreshRoomContractDB(t, driver))
			room, err := store.Create(t.Context(), roomInput("corrupt-upgrade"))
			if err != nil {
				t.Fatal(err)
			}
			joined, err := store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "Student", ProtocolVersion: 2, Token: access.Hash("corrupt-student")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE participants SET joined_at=$2 WHERE id=$1", joined.Session.ParticipantID, store.timestamp(time.Time{})); err != nil {
				t.Fatal(err)
			}
			limit := int64(10000)
			if _, err := store.PatchManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, ManagedRoomPatch{ExpectedVersion: 0, TimeLimitMS: OptionalInt64{Set: true, Value: &limit}}); err == nil {
				t.Fatal("invented historical admission timestamp")
			}
			var count int
			if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_extensions WHERE room_id=$1", room.ID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("failed upgrade left extension: %d %v", count, err)
			}
		})
	}
}

func TestClassroomOperationsCreationTombstone(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := operationFixtureFromDB(t, driver, openFreshRoomContractDB(t, driver))
			key := newUUID(time.Now())
			input := ManagedRoomInput{Title: "Private", Policy: settings.DefaultPolicy()}
			room, err := f.store.CreateManagedRoom(t.Context(), f.actor, key, input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.db.ExecContext(t.Context(), "UPDATE operations SET gone=1,result=NULL,room_id=NULL WHERE room_id=$1", room.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.CreateManagedRoom(t.Context(), f.actor, key, input); !errors.Is(err, ErrRoomNotFound) {
				t.Fatalf("tombstone replay: %v", err)
			}
			input.Title = "Changed"
			if _, err := f.store.CreateManagedRoom(t.Context(), f.actor, key, input); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatalf("changed tombstone replay: %v", err)
			}
		})
	}
}
