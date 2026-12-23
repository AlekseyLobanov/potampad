package room_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomSeatService(t *testing.T) {
	svc, managed := classroomService(t)
	available, err := svc.Availability(t.Context(), managed.Alias)
	if err != nil || available.State != "waiting" || available.ProtocolVersion != 3 {
		t.Fatalf("availability %+v %v", available, err)
	}
	if _, _, err := svc.Enter(t.Context(), managed.Alias, "", "local", room.JoinRequest{DisplayName: "Old", ProtocolVersion: 2}, false); !errors.Is(err, collaboration.ErrUpgradeRequired) {
		t.Fatalf("old client %v", err)
	}
	joined, credential, err := svc.Enter(t.Context(), managed.Alias, "", "local", room.JoinRequest{DisplayName: "Student", ProtocolVersion: 3, SessionMode: "bearer"}, false)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := svc.BootstrapVersion(t.Context(), managed.Alias, credential, 3)
	if err != nil || boot.ExamState == nil || boot.Document.Text != "synthetic seed" {
		t.Fatalf("bootstrap %+v %v", boot, err)
	}
	actor := collaboration.Actor{Alias: managed.Alias, Token: access.Hash(credential)}
	state, err := svc.ExamState(t.Context(), actor)
	if err != nil || state.FirstJoinAt == nil || state.ActiveSeats != nil {
		t.Fatalf("participant state %+v %v", state, err)
	}
	seats, err := svc.ListAdmissions(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, managed.ID, storage.ClassroomPage{Limit: 2})
	if err != nil || len(seats) != 1 || seats[0].ParticipantID != joined.Session.ParticipantID {
		t.Fatalf("seats %+v %v", seats, err)
	}
	if err := svc.RevokeAdmission(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, managed.ID, joined.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExamState(t.Context(), actor); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked %v", err)
	}
	checkClassroomServiceErrors(t, svc, managed.ID)
}

func checkClassroomServiceErrors(t *testing.T, svc *room.Service, id string) {
	t.Helper()
	if _, err := svc.Availability(t.Context(), "missing-room"); !errors.Is(err, storage.ErrRoomNotFound) {
		t.Fatalf("missing availability %v", err)
	}
	if _, err := svc.ListAdmissions(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "bad", storage.ClassroomPage{Limit: 2}); !errors.Is(err, storage.ErrRoomNotFound) {
		t.Fatalf("missing seats %v", err)
	}
	if err := svc.RevokeAdmission(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, id, "bad"); !errors.Is(err, storage.ErrAdmissionNotFound) {
		t.Fatalf("missing admission %v", err)
	}
}

func classroomService(t *testing.T) (*room.Service, storage.ManagedRoom) {
	t.Helper()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "exam.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	svc, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	managed, err := repo.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{MaxUsers: new(1), Policy: cfg.RoomDefaults, Content: "synthetic seed"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, managed
}
