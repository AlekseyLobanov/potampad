package transport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/changeset"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/coder/websocket"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestWebSocketFallback(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	core, logs := observer.New(zap.InfoLevel)
	router := roomRouterForDatabase(t, cfg, db, true, zap.New(core))
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	editor := editorClient(t, router, owner)
	path := editRoom + "/ws?after_event_seq=1&client_id=" + editor
	failed := browserCall(router, http.MethodGet, path, "", owner)
	if failed.Code != http.StatusUpgradeRequired {
		t.Fatalf("expected failed WebSocket upgrade, got %d", failed.Code)
	}
	failure := assertRequestLog(t, logs, failed, "WebSocket upgrade failed", "192.0.2.1")
	var roomID string
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM rooms WHERE alias=$1", "updates-demo").Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if failure["room_id"] != roomID || failure["client_id"] != editor {
		t.Fatalf("upgrade failure lost room or editor client: %v", failure)
	}
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + path
	headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{owner.Name + "=" + owner.Value}}
	socket, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if response != nil && response.Body != nil {
		defer func() { _ = response.Body.Close() }()
	}
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer func() { _ = socket.CloseNow() }()
	first := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + editor + `","updates":[{"changes":[[0,"one"]]}]}`
	if err := socket.Write(ctx, websocket.MessageText, []byte(`{"type":"edit.push","request_id":"request-0","payload":`+first+`}`)); err != nil {
		t.Fatal(err)
	}
	wsEvent := checkSocketCommit(ctx, t, socket)
	if err := socket.CloseNow(); err != nil {
		t.Fatal(err)
	}
	fallback := openEventStream(t, server.URL, editor, "1", "2", owner)
	defer func() { _ = fallback.Body.Close() }()
	lines := bufio.NewScanner(fallback.Body)
	replayed := readFallbackEvent(t, lines, 2)
	var sseEvent collaboration.Event
	if err := json.Unmarshal([]byte(replayed), &sseEvent); err != nil || !bytes.Equal(wsEvent.Payload, sseEvent.Payload) {
		t.Fatal("WS and SSE canonical payloads differ", err)
	}
	text := applyFallbackEdit(t, 2, "", replayed)
	if text != "one" {
		t.Fatalf("wrong replayed text %q", text)
	}
	second := strings.Replace(first, retryBatchID, "019b3f00-0000-7000-8000-000000000033", 1)
	second = strings.Replace(second, `"base_revision":0`, `"base_revision":1`, 1)
	second = strings.Replace(second, `[[0,"one"]]`, `[3,[0,"two"]]`, 1)
	committed := browserCall(router, http.MethodPost, editRoom+"/updates", second, owner)
	if committed.Code != http.StatusOK {
		t.Fatalf("post after WebSocket loss: %d %s", committed.Code, committed.Body)
	}
	third := strings.Replace(second, "019b3f00-0000-7000-8000-000000000033", "019b3f00-0000-7000-8000-000000000034", 1)
	third = strings.Replace(third, `"base_revision":1`, `"base_revision":2`, 1)
	third = strings.Replace(third, `[3,[0,"two"]]`, `[6,[0,"three"]]`, 1)
	if committed := browserCall(router, http.MethodPost, editRoom+"/updates", third, owner); committed.Code != http.StatusOK {
		t.Fatalf("third push: %d", committed.Code)
	}
	text = readFallbackEdit(t, lines, 3, text)
	if text != "onetwo" {
		t.Fatalf("wrong text after HTTP push %q", text)
	}
	if got := readFallbackEdit(t, lines, 4, text); got != "onetwothree" {
		t.Fatalf("wrong text after buffered push %q", got)
	}
}

func checkSocketCommit(ctx context.Context, t *testing.T, socket *websocket.Conn) collaboration.Event {
	t.Helper()
	var gotReceipt, gotEvent bool
	var event collaboration.Event
	for !gotReceipt || !gotEvent {
		_, data, err := socket.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			EventSeq  int    `json:"event_seq"`
			Payload   struct {
				EventSeq int `json:"event_seq"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(data, &response); err != nil {
			t.Fatal(err)
		}
		switch response.Type {
		case "edit.receipt":
			gotReceipt = response.RequestID == "request-0" && response.Payload.EventSeq == 2
		case "edit.accepted":
			gotEvent = response.EventSeq == 2
			if err := json.Unmarshal(data, &event); err != nil {
				t.Fatal(err)
			}
		}
	}
	return event
}

// This fixture starts at event 1 with an empty document. Each edit adds
// one revision. Keep a single scanner across the replay and the live push.
func readFallbackEdit(t *testing.T, lines *bufio.Scanner, seq int64, before string) string {
	t.Helper()
	return applyFallbackEdit(t, seq, before, readFallbackEvent(t, lines, seq))
}

func readFallbackEvent(t *testing.T, lines *bufio.Scanner, seq int64) string {
	t.Helper()
	var id, kind, data string
	for lines.Scan() {
		line := lines.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "" && id == "":
			kind, data = "", ""
		case line == "":
			if id != strconv.FormatInt(seq, 10) || kind != "edit.accepted" {
				t.Fatalf("unexpected SSE event %q at id %q", kind, id)
			}
			return data
		}
	}
	t.Fatalf("missing SSE edit %d: %v", seq, lines.Err())
	return ""
}

func applyFallbackEdit(t *testing.T, seq int64, before, data string) string {
	t.Helper()
	var event collaboration.Event
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		t.Fatal(err)
	}
	if event.EventSeq != seq || event.Type != "edit.accepted" {
		t.Fatalf("invalid SSE envelope at %d: got %q at %d", seq, event.Type, event.EventSeq)
	}
	var edit collaboration.CanonicalEdit
	if err := json.Unmarshal(event.Payload, &edit); err != nil {
		t.Fatal(err)
	}
	if edit.BaseRevision != seq-2 || edit.LastRevision != seq-1 || len(edit.Updates) != 1 {
		t.Fatalf("invalid edit revisions or update count at %d", seq)
	}
	got, err := changeset.Apply(before, edit.Updates[0].Changes)
	if err != nil {
		t.Fatal(err)
	}
	return got.Text
}
