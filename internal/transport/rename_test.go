package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/coder/websocket"
)

func TestRenamePresenceDuringRegistrationAndStreamReplacement(t *testing.T) {
	router, db := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms",
		`{"alias":"updates-demo","display_name":"Sam"}`, nil))
	streamID, pollID := editorClient(t, router, owner), editorClient(t, router, owner)
	server := httptest.NewServer(router)
	defer server.Close()
	stream := openEventStream(t, server.URL, streamID, "1", "", owner)
	defer func() { _ = stream.Body.Close() }()

	start := make(chan struct{})
	renames := make(chan *httptest.ResponseRecorder, 2)
	patch := func(name string) *httptest.ResponseRecorder {
		return browserCall(router, http.MethodPatch, editRoom+"/participant", fmt.Sprintf(`{"display_name":%q}`, name), owner)
	}
	for _, name := range []string{"Casey", "Taylor"} {
		go func() {
			<-start
			renames <- patch(name)
		}()
	}
	registration := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		registration <- browserCall(router, http.MethodPost, editRoom+"/presence/polling",
			fmt.Sprintf(`{"client_id":%q}`, pollID), owner)
	}()
	close(start)
	replacement := openEventStream(t, server.URL, streamID, "1", "", owner)
	defer func() { _ = replacement.Body.Close() }()

	var latest collaboration.RenameResult
	for range 2 {
		reply := <-renames
		var result collaboration.RenameResult
		if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || reply.Code != http.StatusOK {
			t.Fatalf("rename status %d, response error %v", reply.Code, err)
		}
		if result.EventSeq > latest.EventSeq {
			latest = result
		}
	}
	if reply := <-registration; reply.Code != http.StatusOK {
		t.Fatalf("polling registration status %d", reply.Code)
	}
	if latest.EventSeq != 3 {
		t.Fatalf("two renames through event_seq %d, want 3", latest.EventSeq)
	}
	requireRenamedPresence(t, router, owner, latest, streamID, pollID)
	repeat := patch(latest.DisplayName)
	var result collaboration.RenameResult
	if err := json.Unmarshal(repeat.Body.Bytes(), &result); err != nil ||
		repeat.Code != http.StatusOK || result != latest {
		t.Fatalf("repeat rename status %d, result %+v, response error %v", repeat.Code, result, err)
	}
	durable := browserCall(router, http.MethodGet, editRoom+"/sync?client_id="+pollID+"&after_event_seq=1", "", owner)
	var page collaboration.SyncPage
	if err := json.Unmarshal(durable.Body.Bytes(), &page); err != nil || durable.Code != http.StatusOK || len(page.Events) != 2 {
		t.Fatalf("rename replay status %d, %d events, response error %v", durable.Code, len(page.Events), err)
	}
	for index, event := range page.Events {
		if event.Type != "participant.renamed" || event.EventSeq != int64(index)+2 {
			t.Fatalf("unexpected durable event: %s %d", event.Type, event.EventSeq)
		}
	}
	if _, err := db.ExecContext(t.Context(), `
CREATE TRIGGER reject_rename BEFORE UPDATE ON document_heads
BEGIN SELECT RAISE(ABORT, 'rename test rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if reply := patch("Rolled back"); reply.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed transaction status %d", reply.Code)
	}
	requireRenamedPresence(t, router, owner, latest, streamID, pollID)
}

func requireRenamedPresence(t *testing.T, router http.Handler, owner *http.Cookie, latest collaboration.RenameResult, clientIDs ...string) {
	t.Helper()
	reply := browserCall(router, http.MethodGet, editRoom+"/presence", "", owner)
	var snapshot presence.Snapshot
	if err := json.Unmarshal(reply.Body.Bytes(), &snapshot); err != nil || reply.Code != http.StatusOK {
		t.Fatalf("snapshot status %d, response error %v", reply.Code, err)
	}
	if snapshot.ParticipantCount != 1 || len(snapshot.Clients) != len(clientIDs) {
		t.Fatalf("wrong membership: %+v", snapshot)
	}
	for _, client := range snapshot.Clients {
		if !slices.Contains(clientIDs, client.Client.ClientID) ||
			client.DisplayName != latest.DisplayName || client.DisplayNameEventSeq != latest.EventSeq {
			t.Fatalf("presence entry %+v, want clients %v with latest rename %+v", client, clientIDs, latest)
		}
	}
}

func TestRenamePresenceDuringWebSocketHandshake(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms",
		`{"alias":"updates-demo","display_name":"Sam"}`, nil))
	id := editorClient(t, router, owner)
	started, resume := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(upgradeBarrier{ResponseWriter: w, started: started, resume: resume}, r)
	}))
	defer server.Close()
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socketResult := make(chan error, 1)
	go func() {
		url := "ws" + strings.TrimPrefix(server.URL, "http") + editRoom + "/ws?after_event_seq=1&client_id=" + id
		headers := http.Header{"Origin": []string{testOrigin}, "Cookie": []string{owner.Name + "=" + owner.Value}}
		conn, response, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: headers})
		if response != nil && response.Body != nil {
			defer func() { _ = response.Body.Close() }()
		}
		if err == nil {
			defer func() { _ = conn.CloseNow() }()
			_, _, err = conn.Read(ctx)
			if err == nil {
				socketResult <- nil
				<-ctx.Done()
				return
			}
		}
		socketResult <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("WebSocket did not reach the handshake barrier")
	}

	renamed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		renamed <- browserCall(router, http.MethodPatch, editRoom+"/participant", `{"display_name":"Casey"}`, owner)
	}()
	var latest collaboration.RenameResult
	select {
	case response := <-renamed:
		if err := json.Unmarshal(response.Body.Bytes(), &latest); err != nil || response.Code != http.StatusOK {
			t.Fatalf("rename status %d, response error %v", response.Code, err)
		}
	case <-ctx.Done():
		t.Fatal("rename waited for the paused handshake")
	}
	release()
	if err := <-socketResult; err != nil {
		t.Fatal(err)
	}
	requireRenamedPresence(t, router, owner, latest, id)
}

func TestRenamePresenceDuringFirstHTTPPush(t *testing.T) {
	router, _ := roomTestRouter(t)
	owner := responseCookie(t, browserCall(router, http.MethodPost, "/api/v1/rooms",
		`{"alias":"updates-demo","display_name":"Sam"}`, nil))
	id := editorClient(t, router, owner)
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body := fmt.Sprintf(`{"protocol_version":1,"base_revision":0,"batch_id":%q,"client_id":%q,"updates":[{"changes":[[0,"x"]],"input_kind":"typing"}]}`, retryBatchID, id)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, editRoom+"/updates", &pushBodyBarrier{
		body: body, started: started, resume: resume,
	})
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set("X-PotamPad-CSRF", "1")
	request.AddCookie(owner)
	pushed := make(chan int, 1)
	go func() {
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, request)
		pushed <- reply.Code
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("push did not reach the body barrier")
	}

	renamed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		renamed <- browserCall(router, http.MethodPatch, editRoom+"/participant", `{"display_name":"Casey"}`, owner)
	}()
	var latest collaboration.RenameResult
	select {
	case response := <-renamed:
		if err := json.Unmarshal(response.Body.Bytes(), &latest); err != nil || response.Code != http.StatusOK {
			t.Fatalf("rename status %d, response error %v", response.Code, err)
		}
	case <-ctx.Done():
		t.Fatal("rename waited for the paused push body")
	}
	release()
	if status := <-pushed; status != http.StatusOK {
		t.Fatalf("first push status %d", status)
	}
	requireRenamedPresence(t, router, owner, latest, id)
}

type pushBodyBarrier struct {
	body    string
	started chan<- struct{}
	resume  <-chan struct{}
	once    sync.Once
}

func (r *pushBodyBarrier) Read(p []byte) (int, error) {
	r.once.Do(func() {
		close(r.started)
		<-r.resume
	})
	if r.body == "" {
		return 0, io.EOF
	}
	n := copy(p, r.body)
	r.body = r.body[n:]
	return n, nil
}

type upgradeBarrier struct {
	http.ResponseWriter
	started chan<- struct{}
	resume  <-chan struct{}
}

func (w upgradeBarrier) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	close(w.started)
	<-w.resume
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("hijack test upgrade: %w", err)
	}
	return conn, rw, nil
}
