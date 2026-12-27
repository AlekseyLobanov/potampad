package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminSessionCookieSecurity(t *testing.T) {
	for _, tc := range []struct {
		name, origin  string
		allow, secure bool
	}{
		{"default HTTPS", testOrigin, false, true},
		{"opt-in HTTPS", testOrigin, true, true},
		{"default localhost", "http://localhost:8080", false, true},
		{"opt-in LAN HTTP", "http://192.168.10.2:8080", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkAdminSessionCookieSecurity(t, tc.origin, tc.allow, tc.secure)
		})
	}
}

func checkAdminSessionCookieSecurity(t *testing.T, origin string, allow, secure bool) {
	t.Helper()
	cfg, db := roomTestDatabase(t)
	cfg.Server.PublicURL = origin
	cfg.Server.AllowInsecureHTTP = allow
	router := roomRouterForDatabase(t, cfg, db, true)
	call := func(method, path, body, requestOrigin string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", requestOrigin)
		req.Header.Set(csrfHeader, "1")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, status)
		}
		for _, issued := range w.Result().Cookies() {
			if issued.Secure != secure || !issued.HttpOnly || issued.SameSite != http.SameSiteStrictMode {
				t.Fatalf("unexpected cookie flags: %+v", issued)
			}
		}
		return w
	}
	body := `{"token":"` + cfg.Admin.Token + `"}`
	call(http.MethodPost, adminSessionPath, body, "https://wrong.example", nil, 403)
	login := call(http.MethodPost, adminSessionPath, body, origin, nil, 200)
	cookie := responseCookie(t, login)
	checkHTTPProofOfWorkSettings(t, origin, secure, cookie, call)
	renew := call(http.MethodGet, adminSessionPath, "", origin, cookie, 200)
	if renewed := responseCookie(t, renew); renewed.Name != adminCookie || renewed.Path != adminCookiePath {
		t.Fatal("administrator session was not renewed")
	}
	creation := call(http.MethodPost, adminRoomsPath, `{"alias":"http-check","display_name":"Admin"}`, origin, cookie, 201)
	const roomPath = "/api/v1/rooms/http-check"
	owner := responseCookie(t, creation)
	if owner.Name != roomCookie || owner.Path != roomPath {
		t.Fatal("room creation did not issue a room-scoped cookie")
	}
	var created struct{ Room struct{ ID string } }
	if err := json.Unmarshal(creation.Body.Bytes(), &created); err != nil || created.Room.ID == "" {
		t.Fatalf("room creation returned no ID: %v", err)
	}
	review := call(http.MethodPost, adminRoomsPath+"/"+created.Room.ID+"/review", "", origin, cookie, 201)
	delegate := responseCookie(t, review)
	if delegate.Name != reviewCookie || delegate.Path != roomPath {
		t.Fatal("review did not issue a room-scoped delegated cookie")
	}
	call(http.MethodGet, roomPath+"/session", "", origin, delegate, 200)
	for _, session := range []*http.Cookie{delegate, owner} {
		removed := responseCookie(t, call(http.MethodDelete, roomPath+"/session", "", origin, session, 204))
		if removed.Name != session.Name || removed.Path != roomPath || removed.MaxAge >= 0 {
			t.Fatal("room logout did not remove the session cookie")
		}
	}
	logout := call(http.MethodDelete, adminSessionPath, "", origin, cookie, 204)
	if len(logout.Result().Cookies()) != 2 {
		t.Fatal("logout must clear both admin cookie paths")
	}
	call(http.MethodGet, adminSessionPath, "", origin, cookie, 401)
}

