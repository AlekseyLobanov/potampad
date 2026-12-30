package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/AlekseyLobanov/potampad/internal/health"
)

func TestManagedHealth(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Server.ReadinessVerbose = true
	cfg.Metrics.Enabled = false
	router := roomRouterForDatabase(t, cfg, db, true)
	for _, tc := range []struct {
		query   string
		verbose bool
	}{
		{"", false}, {"?verbose", true}, {"?verbose=1", true}, {"?verbose=true", true}, {"?verbose=0", false}, {"?verbose&verbose", false}, {"?verbose=%", false}, {"?anything", false},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz"+tc.query, nil))
		var body map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || (body["checks"] != nil) != tc.verbose || string(body["status"]) != "\"ready\"" {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body)
		}
		assertPublicChecks(t, body, tc.verbose)
	}
	cfg.Server.ReadinessVerbose = false
	disabled := roomRouterForDatabase(t, cfg, db, true)
	if w := browserCall(disabled, http.MethodGet, "/readyz?verbose", "", nil); w.Code != 200 || w.Body.String() != `{"status":"ready"}` {
		t.Fatal(w.Code, w.Body)
	}
	path := adminPath + "/health"
	if w := browserCall(router, http.MethodGet, path, "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	w := browserCall(router, http.MethodGet, path, "", cookie)
	var snap health.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil || w.Code != 200 || !snap.Ready {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
}

func TestAdminHealthWithClosedDatabase(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = false
	router := roomRouterForDatabase(t, cfg, db, true)
	cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	w := browserCall(router, http.MethodGet, adminPath+"/health", "", cookie)
	var snap health.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil || w.Code != 200 || snap.Ready || !snap.Live || snap.Checks["database"].Reason != "database_unavailable" {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	if w := browserCall(router, http.MethodGet, "/healthz", "", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := browserCall(router, http.MethodGet, "/readyz", "", nil); w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func assertPublicChecks(t *testing.T, body map[string]json.RawMessage, verbose bool) {
	t.Helper()
	if verbose {
		var checks map[string]map[string]json.RawMessage
		if err := json.Unmarshal(body["checks"], &checks); err != nil || len(checks) != 5 {
			t.Fatal(body, err)
		}
		for _, key := range []string{"lifecycle", "database", "migrations", "runtime_settings", "database_writable"} {
			if checks[key] == nil {
				t.Fatal(key, body)
			}
			for field := range checks[key] {
				if field != "status" && field != "reason" && field != "duration_ms" {
					t.Fatal(field, body)
				}
			}
		}
	} else if len(body) != 1 {
		t.Fatal(body)
	}
}

func TestHealthStagingAndMetrics(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = true
	cfg.Metrics.History.Enabled = false
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, repo)
	ready := storage.NewReadiness(cfg.Database.Driver, db, zap.NewNop())
	ready.Health = health.New(ready, func() bool { return true }, zap.NewNop())
	ready.Health.MarkRunning()
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "stage"))
	exports := storage.NewClassroomExports(repo, stage)
	router, _ := NewManagedAppRouter(cfg, db, service, administrator, nil, nil, ready, zap.NewNop(), repo, exports)
	cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	read := func() health.Snapshot {
		t.Helper()
		w := browserCall(router, http.MethodGet, adminPath+"/health", "", cookie)
		var snapshot health.Snapshot
		if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || w.Code != 200 {
			t.Fatal(w.Code, w.Body, err)
		}
		return snapshot
	}
	if snap := read(); !snap.Ready || snap.Status != "degraded" || snap.Checks["classroom_exports"].Reason != "staging_unavailable" {
		t.Fatal(snap)
	}
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stage.Stop() }()
	if snap := read(); snap.Checks["classroom_exports"].Status != "ok" {
		t.Fatal(snap)
	}
	ready.Health.BeginDrain()
	scrape := browserCall(router, http.MethodGet, cfg.Metrics.Endpoint(), "", nil)
	if !strings.Contains(scrape.Body.String(), "potampad_database_ready 1") || !strings.Contains(scrape.Body.String(), "potampad_ready 0") {
		t.Fatal("incorrect draining metrics")
	}
}

func TestHealthAdminAuthentication(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	path := adminPath + "/health"
	cookie := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	bad := http.Cookie{Name: cookie.Name, Value: "synthetic-invalid-session", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
	if w := browserCall(router, http.MethodGet, path, "", &bad); w.Code != 401 {
		t.Fatal(w.Code)
	}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.AddCookie(cookie)
	request.Header.Set("Authorization", "Bearer synthetic-marker")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)
	if w.Code != 401 || strings.Contains(w.Body.String(), "synthetic-marker") {
		t.Fatal(w.Code, w.Body)
	}
	if w := browserCall(router, http.MethodDelete, adminSessionPath, "", cookie); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := browserCall(router, http.MethodGet, path, "", cookie); w.Code != 401 {
		t.Fatal(w.Code)
	}
	cfg.Admin.Token = ""
	disabled := roomRouterForDatabase(t, cfg, db, true)
	if w := browserCall(disabled, http.MethodGet, path, "", cookie); w.Code == 200 {
		t.Fatal(w.Code, w.Body)
	}
}

func TestApplicationReadinessLogged(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	core, events := observer.New(zap.InfoLevel)
	router := roomRouterForDatabase(t, cfg, db, true, zap.New(core))
	if w := browserCall(router, http.MethodGet, "/readyz", "", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	deadline := time.Now().Add(time.Second)
	for events.FilterMessage("application readiness changed").Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if events.FilterMessage("application readiness changed").Len() != 1 {
		t.Fatal("application readiness transition missing")
	}
}
