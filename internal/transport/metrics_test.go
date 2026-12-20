package transport

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxyOrigins(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.Metrics.Enabled = true
	router := roomRouterForDatabase(t, cfg, db, true)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo"}`, nil))
	editor := editorClient(t, router, owner)
	req := httptest.NewRequest(http.MethodGet, editRoom+"/ws?after_event_seq=1&client_id="+editor, nil)
	req.Header.Set("Origin", "https://untrusted.example")
	req.Header.Set("X-Forwarded-Host", "untrusted.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(owner)
	rejected := httptest.NewRecorder()
	router.ServeHTTP(rejected, req)
	if rejected.Code != http.StatusForbidden {
		t.Fatalf("forwarded origin changed WS origin policy: %d", rejected.Code)
	}
	batch := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + editor + `","updates":[{"changes":[[0,"private draft"]]}]}`
	if response := browserCall(router, http.MethodPost, editRoom+"/updates", batch, owner); response.Code != http.StatusOK {
		t.Fatalf("edit status: %d %s", response.Code, response.Body)
	}
	metrics := browserCall(router, http.MethodGet, "/metrics", "", nil)
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), "potampad_batches_total") {
		t.Fatalf("metrics missing: %d", metrics.Code)
	}
	for _, secret := range []string{owner.Value, editor, retryBatchID, "private draft", "updates-demo", "untrusted.example"} {
		if strings.Contains(metrics.Body.String(), secret) {
			t.Fatal("operational output included private request data")
		}
	}
}
