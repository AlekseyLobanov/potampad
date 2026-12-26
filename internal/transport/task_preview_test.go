package transport

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestTaskPreview(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTaskPreview(t, driver) })
	}
}

func checkTaskPreview(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	room, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{Content: "seed", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	grant, _, err := store.ManagementReviewerLink(t.Context(), room.ID, actor, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/rooms/" + room.Alias
	student := browserCall(router, "POST", base+"/join", `{"display_name":"Student","protocol_version":3}`, nil)
	if student.Code != 200 {
		t.Fatalf("join %d", student.Code)
	}
	cookie := responseCookie(t, student)
	denied := browserCall(router, "POST", base+"/task-preview", `{}`, cookie)
	if denied.Code != 403 {
		t.Fatalf("student preview status %d", denied.Code)
	}
	got := browserCall(router, "POST", base+"/task-preview", fmt.Sprintf(`{"grant":%q}`, grant), cookie)
	if got.Code != 200 || got.Header().Get("Set-Cookie") != "" || got.Header().Get("Cache-Control") != noStore {
		t.Fatalf("preview status %d", got.Code)
	}
	if got := browserCall(router, "POST", base+"/task-preview/files/missing.csv", fmt.Sprintf(`{"grant":%q,"version":"1","sha256":"old"}`, grant), cookie); got.Code != 409 {
		t.Fatalf("manifest changed %d", got.Code)
	}

	session := browserCall(router, "GET", base+"/session", "", cookie)
	if session.Code != 200 || !strings.Contains(session.Body.String(), `"role":"participant"`) {
		t.Fatalf("session changed status %d", session.Code)
	}
	if got := browserCall(router, "GET", base+"/task-blocks", "", cookie); got.Code != 403 {
		t.Fatalf("student blocks %d", got.Code)
	}
}

func TestTaskPreviewReviewRoles(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTaskPreviewReviewRoles(t, driver) })
	}
}

func checkTaskPreviewReviewRoles(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	room, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{Content: "seed", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	grant, _, err := store.ManagementReviewerLink(t.Context(), room.ID, actor, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/rooms/" + room.Alias
	administrator := responseCookie(t, browserCall(router, "POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	delegated := responseCookie(t, browserCall(router, "POST", adminRoomsPath+"/"+room.ID+"/review", "", administrator))
	if got := browserCall(router, "POST", base+"/task-preview", `{}`, delegated); got.Code != 403 {
		t.Fatalf("delegated preview %d", got.Code)
	}
	reviewer := responseCookie(t, browserCall(router, "POST", base+"/reviewer", fmt.Sprintf(`{"secret":%q,"display_name":"Reviewer","protocol_version":3}`, grant), nil))
	if got := browserCall(router, "POST", base+"/task-preview", `{}`, reviewer); got.Code != 200 {
		t.Fatalf("reviewer preview %d", got.Code)
	}
	if got := browserCall(router, "GET", base+"/task-blocks", "", reviewer); got.Code != 200 {
		t.Fatalf("reviewer blocks %d", got.Code)
	}
	if got := browserCall(router, "DELETE", base+"/session", "", reviewer); got.Code != 204 {
		t.Fatalf("logout %d", got.Code)
	}
	if got := browserCall(router, "POST", base+"/task-preview", `{}`, reviewer); got.Code != 401 {
		t.Fatalf("revoked session %d", got.Code)
	}
	if got := browserCall(router, "POST", managementRoomsPath+"/"+room.ID+"/close", "", administrator); got.Code != 200 {
		t.Fatalf("close %d", got.Code)
	}
	if got := browserCall(router, "POST", base+"/task-preview", fmt.Sprintf(`{"grant":%q}`, grant), nil); got.Code != 410 {
		t.Fatalf("closed preview %d", got.Code)
	}
}

func TestTaskBlocksOrdinaryRoom(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg, db := managementDatabase(t, driver)
			router := roomRouterForDatabase(t, cfg, db, true)
			created := browserCall(router, "POST", "/api/v1/rooms", `{"alias":"ordinary-task","display_name":"Reviewer"}`, nil)
			if created.Code != 201 {
				t.Fatalf("create ordinary room: %d %s", created.Code, created.Body)
			}
			cookie := responseCookie(t, created)
			base := "/api/v1/rooms/ordinary-task"
			if got := browserCall(router, "GET", base+"/task-blocks", "", cookie); got.Code != 200 || got.Body.String() != `{"prelude":"","postlude":""}` {
				t.Fatalf("ordinary blocks: %d %s", got.Code, got.Body)
			}
			if got := browserCall(router, "DELETE", base+"/session", "", cookie); got.Code != 204 {
				t.Fatalf("logout: %d", got.Code)
			}
			if got := browserCall(router, "GET", base+"/task-blocks", "", cookie); got.Code != 401 {
				t.Fatalf("revoked blocks: %d", got.Code)
			}
		})
	}
}
