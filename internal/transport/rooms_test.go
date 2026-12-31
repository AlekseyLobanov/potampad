package transport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/AlekseyLobanov/potampad/internal/testdb"
	"go.uber.org/zap"
)

const testOrigin = "https://potampad.example"

func TestAccessMatrix(t *testing.T) {
	router, db := roomTestRouter(t)
	create := browserCall(router, "POST", "/api/v1/rooms", `{"alias":"demo","display_name":"Alex"}`, nil)
	if create.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", create.Code, create.Body)
	}
	var created struct {
		Secret string `json:"reviewer_secret"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	reviewer := responseCookie(t, create)
	if !reviewer.HttpOnly || !reviewer.Secure || reviewer.Path != "/api/v1/rooms/demo" ||
		create.Header().Get("Cache-Control") != "no-store" || created.Secret == "" {
		t.Fatalf("invalid create response or cookie: %+v", reviewer)
	}
	base := "/api/v1/rooms/demo"
	join := browserCall(router, "POST", base+"/join", `{"display_name":"Sam"}`, nil)
	if join.Code != http.StatusOK {
		t.Fatalf("join: %d %s", join.Code, join.Body)
	}
	guest := responseCookie(t, join)

	for _, tc := range []struct {
		name, method, path, body string
		cookie                   *http.Cookie
		want                     int
		contains                 string
	}{
		{"guest settings", "GET", base + "/settings", "", guest, 200, `"batch_interval_ms":250`},
		{"reviewer settings", "GET", base + "/settings", "", reviewer, 200, `"group_pause_ms":1000`},
		{"guest client", "POST", base + "/clients", "", guest, 201, `"initial_event_seq":1`},
		{"anonymous client", "POST", base + "/clients", "", nil, 401, "session_required"},
		{"guest grant", "POST", base + "/reviewer-links", "", guest, 403, "reviewer_required"},
		{"renew reviewer link", "POST", base + "/reviewer-links", "", reviewer, 201, "#reviewer="},
		{"bad grant", "POST", base + "/reviewer", `{"secret":"notvalid"}`, guest, 401, "invalid_reviewer_secret"},
		{"join bearer", "POST", base + "/join", `{"session_mode":"bearer","display_name":"Sam"}`, nil, 200, `"token"`},
		{"promote with original secret", "POST", base + "/reviewer", `{"secret":"` + created.Secret + `"}`, guest, 200, `"role":"reviewer"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := browserCall(router, tc.method, tc.path, tc.body, tc.cookie)
			if got.Code != tc.want || !strings.Contains(got.Body.String(), tc.contains) {
				t.Fatalf("got %d %s, want status %d and %q", got.Code, got.Body, tc.want, tc.contains)
			}
		})
	}
	checkOriginAndClosure(t, router, db, base, reviewer)
}

