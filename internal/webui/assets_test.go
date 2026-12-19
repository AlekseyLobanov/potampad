package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSPARoutes(t *testing.T) {
	handler := Handler()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/admin", http.StatusOK},
		{http.MethodGet, "/room/demo", http.StatusOK},
		{http.MethodGet, "/r/demo", http.StatusOK},
		{http.MethodHead, "/admin", http.StatusOK},
		{http.MethodPost, "/admin", http.StatusMethodNotAllowed},
		{http.MethodGet, "/assets/missing.js", http.StatusNotFound},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			if tc.want == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("SPA response must not be cached")
			}
			if tc.method == http.MethodHead && w.Body.Len() != 0 {
				t.Fatal("HEAD returned a body")
			}
		})
	}
}
