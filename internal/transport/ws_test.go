package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	checkSocketCommit(ctx, t, socket)
	if err := socket.CloseNow(); err != nil {
		t.Fatal(err)
	}
	fallback := openEventStream(t, server.URL, editor, "1", "2", owner)
	defer func() { _ = fallback.Body.Close() }()
	readEventID(t, fallback, "2")
	second := strings.Replace(first, retryBatchID, "019b3f00-0000-7000-8000-000000000033", 1)
	second = strings.Replace(second, `"base_revision":0`, `"base_revision":1`, 1)
	second = strings.Replace(second, `[[0,"one"]]`, `[3,[0,"two"]]`, 1)
	committed := browserCall(router, http.MethodPost, editRoom+"/updates", second, owner)
	if committed.Code != http.StatusOK {
		t.Fatalf("post after WebSocket loss: %d %s", committed.Code, committed.Body)
	}
	readEventID(t, fallback, "3")
}

func checkSocketCommit(ctx context.Context, t *testing.T, socket *websocket.Conn) {
	t.Helper()
	var gotReceipt, gotEvent bool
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
		}
	}
}