func checkHTTPProofOfWorkSettings(t *testing.T, origin string, secure bool, cookie *http.Cookie, call func(string, string, string, string, *http.Cookie, int) *httptest.ResponseRecorder) {
	t.Helper()
	settingsResponse := call(http.MethodGet, adminSettingsPath, "", origin, cookie, 200)
	if secure {
		if strings.Contains(settingsResponse.Body.String(), `"proof_of_work_unavailable"`) {
			t.Fatal("verification transport restriction was applied to a secure origin")
		}
		return
	}
	if !strings.Contains(settingsResponse.Body.String(), `"proof_of_work_unavailable":"Proof-of-work verification requires HTTPS`) {
		t.Fatal("HTTP verification availability is missing from admin settings")
	}
	patch := `{"expected_version":0,"overrides":{"protection.pow.create_enabled":true,"protection.pow.export_enabled":true}}`
	rejected := call(http.MethodPatch, adminSettingsPath, patch, origin, cookie, 400)
	if strings.Count(rejected.Body.String(), "Proof-of-work verification requires HTTPS") != 2 {
		t.Fatalf("expected both verification field errors: %s", rejected.Body)
	}
	if current := call(http.MethodGet, adminSettingsPath, "", origin, cookie, 200); !strings.Contains(current.Body.String(), `"version":0`) {
		t.Fatal("rejected verification settings were persisted")
	}
}

