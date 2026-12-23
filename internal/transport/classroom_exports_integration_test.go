package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomExportRegistered(t *testing.T) {
	found := 0
	for _, entry := range plannedRoutes() {
		if entry.method == http.MethodGet && (entry.path == "/api/v1/manage/groups/:id/artifacts.zip" || entry.path == "/api/v1/manage/rooms/:id/artifacts/:kind") {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("artifact routes registered=%d", found)
	}
}

func TestClassroomExportLiveRoutes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomExportLiveRoutes(t, driver) })
	}
}

func checkClassroomExportLiveRoutes(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), store)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	exports := storage.NewClassroomExports(store, stage)
	router := NewAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(driver, db, zap.NewNop()), zap.NewNop(), exports)
	group, err := store.CreateRoomGroup(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "11111111-1111-4111-8111-111111111111", storage.GroupInput{Title: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	login := browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil)
	cookie := responseCookie(t, login)
	path := "/api/v1/manage/groups/" + group.ID + "/artifacts.zip"
	got := browserCall(router, http.MethodGet, path, "", cookie)
	if got.Code != 200 || got.Header().Get("Content-Type") != "application/zip" || got.Header().Get("X-PotamPad-Is-Final") != "false" {
		t.Fatal(got.Code, got.Body.String())
	}
	assertClassroomCapability(t, router, true)
	administrator.Logout(cookie.Value)
	denied := browserCall(router, http.MethodGet, path, "", cookie)
	if denied.Code != 401 {
		t.Fatal(denied.Code)
	}
	if err = stage.Stop(); err != nil {
		t.Fatal(err)
	}
	assertClassroomCapability(t, router, false)
}

func assertClassroomCapability(t *testing.T, router http.Handler, want bool) {
	t.Helper()
	got := browserCall(router, http.MethodGet, "/api/v1/capabilities", "", nil)
	var body struct {
		Available bool `json:"classroom_available"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Available != want {
		t.Fatal(body.Available, want)
	}
}

func TestClassroomExportCurrentCookie(t *testing.T) {
	cfg, db := managementDatabase(t, "sqlite")
	store := storage.NewRooms("sqlite", zap.NewNop(), db)
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	_, raw, err := administrator.Login(cfg.Admin.Token, "synthetic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	management := &managementHTTP{adminHTTP: &adminHTTP{admin: administrator}, adminEnabled: func() bool { return enabled }}
	ctx, recorder := classroomHTTPContext(t)
	ctx.Request.AddCookie(&http.Cookie{Name: adminCookie, Value: raw, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	fixture := classroomHTTPFixture()
	component := newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		administrator.Logout(raw)
		return fixture, nil
	}, management.currentExportAuthority, zap.NewNop())
	component.Room(ctx)
	if recorder.Code != 401 || !fixture.closed || recorder.Header().Get("Content-Disposition") != "" {
		t.Fatal(recorder.Code, recorder.Header())
	}
	_, raw, err = administrator.Login(cfg.Admin.Token, "synthetic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, recorder = classroomHTTPContext(t)
	ctx.Request.AddCookie(&http.Cookie{Name: adminCookie, Value: raw, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	fixture = classroomHTTPFixture()
	component = newClassroomExportsHTTP(func(context.Context, storage.Principal, string, string) (classroomHTTPArtifact, error) {
		enabled = false
		return fixture, nil
	}, management.currentExportAuthority, zap.NewNop())
	component.Room(ctx)
	if recorder.Code != 401 || !fixture.closed {
		t.Fatal(recorder.Code)
	}
}

func TestClassroomCapabilityMissingRoomService(t *testing.T) {
	cfg, db := managementDatabase(t, "sqlite")
	store := storage.NewRooms("sqlite", zap.NewNop(), db)
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	router := NewAppRouter(cfg, db, nil, administrator, nil, nil, storage.NewReadiness("sqlite", db, zap.NewNop()), zap.NewNop(), storage.NewClassroomExports(store, stage))
	assertClassroomCapability(t, router, false)
}