func checkOriginAndClosure(t *testing.T, router http.Handler, db *sql.DB, base string, reviewer *http.Cookie) {
	t.Helper()
	for _, origin := range []string{"", "https://other.example"} {
		r := httptest.NewRequest(http.MethodPost, base+"/clients", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("X-PotamPad-CSRF", "1")
		r.AddCookie(reviewer)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("origin %q allowed with status %d", origin, w.Code)
		}
	}
	noCSRF := httptest.NewRequest(http.MethodPost, base+"/clients", nil)
	noCSRF.Header.Set("Origin", testOrigin)
	noCSRF.AddCookie(reviewer)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, noCSRF)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF header returned %d", w.Code)
	}
	guestJoin := browserCall(router, "POST", base+"/join", `{"display_name":"Sam"}`, nil)
	guest := responseCookie(t, guestJoin)
	if _, err := db.ExecContext(t.Context(), `
UPDATE rooms SET status='closed', closed_at=created_at,
closed_by=(SELECT id FROM participants WHERE room_id=rooms.id AND role='reviewer' LIMIT 1),
final_revision=0,final_event_seq=1 WHERE alias='demo'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, suffix string
		cookie         *http.Cookie
		want           int
	}{
		{"GET", "/session", guest, 200},
		{"GET", "/settings", guest, 410},
		{"POST", "/join", nil, 410},
		{"POST", "/clients", guest, 410},
		{"GET", "/settings", reviewer, 200},
		{"POST", "/reviewer-links", reviewer, 201},
		{"DELETE", "/session", reviewer, 204},
		{"GET", "/settings", reviewer, 401},
	} {
		got := browserCall(router, tc.method, base+tc.suffix, "", tc.cookie)
		if got.Code != tc.want {
			t.Fatalf("%s %s: got %d %s, want %d", tc.method, tc.suffix, got.Code, got.Body, tc.want)
		}
	}
}

func TestNewRoomParticipantsRequireDisplayNames(t *testing.T) {
	router, db := roomTestRouter(t)
	const rooms = "/api/v1/rooms"
	const base = rooms + "/names-demo"

	missing := browserCall(router, http.MethodPost, rooms, `{"alias":"names-demo"}`, nil)
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "display_name_required") {
		t.Fatalf("create without a display name: %d %s", missing.Code, missing.Body)
	}
	created := browserCall(router, http.MethodPost, rooms, `{"alias":"names-demo","display_name":"Alex"}`, nil)
	owner := responseCookie(t, created)
	var result struct {
		Secret string `json:"reviewer_secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil || result.Secret == "" {
		t.Fatalf("read reviewer secret: %v", err)
	}

	for _, check := range []struct {
		path, body string
	}{
		{"/join", ""},
		{"/join", `{"display_name":" \t "}`},
		{"/reviewer", `{"secret":"` + result.Secret + `"}`},
	} {
		got := browserCall(router, http.MethodPost, base+check.path, check.body, nil)
		if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "display_name_required") ||
			got.Header().Get("Set-Cookie") != "" {
			t.Fatalf("unnamed entry via %s: %d %s", check.path, got.Code, got.Body)
		}
	}
	var participants int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM participants").Scan(&participants); err != nil || participants != 1 {
		t.Fatalf("participant count after rejected entries: %d (%v)", participants, err)
	}
	resumed := browserCall(router, http.MethodPost, base+"/join", "", owner)
	if resumed.Code != http.StatusOK || !strings.Contains(resumed.Body.String(), `"display_name":"Alex"`) {
		t.Fatalf("resume named session: %d %s", resumed.Code, resumed.Body)
	}
	reviewer := browserCall(router, http.MethodPost, base+"/reviewer",
		`{"secret":"`+result.Secret+`","display_name":"  Sam  "}`, nil)
	if reviewer.Code != http.StatusOK || !strings.Contains(reviewer.Body.String(), `"display_name":"Sam"`) {
		t.Fatalf("create named reviewer: %d %s", reviewer.Code, reviewer.Body)
	}
}

