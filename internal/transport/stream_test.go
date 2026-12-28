package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func TestStreamParity(t *testing.T) {
	router, db := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	editor := editorClient(t, router, owner)
	server := httptest.NewServer(router)
	defer server.Close()
	svc := collaboration.NewService(storage.NewRooms("sqlite", zap.NewNop(), db))
	actor := collaboration.Actor{Alias: "updates-demo", Token: access.Hash(owner.Value)}

	push := func(t *testing.T) {
		t.Helper()
		receipt, err := svc.PushBatch(t.Context(), actor, collaboration.BatchRequest{
			ProtocolVersion: 1, ClientID: editor, BatchID: retryBatchID,
			Updates: []collaboration.Edit{{Changes: json.RawMessage(`[[0,"first"]]`)}},
		})
		if err != nil || receipt.EventSeq != 2 {
			t.Fatalf("direct commit: %+v %v", receipt, err)
		}
	}

	t.Run("notification loss and applied cursor", func(t *testing.T) {
		stream := openEventStream(t, server.URL, editor, "1", "99", owner)
		defer func() { _ = stream.Body.Close() }()
		if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream refused: %v", stream.Status)
		}
		push(t)
		if text := readFallbackEdit(t, bufio.NewScanner(stream.Body), 2, ""); text != "first" {
			t.Fatal("wrong replay text", text)
		}
	})
	t.Run("reconnect replays unapplied event", func(t *testing.T) {
		push(t)
		stream := openEventStream(t, server.URL, editor, "1", "2", owner)
		defer func() { _ = stream.Body.Close() }()
		if text := readFallbackEdit(t, bufio.NewScanner(stream.Body), 2, ""); text != "first" {
			t.Fatal("wrong replay text", text)
		}
	})
	t.Run("close terminates guest stream", func(t *testing.T) {
		push(t)
		guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
		client := editorClient(t, router, guest)
		stream := openEventStream(t, server.URL, client, "2", "", guest)
		defer func() { _ = stream.Body.Close() }()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(t.Context(), `
UPDATE rooms SET status='closed',closed_at=created_at,
closed_by=(SELECT id FROM participants WHERE room_id=rooms.id AND role='reviewer' LIMIT 1),
final_revision=1,final_event_seq=2 WHERE alias='updates-demo'`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}

		lines := bufio.NewScanner(stream.Body)
		for lines.Scan() {
			if lines.Text() == "event: access.closed" {
				return
			}
		}
		t.Fatalf("closed access event missing: %v", lines.Err())
	})
}

func openEventStream(t *testing.T, base, client, after, seen string, cookie *http.Cookie) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s%s/events?client_id=%s&after_event_seq=%s", base, editRoom, client, after), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	if seen != "" {
		req.Header.Set("Last-Event-ID", seen)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = response.Body.Close()
	})
	return response
}

func readEventID(t *testing.T, response *http.Response, want string) {
	t.Helper()
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() {
		id, found := strings.CutPrefix(lines.Text(), "id: ")
		if found {
			if id != want {
				t.Fatalf("durable ID %s, want %s", id, want)
			}
			return
		}
	}
	t.Fatalf("durable event missing: %v", lines.Err())
}

func TestPresenceOnSSE(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	editor := editorClient(t, router, owner)
	server := httptest.NewServer(router)
	defer server.Close()
	stream := openEventStream(t, server.URL, editor, "1", "", owner)
	defer func() { _ = stream.Body.Close() }()
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("presence stream: %v", stream.Status)
	}
	snapshot := browserCall(router, http.MethodGet, editRoom+"/presence", "", owner)
	if snapshot.Code != http.StatusOK || !strings.Contains(snapshot.Body.String(), `"participant_count":1`) {
		t.Fatalf("presence roster: %d %s", snapshot.Code, snapshot.Body)
	}
	update := `{"client_id":"` + editor + `","presence_seq":1,"revision":0,"selections":[{"anchor":0,"head":0}],"primary":0}`
	reply := browserCall(router, http.MethodPost, editRoom+"/presence", update, owner)
	if reply.Code != http.StatusNoContent {
		t.Fatalf("presence update: %d %s", reply.Code, reply.Body)
	}
	bad := browserCall(router, http.MethodPost, editRoom+"/presence", strings.Replace(update, `"anchor":0`, `"anchor":1`, 1), owner)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid presence position: %d %s", bad.Code, bad.Body)
	}
	lines := bufio.NewScanner(stream.Body)
	for lines.Scan() {
		if lines.Text() == "event: presence.updated" {
			return
		}
	}
	t.Fatalf("presence notice missing: %v", lines.Err())
}

