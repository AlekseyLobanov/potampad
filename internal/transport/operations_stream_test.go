package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/admin"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/realtime"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/coder/websocket"
	"go.uber.org/zap"
)

func TestClassroomOperationsLiveUpgrade(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, mode := range []string{"sse", "ws"} {
				t.Run(mode, func(t *testing.T) { checkLiveOperationUpgrade(t, driver, mode) })
			}
		})
	}
}

func checkLiveOperationUpgrade(t *testing.T, driver, mode string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	hub := realtime.NewHub()
	logger := zap.NewNop()
	store := storage.NewRoomsWithSnapshotCompression(driver, logger, db, storage.SnapshotCompression{}, hub.Notify)
	svc, err := room.NewService(room.Config{Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings}, logger, store)
	if err != nil {
		t.Fatal(err)
	}
	administrator := admin.NewService(admin.Config{Token: cfg.Admin.Token, ResolveSettings: cfg.ResolveSettings}, store)
	router := NewAppRouter(cfg, db, svc, administrator, presence.NewService(), hub, storage.NewReadiness(driver, db, logger), logger)
	r, err := store.Create(t.Context(), storage.CreateInput{Alias: "ordinary-upgrade-stream", Language: "python", DisplayName: "Teacher", Policy: settings.DefaultPolicy(), ReviewerDigest: access.Hash("reviewer"), SessionDigest: access.Hash("owner"), SessionTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/rooms/" + r.Alias
	joined := browserCall(router, http.MethodPost, base+"/join", `{"display_name":"Student","protocol_version":2}`, nil)
	if joined.Code != http.StatusOK {
		t.Fatal(joined.Body)
	}
	cookie := responseCookie(t, joined)
	original, err := store.Account(t.Context(), r.Alias, access.Hash(cookie.Value))
	if err != nil {
		t.Fatal(err)
	}

	boot := browserCall(router, http.MethodPost, base+"/clients", `{"protocol_version":2}`, cookie)
	var b struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil || b.ClientID == "" {
		t.Fatalf("bootstrap %s %v", boot.Body, err)
	}
	call := managementCallerFor(t, router)
	adminCookie := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	upgrade := func() {
		call("PATCH", managementRoomsPath+"/"+r.ID, `{"expected_version":0,"time_limit_ms":3600000}`, "", adminCookie, true, 200)
	}
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	query := "?after_event_seq=1&client_id=" + b.ClientID
	if mode == "sse" {
		checkSeatSSE(ctx, t, server.URL+base+"/events"+query, cookie, upgrade, "client.upgrade_required")
	} else {
		checkUpgradeWebSocket(ctx, t, "ws"+strings.TrimPrefix(server.URL, "http")+base+"/ws"+query, cookie, upgrade)
	}
	again := browserCall(router, http.MethodPost, base+"/clients", `{"protocol_version":3}`, cookie)
	if again.Code != http.StatusCreated || !strings.Contains(again.Body.String(), `"protocol_version":3`) {
		t.Fatalf("v3 identity not retained: %d %s", again.Code, again.Body)
	}
	after, err := store.Account(t.Context(), r.Alias, access.Hash(cookie.Value))
	if err != nil || after.Session.ParticipantID != original.Session.ParticipantID || after.Session.ID != original.Session.ID {
		t.Fatalf("stream upgrade replaced identity: %+v %v", after.Session, err)
	}

	var seats int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1", r.ID).Scan(&seats); err != nil || seats != 1 {
		t.Fatalf("stream upgrade changed seats%d %v", seats, err)
	}
}

func checkUpgradeWebSocket(ctx context.Context, t *testing.T, url string, cookie *http.Cookie, upgrade func()) {
	t.Helper()
	headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{cookie.Name + "=" + cookie.Value}}
	ws, response, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: headers})
	if response != nil && response.Body != nil {
		defer func() { _ = response.Body.Close() }()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	upgrade()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("upgrade control missing: %v", err)
		}
		if strings.Contains(string(raw), `"type":"client.upgrade_required"`) {
			break
		}
	}
	if _, _, err := ws.Read(ctx); err == nil {
		t.Fatal("v2 stream remained open after upgrade control")
	}
}
