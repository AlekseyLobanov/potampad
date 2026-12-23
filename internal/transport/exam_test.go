package transport

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestClassroomSeatHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkSeatHTTP(t, driver) })
	}
}

func checkSeatHTTP(t *testing.T, driver string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	r, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{MaxUsers: new(1), Notes: "secret private note", Content: "private seed", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	base := "/api/v1/rooms/" + r.Alias
	call := func(method, path, body string, cookie *http.Cookie, status int) string {
		t.Helper()
		got := browserCall(router, method, path, body, cookie)
		if got.Code != status {
			t.Fatalf("%s %s=%d %s want%d", method, path, got.Code, got.Body, status)
		}
		if got.Header().Get("Cache-Control") != noStore && status != 204 {
			t.Fatal("cacheable room data")
		}
		return got.Body.String()
	}
	available := call("GET", base+"/availability", "", nil, 200)
	if !strings.Contains(available, `"protocol_version":3`) || strings.Contains(available, "private") {
		t.Fatal(available)
	}
	call("GET", base+"/exam-state", "", nil, 401)
	call("GET", base+"/document", "", nil, 401)
	call("POST", base+"/join", `{"display_name":"Old","protocol_version":2}`, nil, 409)
	joined := browserCall(router, "POST", base+"/join", `{"display_name":"Student","protocol_version":3}`, nil)
	if joined.Code != 200 {
		t.Fatalf("join%d %s", joined.Code, joined.Body)
	}
	cookie := responseCookie(t, joined)
	var j struct {
		Session struct {
			ParticipantID string `json:"participant_id"`
		}
	}
	if err := json.Unmarshal(joined.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		call("POST", base+"/join", `{"protocol_version":3}`, cookie, 200)
	}
	bootstrap := call("POST", base+"/clients", `{"protocol_version":3}`, cookie, 201)
	if !strings.Contains(bootstrap, `"exam_state"`) || strings.Contains(bootstrap, "secret private note") {
		t.Fatal(bootstrap)
	}
	call("POST", base+"/clients", `{"protocol_version":2}`, cookie, 409)
	settingsBody := call("GET", base+"/settings", "", cookie, 200)
	if !strings.Contains(settingsBody, `"protocol_version":3`) {
		t.Fatalf("classroom settings advertise wrong protocol %s", settingsBody)
	}
	exam := call("GET", base+"/exam-state", "", cookie, 200)
	for _, hidden := range []string{"notes", "title", "max_users", "active_seats", "admission_locked"} {
		if strings.Contains(exam, hidden) {
			t.Fatal(exam)
		}
	}
	call("GET", base+"/admissions", "", cookie, 403)
	call("POST", base+"/join", `{"display_name":"Lost","protocol_version":3}`, nil, 409)
	manage := managementCallerFor(t, router)
	admin := responseCookie(t, manage("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	manage("GET", managementRoomsPath+"/"+r.ID+"/admissions", "", "", admin, true, 200)
	manage("DELETE", managementRoomsPath+"/"+r.ID+"/admissions/"+j.Session.ParticipantID, "", "", admin, true, 204)
	call("GET", base+"/document", "", cookie, 401)
	call("POST", base+"/join", `{"display_name":"New","protocol_version":3}`, nil, 200)
	begin := time.Now().UTC().Add(time.Hour)
	end := begin.Add(time.Hour)
	r2, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000002", storage.ManagedRoomInput{BeginAt: &begin, EndAt: &end, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	early := call("POST", "/api/v1/rooms/"+r2.Alias+"/join", `{"display_name":"Early","protocol_version":3}`, nil, 409)
	if !strings.Contains(early, `"opens_at":`) {
		t.Fatal(early)
	}
}

func TestClassroomSeatStreams(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, transport := range []string{"sse", "ws"} {
			t.Run(driver+"/"+transport, func(t *testing.T) { checkSeatStream(t, driver, transport) })
		}
	}
}

func checkSeatStream(t *testing.T, driver, transport string, deadline ...bool) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	store := storage.NewRooms(driver, zap.NewNop(), db)
	r, err := store.CreateManagedRoom(t.Context(), storage.Principal{Kind: storage.PrincipalAdmin}, "019b3f00-0000-7000-8000-000000000001", storage.ManagedRoomInput{MaxUsers: new(1), Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	router := roomRouterForDatabase(t, cfg, db, true)
	base := "/api/v1/rooms/" + r.Alias
	joined := browserCall(router, "POST", base+"/join", `{"display_name":"Student","protocol_version":3}`, nil)
	if joined.Code != 200 {
		t.Fatal(joined.Body)
	}
	cookie := responseCookie(t, joined)
	var j struct {
		Session struct {
			ParticipantID string `json:"participant_id"`
		}
	}
	if err := json.Unmarshal(joined.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	boot := browserCall(router, "POST", base+"/clients", `{"protocol_version":3}`, cookie)
	var b struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	terminal := streamTestTerminal(deadline)
	revoke := func() {
		if terminal == "access.closed" {
			expireStreamTestRoom(t, store, db, driver, r.ID)
			return
		}

		call("DELETE", managementRoomsPath+"/"+r.ID+"/admissions/"+j.Session.ParticipantID, "", "", admin, true, 204)
	}
	if transport == "sse" {
		checkSeatSSE(ctx, t, server.URL+base+"/events?after_event_seq=1&client_id="+b.ClientID, cookie, revoke, terminal)
	} else {
		headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{cookie.Name + "=" + cookie.Value}}
		ws, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+base+"/ws?after_event_seq=1&client_id="+b.ClientID, &websocket.DialOptions{HTTPHeader: headers})
		if response != nil && response.Body != nil {
			defer func() { _ = response.Body.Close() }()
		}
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ws.CloseNow() }()
		revoke()
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("missing revoked WS control: %v", err)
			}
			if strings.Contains(string(raw), `"type":"`+terminal+`"`) {
				break
			}
			if !strings.Contains(string(raw), `"type":"presence.`) {
				t.Fatalf("unexpected pre-revoke frame %s", raw)
			}
		}
		if _, _, err := ws.Read(ctx); err == nil {
			t.Fatal("revoked WS remained open")
		}
	}
}

func expireStreamTestRoom(t *testing.T, store *storage.Rooms, db *sql.DB, driver, id string) {
	t.Helper()
	stamp := time.Now().UTC().Add(-time.Second)
	var value any = stamp
	if driver == "sqlite" {
		value = stamp.Format("2006-01-02T15:04:05.000000Z")
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", id, value); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ExpireRooms(t.Context(), time.Now(), nil); err != nil {
		t.Fatal(err)
	}
}

func streamTestTerminal(deadline []bool) string {
	if len(deadline) > 0 && deadline[0] {
		return "access.closed"
	}
	return "access.revoked"
}

func checkSeatSSE(ctx context.Context, t *testing.T, url string, cookie *http.Cookie, revoke func(), terminal string) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.Status)
	}
	revoke()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "event: "+terminal) || strings.Contains(string(raw), "id:") {
		t.Fatalf("missing ephemeral revoked event %q", raw)
	}
}