func TestAdminScopes(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := func(method, path, body string, status int, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		w := browserCall(router, method, path, body, cookie)
		if w.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, status)
		}
		return w
	}
	call(http.MethodGet, adminRoomsPath, "", http.StatusUnauthorized, nil)
	call(http.MethodPost, adminSessionPath, `{"token":"wrong"}`, http.StatusUnauthorized, nil)
	session := call(http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, http.StatusOK, nil)
	sessionCookie := responseCookie(t, session)
	if sessionCookie.Name != adminCookie || sessionCookie.Path != adminCookiePath || !sessionCookie.HttpOnly ||
		!sessionCookie.Secure || strings.Contains(session.Body.String(), cfg.Admin.Token) {
		t.Fatal("administrator session leaked its token or had the wrong cookie scope")
	}
	call(http.MethodGet, adminSessionPath, "", http.StatusOK, sessionCookie)
	call(http.MethodGet, adminSettingsPath, "", http.StatusOK, sessionCookie)
	call(http.MethodPatch, adminSettingsPath, `{"overrides":{}}`, http.StatusBadRequest, sessionCookie)
	patch := `{"expected_version":0,"overrides":{"creation.public_creation_enabled":false,"reviewer.secret_length":24,"room_defaults.analytics.edits_bucket_seconds":30}}`
	call(http.MethodPatch, adminSettingsPath, patch, http.StatusOK, sessionCookie)
	call(http.MethodPatch, adminSettingsPath, patch, http.StatusConflict, sessionCookie)
	call(http.MethodPost, "/api/v1/rooms", `{"display_name":"Alex"}`, http.StatusForbidden, nil)
	response := call(http.MethodPost, adminRoomsPath, `{"alias":"admin-demo","display_name":"Alex"}`, http.StatusCreated, sessionCookie)
	var created struct {
		Room           struct{ ID string }
		ReviewerSecret string `json:"reviewer_secret"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || len(created.ReviewerSecret) != 24 {
		t.Fatalf("new room did not use updated administrator defaults: %v", err)
	}
	creator := responseCookie(t, response)
	roomPath := "/api/v1/rooms/admin-demo"
	timeline := call(http.MethodGet, roomPath+"/history/analytics", "", http.StatusOK, creator)
	if !strings.Contains(timeline.Body.String(), `"edits_bucket_seconds":30`) {
		t.Fatal("administrator timeline override was not saved in the room policy")
	}
	adminRoom := adminRoomsPath + "/" + created.Room.ID
	list := call(http.MethodGet, adminRoomsPath+"?alias=ADMIN-", "", http.StatusOK, sessionCookie)
	if !strings.Contains(list.Body.String(), created.Room.ID) || strings.Contains(list.Body.String(), created.ReviewerSecret) {
		t.Fatal("room summary omitted the room or leaked the secret")
	}
	call(http.MethodGet, adminRoomsPath+"?limit=0", "", http.StatusBadRequest, sessionCookie)
	call(http.MethodGet, adminRoomsPath+"?cursor=unknown", "", http.StatusBadRequest, sessionCookie)
	call(http.MethodGet, adminRoomsPath+"?sort=unknown", "", http.StatusBadRequest, sessionCookie)
	call(http.MethodGet, adminRoomsPath+"?sort=alias&order=desc", "", http.StatusOK, sessionCookie)
	review := call(http.MethodPost, adminRoom+"/review", "", http.StatusCreated, sessionCookie)
	delegated := responseCookie(t, review)
	if delegated.Name != reviewCookie || delegated.Path != roomPath ||
		!strings.Contains(review.Body.String(), `"role":"delegated_reviewer"`) ||
		strings.Contains(review.Body.String(), created.ReviewerSecret) {
		t.Fatal("invalid review credential")
	}
	checkDelegatedReview(t, router, roomPath, creator, delegated)
	unknown := `{"expected_version":1,"overrides":{"room_defaults.unknown":null}}`
	call(http.MethodPatch, adminSettingsPath, unknown, http.StatusBadRequest, sessionCookie)
	reset := `{"expected_version":1,"overrides":{"creation.public_creation_enabled":null,"reviewer.secret_length":null}}`
	call(http.MethodPatch, adminSettingsPath, reset, http.StatusOK, sessionCookie)
	call(http.MethodPost, "/api/v1/rooms", `{"display_name":"Alex"}`, http.StatusCreated, nil)
	call(http.MethodDelete, adminRoom, "", http.StatusNoContent, sessionCookie)
	call(http.MethodDelete, adminRoom, "", http.StatusNoContent, sessionCookie)
	call(http.MethodGet, roomPath+"/session", "", http.StatusUnauthorized, creator)
	call(http.MethodPost, adminRoom+"/review", "", http.StatusNotFound, sessionCookie)
	call(http.MethodDelete, adminSessionPath, "", http.StatusNoContent, sessionCookie)
	call(http.MethodGet, adminSessionPath, "", http.StatusUnauthorized, sessionCookie)
	active := responseCookie(t, call(http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, http.StatusOK, nil))
	router = roomRouterForDatabase(t, cfg, db, true)
	call(http.MethodGet, adminSessionPath, "", http.StatusUnauthorized, active)
	active = responseCookie(t, call(http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, http.StatusOK, nil))
	settings := call(http.MethodGet, adminSettingsPath, "", http.StatusOK, active)
	if !strings.Contains(settings.Body.String(), `"version":2`) {
		t.Fatal("settings version was lost on restart")
	}
}

func checkDelegatedReview(t *testing.T, router http.Handler, path string, creator, delegated *http.Cookie) {
	t.Helper()
	for _, check := range []struct {
		method, suffix, body string
		want                 int
	}{
		{http.MethodGet, "/history/export", "", http.StatusOK},
		{http.MethodGet, "/history/review", "", http.StatusOK},
		{http.MethodPost, "/history/notes", `{"text":"Read-only"}`, http.StatusForbidden},
		{http.MethodPatch, "/document", `{"language":"go","expected_event_seq":1}`, http.StatusForbidden},
		{http.MethodPatch, "/participant", `{"display_name":"Changed"}`, http.StatusForbidden},
		{http.MethodPost, "/close", "", http.StatusForbidden},
		{http.MethodPost, "/reviewer-links", "", http.StatusForbidden},
		{http.MethodDelete, "/session", "", http.StatusNoContent},
	} {
		req := httptest.NewRequest(check.method, path+check.suffix, strings.NewReader(check.body))
		req.Header.Set("Origin", testOrigin)
		req.Header.Set(csrfHeader, "1")
		req.AddCookie(creator)
		req.AddCookie(delegated)
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != check.want {
			t.Fatalf("delegated %s %s: got %d %s, want %d", check.method, check.suffix, got.Code, got.Body, check.want)
		}
		if check.method == http.MethodDelete && responseCookie(t, got).Name != reviewCookie {
			t.Fatal("delegated logout cleared wrong cookie")
		}
	}
	got := browserCall(router, http.MethodGet, path+"/session", "", creator)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"role":"reviewer"`) {
		t.Fatal("delegated logout revoked the normal reviewer session")
	}
}