func TestPresenceHTTPWithoutStream(t *testing.T) {
	router, db := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	client := editorClient(t, router, guest)
	sync := browserCall(router, http.MethodGet, editRoom+"/sync?client_id="+client+"&after_event_seq=1", "", guest)
	if sync.Code != http.StatusOK {
		t.Fatalf("catch-up status: %d", sync.Code)
	}
	checkPresenceStatus := func(cookie *http.Cookie, clientID string, want int, code string) {
		t.Helper()
		update := `{"client_id":"` + clientID + `","presence_seq":1,"revision":0,"selections":[],"primary":0}`
		reply := browserCall(router, http.MethodPost, editRoom+"/presence", update, cookie)
		if reply.Code != want || !strings.Contains(reply.Body.String(), code) {
			t.Errorf("presence status = %d, want %d with %q", reply.Code, want, code)
		}
	}
	checkPresenceStatus(guest, client, http.StatusConflict, "stale_connection")
	checkPresenceStatus(owner, client, http.StatusForbidden, "client_forbidden")

	roster := browserCall(router, http.MethodGet, editRoom+"/presence", "", owner)
	if roster.Code != http.StatusOK || !strings.Contains(roster.Body.String(), `"participant_count":0`) {
		t.Fatalf("reviewer presence snapshot after catch-up: status %d, want 200 with no participants", roster.Code)
	}
	expired := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Casey"}`, nil))
	expiredClient := editorClient(t, router, expired)
	digest := access.Hash(expired.Value)
	if _, err := db.ExecContext(t.Context(), "UPDATE sessions SET expires_at=created_at WHERE token_hash=$1", digest[:]); err != nil {
		t.Fatal(err)
	}
	checkPresenceStatus(expired, expiredClient, http.StatusUnauthorized, "session_required")

	closed := browserCall(router, http.MethodPost, editRoom+"/close", "", owner)
	if closed.Code != http.StatusOK {
		t.Fatalf("close status: %d", closed.Code)
	}
	checkPresenceStatus(guest, client, http.StatusGone, "room_closed")
}

func TestPollingPresenceRegistration(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.RoomDefaults.MaxParticipants = 1
	router := roomRouterForDatabase(t, cfg, db, false)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	clientID := editorClient(t, router, owner)
	register := func(cookie *http.Cookie, id string) *httptest.ResponseRecorder {
		return browserCall(router, http.MethodPost, editRoom+"/presence/polling", fmt.Sprintf(`{"client_id":%q}`, id), cookie)
	}
	for _, tc := range []struct {
		cookie *http.Cookie
		status int
		code   string
	}{
		{nil, http.StatusUnauthorized, "session_required"},
		{guest, http.StatusForbidden, "client_forbidden"},
	} {
		got := register(tc.cookie, clientID)
		if got.Code != tc.status || !strings.Contains(got.Body.String(), tc.code) {
			t.Errorf("registration = %d, want %d %q", got.Code, tc.status, tc.code)
		}
	}
	reply := register(owner, clientID)
	if reply.Code != http.StatusOK {
		t.Fatalf("registration status = %d, want 200", reply.Code)
	}
	var registered struct {
		ID string `json:"polling_id"`
	}
	if err := json.Unmarshal(reply.Body.Bytes(), &registered); err != nil || registered.ID == "" {
		t.Fatalf("missing polling generation: %v", err)
	}
	if got := register(owner, clientID); got.Code != http.StatusOK || got.Body.String() != reply.Body.String() {
		t.Fatal("retry after a lost registration response changed the generation")
	}
	update := func(router http.Handler, pollingID string, anchor int) *httptest.ResponseRecorder {
		payload := fmt.Sprintf(`{"client_id":%q,"presence_seq":1,"revision":0,"selections":[{"anchor":%d,"head":0}],"primary":0%s}`,
			clientID, anchor, pollingID)
		return browserCall(router, http.MethodPost, editRoom+"/presence", payload, owner)
	}
	if got := update(router, "", 0); got.Code != http.StatusConflict {
		t.Errorf("SSE POST against polling status = %d, want 409", got.Code)
	}
	field := fmt.Sprintf(`,"polling_id":%q`, registered.ID)
	if got := update(router, field, -1); got.Code != http.StatusBadRequest {
		t.Errorf("invalid cursor status = %d, want 400", got.Code)
	}
	if got := update(router, field, 0); got.Code != http.StatusNoContent {
		t.Errorf("polling update status = %d, want 204", got.Code)
	}
	if got := register(guest, editorClient(t, router, guest)); got.Code != http.StatusTooManyRequests || !strings.Contains(got.Body.String(), "room_full") {
		t.Errorf("registration over limit = %d, want 429 room_full", got.Code)
	}
	restarted := roomRouterForDatabase(t, cfg, db, false)
	if got := update(restarted, field, 0); got.Code != http.StatusConflict {
		t.Errorf("old polling generation after restart = %d, want 409", got.Code)
	}
	afterRestart := browserCall(restarted, http.MethodPost, editRoom+"/presence/polling", fmt.Sprintf(`{"client_id":%q}`, clientID), owner)
	if afterRestart.Code != http.StatusOK || strings.Contains(afterRestart.Body.String(), registered.ID) {
		t.Fatal("restarting reused the previous polling generation")
	}
	if got := browserCall(router, http.MethodPost, editRoom+"/close", "", owner); got.Code != http.StatusOK {
		t.Fatalf("close status = %d, want 200", got.Code)
	}
	if got := register(owner, clientID); got.Code != http.StatusGone {
		t.Errorf("closed room registration = %d, want 410", got.Code)
	}
}

