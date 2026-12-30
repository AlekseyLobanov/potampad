package transport

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestGroupReviewHTTP(t *testing.T) {
	cfg, db := managementDatabase(t, "sqlite")
	repo := storage.NewRooms("sqlite", zap.NewNop(), db)
	principal := storage.Principal{Kind: storage.PrincipalAdmin}
	group, err := repo.CreateRoomGroup(t.Context(), principal, "019b3f00-0000-7000-8000-000000000011", storage.GroupInput{Title: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := repo.CreateManagedRoom(t.Context(), principal, "019b3f00-0000-7000-8000-000000000012", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	base := "/api/v1/admin/groups/" + group.ID
	grant := call("POST", base+"/review-links", `{"label":"test"}`, "", admin, true, 201)
	var link struct{ ID, URL string }
	if err := json.Unmarshal(grant.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	_, key, ok := strings.Cut(link.URL, "#key=")
	if !ok {
		t.Fatal("missing fragment")
	}
	listed := call("GET", base+"/review-links", "", "", admin, true, 200)
	if strings.Contains(listed.Body.String(), key) {
		t.Fatal("link credential leaked")
	}
	path := "/api/v1/group-review/" + link.ID
	call("POST", path+"/session", `{"key":"`+key+`"}`, "", nil, false, 403)
	issued := call("POST", path+"/session", `{"key":"`+key+`"}`, "", nil, true, 200)
	cookie := responseCookie(t, issued)
	if cookie.Path != path || !cookie.HttpOnly || cookie.Expires.Before(time.Now()) {
		t.Fatalf("invalid cookie attributes")
	}
	call("GET", path+"/overview", "", "", cookie, true, 200)
	assertPagedReviewHTTP(t, call, base, path, room.ID, admin, cookie)
	calls := path + "/rooms/" + room.ID
	call("GET", calls+"/history/analytics?max_points=80", "", "", cookie, true, 200)
	call("GET", calls+"/history/at-time?at=2026-01-01T00:00:00Z", "", "", cookie, true, 200)
	call("GET", calls+"/admissions", "", "", cookie, true, 200)
	call("PATCH", calls+"/metadata", `{"title":"invalid"}`, "", cookie, true, 400)
	call("PATCH", calls+"/limits", `{"expected_version":1,"role":"reviewer"}`, "", cookie, true, 400)
	call("PATCH", calls+"/metadata", `{"expected_version":1,"group_id":"foreign"}`, "", cookie, true, 400)
	call("POST", calls+"/close", `{}`, "", cookie, true, 403)
	call("PATCH", calls+"/metadata", `{"expected_version":1,"title":"Updated"}`, "", cookie, true, 200)
	call("PATCH", calls+"/metadata", `{"expected_version":1,"title":"Stale"}`, "", cookie, true, 409)
	call("PATCH", calls+"/limits", `{"expected_version":2,"max_users":12}`, "", cookie, true, 200)
	call("PATCH", calls+"/limits", `{"expected_version":3,"time_limit_ms":600000}`, "", cookie, true, 200)
	call("PATCH", calls+"/limits", `{"expected_version":4,"max_users":null,"time_limit_ms":null}`, "", cookie, true, 200)
	call("PATCH", calls+"/limits", `{"expected_version":5,"max_users":0}`, "", cookie, true, 400)

	call("GET", base+"/analytics-cache", "", "", admin, true, 200)
	call("DELETE", base+"/review-links/"+link.ID, "", "", admin, true, 200)
	call("GET", path+"/overview", "", "", cookie, true, 401)
	call("DELETE", path+"/session", "", "", cookie, true, 200)
	assertLongReviewHTTP(t, call, base, admin)
}

func assertPagedReviewHTTP(t *testing.T, call managementCaller, base, path, roomID string, admin, cookie *http.Cookie) {
	t.Helper()
	paged := call("GET", path+"/overview?sort=title&limit=1&search=nonexistent", "", "", cookie, true, 200)
	var overview storage.GroupReviewOverview
	if err := json.Unmarshal(paged.Body.Bytes(), &overview); err != nil || overview.Order == nil || overview.Matched != 0 || overview.Actions.OpenRooms != 1 || overview.ServerNow.Before(overview.AsOf) {
		t.Fatalf("page metadata: %+v %v", overview, err)
	}
	call("GET", path+"/overview?sort=title&limit=1&search=nonexistent&order="+*overview.Order, "", "", cookie, true, 200)
	call("GET", path+"/overview?sort=title&limit=1&order="+*overview.Order, "", "", cookie, true, 400)
	links := call("GET", base+"/room-links", "", "", admin, true, 200)
	var exported storage.GroupReviewRoomLinks
	if err := json.Unmarshal(links.Body.Bytes(), &exported); err != nil || len(exported.Rooms) != 1 || exported.Rooms[0].RoomID != roomID {
		t.Fatalf("room links: %+v %v", exported, err)
	}
	call("GET", base+"/room-links", "", "", cookie, true, 401)
	call("GET", path+"/overview?limit=1&cursor=invalid", "", "", cookie, true, 400)
	call("GET", path+"/overview?limit=-1", "", "", cookie, true, 400)
	call("GET", base+"/overview", "", "", cookie, true, 401)
	calls := path + "/rooms/" + roomID
	roomResponse := call("GET", calls+"?window=60m", "", "", cookie, true, 200)
	var detail storage.GroupReviewRoomDetail
	if err := json.Unmarshal(roomResponse.Body.Bytes(), &detail); err != nil || detail.Metrics == nil || detail.Metrics.ID != roomID || detail.ServerNow.Before(detail.AsOf) {
		t.Fatalf("room metrics: %+v %v", detail, err)
	}
}

func assertLongReviewHTTP(t *testing.T, call managementCaller, base string, admin *http.Cookie) {
	t.Helper()
	expiry := time.Now().UTC().Add(29 * 24 * time.Hour)
	request := `{"label":"month","expires_at":"` + expiry.Format(time.RFC3339Nano) + `"}`
	issued := call("POST", base+"/review-links", request, "", admin, true, 201)
	var link struct {
		ID        string
		URL       string
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(issued.Body.Bytes(), &link); err != nil || link.ExpiresAt.Sub(expiry).Abs() > time.Microsecond {
		t.Fatalf("long link expiry: %v", err)
	}
	_, key, ok := strings.Cut(link.URL, "#key=")
	if !ok {
		t.Fatal("missing long link fragment")
	}
	path := "/api/v1/group-review/" + link.ID
	response := call("POST", path+"/session", `{"key":"`+key+`"}`, "", nil, true, 200)
	cookie := responseCookie(t, response)
	if remaining := time.Until(cookie.Expires); remaining < 23*time.Hour || remaining > 24*time.Hour {
		t.Fatalf("long link cookie duration: %v", remaining)
	}
	call("GET", path+"/overview", "", "", cookie, true, 200)
	call("DELETE", base+"/review-links/"+link.ID, "", "", admin, true, 200)
	call("GET", path+"/overview", "", "", cookie, true, 401)
	call("POST", path+"/session", `{"key":"`+key+`"}`, "", nil, true, 401)
}
