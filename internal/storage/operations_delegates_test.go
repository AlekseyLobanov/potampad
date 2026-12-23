package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"go.uber.org/zap"
)

func TestClassroomOperationsDelegateProvenance(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, state := range []string{"active", "logout", "expired", "cleaned"} {
				t.Run(state, func(t *testing.T) { checkDelegateUpgrade(t, driver, state) })
			}
		})
	}
}

func checkDelegateUpgrade(t *testing.T, driver, state string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	room, err := store.Create(t.Context(), roomInput("delegated-upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	digest := access.Hash("synthetic-delegation")
	delegate, err := store.DelegateReview(t.Context(), room.ID, digest, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	switch state {
	case "logout":
		if err := store.Logout(t.Context(), room.Alias, digest); err != nil {
			t.Fatal(err)
		}
	case "expired":
		if _, err := store.db.ExecContext(t.Context(), "UPDATE sessions SET expires_at=created_at WHERE id=$1", delegate.Session.ID); err != nil {
			t.Fatal(err)
		}
	case "cleaned":
		if _, err := store.db.ExecContext(t.Context(), "DELETE FROM sessions WHERE id=$1", delegate.Session.ID); err != nil {
			t.Fatal(err)
		}
	}
	student := JoinInput{Alias: room.Alias, DisplayName: "Administrator", Token: access.Hash("legitimate-lost-student"), ProtocolVersion: 2}
	joined, err := store.Join(t.Context(), student)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Logout(t.Context(), room.Alias, student.Token); err != nil {
		t.Fatal(err)
	}
	revoked, err := store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "Revoked student", Token: access.Hash("revoked-student"), ProtocolVersion: 2})
	if err != nil {
		t.Fatal(err)
	}
	at := store.timestamp(time.Now().UTC())
	if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_admissions(room_id,participant_id,admitted_at,revoked_at) VALUES($1,$2,$3,$3)", room.ID, revoked.Session.ParticipantID, at); err != nil {
		t.Fatal(err)
	}
	limit := int64(10000)
	if _, err := store.PatchManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, ManagedRoomPatch{ExpectedVersion: 0, TimeLimitMS: OptionalInt64{Set: true, Value: &limit}}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND participant_id=$2", room.ID, delegate.Session.ParticipantID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s delegate acquired%d seats: %v", state, count, err)
	}
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND participant_id=$2 AND revoked_at IS NULL", room.ID, joined.Session.ParticipantID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("lost legitimate student %d %v", count, err)
	}
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND participant_id=$2 AND revoked_at IS NOT NULL", room.ID, revoked.Session.ParticipantID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("revocation erased %d %v", count, err)
	}
}
