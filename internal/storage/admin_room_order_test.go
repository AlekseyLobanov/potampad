package storage

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestAdminRoomOrder(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			ctx := t.Context()
			prefix := "admin-sort-" + newUUID(time.Now())
			early := time.Now().UTC().Truncate(time.Microsecond)
			late := early.Add(time.Microsecond)
			roomIDs := make(map[string]string)
			for _, row := range []struct {
				alias             string
				created, activity time.Time
			}{
				{"z", late, early},
				{"a", early, early},
				{"m", early, late},
			} {
				room, err := store.Create(ctx, roomInput(prefix+"-"+row.alias))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "UPDATE rooms SET created_at=$1,last_activity_at=$2 WHERE id=$3",
					store.timestamp(row.created), store.timestamp(row.activity), room.ID); err != nil {
					t.Fatal(err)
				}
				roomIDs[row.alias] = room.ID
			}
			createdTie := []string{roomIDs["a"], roomIDs["m"]}
			activityTie := []string{roomIDs["a"], roomIDs["z"]}
			slices.Sort(createdTie)
			slices.Sort(activityTie)
			for _, check := range []struct {
				field, direction string
				want             []string
			}{
				{sortAlias, orderAsc, []string{roomIDs["a"], roomIDs["m"], roomIDs["z"]}},
				{sortAlias, orderDesc, []string{roomIDs["z"], roomIDs["m"], roomIDs["a"]}},
				{sortCreated, orderAsc, append(createdTie, roomIDs["z"])},
				{sortCreated, orderDesc, []string{roomIDs["z"], createdTie[1], createdTie[0]}},
				{sortActivity, orderAsc, append(activityTie, roomIDs["m"])},
				{sortActivity, orderDesc, []string{roomIDs["m"], activityTie[1], activityTie[0]}},
			} {
				order, err := ParseAdminRoomOrder(check.field, check.direction)
				if err != nil {
					t.Fatal(err)
				}
				checkRoomPages(t, store, prefix, order, check.want)
			}
			checkAliasBoundaries(t, store, prefix, roomIDs)
		})
	}
}

func checkAliasBoundaries(t *testing.T, store *Rooms, prefix string, roomIDs map[string]string) {
	t.Helper()
	ctx := t.Context()
	first := RoomSummary{ID: roomIDs["a"], Alias: prefix + "-a"}
	asc, _ := ParseAdminRoomOrder(sortAlias, "")
	desc, _ := ParseAdminRoomOrder(sortAlias, orderDesc)
	cursor := asc.Cursor(first)
	if _, err := store.ListAdminRooms(ctx, prefix, cursor, 1, desc); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("accepted a cursor for a different order: %v", err)
	}
	if _, err := store.DeleteRoom(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListAdminRooms(ctx, prefix, cursor, 1, asc)
	if err != nil || len(page) != 1 || page[0].ID != roomIDs["m"] {
		t.Fatalf("resume after deleted room: %+v, %v", page, err)
	}
	longAlias := prefix + "-zz-" + strings.Repeat("x", 160)
	longRoom, err := store.Create(ctx, roomInput(longAlias))
	if err != nil {
		t.Fatal(err)
	}
	checkRoomPages(t, store, prefix, desc, []string{longRoom.ID, roomIDs["z"], roomIDs["m"]})
}

func checkRoomPages(t *testing.T, store *Rooms, filter string, order AdminRoomOrder, want []string) {
	t.Helper()
	cursor := ""
	for _, id := range want {
		page, err := store.ListAdminRooms(t.Context(), filter, cursor, 1, order)
		if err != nil || len(page) != 1 || page[0].ID != id {
			t.Fatalf("list with %+v: want %s, got %+v, %v", order, id, page, err)
		}
		cursor = order.Cursor(page[0])
	}
	if page, err := store.ListAdminRooms(t.Context(), filter, cursor, 1, order); err != nil || len(page) != 0 {
		t.Fatalf("list with %+v: unexpected additional page %+v, %v", order, page, err)
	}
}
