package transport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecutionAccess(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	legacy := editorClient(t, router, owner)
	client := executionClient(t, router, owner)
	foreign := executionClient(t, router, guest)
	command := func(tab string, request int) string {
		return fmt.Sprintf(`"request_id":"019b3f00-0000-7000-8000-%012d","client_id":%q`, request, tab)
	}
	settings := func(tab string, request int) string {
		return "{" + command(tab, request) + `,"enabled":true}`
	}
	start := func(tab string, request int) string {
		return "{" + command(tab, request) + `,"revision":0,"language":"python","event_seq":2}`
	}
	executionCall(t, router, "PUT", "/execution/settings", settings(foreign, 1), guest, http.StatusForbidden)
	executionCall(t, router, "PUT", "/execution/settings", settings(client, 1), owner, http.StatusOK)
	checkLegacyExecutionClient(t, router, owner, legacy)
	origin := httptest.NewRequest(http.MethodPost, editRoom+"/runs", strings.NewReader(start(client, 2)))
	origin.Header.Set("Origin", "https://other.example")
	origin.Header.Set("X-PotamPad-CSRF", "1")
	origin.AddCookie(owner)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, origin)
	if response.Code != http.StatusForbidden {
		t.Fatal("foreign origin accepted", response.Code)
	}
	executionCall(t, router, "POST", "/runs", start(client, 2), nil, http.StatusUnauthorized)
	executionCall(t, router, "POST", "/runs", start(client, 2), guest, http.StatusForbidden)
	reply := executionCall(t, router, "POST", "/runs", start(client, 2), owner, http.StatusOK)
	var run struct {
		ID    string `json:"run_id"`
		Token string `json:"finish_token"`
	}
	if err := json.Unmarshal([]byte(reply), &run); err != nil || run.ID == "" || run.Token == "" {
		t.Fatal("run permission is missing", err)
	}
	stop := "/runs/" + run.ID + "/stop"
	finish := "/runs/" + run.ID + "/finish"
	executionCall(t, router, "POST", stop, "{"+command(foreign, 3)+"}", guest, http.StatusForbidden)
	otherTab := executionClient(t, router, owner)
	finishBody := func(tab, stdout string, request int) string {
		return "{" + command(tab, request) + fmt.Sprintf(`,"finish_token":%q,"status":"completed","stdout":%q,"stderr":"","duration_ms":0}`, run.Token, stdout)
	}
	executionCall(t, router, "POST", finish, finishBody(otherTab, "", 3), owner, http.StatusForbidden)
	executionCall(t, router, "POST", finish, finishBody(client, strings.Repeat("x", 65537), 3), owner, http.StatusRequestEntityTooLarge)
	executionCall(t, router, "POST", finish, finishBody(client, "ok", 3), owner, http.StatusOK)
	executionCall(t, router, "POST", stop, "{"+command(client, 4)+"}", owner, http.StatusOK)
	retry := browserCall(router, "POST", editRoom+"/runs", strings.Replace(start(client, 5), `"event_seq":2`, `"event_seq":4`, 1), owner)
	if retry.Code != http.StatusTooManyRequests || retry.Header().Get("Retry-After") != "1" {
		t.Fatalf("run retry did not get a rate limit: %d %q", retry.Code, retry.Header().Get("Retry-After"))
	}
}

func checkLegacyExecutionClient(t *testing.T, router http.Handler, owner *http.Cookie, client string) {
	t.Helper()
	executionCall(t, router, "POST", "/clients", "", owner, http.StatusConflict)
	for _, mode := range []string{"sync", "events", "ws"} {
		path := "/" + mode + "?client_id=" + client + "&after_event_seq=1"
		reply := executionCall(t, router, "GET", path, "", owner, http.StatusConflict)
		if !strings.Contains(reply, "client_upgrade_required") {
			t.Fatalf("legacy %s did not receive an upgrade response", mode)
		}
	}
}

func executionCall(t *testing.T, router http.Handler, method, path, body string, cookie *http.Cookie, status int) string {
	t.Helper()
	response := browserCall(router, method, editRoom+path, body, cookie)
	if response.Code != status {
		t.Fatalf("%s %s: got %d, want %d", method, path, response.Code, status)
	}
	return response.Body.String()
}

func executionClient(t *testing.T, router http.Handler, cookie *http.Cookie) string {
	t.Helper()
	data := executionCall(t, router, "POST", "/clients", `{"protocol_version":2}`, cookie, http.StatusCreated)
	var reply struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal([]byte(data), &reply); err != nil || reply.ClientID == "" {
		t.Fatal("execution client was not issued", err)
	}
	return reply.ClientID
}
