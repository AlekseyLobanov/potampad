package transport

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestManagementAuth(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg, db := managementDatabase(t, driver)
			checkManagementAuth(t, cfg, db)
		})
	}
}

type managementCaller func(string, string, string, string, *http.Cookie, bool, int) *httptest.ResponseRecorder

func managementCallerFor(t *testing.T, router http.Handler) managementCaller {
	t.Helper()
	return func(method, path, body, bearer string, cookie *http.Cookie, browser bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if browser {
			req.Header.Set("Origin", testOrigin)
			req.Header.Set(csrfHeader, "1")
		}
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, got.Code, got.Body, want)
		}
		return got
	}
}

func checkManagementAuth(t *testing.T, cfg config.Config, db *sql.DB) {
	t.Helper()
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	const tokenPath = apiTokensPath
	const settings = "/api/v1/manage/settings"
	call("GET", settings, "", "room-bearer", nil, false, 401)
	administrator := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	call("POST", tokenPath, `{"label":"operator"}`, "", administrator, false, 403)
	created := call("POST", tokenPath, `{"label":"operator"}`, "", administrator, true, 201)
	var token struct{ ID, Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil || token.ID == "" || !strings.HasPrefix(token.Secret, "api_") {
		t.Fatalf("invalid token: %s (%v)", created.Body, err)
	}
	if created.Header().Get("Cache-Control") != noStore {
		t.Fatal("secret response may be cached")
	}
	list := call("GET", tokenPath, "", "", administrator, true, 200)
	if strings.Contains(list.Body.String(), token.Secret) || strings.Contains(list.Body.String(), "digest") {
		t.Fatal("credentials leaked in list")
	}
	safe := call("GET", settings, "", token.Secret, nil, false, 200)
	if strings.Contains(safe.Body.String(), "sources") || strings.Contains(safe.Body.String(), "base_values") || strings.Contains(safe.Body.String(), cfg.Admin.Token) {
		t.Fatal("unsafe settings projection")
	}
	call("GET", tokenPath, "", token.Secret, nil, false, 401)
	call("PATCH", adminSettingsPath, `{"expected_version":0,"overrides":{}}`, token.Secret, nil, false, 401)
	owner := call("POST", "/api/v1/rooms", `{"alias":"management-auth","display_name":"Teacher","session_mode":"bearer"}`, "", nil, true, 201)
	var room struct {
		Room    struct{ ID string }
		Session struct{ Token string }
	}
	if err := json.Unmarshal(owner.Body.Bytes(), &room); err != nil {
		t.Fatal(err)
	}
	call("GET", settings, "", room.Session.Token, nil, false, 401)
	path := "/api/v1/manage/rooms/" + room.Room.ID + "/reviewer-links"
	link := call("POST", path, "", token.Secret, nil, false, 201)
	var grant struct {
		Secret string `json:"reviewer_secret"`
		URL    string `json:"reviewer_url"`
	}
	if err := json.Unmarshal(link.Body.Bytes(), &grant); err != nil || grant.Secret == "" || !strings.Contains(grant.URL, "#reviewer=") {
		t.Fatalf("invalid link: %s", link.Body)
	}
	call("POST", "/api/v1/rooms/management-auth/reviewer", `{"secret":"`+grant.Secret+`","display_name":"Reviewer"}`, "", nil, true, 200)
	checkManagementAuditAndUsage(t, db, call, token.ID, token.Secret)
	call("PATCH", tokenPath+"/"+token.ID, `{"disabled":true}`, "", administrator, true, 200)
	call("GET", settings, "", token.Secret, nil, false, 401)
	call("PATCH", tokenPath+"/"+token.ID, `{"disabled":false}`, "", administrator, true, 200)
	call("GET", settings, "", token.Secret, nil, false, 200)
	call("DELETE", tokenPath+"/"+token.ID, "", "", administrator, true, 204)
	call("GET", settings, "", token.Secret, nil, false, 401)
	call("POST", "/api/v1/rooms/management-auth/reviewer", `{"secret":"`+grant.Secret+`","display_name":"Other"}`, "", nil, true, 200)
	expired := call("POST", tokenPath, `{"label":"expired","expires_at":"2020-01-01T00:00:00Z"}`, "", administrator, true, 201)
	if err := json.Unmarshal(expired.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	call("GET", settings, "", token.Secret, nil, false, 401)
	call("POST", path, "", "", administrator, false, 403)
	call("POST", path, "", "", administrator, true, 201)
	call("GET", settings, "", "", administrator, true, 200)
}

func checkManagementAuditAndUsage(t *testing.T, db *sql.DB, call managementCaller, id, secret string) {
	t.Helper()
	const settings = managementSettingsPath
	var used, again string
	if err := db.QueryRowContext(t.Context(), "SELECT CAST(last_used_at AS TEXT) FROM api_tokens WHERE id=$1", id).Scan(&used); err != nil {
		t.Fatal(err)
	}
	call("GET", settings, "", secret, nil, false, 200)
	if err := db.QueryRowContext(t.Context(), "SELECT CAST(last_used_at AS TEXT) FROM api_tokens WHERE id=$1", id).Scan(&again); err != nil || used != again {
		t.Fatalf("last_used not coalesced: %v", err)
	}
	var actors, audits int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM participants").Scan(&actors); err != nil || actors != 2 {
		t.Fatalf("fake participant: %d %v", actors, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM management_audit WHERE actor_kind='api' AND actor_id=$1 AND action='reviewer_link.created'", id).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("missing audit: %d %v", audits, err)
	}
}

func managementDatabase(t *testing.T, driver string) (config.Config, *sql.DB) {
	t.Helper()
	cfg, sqlite := roomTestDatabase(t)
	if driver == "sqlite" {
		return cfg, sqlite
	}
	dsn := os.Getenv("POTAMPAD_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POTAMPAD_TEST_POSTGRES_DSN requires disposable PostgreSQL")
	}
	pgcfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := storage.Open(t.Context(), config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := pgx.Identifier{"management_" + strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")}.Sanitize()
	if _, err := admin.ExecContext(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	pgcfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*pgcfg)
	t.Cleanup(func() { _ = db.Close() })
	cfg.Database.Driver = "postgres"
	for range 2 {
		if err := storage.Migrate(t.Context(), db, "postgres"); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, db
}

// A legacy session must move to the common API path; stale duplicate cookies must not mask a valid one.
func TestManagementLegacyAdminCookie(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	login := browserCall(router, "POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil)
	cookie := responseCookie(t, login)
	if cookie.Path != "/api/v1" {
		t.Fatalf("admin cookie cannot reach manage: %s", cookie.Path)
	}
	renewed := browserCall(router, "GET", adminSessionPath, "", cookie)
	checkAdminCookiePaths(t, renewed, cookie.Value)
	req := httptest.NewRequest(http.MethodGet, adminSessionPath, nil)
	req.AddCookie(&http.Cookie{Name: adminCookie, Value: "stale-legacy", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("valid cookie masked: %d %s", w.Code, w.Body)
	}
	logout := browserCall(router, "DELETE", adminSessionPath, "", cookie)
	checkAdminCookiePaths(t, logout, "")
}

func checkAdminCookiePaths(t *testing.T, w *httptest.ResponseRecorder, value string) {
	t.Helper()
	paths := map[string]*http.Cookie{}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == adminCookie {
			paths[cookie.Path] = cookie
		}
	}
	legacy, ok := paths[adminPath]
	if !ok || legacy.MaxAge >= 0 {
		t.Fatal("legacy cookie was not expired")
	}
	current, ok := paths[adminCookiePath]
	if !ok || current.Value != value {
		t.Fatal("common API cookie was not written")
	}
	if value == "" && current.MaxAge >= 0 {
		t.Fatal("common API cookie was not expired")
	}
}

func TestManagementAuthenticationBoundaries(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	administrator := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	created := browserCall(router, http.MethodPost, apiTokensPath, `{"label":"boundaries"}`, administrator)
	var token struct{ Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		name, header, path, origin, csrf string
		cookie                           *http.Cookie
		want                             int
	}{
		{name: "query secret", path: managementSettingsPath + "?token=" + token.Secret, want: 401},
		{name: "cookie secret", path: managementSettingsPath, cookie: &http.Cookie{Name: adminCookie, Value: token.Secret, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}, want: 401},
		{name: "header precedence", path: managementSettingsPath, header: "Bearer invalid", cookie: administrator, want: 401},
		{name: "wrong scheme", path: managementSettingsPath, header: "Basic " + token.Secret, want: 401},
	} {
		t.Run(check.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, check.path, nil)
			req.Header.Set("Authorization", check.header)
			if check.cookie != nil {
				req.AddCookie(check.cookie)
			}
			got := httptest.NewRecorder()
			router.ServeHTTP(got, req)
			if got.Code != check.want {
				t.Fatalf("got %d %s", got.Code, got.Body)
			}
		})
	}
	for _, body := range []string{`{}`, `{"disabled":null}`, `{"disabled":true,"unknown":1}`} {
		got := browserCall(router, http.MethodPatch, apiTokensPath+"/bad-id", body, administrator)
		if got.Code != http.StatusBadRequest {
			t.Fatalf("invalid patch accepted: %d %s", got.Code, got.Body)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=invalid", "?cursor=unknown"} {
		got := browserCall(router, http.MethodGet, apiTokensPath+query, "", administrator)
		if got.Code != http.StatusBadRequest {
			t.Fatalf("invalid list accepted: %d %s", got.Code, got.Body)
		}
	}
}

func TestManagementAuthenticationRateLimit(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	for i := range 61 {
		req := httptest.NewRequest(http.MethodGet, managementSettingsPath, nil)
		raw := "Bearer api_AAAAAAAAAAAAAAAAAAAAAAAAAA"
		if i%2 == 0 {
			raw = "Bearer malformed"
		}
		req.Header.Set("Authorization", raw)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		want := http.StatusUnauthorized
		if i == 60 {
			want = http.StatusTooManyRequests
		}
		if got.Code != want {
			t.Fatalf("attempt %d: %d %s, want %d", i, got.Code, got.Body, want)
		}
		if want == http.StatusUnauthorized && !strings.Contains(got.Body.String(), `"code":"invalid_token"`) {
			t.Fatalf("wrong token error: %s", got.Body)
		}
		if want == http.StatusTooManyRequests && got.Header().Get("Retry-After") == "" {
			t.Fatal("missing Retry-After")
		}
	}
}

func TestManagementTokenPagination(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	administrator := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	for _, label := range []string{"first", "second", "third"} {
		w := browserCall(router, http.MethodPost, apiTokensPath, `{"label":"`+label+`"}`, administrator)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
	}
	page := browserCall(router, http.MethodGet, apiTokensPath+"?limit=1", "", administrator)
	var first struct {
		Items      []struct{ ID, Label string }
		NextCursor *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &first); err != nil || len(first.Items) != 1 || first.Items[0].Label != "first" || first.NextCursor == nil {
		t.Fatalf("invalid first page: %s (%v)", page.Body, err)
	}
	deleted := browserCall(router, http.MethodDelete, apiTokensPath+"/"+first.Items[0].ID, "", administrator)
	if deleted.Code != http.StatusNoContent {
		t.Fatal(deleted.Body)
	}
	next := browserCall(router, http.MethodGet, apiTokensPath+"?limit=1&cursor="+*first.NextCursor, "", administrator)
	if next.Code != http.StatusOK || !strings.Contains(next.Body.String(), `"label":"second"`) {
		t.Fatalf("deleted cursor lost remaining rows: %d %s", next.Code, next.Body)
	}
}

func TestManagementSuccessfulAuthenticationBudget(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	administrator := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	created := browserCall(router, http.MethodPost, apiTokensPath, `{"label":"busy operator"}`, administrator)
	var token struct{ Secret string }
	if err := json.Unmarshal(created.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	for i := range 75 {
		req := httptest.NewRequest(http.MethodGet, managementSettingsPath, nil)
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != http.StatusOK {
			t.Fatalf("successful authentication %d exhausted failure budget: %d %s", i, got.Code, got.Body)
		}
	}
}

func TestManagementMiddlewareGuardsFutureRoutes(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true).(*gin.Engine)
	calls := 0
	router.GET("/api/v1/manage/future", func(c *gin.Context) {
		calls++
		principal, _ := managementIdentity(c.Request.Context())
		c.JSON(http.StatusOK, principal)
	})
	created := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"middleware-room","display_name":"Teacher"}`, nil)
	ordinary := responseCookie(t, created)
	for _, credential := range []string{"", ordinary.Value, "api_AAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/manage/future", nil)
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
		req.AddCookie(ordinary)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != http.StatusUnauthorized || calls != 0 {
			t.Fatalf("new management handler bypassed mandatory auth: %d calls=%d", got.Code, calls)
		}
	}
	administrator := responseCookie(t, browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	got := browserCall(router, http.MethodGet, "/api/v1/manage/future", "", administrator)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"Kind":"admin"`) {
		t.Fatalf("admin principal missing: %d %s", got.Code, got.Body)
	}
	tokenResponse := browserCall(router, http.MethodPost, apiTokensPath, `{"label":"future route"}`, administrator)
	var token struct{ ID, Secret string }
	if err := json.Unmarshal(tokenResponse.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/manage/future", nil)
	req.Header.Set("Authorization", "Bearer "+token.Secret)
	got = httptest.NewRecorder()
	router.ServeHTTP(got, req)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), token.ID) || !strings.Contains(got.Body.String(), `"Kind":"api"`) {
		t.Fatalf("API principal missing: %d %s", got.Code, got.Body)
	}
}
