package transport

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupExpiryManagementHTTP(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, role := range []string{"admin", "api"} {
			t.Run(driver+"/"+role, func(t *testing.T) { checkManagementExpiry(t, driver, role) })
		}
	}
}

func checkManagementExpiry(t *testing.T, driver, role string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	ctx := t.Context()
	group, err := store.CreateRoomGroup(ctx, actor, "019b3f00-0000-7000-8000-000000000001", storage.GroupInput{Title: "Hidden at expiry"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateManagedRoom(ctx, actor, "019b3f00-0000-7000-8000-000000000002", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	cookie := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	reply := call("POST", apiTokensPath, `{"label":"expiry"}`, "", cookie, true, 201)
	var token struct{ Secret string }
	if err := json.Unmarshal(reply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	bearer := ""
	if role == "api" {
		bearer = token.Secret
		cookie = nil
	}
	var stamp any = time.Now().UTC()
	if driver == "sqlite" {
		stamp = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	}
	if _, err := db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, stamp); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{managementGroupsPath + "/" + group.ID, managementGroupsPath + "/" + group.ID + "/rooms", managementGroupsPath + "/" + group.ID + "/summary", managementRoomsPath + "/" + room.ID, managementGroupsPath + "/" + group.ID + "/files", managementRoomsPath + "/" + room.ID + "/files"} {
		call("GET", path, "", bearer, cookie, true, 404)
	}
	for _, path := range []string{managementGroupsPath, managementRoomsPath} {
		got := call("GET", path, "", bearer, cookie, true, 200)
		if strings.Contains(got.Body.String(), group.ID) || strings.Contains(got.Body.String(), room.ID) {
			t.Fatalf("expired resource listed %s", got.Body)
		}
	}
	call("PATCH", managementGroupsPath+"/"+group.ID, `{"expected_version":1,"expires_at":null}`, bearer, cookie, true, 404)
	var marker any
	if err := db.QueryRowContext(ctx, "SELECT deleting_at FROM room_groups WHERE id=$1", group.ID).Scan(&marker); err != nil || marker != nil {
		t.Fatalf("HTTP waited for worker %v %v", marker, err)
	}
}
