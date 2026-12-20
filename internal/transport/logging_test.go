package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestHTTPFailureLogs(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := config.Config{Server: config.Server{TrustedProxies: []string{"10.0.0.0/8"}}}
	router := newRouter(cfg, nil, nil, nil, nil, nil, nil, zap.New(core))
	const secret = "private-user-data"
	router.GET("/storage/:alias", func(c *gin.Context) {
		roomError(c, fmt.Errorf("lookup storage: %w", &pgconn.PgError{Code: "23505", Detail: secret}))
	})
	router.GET("/panic/:alias", func(*gin.Context) { panic(secret) })

	for _, test := range []struct {
		path, remote, ip, message, code string
		status                          int
	}{
		{"/storage", "10.0.0.2:1234", "198.51.100.1", "HTTP request failed", "storage_unavailable", 503},
		{"/panic", "192.0.2.1:1234", "192.0.2.1", "HTTP handler panicked", "internal_error", 500},
	} {
		req := httptest.NewRequest(http.MethodGet, test.path+"/"+secret+"?secret="+secret, nil)
		req.RemoteAddr = test.remote
		req.Header.Set("X-Forwarded-For", "203.0.113.1, 198.51.100.1, 10.0.0.1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		entry := assertRequestLog(t, logs, rec, test.message, test.ip)
		var failure errorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		if rec.Code != test.status || failure.RequestID != entry["request_id"] || entry["code"] != test.code ||
			entry["route"] != test.path+"/:alias" || strings.Contains(fmt.Sprint(entry), secret) {
			t.Fatalf("unexpected failure response or fields: %d %+v %v", rec.Code, failure, entry)
		}
		if test.status == http.StatusServiceUnavailable && entry["sqlstate"] != "23505" {
			t.Fatal("storage failure lost its SQLSTATE")
		}
	}
}

func TestRoomAndAdminAuditLogs(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Server.TrustedProxies = []string{"192.0.2.10"}
	core, logs := observer.New(zap.InfoLevel)
	router := roomRouterForDatabase(t, cfg, db, true, zap.New(core))
	const ip = "198.51.100.10"
	call := func(method, path, body string, status int, cookie *http.Cookie, message string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.10:443"
		req.Header.Set("X-Forwarded-For", ip)
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("X-PotamPad-CSRF", "1")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, status)
		}
		if message != "" {
			assertRequestLog(t, logs, rec, message, ip)
		}
		return rec
	}

	const roomPath = "/api/v1/rooms/audit-room"
	created := call(http.MethodPost, "/api/v1/rooms", `{"alias":"audit-room","display_name":"Private Name"}`,
		http.StatusCreated, nil, "room created")
	owner := responseCookie(t, created)
	call(http.MethodPost, roomPath+"/close", "", http.StatusOK, owner, "room closed")
	call(http.MethodPost, roomPath+"/close", "", http.StatusOK, owner, "")
	call(http.MethodGet, roomPath+"/history/export", "", http.StatusOK, owner, "history export started")

	call(http.MethodGet, adminRoomsPath, "", http.StatusUnauthorized, nil, "administrator session rejected")
	const invalidToken = "private-incorrect-admin-token"
	call(http.MethodPost, adminSessionPath, `{"token":"`+invalidToken+`"}`, http.StatusUnauthorized, nil, "administrator login rejected")
	session := call(http.MethodPost, adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, http.StatusOK, nil, "administrator login succeeded")
	adminCookie := responseCookie(t, session)
	patch := `{"expected_version":0,"overrides":{"creation.public_creation_enabled":false}}`
	updated := call(http.MethodPatch, adminSettingsPath, patch, http.StatusOK, adminCookie, "administrator settings updated")
	call(http.MethodPatch, adminSettingsPath, patch, http.StatusConflict, adminCookie, "")
	adminRoom := call(http.MethodPost, adminRoomsPath, `{"alias":"audit-admin","display_name":"Private Name"}`,
		http.StatusCreated, adminCookie, "room created")
	if assertRequestLog(t, logs, adminRoom, "room created", ip)["source"] != "admin" {
		t.Fatal("admin room creation has the wrong source")
	}
	updateFields := assertRequestLog(t, logs, updated, "administrator settings updated", ip)
	if updateFields["version"] != int64(1) ||
		fmt.Sprint(updateFields["updated_keys"]) != "[creation.public_creation_enabled]" {
		t.Fatalf("unexpected updated settings fields: %v", updateFields)
	}
	for _, event := range []string{"room closed", "administrator settings updated"} {
		if logs.FilterMessage(event).Len() != 1 {
			t.Fatalf("expected one %q event", event)
		}
	}
	fields := fmt.Sprint(logs.All())
	for _, private := range []string{cfg.Admin.Token, invalidToken, adminCookie.Value, owner.Value, "Private Name"} {
		if strings.Contains(fields, private) {
			t.Fatal("audit log includes private request data")
		}
	}
}

func assertRequestLog(t *testing.T, logs *observer.ObservedLogs, rec *httptest.ResponseRecorder, message, ip string) map[string]any {
	t.Helper()
	id := rec.Header().Get(requestIDHeader)
	entries := logs.FilterMessage(message).FilterField(zap.String("request_id", id)).All()
	if id == "" || len(entries) != 1 {
		t.Fatalf("expected one %q entry for request %q, got %d", message, id, len(entries))
	}
	fields := entries[0].ContextMap()
	if fields["client_ip"] != ip {
		t.Fatalf("logged %v as client IP, want %s", fields["client_ip"], ip)
	}
	return fields
}

type failingFlushWriter struct{ *httptest.ResponseRecorder }

func (failingFlushWriter) FlushError() error { return context.DeadlineExceeded }

func TestSSELogsFlushError(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	core, logs := observer.New(zap.WarnLevel)
	router := roomRouterForDatabase(t, cfg, db, true, zap.New(core))
	created := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil)
	owner := responseCookie(t, created)
	client := editorClient(t, router, owner)
	req := httptest.NewRequest(http.MethodGet, editRoom+"/events?after_event_seq=1&client_id="+client, nil)
	req.AddCookie(owner)
	rec := httptest.NewRecorder()
	router.ServeHTTP(failingFlushWriter{rec}, req)

	fields := assertRequestLog(t, logs, rec, "stream interrupted", "192.0.2.1")
	var roomID string
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM rooms WHERE alias=$1", "updates-demo").Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if fields["stage"] != "bootstrap" || fields["reason"] != "deadline_exceeded" ||
		fields["room_id"] != roomID || fields["client_id"] != client {
		t.Fatalf("unexpected SSE flush error fields: %v", fields)
	}
}

func TestPanicAfterHTTPResponseStarts(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	router := newRouter(config.Config{}, nil, nil, nil, nil, nil, nil, zap.New(core))
	router.GET("/partial", func(c *gin.Context) {
		c.String(http.StatusOK, "partial")
		panic("private data")
	})
	rec := httptest.NewRecorder()
	defer func() {
		err, ok := recover().(error)
		if !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.Fatalf("committed response was not aborted: %v", err)
		}
		fields := assertRequestLog(t, logs, rec, "HTTP handler panicked", "192.0.2.1")
		if fields["response_committed"] != true || fields["status"] != int64(http.StatusOK) || rec.Body.String() != "partial" {
			t.Fatalf("unexpected committed response or log fields: %q %v", rec.Body, fields)
		}
	}()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/partial", nil))
}
