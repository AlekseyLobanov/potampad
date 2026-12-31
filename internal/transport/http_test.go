package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/buildinfo"
	"github.com/AlekseyLobanov/potampad/internal/config"
)

type ping struct{}

func (ping) PingContext(context.Context) error { return nil }
func TestRoutes(t *testing.T) {
	r := NewRouter(config.Config{}, ping{})
	for _, v := range []struct {
		method, path string
		status       int
	}{{"GET", "/healthz", 200}, {"GET", "/readyz", 200}, {"GET", "/api/v1/capabilities", 200}, {"GET", "/api/v1/version", 200}, {"POST", "/api/v1/rooms", 501}, {"GET", "/api/v1/rooms/test/history/revisions", 501}, {"GET", "/api/v1/nope", 404}, {"GET", "/r/demo", 200}} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(v.method, v.path, nil))
		if w.Code != v.status {
			t.Errorf("%s %s got %d", v.method, v.path, w.Code)
		}
	}
}

func TestPublicVersion(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	info := buildinfo.Current()
	data, err := json.Marshal(map[string]any{
		"version": info.Version, "backend_commit": info.Backend, "frontend_commit": info.Frontend,
		"api_version": "v1", "supported_protocol_versions": []int{1, 2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/version", nil))
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("unexpected version response: %d %v", response.Code, response.Header())
	}
	assertExample(t, response, want)
}
