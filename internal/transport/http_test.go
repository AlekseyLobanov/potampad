package transport

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/config"
)

type ping struct{}

func (ping) PingContext(context.Context) error { return nil }
func TestRoutes(t *testing.T) {
	r := NewRouter(config.Config{}, ping{})
	for _, v := range []struct {
		method, path string
		status       int
	}{{"GET", "/healthz", 200}, {"GET", "/readyz", 200}, {"GET", "/api/v1/capabilities", 200}, {"POST", "/api/v1/rooms", 501}, {"GET", "/api/v1/rooms/test/history/revisions", 501}, {"GET", "/api/v1/nope", 404}, {"GET", "/r/demo", 200}} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(v.method, v.path, nil))
		if w.Code != v.status {
			t.Errorf("%s %s got %d", v.method, v.path, w.Code)
		}
	}
}
