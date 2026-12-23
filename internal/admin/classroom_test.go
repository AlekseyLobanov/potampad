package admin

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomEffectivePolicy(t *testing.T) {
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "classroom.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	store := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service := NewService(Config{ResolveSettings: cfg.ResolveSettings}, store)
	defaults, err := service.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PatchSettings(t.Context(), defaults.Version, settings.Overrides{"room_defaults.max_participants": json.RawMessage("7")}); err != nil {
		t.Fatal(err)
	}
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	const key = "019b3f00-0000-7000-8000-000000000001"
	group, err := service.CreateRoomGroup(t.Context(), actor, key, storage.GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := service.CreateManagedRoom(t.Context(), actor, key, storage.ManagedRoomInput{Title: "Variant", GroupID: &group.ID, Content: "😀\n", MaxUsers: new(7)})
	if err != nil {
		t.Fatal(err)
	}
	limits, ok := room.EffectivePolicy["limits"].(map[string]int)
	if !ok || limits["max_participants"] != 7 {
		t.Fatalf("policy did not snapshot override %+v", room.EffectivePolicy)
	}
	if _, err := service.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000002", storage.ManagedRoomInput{Title: "Too many", MaxUsers: new(8)}); err == nil {
		t.Fatal("ignored server participant ceiling")
	}
	checkClassroomServiceReads(t, service, group, room, actor)
	checkClassroomServiceOperations(t, service, group, room, actor)
}

func checkClassroomServiceReads(t *testing.T, service *Service, group storage.RoomGroup, room storage.ManagedRoom, actor storage.Principal) {
	t.Helper()
	if got, err := service.GetRoomGroup(t.Context(), group.ID); err != nil || got.ID != group.ID {
		t.Fatalf("group %+v %v", got, err)
	}
	if got, err := service.ListRoomGroups(t.Context(), storage.ClassroomPage{Limit: 2}); err != nil || len(got) != 1 {
		t.Fatalf("groups %+v %v", got, err)
	}
	if got, err := service.GetManagedRoom(t.Context(), room.ID); err != nil || got.Summary.SizeBytes != 5 {
		t.Fatalf("room %+v %v", got, err)
	}
	if got, err := service.ListManagedRooms(t.Context(), storage.ClassroomPage{Limit: 2, GroupID: group.ID}); err != nil || len(got) != 1 {
		t.Fatalf("rooms %+v %v", got, err)
	}
	if got, err := service.RoomGroupSummary(t.Context(), group.ID); err != nil || got.Total != 1 {
		t.Fatalf("summary %+v %v", got, err)
	}
	if got, err := service.PatchManagedMetadata(t.Context(), actor, room.ID, storage.MetadataPatch{ExpectedVersion: 1, Notes: new("private")}); err != nil || got.Version != 2 {
		t.Fatalf("metadata %+v %v", got, err)
	}
	patch := storage.MetadataPatch{ExpectedVersion: 1, Title: new("New title")}
	if got, err := service.PatchRoomGroup(t.Context(), actor, group.ID, storage.GroupPatch{MetadataPatch: patch}); err != nil || got.Version != 2 {
		t.Fatalf("patch group %+v %v", got, err)
	}
	if _, err := service.PatchRoomGroup(t.Context(), actor, group.ID, storage.GroupPatch{MetadataPatch: patch}); !errors.Is(err, storage.ErrClassroomVersion) {
		t.Fatalf("lost conflict %v", err)
	}
}

func checkClassroomServiceOperations(t *testing.T, service *Service, group storage.RoomGroup, room storage.ManagedRoom, actor storage.Principal) {
	t.Helper()
	patch := storage.ManagedRoomPatch{ExpectedVersion: 2, TimeLimitMS: storage.OptionalInt64{Set: true, Value: new(int64(10000))}}
	denied := storage.Principal{Kind: storage.PrincipalAPI, ID: "019b3f00-0000-7000-8000-000000000075"}
	if _, err := service.PatchManagedRoom(t.Context(), denied, room.ID, patch); err == nil {
		t.Fatal("unauthenticated mutation")
	}
	got, err := service.PatchManagedRoom(t.Context(), actor, room.ID, patch)
	if err != nil || got.Version != 3 {
		t.Fatalf("temporal service %+v %v", got, err)
	}
	key := "019b3f00-0000-7000-8000-000000000076"
	if _, err := service.StartGroupAction(t.Context(), denied, group.ID, key, storage.GroupAction{Action: "close"}); err == nil {
		t.Fatal("unauthenticated action")
	}
	op, err := service.StartGroupAction(t.Context(), actor, group.ID, key, storage.GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	read, err := service.ReadOperation(t.Context(), op.ID, 50, "")
	if err != nil || read.Counters.Pending != 1 {
		t.Fatalf("read service %+v %v", read, err)
	}
	if _, err := service.ReadOperation(t.Context(), "019b3f00-0000-7000-8000-000000000077", 50, ""); !errors.Is(err, storage.ErrOperationNotFound) {
		t.Fatalf("missing operation %v", err)
	}
}
