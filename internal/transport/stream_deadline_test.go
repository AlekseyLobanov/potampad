package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"
)

type deadlineStreamWriter struct {
	*httptest.ResponseRecorder
	deadline  time.Time
	failClear bool
	failFlush bool
}

func (w *deadlineStreamWriter) SetWriteDeadline(deadline time.Time) error {
	if deadline.IsZero() && w.failClear {
		return errors.New("cannot clear write deadline")
	}
	w.deadline = deadline
	return nil
}

func (w *deadlineStreamWriter) FlushError() error {
	if w.failFlush {
		return context.DeadlineExceeded
	}
	w.Flush()
	return nil
}

func TestSSEClearsDeadlineAfterFailedFlush(t *testing.T) {
	writer := &deadlineStreamWriter{ResponseRecorder: httptest.NewRecorder(), failFlush: true}
	stream := eventStream{response: writer, control: http.NewResponseController(writer), logger: zap.NewNop()}
	if stream.write("send", ": heartbeat\n\n") {
		t.Fatal("failed flush was accepted")
	}
	if !writer.deadline.IsZero() {
		t.Fatal("failed flush left a deadline on the response")
	}
}

func TestSSERejectsDeadlineClearFailure(t *testing.T) {
	writer := &deadlineStreamWriter{ResponseRecorder: httptest.NewRecorder(), failClear: true}
	stream := eventStream{response: writer, control: http.NewResponseController(writer), logger: zap.NewNop()}
	if stream.write("send", ": heartbeat\n\n") {
		t.Fatal("deadline clear failure was accepted")
	}
}

func TestSSEFinishesResponseAfterIdle(t *testing.T) {
	const body = ": connected\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		stream := eventStream{response: w, control: http.NewResponseController(w), logger: zap.NewNop()}
		if !stream.write("bootstrap", body) {
			return
		}
		// No heartbeat or event refreshes the deadline before the room expires.
		<-time.After(streamWriteTimeout + 100*time.Millisecond)
	}))
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 2 * streamWriteTimeout}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	actual, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("idle SSE response did not finish cleanly: %v", err)
	}
	if response.StatusCode != http.StatusOK || string(actual) != body {
		t.Fatalf("unexpected SSE response: %d %q", response.StatusCode, actual)
	}
}