func TestBearerOwnershipAndMutationBody(t *testing.T) {
	router, _ := roomTestRouter(t)
	for _, invalid := range []string{"null", `{"unexpected":"field"}`, "{} {}"} {
		got := browserCall(router, http.MethodPost, "/api/v1/rooms", invalid, nil)
		if got.Code != http.StatusBadRequest {
			t.Fatalf("invalid request body accepted: %s (%d)", invalid, got.Code)
		}
	}
	create := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"demo","display_name":"Alex"}`, nil)
	owner := responseCookie(t, create)
	guestJoin := browserCall(router, http.MethodPost, "/api/v1/rooms/demo/join", `{"session_mode":"bearer","display_name":"Sam"}`, owner)
	var guest struct {
		Session struct{ Token string } `json:"session"`
	}
	if err := json.Unmarshal(guestJoin.Body.Bytes(), &guest); err != nil || guest.Session.Token == "" || guest.Session.Token == owner.Value {
		t.Fatal("bearer credentials did not receive an independent token")
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/rooms/demo/clients", nil)
	r.Header.Set("Authorization", "Bearer "+guest.Session.Token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("non-browser bearer request failed: %d %s", w.Code, w.Body)
	}
	var reply struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.ClientID == "" {
		t.Fatal("missing client ID")
	}
	got := browserCall(router, http.MethodGet, "/api/v1/rooms/demo/sync?after_event_seq=1&client_id="+reply.ClientID, "", owner)
	if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "client_forbidden") {
		t.Fatalf("foreign editor client was accepted: %d %s", got.Code, got.Body)
	}
}

func responseCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	response := w.Result()
	defer func() { _ = response.Body.Close() }()
	cookies := response.Cookies()
	cookies = slices.DeleteFunc(cookies, func(cookie *http.Cookie) bool {
		return cookie.Name == adminCookie && cookie.Path == adminPath && cookie.MaxAge < 0
	})
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want one", len(cookies))
	}
	return cookies[0]
}

func TestAdminOnlyCreation(t *testing.T) {
	router, db := roomTestRouter(t)
	if _, err := db.ExecContext(t.Context(), "UPDATE admin_settings SET overrides=$1 WHERE id=1", `{"creation.public_creation_enabled":false}`); err != nil {
		t.Fatal(err)
	}
	public := browserCall(router, "GET", "/api/v1/capabilities", "", nil)
	if public.Code != http.StatusOK || !strings.Contains(public.Body.String(), `"public_creation_enabled":false`) ||
		strings.Contains(public.Body.String(), "suggested_room_alias") {
		t.Fatalf("capabilities ignored override: %d %s", public.Code, public.Body)
	}
	got := browserCall(router, "POST", "/api/v1/rooms", `{"display_name":"Alex"}`, nil)
	if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "public_creation_disabled") {
		t.Fatalf("create ignored override: %d %s", got.Code, got.Body)
	}
}

func TestSuggestedRoomAlias(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Alias.WordCount = 4
	cfg.Alias.AllowCustom = true
	router := roomRouterForDatabase(t, cfg, db, false)
	const capabilities = "/api/v1/capabilities"
	const rooms = "/api/v1/rooms"
	got := browserCall(router, http.MethodGet, capabilities, "", nil)
	if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("capabilities: %d %s", got.Code, got.Body)
	}
	var response struct {
		Alias string `json:"suggested_room_alias"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(strings.Split(response.Alias, "-")) != cfg.Alias.WordCount {
		t.Fatalf("suggested alias %q does not use %d words", response.Alias, cfg.Alias.WordCount)
	}

	body := `{"alias":"` + response.Alias + `","display_name":"Alex"}`
	created := browserCall(router, http.MethodPost, rooms, body, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create suggested alias: %d %s", created.Code, created.Body)
	}
	var result room.Created
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Room.Alias != response.Alias {
		t.Fatalf("created alias %q differs from suggestion %q", result.Room.Alias, response.Alias)
	}
	conflict := browserCall(router, http.MethodPost, rooms, body, nil)
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "alias_taken") {
		t.Fatalf("taken suggestion: %d %s", conflict.Code, conflict.Body)
	}

	cfg.Alias.AllowCustom = false
	router = roomRouterForDatabase(t, cfg, db, false)
	got = browserCall(router, http.MethodGet, capabilities, "", nil)
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), "suggested_room_alias") {
		t.Fatalf("capabilities with custom aliases disabled: %d %s", got.Code, got.Body)
	}
}

func roomTestRouter(t *testing.T) (http.Handler, *sql.DB) {
	t.Helper()
	cfg, db := roomTestDatabase(t)
	return roomRouterForDatabase(t, cfg, db, false), db
}

func roomTestConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.PublicURL = testOrigin
	cfg.Admin.Token = "synthetic-admin-token"
	return cfg
}

var roomDatabaseTemplate testdb.Template

func roomTestDatabase(t *testing.T) (config.Config, *sql.DB) {
	t.Helper()
	cfg := roomTestConfig(t)
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "rooms.db")
	if err := roomDatabaseTemplate.Copy(t.Context(), cfg.Database.SQLitePath, func(ctx context.Context, path string) error {
		database := cfg.Database
		database.SQLitePath = path
		db, err := storage.Open(ctx, database)
		if err != nil {
			return fmt.Errorf("open SQLite template: %w", err)
		}
		return errors.Join(storage.Migrate(ctx, db, database.Driver), db.Close())
	}); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return cfg, db
}

func roomRouterForDatabase(t *testing.T, cfg config.Config, db *sql.DB, enableAdmin bool, loggers ...*zap.Logger) http.Handler {
	t.Helper()
	repo := storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db)
	service, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, zap.NewNop(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if enableAdmin {
		administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, repo)
		logger := zap.NewNop()
		if len(loggers) != 0 {
			logger = loggers[0]
		}
		return NewAppRouter(cfg, db, service, administrator, nil, nil, storage.NewReadiness(cfg.Database.Driver, db, logger), logger)
	}
	return NewRouter(cfg, db, service)
}

