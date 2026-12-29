package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupReviewActionsHTTP(t *testing.T) {
	cfg, db := managementDatabase(t, "sqlite")
	repo := storage.NewRooms("sqlite", zap.NewNop(), db)
	group, err := repo.CreateRoomGroup(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000311", storage.GroupInput{Title: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := repo.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000312", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	link, key, err := repo.CreateGroupReviewLink(t.Context(), group.ID, storage.GroupReviewLinkInput{Label: "limited"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/group-review/" + link.ID
	cookie := responseCookie(t, call("POST", path+"/session", `{"key":"`+key+`"}`, "", nil, true, 200))
	invoke := func(path, body string, c *http.Cookie, browser bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "019b3f00-0000-7000-8000-000000000313")
		if c != nil {
			req.AddCookie(c)
		}
		if browser {
			req.Header.Set("Origin", testOrigin)
			req.Header.Set(csrfHeader, "1")
		}
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != want {
			t.Fatalf("%s %s => %d %s, want %d", path, body, got.Code, got.Body, want)
		}
		return got
	}
	base := "/api/v1/admin/groups/" + group.ID + "/review-actions"
	invoke(path+"/actions", `{"action":"close"}`, cookie, true, 403)
	invoke(base, `{"action":"close"}`, cookie, true, 401)
	invoke(path+"/actions", `{"action":"admission","enabled":false,"room_id":null}`, cookie, true, 400)
	invoke(path+"/actions", `{"action":"admission","enabled":false,"review_session_id":"foreign"}`, cookie, true, 400)
	invoke(path+"/actions", `{"action":"admission","enabled":false}`, cookie, false, 403)
	got := invoke(path+"/actions", `{"action":"admission","enabled":false,"room_id":"`+room.ID+`"}`, cookie, true, 202)
	var op storage.Operation
	if err := json.Unmarshal(got.Body.Bytes(), &op); err != nil || op.ID == "" {
		t.Fatalf("invalid operation: %+v %v", op, err)
	}
	call("GET", path+"/actions/"+op.ID, "", "", cookie, true, 200)
	call("GET", base+"/"+op.ID, "", "", admin, true, 200)
	if err := repo.RevokeGroupReviewLink(t.Context(), group.ID, link.ID); err != nil {
		t.Fatal(err)
	}
	call("GET", path+"/actions/"+op.ID, "", "", cookie, true, 401)
}
