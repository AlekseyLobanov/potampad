package presence

import (
	"reflect"
	"testing"
	"time"
)

func TestRenamePresencePreservesClientState(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 3, MaxSelections: 1, MaxDocumentBytes: 10, UpdateInterval: time.Millisecond, TTL: time.Minute}
	who := Identity{Room: "room", ClientID: "stream", ParticipantID: "person", DisplayName: "Sam"}
	stream, _, err := s.Connect(who, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	who.ClientID = "poll"
	poll, _, err := s.RegisterPolling(who, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, identity := range []Identity{
		{Room: "room", ClientID: "namesake", ParticipantID: "another", DisplayName: "Sam"},
		{Room: "other", ClientID: "stream", ParticipantID: "person", DisplayName: "Sam"},
	} {
		if _, _, err := s.Connect(identity, policy, now); err != nil {
			t.Fatal(err)
		}
	}
	update := Update{ClientID: "stream", Sequence: 5, Selections: []Selection{{Anchor: 1, Head: 1}}}
	if _, err := s.Update(stream, update, 0, "x", now); err != nil {
		t.Fatal(err)
	}
	before := s.Snapshot("room", now)
	s.Rename("room", "person", "Casey", 9)
	s.Rename("room", "person", "Stale", 8)
	s.Rename("room", "absent", "Nobody", 10)
	after := s.Snapshot("room", now)
	if after.ParticipantCount != 2 || len(after.Clients) != 3 || !s.Current(stream) {
		t.Fatalf("rename changed membership or generation: %+v", after)
	}
	entries := make(map[string]Entry)
	for _, entry := range after.Clients {
		entries[entry.Client.ClientID] = entry
	}
	for _, old := range before.Clients {
		current := entries[old.Client.ClientID]
		want := "Sam"
		if old.ParticipantID == "person" {
			want = "Casey"
		}
		if old.DisplayName != "Sam" || current.DisplayName != want || !reflect.DeepEqual(old.Client, current.Client) {
			t.Fatalf("before = %+v, after = %+v, want name %q and same cursor", old, current, want)
		}
	}
	if other := s.Snapshot("other", now); other.Clients[0].DisplayName != "Sam" {
		t.Fatalf("rename crossed room boundary: %+v", other)
	}
	if expired := s.Snapshot("room", now.Add(policy.TTL)); len(expired.Clients) != 0 {
		t.Fatalf("rename extended TTL: %+v", expired)
	}
	notice, err := s.UpdatePolling("room", poll, Update{ClientID: who.ClientID, Sequence: 2}, 0, "", now)
	if err != nil || notice.Payload.(Entry).DisplayName != "Casey" {
		t.Fatalf("polling heartbeat: %+v, %v", notice, err)
	}
}
