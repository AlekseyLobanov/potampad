package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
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

	t.Run("notification loss and applied cursor", func(t *testing.T) {
		stream := openEventStream(t, server.URL, editor, "1", "99", owner)
		defer func() { _ = stream.Body.Close() }()
		if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream refused: %v", stream.Status)
		}
		receipt, err := svc.PushBatch(t.Context(), actor, collaboration.BatchRequest{
			ProtocolVersion: 1, ClientID: editor, BatchID: retryBatchID,
			Updates: []collaboration.Edit{{Changes: json.RawMessage(`[[0,"first"]]`)}},
		})
		if err != nil || receipt.EventSeq != 2 {
			t.Fatalf("direct commit: %+v %v", receipt, err)
		}
		readEventID(t, stream, "2")
	})
	t.Run("reconnect replays unapplied event", func(t *testing.T) {
		stream := openEventStream(t, server.URL, editor, "1", "2", owner)
		defer func() { _ = stream.Body.Close() }()
		readEventID(t, stream, "2")
	})
	t.Run("close terminates guest stream", func(t *testing.T) {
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
