package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupDeleteHTTP(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupDeleteHTTP(t, driver) })
	}
}

func checkGroupDeleteHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, "019b3f00-0000-7000-8000-000000000001", storage.GroupInput{Title: "Delete"})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	reply := call("POST", apiTokensPath, `{"label":"delete"}`, "", admin, true, 201)
	var token struct{ ID, Secret string }
	if err := json.Unmarshal(reply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	path := managementGroupsPath + "/" + group.ID
	body := `{"confirm_id":"` + group.ID + `"}`
	key := "019b3f00-0000-7000-8000-000000000002"
	invoke := func(path, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != want {
			t.Fatalf("DELETE %s %d %s want%d", path, got.Code, got.Body, want)
		}
		return got
	}
	bad := invoke(managementGroupsPath+"/bad", key, body, 404)
	if !strings.Contains(bad.Body.String(), `"code":"resource_not_found"`) {
		t.Fatal(bad.Body)
	}
	invoke(path, key, `{}`, 400)
	invoke(path, key, `{"confirm_id":"bad"}`, 400)
	invoke(path, key, body[:len(body)-1]+`,"unexpected":1}`, 400)
	invoke(path, "", body, 400)
	call("DELETE", path, body, "", admin, false, 403)
	accepted := invoke(path, key, body, 202)
	if accepted.Body.Len() != 0 || accepted.Header().Get("Location") != "" || accepted.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("acceptance leaked job/body/headers %v %s", accepted.Header(), accepted.Body)
	}
	invoke(managementGroupsPath+"/"+strings.ToUpper(group.ID), key, `{"confirm_id":"`+strings.ToUpper(group.ID)+`"}`, 202)
	invoke(path, key, `{"confirm_id":"019b3f00-0000-7000-8000-000000000099"}`, 409)
	call("GET", path, "", token.Secret, nil, true, 404)
	adminKey := "019b3f00-0000-7000-8000-000000000003"
	adminDelete := func() {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
		req.AddCookie(admin)
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("X-PotamPad-CSRF", "1")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", adminKey)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != 202 || got.Body.Len() != 0 {
			t.Fatalf("admin deletion %d %s", got.Code, got.Body)
		}
	}
	adminDelete()

	if _, err := store.PurgeGroups(t.Context(), time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	invoke(path, key, body, 202)
	adminDelete()
	var operationID string
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM operations WHERE request_id=$1", key).Scan(&operationID); err != nil {
		t.Fatal(err)
	}
	call("GET", managementPath+"/operations/"+operationID, "", token.Secret, nil, true, 404)
	call("PATCH", apiTokensPath+"/"+token.ID, `{"disabled":true}`, "", admin, true, 200)
	denied := invoke(path, key, body, 401)
	if !strings.Contains(denied.Body.String(), `"code":"invalid_token"`) {
		t.Fatal(denied.Body)
	}
}
