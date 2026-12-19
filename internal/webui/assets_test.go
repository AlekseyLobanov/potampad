package webui

import (
	"net/http/httptest"
	"testing"
)

func TestSPA(t *testing.T) {
	for _, path := range []string{"/", "/r/test-room"} {
		w := httptest.NewRecorder()
		Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
}
