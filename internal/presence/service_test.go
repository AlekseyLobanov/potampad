package presence

import (
	"errors"
	"strings"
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

func TestCursorIdleAgeInPresenceSnapshot(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, MaxSelections: 1, MaxDocumentBytes: 100, UpdateInterval: time.Millisecond, TTL: time.Minute}
	who := Identity{Room: "room", ClientID: "tab", ParticipantID: "person"}
	handle, _, err := s.Connect(who, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	update := Update{ClientID: who.ClientID, Sequence: 1, CursorIdleMS: 2000, Selections: []Selection{{}}}
	if _, err := s.Update(handle, update, 0, "", now); err != nil {
		t.Fatal(err)
	}
	snapshot := s.Snapshot("room", now.Add(14*time.Second))
	if snapshot.ParticipantCount != 1 || snapshot.Clients[0].Client.CursorIdleMS != 16000 {
		t.Fatalf("snapshot did not advance idle age independently of membership: %+v", snapshot)
	}
	update.Sequence++
	update.CursorIdleMS = -1
	if _, err := s.Update(handle, update, 0, "", now.Add(15*time.Second)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative idle age: %v", err)
	}
	update.CursorIdleMS = 0
	if notice, err := s.Update(handle, update, 0, "", now.Add(16*time.Second)); err != nil || notice.Type != updated {
		t.Fatalf("new cursor activity: %+v, %v", notice, err)
	}
	if got := s.Snapshot("room", now.Add(16*time.Second)).Clients[0].Client.CursorIdleMS; got != 0 {
		t.Fatalf("cursor age after new activity: %d", got)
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

	if got := s.Snapshot(identity.Room, now); got.Clients[0].Client.Selections == nil {
		t.Fatal("presence with no selections must serialize as an empty array")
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

func TestPollingLifetime(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, MaxSelections: 1, MaxDocumentBytes: 16, UpdateInterval: 100 * time.Millisecond, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "tab", ParticipantID: "person", DisplayName: "Alex"}
	id, notices, err := s.RegisterPolling(identity, policy, now)
	if err != nil || id == "" || len(notices) != 1 || notices[0].Type != "presence.joined" {
		t.Fatalf("polling join: %v, %v", notices, err)
	}
	if retry, notices, err := s.RegisterPolling(identity, policy, now.Add(500*time.Millisecond)); err != nil || retry != id || len(notices) != 0 {
		t.Fatalf("lost response retry should reuse the generation: %v, %v", notices, err)
	}
	update := Update{ClientID: identity.ClientID, Sequence: 1, Selections: []Selection{{Anchor: 1, Head: 1}}}
	heartbeat := now.Add(600 * time.Millisecond)
	if notice, err := s.UpdatePolling(identity.Room, id, update, 0, "x", heartbeat); err != nil || notice.Type != "presence.updated" {
		t.Fatalf("valid polling update: %+v, %v", notice, err)
	}
	update.Sequence = 3
	update.Selections = []Selection{{Anchor: 0, Head: 0}}
	latest := heartbeat.Add(time.Millisecond)
	if notice, err := s.UpdatePolling(identity.Room, id, update, 0, "x", latest); err != nil || notice.Type != "" {
		t.Fatalf("within the publish interval: %+v, %v", notice, err)
	}
	update.Sequence = 2
	stale := now.Add(time.Second)
	if _, err := s.UpdatePolling(identity.Room, id, update, 0, "x", stale); err != nil {
		t.Fatalf("out-of-order update should be ignored: %v", err)
	}
	if got := s.Snapshot(identity.Room, stale); got.ParticipantCount != 1 ||
		got.Clients[0].Client.Sequence != 1 || got.Clients[0].Client.Selections[0].Head != 1 {
		t.Fatalf("stale update changed the roster: %+v", got)
	}
	expiry := latest.Add(policy.TTL)
	if got := s.Snapshot(identity.Room, expiry.Add(-time.Millisecond)); got.ParticipantCount != 1 {
		t.Fatal("valid throttled heartbeat did not extend TTL")
	}
	if got := s.Snapshot(identity.Room, expiry); got.ParticipantCount != 0 {
		t.Fatal("an out-of-order heartbeat extended TTL")
	}
}

func TestPollingSweepDeletesEmptyRoom(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "tab", ParticipantID: "person"}
	id, _, err := s.RegisterPolling(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	expiry := now.Add(policy.TTL)
	var leaves int
	publish := func(room string, notice Notice) {
		if room != identity.Room || notice.Type != "presence.left" {
			t.Errorf("unexpected expiry notice: %s %+v", room, notice)
		}
		leaves++
	}
	s.SweepAll(expiry, publish)
	s.SweepAll(expiry, publish)
	if leaves != 1 || len(s.rooms) != 0 {
		t.Fatalf("expiry left %d rooms and emitted %d leaves", len(s.rooms), leaves)
	}
	fresh, _, err := s.RegisterPolling(identity, policy, expiry)
	if err != nil || fresh == "" || fresh == id {
		t.Fatalf("polling resume after expiry: %v", err)
	}
}

func TestPollingRejectsUpdatesOutsideItsGeneration(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "tab", ParticipantID: "person"}
	id, _, err := s.RegisterPolling(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	stale := now.Add(500 * time.Millisecond)
	update := Update{ClientID: identity.ClientID, Sequence: 1}
	if _, err := s.UpdateHTTP(identity.Room, update, 0, "", stale); !errors.Is(err, ErrExpired) {
		t.Fatalf("SSE POST changed polling: %v", err)
	}
	if _, err := s.UpdatePolling(identity.Room, "wrong", update, 0, "", stale); !errors.Is(err, ErrExpired) {
		t.Fatalf("wrong generation changed polling: %v", err)
	}
	expiry := now.Add(policy.TTL)
	if _, err := s.UpdatePolling(identity.Room, id, update, 0, "", expiry); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired heartbeat revived polling: %v", err)
	}
}

func TestPollingAndStreamShareCanonicalClientID(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "0115cdbc-4c50-4ae3-8736-dd3948f00fcc", ParticipantID: "person"}
	handle, _, err := s.Connect(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	identity.ClientID = strings.ToUpper(identity.ClientID)
	if _, _, err := s.RegisterPolling(identity, policy, now); !errors.Is(err, ErrExpired) {
		t.Fatalf("case variant bypassed stream priority: %v", err)
	}
	if _, err := s.Update(handle, Update{ClientID: identity.ClientID, Sequence: 1}, 0, "", now); err != nil {
		t.Fatalf("canonical stream update rejected: %v", err)
	}
}

func TestPollingYieldsToConcurrentStream(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "tab", ParticipantID: "person"}
	id, _, err := s.RegisterPolling(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func(polling Identity) {
		defer close(done)
		if _, _, err := s.RegisterPolling(polling, policy, now); err != nil && !errors.Is(err, ErrExpired) {
			t.Errorf("racing polling registration: %v", err)
		}
	}(identity)
	identity.HTTP = true
	stream, _, err := s.Connect(identity, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if _, _, err := s.RegisterPolling(identity, policy, now); !errors.Is(err, ErrExpired) {
		t.Fatalf("polling replaced a stream: %v", err)
	}
	update := Update{ClientID: identity.ClientID, Sequence: 100}
	if _, err := s.UpdatePolling(identity.Room, id, update, 0, "", now); !errors.Is(err, ErrExpired) {
		t.Fatalf("retired generation still updates presence: %v", err)
	}
	update.Sequence = 1
	if notice, err := s.UpdateHTTP(identity.Room, update, 0, "", now); err != nil || notice.Type != "presence.updated" {
		t.Fatalf("stream lost its active generation: %v, %v", notice, err)
	}
	expiry := now.Add(policy.TTL)
	leaves := 0
	s.SweepAll(expiry, func(string, Notice) { leaves++ })
	if !s.Current(stream) || leaves != 1 {
		t.Fatalf("sweep dropped active transport or lost its leave: %d", leaves)
	}
	if _, _, err := s.RegisterPolling(identity, policy, expiry); !errors.Is(err, ErrExpired) {
		t.Fatalf("polling replaced an idle stream: %v", err)
	}
	if _, ok := s.Disconnect(stream); ok || len(s.rooms) != 0 {
		t.Fatal("idle stream emitted a duplicate leave or retained an empty room")
	}
}

func TestMonitoringCounts(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 4, MaxSelections: 1, MaxDocumentBytes: 16, UpdateInterval: time.Millisecond, TTL: time.Minute}
	for _, who := range []Identity{
		{Room: "a", ClientID: "tab1", ParticipantID: "person"},
		{Room: "a", ClientID: "tab2", ParticipantID: "person"},
		{Room: "b", ClientID: "tab3", ParticipantID: "person"},
	} {
		if _, _, err := s.Connect(who, policy, now); err != nil {
			t.Fatal(err)
		}
	}
	if participants, clients := s.Counts(now); participants != 2 || clients != 3 {
		t.Fatalf("count: %d %d", participants, clients)
	}
	if participants, clients := s.Counts(now.Add(time.Minute)); participants != 0 || clients != 0 {
		t.Fatalf("expired: %d %d", participants, clients)
	}
}
