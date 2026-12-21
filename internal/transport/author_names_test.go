package transport

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestExecutionAuthorProjection(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms",
		`{"alias":"updates-demo","display_name":"Sam"}`, nil))
	client := executionClient(t, router, owner)
	command := func(request int) string {
		return fmt.Sprintf(`"request_id":"019b3f00-0000-7000-8000-%012d","client_id":%q`, request, client)
	}
	executionCall(t, router, "PUT", "/execution/settings", "{"+command(1)+`,"enabled":true}`, owner, http.StatusOK)
	executionCall(t, router, "POST", "/runs", "{"+command(2)+
		`,"revision":0,"language":"python","event_seq":2}`, owner, http.StatusOK)
	executionCall(t, router, "PATCH", "/participant", `{"display_name":"Casey"}`, owner, http.StatusOK)
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/sync?client_id=" + client + "&after_event_seq=2", "", http.StatusOK},
		{"POST", "/clients", `{"protocol_version":2}`, http.StatusCreated},
		{"GET", "/history/feed?through_event_seq=3", "", http.StatusOK},
	} {
		reply := executionCall(t, router, test.method, test.path, test.body, owner, test.status)
		if !strings.Contains(reply, `"author_display_name":"Sam"`) {
			t.Errorf("%s %s omitted the original author", test.method, test.path)
		}
	}
	guest := responseCookie(t, browserCall(router, "POST", editRoom+"/join", `{"display_name":"Guest"}`, nil))
	executionCall(t, router, "GET", "/history/feed", "", guest, http.StatusForbidden)
	guestTab := executionClient(t, router, guest)
	executionCall(t, router, "GET", "/sync?client_id="+guestTab+"&after_event_seq=2", "", guest, http.StatusForbidden)
	executionCall(t, router, "POST", "/close", "", owner, http.StatusOK)
	executionCall(t, router, "GET", "/history/feed", "", guest, http.StatusGone)
}
