package transport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCapacityRejectsHTTPPush(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.RoomDefaults.MaxParticipants = 1
	router := roomRouterForDatabase(t, cfg, db, false)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	register := func(cookie *http.Cookie, client string) (int, string) {
		reply := browserCall(router, http.MethodPost, editRoom+"/presence/polling", fmt.Sprintf(`{"client_id":%q}`, client), cookie)
		return reply.Code, reply.Body.String()
	}
	if status, _ := register(owner, editorClient(t, router, owner)); status != http.StatusOK {
		t.Fatalf("owner registration = %d", status)
	}
	client := editorClient(t, router, guest)
	if status, body := register(guest, client); status != http.StatusTooManyRequests || !strings.Contains(body, "room_full") {
		t.Fatalf("guest registration = %d, want 429 room_full", status)
	}
	push := fmt.Sprintf(`{"protocol_version":1,"base_revision":0,"batch_id":%q,"client_id":%q,"updates":[{"changes":[[0,"sam"]],"input_kind":"typing"}]}`, retryBatchID, client)
	before := browserCall(router, http.MethodGet, editRoom+"/document", "", owner)
	journal := browserCall(router, http.MethodGet, editRoom+"/history/export", "", owner)
	got := browserCall(router, http.MethodPost, editRoom+"/updates", push, guest)
	if got.Code != http.StatusTooManyRequests || !strings.Contains(got.Body.String(), "room_full") {
		t.Errorf("push after rejected admission = %d, want 429 room_full", got.Code)
	}
	if got := browserCall(router, http.MethodGet, editRoom+"/clients/"+client+"/batches/"+retryBatchID, "", guest); got.Code != http.StatusNotFound {
		t.Errorf("receipt for rejected push = %d, want 404", got.Code)
	}
	if after := browserCall(router, http.MethodGet, editRoom+"/document", "", owner); !sameCapacityResponse(before.Code, before.Body.String(), after.Code, after.Body.String()) {
		t.Error("push after rejected admission changed document head")
	}
	if after := browserCall(router, http.MethodGet, editRoom+"/history/export", "", owner); !sameCapacityEvents(journal.Code, journal.Body.Bytes(), after.Code, after.Body.Bytes()) {
		t.Error("push after rejected admission changed journal")
	}
}

func sameCapacityResponse(beforeStatus int, before string, afterStatus int, after string) bool {
	return beforeStatus == http.StatusOK && afterStatus == http.StatusOK && before == after
}

func sameCapacityEvents(beforeStatus int, before []byte, afterStatus int, after []byte) bool {
	var first, second struct {
		Events json.RawMessage `json:"events"`
	}
	return beforeStatus == http.StatusOK && afterStatus == http.StatusOK &&
		json.Unmarshal(before, &first) == nil && json.Unmarshal(after, &second) == nil &&
		len(first.Events) != 0 && string(first.Events) == string(second.Events)
}

func TestCapacityConcurrentHTTPPush(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.RoomDefaults.MaxParticipants = 1
	router := roomRouterForDatabase(t, cfg, db, false)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	start := make(chan struct{})
	replies := make(chan int, 2)
	for _, cookie := range []*http.Cookie{owner, guest} {
		client := editorClient(t, router, cookie)
		go func() {
			<-start
			push := fmt.Sprintf(`{"protocol_version":1,"base_revision":0,"batch_id":%q,"client_id":%q,"updates":[{"changes":[[0,"x"]],"input_kind":"typing"}]}`, retryBatchID, client)
			reply := browserCall(router, http.MethodPost, editRoom+"/updates", push, cookie)
			if reply.Code == http.StatusTooManyRequests && !strings.Contains(reply.Body.String(), "room_full") {
				replies <- 0
				return
			}
			replies <- reply.Code
		}()
	}
	close(start)
	a, b := <-replies, <-replies
	if min(a, b) != http.StatusOK || max(a, b) != http.StatusTooManyRequests {
		t.Errorf("last place contested: got %d and %d, want 200 and 429 room_full", a, b)
	}
}

func TestCapacityPreservesReceiptAtLimit(t *testing.T) {
	cfg, db := roomTestDatabase(t)
	cfg.RoomDefaults.MaxParticipants = 1
	router := roomRouterForDatabase(t, cfg, db, false)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms", `{"alias":"updates-demo","display_name":"Alex"}`, nil))
	guest := responseCookie(t, browserCall(router, http.MethodPost, editRoom+"/join", `{"display_name":"Sam"}`, nil))
	client := editorClient(t, router, owner)
	guestID := editorClient(t, router, guest)
	push := fmt.Sprintf(`{"protocol_version":1,"base_revision":0,"batch_id":%q,"client_id":%q,"updates":[{"changes":[[0,"x"]],"input_kind":"typing"}]}`, retryBatchID, client)
	accepted := browserCall(router, http.MethodPost, editRoom+"/updates", push, owner)
	if accepted.Code != http.StatusOK {
		t.Fatalf("HTTP writer failed to commit with free capacity: %d", accepted.Code)
	}
	router = roomRouterForDatabase(t, cfg, db, false)
	receiptPath := editRoom + "/clients/" + client + "/batches/" + retryBatchID
	if got := browserCall(router, http.MethodGet, receiptPath, "", owner); got.Code != http.StatusOK {
		t.Fatalf("receipt after restart = %d", got.Code)
	}
	register := fmt.Sprintf(`{"client_id":%q}`, guestID)
	if got := browserCall(router, http.MethodPost, editRoom+"/presence/polling", register, guest); got.Code != http.StatusOK {
		t.Fatalf("receipt occupied the free place: registration = %d", got.Code)
	}
	next := fmt.Sprintf(`{"protocol_version":1,"base_revision":1,"batch_id":"019b3f00-0000-7000-8000-000000000033","client_id":%q,"updates":[{"changes":[1,[0,"y"]],"input_kind":"typing"}]}`, client)
	for _, request := range []struct {
		method, path, body string
		cookie             *http.Cookie
		status             int
		contains           string
	}{
		{http.MethodPost, editRoom + "/updates", push, owner, 200, accepted.Body.String()},
		{http.MethodPost, editRoom + "/updates", strings.Replace(push, `"x"`, `"y"`, 1), owner, 409, "idempotency_conflict"},
		{http.MethodGet, receiptPath, "", guest, 403, "client_forbidden"},
		{http.MethodPost, editRoom + "/updates", push, guest, 403, "client_forbidden"},
		{http.MethodPost, editRoom + "/updates", next, owner, 429, "room_full"},
	} {
		got := browserCall(router, request.method, request.path, request.body, request.cookie)
		if got.Code != request.status || !strings.Contains(got.Body.String(), request.contains) {
			t.Errorf("%s %s = %d, want %d", request.method, request.path, got.Code, request.status)
		}
	}
	got := browserCall(router, http.MethodGet, editRoom+"/presence", "", owner)
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), client) || !strings.Contains(got.Body.String(), guestID) {
		t.Errorf("receipt retry changed membership: status %d", got.Code)
	}
}
