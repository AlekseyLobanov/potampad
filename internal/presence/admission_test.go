package presence

import (
	"errors"
	"testing"
	"time"
)

func TestEditAdmissionHoldsLastPlaceThroughExpiryAndDisconnect(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	alex := Identity{Room: "room", ClientID: "alex-tab", ParticipantID: "alex"}
	sam := Identity{Room: "room", ClientID: "sam-tab", ParticipantID: "sam"}
	stream, _, err := s.Connect(alex, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	finish, err := s.HoldEdit(alex, policy, stream, now)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(policy.TTL)
	s.Sweep(alex.Room, now)
	s.Disconnect(stream)
	if snapshot := s.Snapshot(alex.Room, now); snapshot.ParticipantCount != 0 {
		t.Fatalf("reservation appeared online: %+v", snapshot)
	}
	if _, _, err := s.RegisterPolling(sam, policy, now); !errors.Is(err, ErrFull) {
		t.Fatalf("polling took the reserved place: %v", err)
	}
	if _, _, err := s.Connect(sam, policy, now); !errors.Is(err, ErrFull) {
		t.Fatalf("stream took the reserved place: %v", err)
	}
	finish(true, now)
	if snapshot := s.Snapshot(alex.Room, now); snapshot.ParticipantCount != 0 {
		t.Fatalf("commit revived a disconnected generation: %+v", snapshot)
	}
	if _, _, err := s.RegisterPolling(sam, policy, now); err != nil {
		t.Fatalf("place was not released: %v", err)
	}
	if _, err := s.HoldEdit(alex, policy, Handle{}, now); !errors.Is(err, ErrFull) {
		t.Fatalf("expired client bypassed the limit: %v", err)
	}
}

func TestEditAdmissionAllowsTabsAndKeepsCurrentGeneration(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	first := Identity{Room: "room", ClientID: "first", ParticipantID: "alex"}
	second := Identity{Room: "room", ClientID: "second", ParticipantID: "alex"}
	old, _, err := s.Connect(first, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	finish, err := s.HoldEdit(first, policy, old, now)
	if err != nil {
		t.Fatal(err)
	}
	current, _, err := s.Connect(first, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterPolling(second, policy, now); err != nil {
		t.Fatal(err)
	}
	finish(true, now)
	s.Disconnect(old)
	if _, err := s.HoldEdit(first, policy, old, now); !errors.Is(err, ErrExpired) {
		t.Fatalf("old generation can write: %v", err)
	}
	if snapshot := s.Snapshot(first.Room, now); !s.Current(current) || snapshot.ParticipantCount != 1 || len(snapshot.Clients) != 2 {
		t.Fatalf("lost current tab or double-counted participant: %+v", snapshot)
	}
}

func TestFailedEditAdmissionDoesNotRegisterHTTPWriter(t *testing.T) {
	s := NewService()
	now := time.Now()
	policy := Policy{MaxParticipants: 1, TTL: time.Second}
	identity := Identity{Room: "room", ClientID: "client", ParticipantID: "alex"}
	finish, err := s.HoldEdit(identity, policy, Handle{}, now)
	if err != nil {
		t.Fatal(err)
	}
	finish(false, now)
	if snapshot := s.Snapshot(identity.Room, now); snapshot.ParticipantCount != 0 {
		t.Fatalf("failed edit left a participant online: %+v", snapshot)
	}
	finish, err = s.HoldEdit(identity, policy, Handle{}, now)
	if err != nil {
		t.Fatal(err)
	}
	finish(true, now)
	if snapshot := s.Snapshot(identity.Room, now); snapshot.ParticipantCount != 1 {
		t.Fatalf("HTTP writer failed to occupy its place: %+v", snapshot)
	}
	if _, _, err := s.RegisterPolling(identity, policy, now); err != nil {
		t.Fatalf("polling could not take over HTTP admission: %v", err)
	}
}
