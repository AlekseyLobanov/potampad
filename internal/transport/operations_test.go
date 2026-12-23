package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClassroomOperationsHTTP(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomOperationsHTTP(t, driver) })
	}
}

func checkClassroomOperationsHTTP(t *testing.T, driver string) {
	t.Helper()

	cfg, db := managementDatabase(t, driver)
	router := roomRouterForDatabase(t, cfg, db, true)
	call := managementCallerFor(t, router)
	admin := responseCookie(t, call("POST", adminSessionPath, `{"token":"`+cfg.Admin.Token+`"}`, "", nil, true, 200))
	reply := call("POST", apiTokensPath, `{"label":"operations"}`, "", admin, true, 201)
	var token struct{ Secret string }
	if err := json.Unmarshal(reply.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	invoke := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "019b3f00-0000-7000-8000-000000000062")
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		return got
	}
	group := invoke("POST", "/api/v1/manage/groups", `{"title":"Exam"}`)
	if group.Code != 201 {
		t.Fatalf("group: %d %s", group.Code, group.Body)
	}
	var g struct{ ID string }
	if err := json.Unmarshal(group.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	t.Run("action-route", func(t *testing.T) {
		got := invoke("POST", "/api/v1/manage/groups/"+g.ID+"/actions", `{"action":"extend","delta_ms":1000}`)
		if got.Code != 202 {
			t.Fatalf("action: %d %s, want202", got.Code, got.Body)
		}
		var op struct {
			ID string `json:"operation_id"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &op); err != nil {
			t.Fatal(err)
		}
		read := invoke("GET", "/api/v1/manage/operations/"+op.ID, "")
		if read.Code != 200 || !strings.Contains(read.Body.String(), `"succeeded":0`) {
			t.Fatalf("read %d %s", read.Code, read.Body)
		}
		bad := invoke("GET", "/api/v1/manage/operations/"+op.ID+"?limit=101", "")
		if bad.Code != 400 {
			t.Fatalf("limit %d", bad.Code)
		}
		conflict := invoke("POST", "/api/v1/manage/groups/"+g.ID+"/actions", `{"action":"close"}`)
		if conflict.Code != 409 {
			t.Fatalf("idempotency %d %s", conflict.Code, conflict.Body)
		}
	})
	t.Run("collapsed-window", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/manage/groups/"+g.ID+"/actions", strings.NewReader(`{"action":"window","begin_at":"2031-01-01T00:00:00.000000001Z","end_at":"2031-01-01T00:00:00.000000002Z"}`))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "019b3f00-0000-7000-8000-000000000079")
		got := httptest.NewRecorder()
		router.ServeHTTP(got, req)
		if got.Code != 400 {
			t.Fatalf("collapsed window status%d %s", got.Code, got.Body)
		}
	})

	t.Run("temporal-patch", func(t *testing.T) {
		got := invoke("POST", "/api/v1/manage/rooms", `{"title":"Room"}`)
		if got.Code != 201 {
			t.Fatalf("room: %d %s", got.Code, got.Body)
		}
		var r struct{ ID string }
		if err := json.Unmarshal(got.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{`{"expected_version":1}`, `{"expected_version":1,"title":null,"time_limit_ms":10000}`, `{"expected_version":1,"notes":null,"time_limit_ms":10000}`} {
			bad := invoke("PATCH", "/api/v1/manage/rooms/"+r.ID, body)
			if bad.Code != 400 {
				t.Fatalf("invalid patch %s: %d %s", body, bad.Code, bad.Body)
			}
		}
		got = invoke("PATCH", "/api/v1/manage/rooms/"+r.ID, `{"expected_version":1,"time_limit_ms":10000}`)
		if got.Code != 200 {
			t.Fatalf("patch: %d %s, want200", got.Code, got.Body)
		}
	})
}
