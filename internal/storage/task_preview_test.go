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

func TestTaskPreview(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTaskPreview(t, driver) })
	}
}

func checkTaskPreview(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	begin, end := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{BeginAt: &begin, EndAt: &end, Content: "initial", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	grant := "test-preview-grant"
	digest := access.Hash(grant)
	if _, err := db.ExecContext(t.Context(), "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", room.ID, digest[:], store.timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetManagedRoom(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := store.TaskPreview(t.Context(), room.Alias, "", grant)
	if err != nil || preview.Document.Text != "initial" || preview.Document.Revision != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	after, err := store.GetManagedRoom(t.Context(), room.ID)
	if err != nil || after.Summary.FirstJoinAt != nil || after.Summary.ActiveSeats != before.Summary.ActiveSeats || after.Summary.Revision != before.Summary.Revision || after.Summary.RunCount != before.Summary.RunCount {
		t.Fatalf("room changed %+v %v", after, err)
	}
	for _, table := range []string{"participants", "sessions", "room_admissions"} {
		var n int
		if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table+" WHERE room_id=$1", room.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s changed %d %v", table, n, err)
		}
	}
	if _, err := store.TaskPreview(t.Context(), room.Alias, "", "wrong"); !errors.Is(err, access.ErrInvalidReviewer) {
		t.Fatalf("invalid grant %v", err)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM reviewer_grants WHERE room_id=$1", room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TaskPreview(t.Context(), room.Alias, "", grant); !errors.Is(err, access.ErrInvalidReviewer) {
		t.Fatalf("revoked grant %v", err)
	}
}

func TestTaskPreviewFiles(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTaskPreviewFiles(t, driver) })
	}
}

func checkTaskPreviewFiles(t *testing.T, driver string) {
	t.Helper()
	store, room, group := seatRoom(t, driver, nil)
	actor := Principal{Kind: PrincipalAdmin}
	grant, _, err := store.ManagementReviewerLink(t.Context(), room.ID, actor, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner := FileOwner{Scope: "group", ID: group.ID, Principal: actor}
	file, err := store.PutFile(t.Context(), owner, "shared.csv", strings.NewReader("a,b\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := store.TaskPreview(t.Context(), room.Alias, "", grant)
	if err != nil || len(preview.Files) != 1 {
		t.Fatalf("manifest %v %v", preview.Files, err)
	}
	info, body, err := store.TaskPreviewFile(t.Context(), room.Alias, "", grant, file.Name, file.Version, file.SHA256)
	if err != nil || info.SHA256 != file.SHA256 || string(body) != "a,b\n" {
		t.Fatalf("preview file %v", err)
	}
	if _, err := store.PutFile(t.Context(), owner, "shared.csv", strings.NewReader("a,c\n"), file.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.TaskPreviewFile(t.Context(), room.Alias, "", grant, file.Name, file.Version, file.SHA256); !errors.Is(err, ErrClassroomVersion) {
		t.Fatalf("stale file %v", err)
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "student")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TaskPreview(t.Context(), room.Alias, "student", ""); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("participant session %v", err)
	}
	if _, err := store.TaskPreview(t.Context(), room.Alias, "student", grant); err != nil {
		t.Fatal(err)
	}
}