func TestPreloadAdminSettings(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	session := browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil)
	cookie := responseCookie(t, session)
	for _, bad := range []string{`{"code_execution.preload_mode":"fast"}`, `{"code_execution.preload_retries":6}`, `{"code_execution.preload_timeout":900001}`} {
		got := browserCall(router, http.MethodPatch, adminSettingsPath, `{"expected_version":0,"overrides":`+bad+`}`, cookie)
		if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), `"code":"invalid_request"`) {
			t.Fatalf("invalid preload override: %d %s", got.Code, got.Body)
		}
	}
	patch := `{"expected_version":0,"overrides":{"code_execution.preload_mode":"parallel","code_execution.preload_timeout":12345,"code_execution.preload_retries":0}}`
	got := browserCall(router, http.MethodPatch, adminSettingsPath, patch, cookie)
	if got.Code != http.StatusOK {
		t.Fatalf("patch preload: %d %s", got.Code, got.Body)
	}
	var dto struct {
		Values     map[string]any    `json:"values"`
		Sources    map[string]string `json:"sources"`
		BaseValues map[string]any    `json:"base_values"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.Values["code_execution.preload_retries"] != float64(0) || dto.Values["code_execution.preload_mode"] != "parallel" || dto.Values["code_execution.preload_timeout"] != float64(12345) || dto.Sources["code_execution.preload_mode"] != "admin" || dto.BaseValues["code_execution.preload_mode"] != "lazy" {
		t.Fatalf("admin preparation projection: %s", got.Body)
	}
	created := browserCall(router, http.MethodPost, adminRoomsPath, `{"alias":"preload-snapshot","display_name":"Teacher"}`, cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create with preload snapshot: %d %s", created.Code, created.Body)
	}
	roomCookie := responseCookie(t, created)
	reset := browserCall(router, http.MethodPatch, adminSettingsPath, `{"expected_version":1,"overrides":{"code_execution.preload_mode":null,"code_execution.preload_timeout":null,"code_execution.preload_retries":null}}`, cookie)
	if reset.Code != http.StatusOK {
		t.Fatalf("reset preload: %d %s", reset.Code, reset.Body)
	}
	saved := browserCall(router, http.MethodGet, "/api/v1/rooms/preload-snapshot/settings", "", roomCookie)
	if saved.Code != http.StatusOK || !strings.Contains(saved.Body.String(), `"preload_mode":"parallel"`) || !strings.Contains(saved.Body.String(), `"preload_retries":0`) || !strings.Contains(saved.Body.String(), `"preload_timeout_ms":12345`) {
		t.Fatalf("reset mutated existing room: %d %s", saved.Code, saved.Body)
	}
}

func TestAdminValidationDetails(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	session := browserCall(router, http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil)
	cookie := responseCookie(t, session)
	patch := `{"expected_version":0,"overrides":{"protection.pow.create_enabled":true,"room_defaults.max_participants":0}}`
	got := browserCall(router, http.MethodPatch, adminSettingsPath, patch, cookie)
	if got.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", got.Code, got.Body)
	}
	var body struct {
		Error struct {
			Details struct {
				Issues []struct{ Field, Message, Hint string }
			}
		}
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Error.Details.Issues) != 2 {
		t.Fatalf("expected both field errors: %s", got.Body)
	}
	if !strings.Contains(got.Body.String(), "secret_file") || strings.Contains(got.Body.String(), cfg.Admin.Token) {
		t.Fatal("missing recovery hint or exposed administrator token")
	}
	current := browserCall(router, http.MethodGet, adminSettingsPath, "", cookie)
	if !strings.Contains(current.Body.String(), `"version":0`) {
		t.Fatal("rejected patch changed settings")
	}
}
