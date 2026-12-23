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

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/coder/websocket"
	"go.uber.org/zap"
)

func TestGroupExpiryStreams(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, role := range []string{"participant", "reviewer", "delegate"} {
			for _, mode := range []string{"sse", "ws"} {
				t.Run(driver+"/"+role+"/"+mode, func(t *testing.T) { checkGroupExpiryStream(t, driver, role, mode) })
			}
		}
	}
}

func checkGroupExpiryStream(t *testing.T, driver, role, mode string) {
	t.Helper()
	cfg, db := managementDatabase(t, driver)
	s := storage.NewRooms(driver, zap.NewNop(), db)
	actor := storage.Principal{Kind: storage.PrincipalAdmin}
	ctx := t.Context()
	group, err := s.CreateRoomGroup(ctx, actor, "019b3f00-0000-7000-8000-000000000001", storage.GroupInput{Title: "Expiry"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateManagedRoom(ctx, actor, "019b3f00-0000-7000-8000-000000000002", storage.ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	raw := groupExpirySession(t, s, db, driver, role, room.ID, room.Alias)
	router := roomRouterForDatabase(t, cfg, db, true)
	cookie := &http.Cookie{Name: roomCookie, Value: raw, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
	base := "/api/v1/rooms/" + room.Alias
	boot := browserCall(router, "POST", base+"/clients", `{"protocol_version":3}`, cookie)
	var b struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil || b.ClientID == "" {
		t.Fatalf("bootstrap %d %s %v", boot.Code, boot.Body, err)
	}
	server := httptest.NewServer(router)
	defer server.Close()
	streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	expire := func() {
		stamp := time.Now().UTC().Add(-time.Second)
		var value any = stamp
		if driver == "sqlite" {
			value = stamp.Format("2006-01-02T15:04:05.000000Z")
		}
		if _, err := db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, value); err != nil {
			t.Fatal(err)
		}
	}
	query := "?after_event_seq=1&client_id=" + b.ClientID
	if mode == "sse" {
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, server.URL+base+"/events"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(cookie)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			t.Fatal(res.Status)
		}
		expire()
		if _, err := io.ReadAll(res.Body); err != nil {
			t.Fatalf("expired SSE remained open %v", err)
		}
	} else {
		checkExpiredGroupSocket(streamCtx, t, "ws"+strings.TrimPrefix(server.URL, "http")+base+"/ws"+query, cookie, expire)
	}
	for _, path := range []string{"/exam-state", "/availability", "/files", "/metadata"} {
		got := browserCall(router, "GET", base+path, "", cookie)
		if got.Code != 404 {
			t.Fatalf("expired role %s %s=%d %s", role, path, got.Code, got.Body)
		}
	}
	var deleting any
	var closed int
	if err := db.QueryRowContext(ctx, "SELECT deleting_at FROM room_groups WHERE id=$1", group.ID).Scan(&deleting); err != nil || deleting != nil {
		t.Fatalf("worker ran unexpectedly %v %v", deleting, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed'", room.ID).Scan(&closed); err != nil || closed != 0 {
		t.Fatalf("fake close %d %v", closed, err)
	}
}

func checkExpiredGroupSocket(ctx context.Context, t *testing.T, url string, cookie *http.Cookie, expire func()) {
	t.Helper()
	headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{cookie.Name + "=" + cookie.Value}}
	ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: headers})
	if res != nil && res.Body != nil {
		defer func() { _ = res.Body.Close() }()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	expire()
	for {
		_, _, err := ws.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				t.Fatalf("expired WS remained open %v", err)
			}
			return
		}
	}
}

func groupExpirySession(t *testing.T, s *storage.Rooms, db *sql.DB, driver, role, roomID, alias string) string {
	t.Helper()
	ctx := t.Context()
	raw := access.SessionToken()
	digest := access.Hash(raw)
	if role == "delegate" {
		if _, err := s.DelegateReview(ctx, roomID, digest, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	} else {
		in := storage.JoinInput{Alias: alias, DisplayName: role, Token: digest, ProtocolVersion: 3}
		if role == "reviewer" {
			grant := access.Hash("reviewer")
			var value any = time.Now().UTC()
			if driver == "sqlite" {
				value = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", roomID, grant[:], value); err != nil {
				t.Fatal(err)
			}
			in.Reviewer = &grant
		}
		if _, err := s.Join(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}