func browserCall(router http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("X-PotamPad-CSRF", "1")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func TestReviewAndAdmissionEndpoints(t *testing.T) {
	router, _ := roomTestRouter(t)
	base := "/api/v1/rooms/review-endpoints"
	owner := responseCookie(t, browserCall(router, "POST", "/api/v1/rooms",
		`{"alias":"review-endpoints","display_name":"Owner"}`, nil))
	guest := responseCookie(t, browserCall(router, "POST", base+"/join", `{"display_name":"Guest"}`, nil))
	for _, tc := range []struct {
		method, path, body string
		cookie             *http.Cookie
		status             int
	}{
		{"PUT", "/admission", `{"locked":true}`, guest, 403},
		{"PUT", "/admission", `{"locked":true}`, owner, 200},
		{"POST", "/join", `{"display_name":"New"}`, nil, 403},
		{"POST", "/join", `{}`, guest, 200},
		{"POST", "/history/notes", `{"text":"First","revision":0}`, guest, 403},
		{"GET", "/history/list", "", guest, 403},
		{"GET", "/history/list?anchor_item=1", "", owner, 400},
		{"GET", "/history/list?anchor_item=1&after_item=1&through_event_seq=0&through_review_seq=0", "", owner, 400},
		{"GET", "/history/list?anchor_item=1&through_event_seq=1&through_review_seq=0", "", owner, 200},
		{"GET", "/history/review", "", owner, 200},
		{"POST", "/review-context", `{"client_id":"unknown","sequence":1}`, guest, 403},
	} {
		got := browserCall(router, tc.method, base+tc.path, tc.body, tc.cookie)
		if got.Code != tc.status {
			t.Fatalf("%s %s: got %d %s, want %d", tc.method, tc.path, got.Code, got.Body, tc.status)
		}
	}
	created := browserCall(router, "POST", base+"/history/notes", `{"text":"First","revision":0}`, owner)
	if created.Code != http.StatusCreated {
		t.Fatalf("create note: %d %s", created.Code, created.Body)
	}
	var note struct{ ID string }
	if err := json.Unmarshal(created.Body.Bytes(), &note); err != nil || note.ID == "" {
		t.Fatalf("invalid note response: %s (%v)", created.Body, err)
	}
	path := base + "/history/notes/" + note.ID
	for i, status := range []int{200, 409} {
		got := browserCall(router, "PATCH", path, `{"text":"Edited","expected_version":1}`, owner)
		if got.Code != status {
			t.Fatalf("note edit %d: %d %s, want %d", i, got.Code, got.Body, status)
		}
	}
}

func TestReviewClockStartsWithFirstCandidateAndStopsAtClose(t *testing.T) {
	router, _ := roomTestRouter(t)
	const roomPath = "/api/v1/rooms/review-clock"
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms",
		`{"alias":"review-clock","display_name":"Owner"}`, nil))
	initial := readReviewClock(t, router, roomPath, owner)
	if initial.InterviewStartedAt != nil || initial.ServerNow.IsZero() {
		t.Fatalf("clock before first candidate: %+v", initial)
	}
	guest := responseCookie(t, browserCall(router, http.MethodPost, roomPath+"/join", `{"display_name":"Candidate"}`, nil))
	started := readReviewClock(t, router, roomPath, owner)
	if started.InterviewStartedAt == nil || started.InterviewStartedAt.After(started.ServerNow) ||
		started.EventSeq != initial.EventSeq {
		t.Fatalf("first candidate clock: %+v", started)
	}
	second := browserCall(router, http.MethodPost, roomPath+"/join", `{"display_name":"Second"}`, nil)
	if second.Code != http.StatusOK {
		t.Fatalf("second candidate join: %d %s", second.Code, second.Body)
	}
	guestSession := browserCall(router, http.MethodGet, roomPath+"/session", "", guest)
	if strings.Contains(guestSession.Body.String(), "review_status") {
		t.Fatal("participant received reviewer clock and cut")
	}
	closed := browserCall(router, http.MethodPost, roomPath+"/close", "", owner)
	if closed.Code != http.StatusOK {
		t.Fatalf("close: %d %s", closed.Code, closed.Body)
	}
	final := readReviewClock(t, router, roomPath, owner)
	if final.InterviewStartedAt == nil || !final.InterviewStartedAt.Equal(*started.InterviewStartedAt) ||
		final.ClosedAt == nil || final.ClosedAt.Before(*started.InterviewStartedAt) || final.EventSeq <= started.EventSeq {
		t.Fatalf("closed clock: %+v", final)
	}
}

func readReviewClock(t *testing.T, router http.Handler, roomPath string, cookie *http.Cookie) sessionReviewStatus {
	t.Helper()
	response := browserCall(router, http.MethodGet, roomPath+"/session", "", cookie)
	var result struct {
		Review sessionReviewStatus `json:"review_status"`
	}
	if response.Code != http.StatusOK {
		t.Fatalf("session: %d %s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Review
}
