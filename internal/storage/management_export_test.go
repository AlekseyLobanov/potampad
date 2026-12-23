package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"go.uber.org/zap"
)

func TestManagementExportPrincipalBoundary(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			room, err := store.Create(t.Context(), roomInput("managed-export"))
			if err != nil {
				t.Fatal(err)
			}
			token, raw, err := store.CreateAPIToken(t.Context(), "exporter", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			principal := Principal{Kind: PrincipalAPI, ID: token.ID}
			cut, err := store.ReadExportAsPrincipal(t.Context(), room.ID, principal, raw, time.Now())
			if err != nil || cut.RoomID != room.ID {
				t.Fatalf("export: %+v %v", cut, err)
			}
			if _, err := store.ReadExportAsPrincipal(t.Context(), room.ID, principal, "wrong", time.Now()); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatal("wrong token accepted", err)
			}
			disabled := true
			if err := store.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ReadExportAsPrincipal(t.Context(), room.ID, principal, raw, time.Now()); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatal("revoked token accepted", err)
			}
			if _, err := store.ReadExportAsPrincipal(t.Context(), room.ID, Principal{Kind: "room"}, raw, time.Now()); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatal("room principal accepted", err)
			}
		})
	}
}
