package presence

import (
	"errors"
	"testing"
	"time"
)

func TestPresenceGeneration(t *testing.T) {
	s := NewService()
	clock := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	policy := Policy{MaxParticipants: 32, MaxSelections: 2, MaxDocumentBytes: 100, UpdateInterval: 100 * time.Millisecond, TTL: 45 * time.Second}
	who := Identity{Room: "room", ClientID: "tab-a", ParticipantID: "person", DisplayName: "Alex"}
	old, joined, err := s.Connect(who, policy, clock)
	if err != nil || len(joined) != 1 {
		t.Fatalf("connect: %v %v", joined, err)
	}
	fresh, _, err := s.Connect(who, policy, clock)
	if err != nil || old.Generation == fresh.Generation {
		t.Fatalf("reconnect reused generation: %v", err)
	}
	if _, ok := s.Disconnect(old); ok {
		t.Fatal("old connection removed the new one")
	}
	update := Update{ClientID: who.ClientID, Sequence: 1, Revision: 0, Selections: []Selection{{Anchor: 0, Head: 0}}}
	if _, err := s.Update(old, update, 0, "", clock); !errors.Is(err, ErrExpired) {
		t.Fatalf("old connection updated presence: %v", err)
	}
	if event, err := s.Update(fresh, update, 0, "", clock); err != nil || event.Type != "presence.updated" {
		t.Fatalf("new connection: %+v %v", event, err)
	}
	who.ClientID = "tab-b"
	if _, _, err := s.Connect(who, policy, clock); err != nil {
		t.Fatal(err)
	}
	if snapshot := s.Snapshot("room", clock.Add(44*time.Second)); snapshot.ParticipantCount != 1 || len(snapshot.Clients) != 2 {
		t.Fatalf("bad presence within TTL: %+v", snapshot)
	}
	if expired := s.Sweep("room", clock.Add(45*time.Second)); len(expired) != 2 {
		t.Fatalf("expiry returned %d notices", len(expired))
	}
	if snapshot := s.Snapshot("room", clock.Add(45*time.Second)); snapshot.ParticipantCount != 0 {
		t.Fatalf("expired peers remain in roster: %+v", snapshot)
	}
}

func TestPresenceLimits(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, MaxSelections: 1, MaxDocumentBytes: 100, UpdateInterval: time.Millisecond, TTL: time.Second}
	who := Identity{Room: "room", ClientID: "a", ParticipantID: "alice"}
	handle, _, err := s.Connect(who, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Connect(Identity{Room: "room", ClientID: "b", ParticipantID: "bob"}, policy, now); !errors.Is(err, ErrFull) {
		t.Fatalf("unexpected room limit result: %v", err)
	}
	for _, input := range []Update{
		{ClientID: "b", Sequence: 1},
		{ClientID: "a", Sequence: 1, Revision: 2},
		{ClientID: "a", Sequence: 1, Selections: []Selection{{Anchor: 1, Head: 2}}},
		{ClientID: "a", Sequence: 1, Selections: []Selection{{}, {}}},
	} {
		if _, err := s.Update(handle, input, 0, "😀", now); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid presence accepted: %+v %v", input, err)
		}
	}
	ok := Update{ClientID: "a", Sequence: 1, Selections: []Selection{{Anchor: 0, Head: 2}}}
	if result, err := s.Update(handle, ok, 0, "😀", now); err != nil || result.Type == "" {
		t.Fatalf("valid UTF-16 range rejected: %v", err)
	}
	if result, err := s.Update(handle, ok, 0, "😀", now); err != nil || result.Type != "" {
		t.Fatalf("duplicate update republished: %v", err)
	}
	if _, ok := s.Disconnect(handle); !ok {
		t.Fatal("own connection was not removed")
	}
}

func TestHTTPPresenceRequiresCurrentStream(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, MaxSelections: 1, MaxDocumentBytes: 100, UpdateInterval: time.Millisecond, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "tab", ParticipantID: "person", DisplayName: "Sam", HTTP: true}
	sse, _, err := s.Connect(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	update := Update{ClientID: identity.ClientID, Sequence: 1}
	notice, err := s.UpdateHTTP(identity.Room, update, 0, "", now)
	if err != nil || notice.Type != "presence.updated" {
		t.Fatalf("current SSE presence update: %v, %v", notice.Type, err)
	}

	identity.HTTP = false
	ws, _, err := s.Connect(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Disconnect(sse); ok {
		t.Fatal("old SSE disconnect removed replacement WS")
	}
	update.Sequence++
	if _, err := s.UpdateHTTP(identity.Room, update, 0, "", now); !errors.Is(err, ErrExpired) {
		t.Fatalf("old SSE POST against WS: %v", err)
	}
	if !s.Current(ws) {
		t.Fatal("late POST displaced current WS generation")
	}
	if _, ok := s.Disconnect(ws); !ok {
		t.Fatal("current WS disconnect did not remove presence")
	}
	if _, err := s.UpdateHTTP(identity.Room, update, 0, "", now); !errors.Is(err, ErrExpired) {
		t.Fatalf("old SSE POST after disconnect: %v", err)
	}
}