func TestPollingPresenceValidatesUpdate(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	clientID := editorClient(t, router, owner)
	payload := fmt.Sprintf(`{"client_id":%q}`, clientID)
	registered := browserCall(router, http.MethodPost, editRoom+"/presence/polling", payload, owner)
	var generation struct {
		ID string `json:"polling_id"`
	}
	if err := json.Unmarshal(registered.Body.Bytes(), &generation); err != nil || generation.ID == "" {
		t.Fatalf("failed to register polling: status %d, %v", registered.Code, err)
	}
	for _, fields := range []string{
		`"selections":[]`,
		`"selections":[],"presence_seq":null`,
		`"selections":[],"presence_seq":-1`,
		`"selections":[],"presence_seq":9007199254740992`,
		`"presence_seq":1`,
		`"presence_seq":1,"selections":null`,
	} {
		body := fmt.Sprintf(`{"client_id":%q,"polling_id":%q,"revision":0,"primary":0,%s}`, clientID, generation.ID, fields)
		got := browserCall(router, http.MethodPost, editRoom+"/presence", body, owner)
		if got.Code != http.StatusBadRequest {
			t.Errorf("polling update with fields %q = %d, want 400", fields, got.Code)
		}
	}
}

func TestPollingRegistrationRequiresBrowserOriginAndCSRF(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	clientID := editorClient(t, router, owner)
	body := fmt.Sprintf(`{"client_id":%q}`, clientID)
	for _, tc := range []struct{ origin, csrf, code string }{
		{"https://invalid.example", "1", "invalid_origin"},
		{testOrigin, "", "csrf_required"},
	} {
		req := httptest.NewRequest(http.MethodPost, editRoom+"/presence/polling", strings.NewReader(body))
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("X-PotamPad-CSRF", tc.csrf)
		req.AddCookie(owner)
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, req)
		if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), tc.code) {
			t.Errorf("registration with bad browser proof = %d, want 403 %s", reply.Code, tc.code)
		}
	}
}

type presenceBody struct {
	payload         []byte
	beforeFirstRead func()
}

func (body *presenceBody) Read(buf []byte) (int, error) {
	if body.beforeFirstRead != nil {
		body.beforeFirstRead()
		body.beforeFirstRead = nil
	}
	if len(body.payload) == 0 {
		return 0, io.EOF
	}
	n := copy(buf, body.payload)
	body.payload = body.payload[n:]
	return n, nil
}

func TestPollingRegistrationChecksRoomAfterReadingBody(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	clientID := editorClient(t, router, owner)
	body := &presenceBody{
		payload: []byte(fmt.Sprintf(`{"client_id":%q}`, clientID)),
		beforeFirstRead: func() {
			if got := browserCall(router, http.MethodPost, editRoom+"/close", "", owner); got.Code != http.StatusOK {
				t.Fatalf("close while reading the request body: %d", got.Code)
			}
		},
	}
	req := httptest.NewRequest(http.MethodPost, editRoom+"/presence/polling", body)
	req.AddCookie(owner)
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("X-PotamPad-CSRF", "1")
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, req)
	if reply.Code != http.StatusGone {
		t.Fatalf("registration after closure = %d, want 410", reply.Code)
	}
}
