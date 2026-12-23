package transport

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupCreationReplayHTTP(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, state := range []string{"expired", "deleting"} {
			t.Run(driver+"/"+state, func(t *testing.T) { checkCachedCreationHTTP(t, driver, state) })
		}
	}
}

func checkCachedCreationHTTP(t *testing.T, driver, state string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	cookie := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	reply := call("POST", apiTokensPath, `{"label":"cached creation"}`, "", cookie, true, 201)
	var token struct{ Secret string }
	if err := json.Unmarshal(reply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	invoke := func(method, path, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != want {
			t.Fatalf("cached %s %s %d %s want%d", method, path, got.Code, got.Body, want)
		}
		return got
	}
	groupKey, roomKey := "019b3f00-0000-7000-8000-000000000001", "019b3f00-0000-7000-8000-000000000002"
	groupBody := `{"title":"Cached descriptor"}`
	groupReply := invoke("POST", managementGroupsPath, groupKey, groupBody, 201)
	var group storage.RoomGroup
	if err := json.Unmarshal(groupReply.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	roomBody := `{"group_id":"` + group.ID + `"}`
	roomReply := invoke("POST", managementRoomsPath, roomKey, roomBody, 201)
	if got := invoke("POST", managementGroupsPath, groupKey, groupBody, 201); got.Body.String() != groupReply.Body.String() {
		t.Fatal("group saved201 bytes changed")
	}
	assertCachedCreationJSON(t, roomReply, invoke("POST", managementRoomsPath, roomKey, roomBody, 201))

	if state == "deleting" {
		invoke("DELETE", managementGroupsPath+"/"+group.ID, "019b3f00-0000-7000-8000-000000000003", `{"confirm_id":"`+group.ID+`"}`, 202)
	} else {
		var stamp any = time.Now().UTC()
		if driver == "sqlite" {
			stamp = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
		}
		if _, err := db.ExecContext(t.Context(), "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, stamp); err != nil {
			t.Fatal(err)
		}
	}
	invoke("POST", managementGroupsPath, groupKey, groupBody, 404)
	invoke("POST", managementRoomsPath, roomKey, roomBody, 404)
	invoke("POST", managementGroupsPath, groupKey, `{"title":"changed"}`, 409)
	invoke("POST", managementRoomsPath, roomKey, `{"group_id":"`+group.ID+`","title":"changed"}`, 409)
	var rewritten int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM operations WHERE kind='creation' AND (result IS NULL OR gone<>0)").Scan(&rewritten); err != nil || rewritten != 0 {
		t.Fatalf("cached guard rewrote payload %d %v", rewritten, err)
	}
	store := storage.NewRooms(driver, zap.NewNop(), db)
	if _, err := store.PurgeGroups(t.Context(), time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	invoke("POST", managementGroupsPath, groupKey, groupBody, 404)
	invoke("POST", managementRoomsPath, roomKey, roomBody, 404)
}

func assertCachedCreationJSON(t *testing.T, before, after *httptest.ResponseRecorder) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(before.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("room saved201 response changed BEFORE=%s AFTER=%s", before.Body, after.Body)
	}
}
