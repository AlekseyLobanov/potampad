package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReviewerExchangeAfterDelegatedReview(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	router := roomRouterForDatabase(t, cfg, db, true)
	created := browserCall(router, "POST", "/api/v1/rooms", `{"alias":"review-transition","display_name":"Original"}`, nil)
	var room struct {
		Room   struct{ ID string }
		Secret string `json:"reviewer_secret"`
	}
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &room) != nil {
		t.Fatal("create fixture room")
	}
	admin := responseCookie(t, browserCall(router, "POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, nil))
	delegate := responseCookie(t, browserCall(router, "POST", adminRoomsPath+"/"+room.Room.ID+"/review", "", admin))
	path := "/api/v1/rooms/review-transition"
	call := func(body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path+"/reviewer", strings.NewReader(body))
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-PotamPad-CSRF", "1")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	t.Run("invalid grant preserves delegation", func(t *testing.T) {
		w := call(`{"secret":"invalid","display_name":"Personal"}`, delegate)
		if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
			t.Fatal("invalid grant changed the session")
		}
	})
	t.Run("fresh identity requires a name", func(t *testing.T) {
		w := call(`{"secret":"`+room.Secret+`"}`, delegate)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "display_name_required") {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	})
	t.Run("named reviewer replaces delegated browser scope", func(t *testing.T) {
		w := call(`{"secret":"`+room.Secret+`","display_name":"Personal"}`, delegate)
		checkReviewerTransition(t, router, w, path, "Personal")
	})
	t.Run("existing personal identity wins over delegation", func(t *testing.T) {
		w := call(`{"secret":"`+room.Secret+`"}`, delegate, responseCookie(t, created))
		checkReviewerTransition(t, router, w, path, "Original")
	})
}

func checkReviewerTransition(t *testing.T, router http.Handler, w *httptest.ResponseRecorder, path, name string) {
	t.Helper()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"role":"reviewer"`) || !strings.Contains(w.Body.String(), `"display_name":"`+name+`"`) {
		t.Fatalf("expected named full reviewer, got %d %s", w.Code, w.Body)
	}
	cleared := false
	var personal *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == reviewCookie && c.MaxAge < 0 && c.Path == path {
			cleared = true
		}
		if c.Name == roomCookie && c.MaxAge >= 0 {
			personal = c
		}
	}
	if !cleared {
		t.Fatal("delegated cookie still shadows the reviewer session")
	}
	if personal != nil {
		got := browserCall(router, "GET", path+"/session", "", personal)
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"role":"reviewer"`) {
			t.Fatal("reviewer session was not retained")
		}
	}
}
