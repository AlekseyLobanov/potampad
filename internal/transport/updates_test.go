package transport

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	editRoom     = "/api/v1/rooms/updates-demo"
	retryBatchID = "019b3f00-0000-7000-8000-000000000022"
)

func TestCommittedEditorHTTP(t *testing.T) {
	router, _ := roomTestRouter(t)
	created := browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil)
	owner := responseCookie(t, created)
	client := editorClient(t, router, owner)
	push := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + client + `","updates":[{"changes":[[0,"abc"]],"input_kind":"typing"}]}`
	first := browserCall(router, http.MethodPost, editRoom+"/updates", push, owner)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"last_revision":1`) {
		t.Fatalf("push: %d %s", first.Code, first.Body)
	}
	checkHTTPReceipt(t, router, owner, client, push, first.Body.String())
	checkHTTPMetadata(t, router, owner, client)
}

func editorClient(t *testing.T, router http.Handler, cookie *http.Cookie) string {
	t.Helper()
	reply := browserCall(router, http.MethodPost, editRoom+"/clients", "", cookie)
	var client struct {
		ID string `json:"client_id"`
	}
	if err := json.Unmarshal(reply.Body.Bytes(), &client); err != nil || reply.Code != http.StatusCreated || client.ID == "" {
		t.Fatalf("bootstrap: %d %s", reply.Code, reply.Body)
	}
	return client.ID
}

func checkHTTPReceipt(t *testing.T, router http.Handler, owner *http.Cookie, client, push, receipt string) {
	t.Helper()
	cases := []struct {
		method, path, body string
		want               int
		contains           string
	}{
		{http.MethodPost, "/updates", push, 200, receipt},
		{http.MethodGet, "/clients/" + client + "/batches/" + retryBatchID, "", 200, receipt},
		{http.MethodPost, "/updates", strings.Replace(push, `"abc"`, `"def"`, 1), 409, "idempotency_conflict"},
		{http.MethodPost, "/updates", strings.Replace(push, `"base_revision":0`, `"base_revision":2`, 1), 409, "idempotency_conflict"},
		{http.MethodPost, "/updates", strings.Replace(push, `[[0,"abc"]]`, `[[0,null]]`, 1), 400, "invalid_changeset"},
	}
	for _, req := range cases {
		got := browserCall(router, req.method, editRoom+req.path, req.body, owner)
		if got.Code != req.want || !strings.Contains(got.Body.String(), req.contains) {
			t.Errorf("%s %s: %d %s", req.method, req.path, got.Code, got.Body)
		}
	}
}

func checkHTTPMetadata(t *testing.T, router http.Handler, owner *http.Cookie, client string) {
	t.Helper()
	for _, req := range []struct {
		method, path, body string
		want               int
		contains           string
	}{
		{http.MethodGet, "/document", "", 200, `"text":"abc"`},
		{http.MethodPatch, "/document", `{"language":"go","expected_event_seq":2}`, 200, `"event_seq":3`},
		{http.MethodPatch, "/document", `{"language":"python","expected_event_seq":2}`, 409, "state_conflict"},
		{http.MethodPatch, "/participant", `{"display_name":"Taylor"}`, 200, `"event_seq":4`},
		{http.MethodGet, "/sync?client_id=" + client + "&after_event_seq=1", "", 200, `"head_revision":1`},
		{http.MethodGet, "/sync?client_id=" + client + "&after_event_seq=0", "", 403, "sync_before_join"},
		{http.MethodGet, "/sync?client_id=" + client + "&after_event_seq=99", "", 400, "invalid_cursor"},
	} {
		got := browserCall(router, req.method, editRoom+req.path, req.body, owner)
		if got.Code != req.want || !strings.Contains(got.Body.String(), req.contains) {
			t.Errorf("%s %s: %d %s", req.method, req.path, got.Code, got.Body)
		}
	}
}

func TestGuestExportAndCloseGuard(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	for _, tc := range []struct {
		method, path string
		cookie       *http.Cookie
		status       int
		contains     string
	}{
		{http.MethodGet, "/history/export", guest, 403, "reviewer_required"},
		{http.MethodGet, "/history/export", owner, 200, "potampad-history"},
		{http.MethodPost, "/close", guest, 403, "reviewer_required"},
		{http.MethodPost, "/close", owner, 200, `"final_event_seq":2`},
		{http.MethodPost, "/close", owner, 200, `"final_event_seq":2`},
		{http.MethodGet, "/document", guest, 410, "room_closed"},
		{http.MethodGet, "/document", owner, 200, `"event_seq":2`},
	} {
		response := browserCall(router, tc.method, editRoom+tc.path, "", tc.cookie)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
}

func TestReviewHistoryHTTP(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	client := editorClient(t, router, owner)
	push := `{"protocol_version":1,"base_revision":0,"batch_id":"` + retryBatchID + `","client_id":"` + client + `","updates":[{"changes":[[0,"abc"]],"input_kind":"typing"}]}`
	if response := browserCall(router, http.MethodPost, editRoom+"/updates", push, owner); response.Code != 200 {
		t.Fatalf("prepare history: %d %s", response.Code, response.Body)
	}
	for _, tc := range []struct {
		path     string
		want     int
		contains string
	}{
		{"/history/groups?after_revision=0&limit=1", 200, `"pending_group"`},
		{"/history/events?after_event_seq=0&through_event_seq=2", 200, `"type":"edit.accepted"`},
		{"/history/revisions?after_revision=0", 200, `"revision":1`},
		{"/history/revisions/0?at_event_seq=1", 200, `"text":""`},
		{"/history/revisions/1", 200, `"text":"abc"`},
		{"/history/revisions/2", 404, "revision_not_found"},
		{"/history/diff?from_revision=0&to_revision=1", 200, `"insert"`},
		{"/history/analytics?max_points=1", 200, `"char_count":3`},
		{"/history/analytics?start_at=no", 400, "invalid_cursor"},
		{"/history/analytics?max_points=0", 400, "invalid_cursor"},
		{"/history/groups?limit=999", 400, "invalid_cursor"},
	} {
		response := browserCall(router, http.MethodGet, editRoom+tc.path, "", owner)
		if response.Code != tc.want || !strings.Contains(response.Body.String(), tc.contains) {
			t.Errorf("%s: %d %s", tc.path, response.Code, response.Body)
		}
	}
}
