package room_test

import (
	"errors"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
)

func TestPrivateExecutionReads(t *testing.T) {
	service := testService(t)
	_, token, err := service.Create(t.Context(), room.CreateRequest{Alias: "private-execution-reads", DisplayName: "Reviewer", SessionMode: "bearer"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: "private-execution-reads", Token: access.Hash(token)}
	items, err := service.RoomFiles(t.Context(), actor)
	if err != nil || len(items) != 0 {
		t.Fatalf("empty room files %+v %v", items, err)
	}
	if _, _, err := service.RoomFile(t.Context(), actor, "missing"); !errors.Is(err, storage.ErrFileNotFound) {
		t.Fatalf("missing private file %v", err)
	}
	if _, err := service.ExecutionPreparation(t.Context(), actor); !errors.Is(err, storage.ErrExecutionForbidden) {
		t.Fatalf("disabled preparation %v", err)
	}
	actor.Token = access.Hash("other room")
	if _, err := service.RoomFiles(t.Context(), actor); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("foreign credential %v", err)
	}
}
