package history

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGroupEdges(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	p := Policy{Pause: time.Second, MaxAge: time.Minute}
	first := Edit{Revision: 1, Participant: "a", Client: "a1", At: now, InputKind: "typing", Added: 1, Single: true, From: 0, To: 0, InsertedUnits: 1}
	for _, tc := range []struct {
		name                 string
		delta                time.Duration
		firstAge             time.Duration
		client, kind, reason string
	}{
		{"X minus one", time.Second - time.Millisecond, 0, "a1", "typing", ""},
		{"X exact", time.Second, 0, "a1", "typing", "idle"},
		{"Y minus one", time.Millisecond, time.Minute - 2*time.Millisecond, "a1", "typing", ""},
		{"Y exact", time.Millisecond, time.Minute - time.Millisecond, "a1", "typing", "max_age"},
		{"other tab", time.Millisecond, 0, "a2", "typing", "client_switch"},
		{"paste", time.Millisecond, 0, "a1", "paste", "operation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group, _ := Advance(Group{}, first, p)
			group.StartedAt = now.Add(-tc.firstAge)
			next := Edit{Revision: 2, Participant: "a", Client: tc.client, At: now.Add(tc.delta), InputKind: tc.kind, Added: 1, From: 1, To: 1, InsertedUnits: 1, Single: true}
			got, closed := Advance(group, next, p)
			if tc.reason == "" {
				if len(closed) != 0 || got.FirstRevision != 1 || got.LastRevision != 2 {
					t.Fatalf("group did not extend: %+v %+v", got, closed)
				}
				return
			}
			if len(closed) == 0 || closed[0].EndReason != tc.reason || !closed[0].EndedAt.Equal(now) {
				t.Fatalf("wrong boundary: %+v", closed)
			}
			if tc.kind == "paste" && (len(closed) != 2 || closed[1].Type != Pasted || got.FirstRevision != 0) {
				t.Fatalf("paste should stand alone: %+v %+v", got, closed)
			}
		})
	}
}

func TestDelayedBoundary(t *testing.T) {
	now := time.Now()
	p := Policy{Pause: time.Second, MaxAge: time.Minute}
	first := Edit{Revision: 1, Participant: "a", Client: "a1", At: now, InputKind: "typing", Added: 1, Single: true}
	group, _ := Advance(Group{}, first, p)
	if _, ok := Boundary(group, "other-client", 1, "disconnect"); ok {
		t.Fatal("foreign disconnect ended a group")
	}
	if _, ok := Boundary(group, "a1", 0, "cursor_move"); ok {
		t.Fatal("late boundary ended a newer group")
	}
	for _, reason := range []string{"cursor_move", "disconnect", "pause"} {
		if sealed, ok := Boundary(group, "a1", 1, reason); !ok || sealed.EndReason != reason {
			t.Fatalf("boundary %q did not seal group", reason)
		}
	}
	rebuilt := group
	if sealed, ok := Expire(rebuilt, now.Add(time.Second), p); !ok || sealed.EndReason != "idle" || !sealed.EndedAt.Equal(now) {
		t.Fatalf("restored group expires incorrectly: %+v", sealed)
	}
}

func TestDeleteDirectionAndAuthor(t *testing.T) {
	p := Policy{Pause: time.Second, MaxAge: time.Minute}
	now := time.Now()
	base := Edit{Revision: 1, Client: "a", Participant: "a", At: now, InputKind: "typing", Deleted: 1, Single: true, From: 3, To: 4}
	group, _ := Advance(Group{}, base, p)
	base.Revision, base.From, base.To = 2, 2, 3
	group, sealed := Advance(group, base, p)
	if len(sealed) != 0 || group.Count != 2 {
		t.Fatalf("backspace should extend the group: %+v", group)
	}
	base.Revision, base.From, base.To = 3, 2, 3
	group, sealed = Advance(group, base, p)
	if len(sealed) != 1 || group.FirstRevision != 3 {
		t.Fatalf("deletion changed direction: %+v %+v", group, sealed)
	}
	base.Revision, base.Client, base.Participant = 4, "b", "b"
	group, sealed = Advance(group, base, p)
	if len(sealed) != 1 || sealed[0].Author != "a" || group.Author != "b" {
		t.Fatalf("author switch: %+v %+v", group, sealed)
	}
	base.Revision, base.Client, base.Participant = 5, "a", "a"
	group, sealed = Advance(group, base, p)
	if len(sealed) != 1 || sealed[0].Author != "b" || group.Author != "a" {
		t.Fatalf("switch back to author A: %+v %+v", group, sealed)
	}
}

func TestReplayAndDiff(t *testing.T) {
	got, err := Replay("", []json.RawMessage{json.RawMessage(`[[0,"a😀"]]`), json.RawMessage(`[1,[2,"b"]]`)})
	if err != nil || got != "ab" {
		t.Fatalf("replay = %q %v", got, err)
	}
	if _, err := Replay("😀", []json.RawMessage{json.RawMessage(`[1,[1]]`)}); err == nil {
		t.Fatal("split surrogate accepted")
	}
	diff := Diff("a😀c", "aбc")
	if len(diff) != 4 || diff[0].Text != "a" || diff[1].Type != "delete" || diff[1].Text != "😀" ||
		diff[2].Type != "insert" || diff[2].Text != "б" || diff[3].Text != "c" {
		t.Fatalf("invalid structured diff: %+v", diff)
	}
}
