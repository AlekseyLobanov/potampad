package realtime

import (
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/presence"
)

func TestNotificationsCoalesce(t *testing.T) {
	hub := NewHub()
	first := hub.Subscribe("room")
	second := hub.Subscribe("other")
	defer second.Close()
	for range 10 {
		hub.Notify("room")
	}
	select {
	case <-first.Wake:
	default:
		t.Fatal("no durable wake-up")
	}
	select {
	case <-first.Wake:
		t.Fatal("multiple durable wake-ups queued")
	case <-second.Wake:
		t.Fatal("notification leaked between rooms")
	default:
	}
	for i := range noticeCapacity + 1 {
		hub.Publish("room", presence.Notice{Type: "presence.updated", Payload: i})
	}
	if len(first.Notices) != noticeCapacity {
		t.Fatalf("ephemeral queue exceeded its bound: %d", len(first.Notices))
	}
	for i := 1; i <= noticeCapacity; i++ {
		if notice := <-first.Notices; notice.Payload != i {
			t.Fatalf("queued notice %v, want %d", notice.Payload, i)
		}
	}
	if len(second.Notices) != 0 {
		t.Fatal("notice leaked to another room")
	}
	first.Close()
	first.Close()
	hub.Notify("room")
	hub.Publish("room", presence.Notice{})
	if len(first.Wake) != 0 || len(first.Notices) != 0 {
		t.Fatal("unsubscribed client received notification")
	}
}
