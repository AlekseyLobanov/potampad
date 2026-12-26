package transport

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomManagementHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomManagementHTTP(t, driver) })
	}
}

func checkClassroomManagementHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	created := call("POST", apiTokensPath, `{"label":"classroom"}`, "", admin, true, 201)
	var token struct{ ID, Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	invoke := func(method, path, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, got.Code, got.Body, want)
		}
		return got
	}
	const key = "019b3f00-0000-7000-8000-000000000001"
	invoke("POST", "/api/v1/manage/groups", "019b3f00-0000-7000-8000-000000000004", `{"title":"Note limit","notes":"`+strings.Repeat("x", 16<<10)+`"}`, 201)
	groupReply := invoke("POST", "/api/v1/manage/groups", key, `{"title":"Exam","notes":"private group"}`, 201)
	var group storage.RoomGroup
	if err := json.Unmarshal(groupReply.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	roomBody := `{"group_id":"` + group.ID + `","title":"Variant 😀","notes":"private room","content":"print('😀')\n","max_users":1}`
	first := invoke("POST", "/api/v1/manage/rooms", key, roomBody, 201)
	retry := invoke("POST", "/api/v1/manage/rooms", key, roomBody, 201)
	var firstJSON, retryJSON any
	if err := json.Unmarshal(first.Body.Bytes(), &firstJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &retryJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(firstJSON, retryJSON) {
		t.Fatalf("retry changed response: %s vs %s", first.Body, retry.Body)
	}
	invoke("POST", "/api/v1/manage/rooms", key, `{"title":"different"}`, 409)
	invoke("POST", "/api/v1/manage/rooms", "019b3f00-0000-7000-8000-000000000002", `{"title":"Runtime","runtime":"python-base"}`, 409)
	invoke("POST", "/api/v1/manage/rooms", "019b3f00-0000-7000-8000-000000000003", `{"notes":"\ud800"}`, 400)
	var room storage.ManagedRoom
	if err := json.Unmarshal(first.Body.Bytes(), &room); err != nil {
		t.Fatal(err)
	}
	invoke("GET", "/api/v1/manage/rooms/"+room.ID, "", "", 200)
	invoke("GET", "/api/v1/manage/groups/"+group.ID, "", "", 200)
	invoke("GET", "/api/v1/manage/groups?limit=1", "", "", 200)
	invoke("GET", "/api/v1/manage/rooms?limit=1", "", "", 200)
	invoke("GET", "/api/v1/manage/rooms/bad-id", "", "", 404)
	invoke("GET", "/api/v1/manage/groups/bad-id", "", "", 404)
	invoke("PATCH", "/api/v1/manage/groups/"+group.ID, "", `{"expected_version":1,"expires_at":null}`, 200)
	invoke("GET", "/api/v1/manage/groups/"+group.ID+"/rooms?limit=1", "", "", 200)
	invoke("GET", "/api/v1/manage/groups/"+group.ID+"/summary", "", "", 200)
	invoke("PATCH", "/api/v1/manage/rooms/"+room.ID, "", `{"expected_version":1,"notes":"new private notes"}`, 200)
	invoke("PATCH", "/api/v1/manage/rooms/"+room.ID, "", `{"expected_version":1,"notes":"stale"}`, 409)
	invoke("PATCH", "/api/v1/manage/rooms/"+room.ID, "", `{"expected_version":2,"end_at":null}`, 200)
	invoke("PATCH", "/api/v1/manage/rooms/"+room.ID, "", `{"notes":"missing expected version"}`, 400)
	invoke("PATCH", "/api/v1/manage/groups/"+group.ID, "", `{"notes":"missing expected version"}`, 400)
	if strings.Contains(first.Body.String(), `"secret"`) || first.Header().Get("Cache-Control") != noStore {
		t.Fatal("creation response leaks secret or caches private data")
	}
	invoke("DELETE", "/api/v1/manage/rooms/bad-id", "", "", 404)
	deleted := invoke("DELETE", "/api/v1/manage/rooms/"+room.ID, "", "", 204)
	if deleted.Body.Len() != 0 {
		t.Fatal("delete returned body")
	}
	invoke("DELETE", "/api/v1/manage/rooms/"+room.ID, "", "", 204)
	invoke("POST", "/api/v1/manage/rooms", key, roomBody, 404)
	invoke("POST", "/api/v1/manage/rooms", key, `{"title":"changed after delete"}`, 409)
	call("PATCH", apiTokensPath+"/"+token.ID, `{"disabled":true}`, "", admin, true, 200)
	denied := invoke("DELETE", "/api/v1/manage/rooms/"+room.ID, "", "", 401)
	if !strings.Contains(denied.Body.String(), `"code":"invalid_token"`) {
		t.Fatalf("revoked deletion mapping %s", denied.Body)
	}
}

func TestClassroomReviewerHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomReviewerHTTP(t, driver) })
	}
}

func checkClassroomReviewerHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	const base = "/api/v1/rooms/metadata-http"
	created := browserCall(router, "POST", "/api/v1/rooms", `{"alias":"metadata-http","display_name":"Teacher"}`, nil)
	if created.Code != 201 {
		t.Fatalf("create %d %s", created.Code, created.Body)
	}
	reviewer := responseCookie(t, created)
	joined := browserCall(router, "POST", base+"/join", `{"display_name":"Student"}`, nil)
	if joined.Code != 200 {
		t.Fatalf("join %d %s", joined.Code, joined.Body)
	}
	student := responseCookie(t, joined)
	got := browserCall(router, "PATCH", base+"/metadata", `{"expected_version":0,"notes":"private-wire-notes"}`, reviewer)
	if got.Code != 200 {
		t.Fatalf("patch %d %s", got.Code, got.Body)
	}
	if got := browserCall(router, "GET", base+"/metadata", "", student); got.Code != 403 {
		t.Fatalf("student metadata %d %s", got.Code, got.Body)
	}
	if got := browserCall(router, "PATCH", base+"/metadata", `{"notes":"missing version"}`, reviewer); got.Code != 400 {
		t.Fatalf("missing version %d %s", got.Code, got.Body)
	}
	for _, suffix := range []string{"/settings", "/clients"} {
		method := "GET"
		if suffix == "/clients" {
			method = "POST"
		}
		got := browserCall(router, method, base+suffix, "", student)
		if got.Code >= 300 || strings.Contains(got.Body.String(), "private-wire-notes") {
			t.Fatalf("participant response %d %s", got.Code, got.Body)
		}
	}
	if got := browserCall(router, "POST", base+"/close", "", reviewer); got.Code != 200 {
		t.Fatalf("close %d %s", got.Code, got.Body)
	}
	got = browserCall(router, "PATCH", base+"/metadata", `{"expected_version":1,"title":""}`, reviewer)
	if got.Code != 200 {
		t.Fatalf("closed patch %d %s", got.Code, got.Body)
	}
	got = browserCall(router, "GET", base+"/metadata", "", reviewer)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "private-wire-notes") {
		t.Fatalf("closed metadata %d %s", got.Code, got.Body)
	}
}

func TestClassroomMalformedPatchUUID(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, resource := range []string{"groups", "rooms"} {
			t.Run(driver+"/"+resource, func(t *testing.T) { checkClassroomMalformedPatchUUID(t, driver, resource) })
		}
	}
}

func checkClassroomMalformedPatchUUID(t *testing.T, driver, resource string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	administrator := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	created := call("POST", apiTokensPath, `{"label":"malformed-path"}`, "", administrator, true, 201)
	var token struct{ Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	call("PATCH", "/api/v1/manage/"+resource+"/bad-id", `{"expected_version":1,"notes":"private"}`, token.Secret, nil, false, 404)
}

func TestClassroomRoomSort(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg, db := managementDatabase(t, driver)
			router := roomRouterForDatabase(t, cfg, db, true)
			call := managementCallerFor(t, router)
			admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
			store := storage.NewRooms(driver, zap.NewNop(), db)
			actor := storage.Principal{Kind: storage.PrincipalAdmin}
			group, err := store.CreateRoomGroup(t.Context(), actor, "019b3f00-0000-7000-8000-000000000001", storage.GroupInput{Title: "Sort"})
			if err != nil {
				t.Fatal(err)
			}
			for i, title := range []string{"B", "A"} {
				_, err := store.CreateManagedRoom(t.Context(), actor, fmt.Sprintf("019b3f00-0000-7000-8000-%012d", i+2), storage.ManagedRoomInput{GroupID: &group.ID, Title: title, Policy: settings.DefaultPolicy()})
				if err != nil {
					t.Fatal(err)
				}
			}
			path := managementGroupsPath + "/" + group.ID + "/rooms"
			got := call("GET", path+"?sort=title&direction=asc&limit=1", "", "", admin, true, 200)
			var page struct {
				Items []storage.ManagedRoom `json:"items"`
				Next  string                `json:"next_cursor"`
			}
			if err := json.Unmarshal(got.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].Title != "A" || page.Next == "" {
				t.Fatalf("page %s %v", got.Body, err)
			}
			call("GET", path+"?sort=status&direction=asc&cursor="+page.Next, "", "", admin, true, 400)
			call("GET", managementRoomsPath+"?sort=title&direction=desc", "", "", admin, true, 200)
		})
	}
}
