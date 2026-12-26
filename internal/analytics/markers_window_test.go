package analytics

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestRapidMarkersMatchReference(t *testing.T) {
	random := rand.New(rand.NewPCG(123, 456))
	policy := settings.DefaultPolicy().Analytics
	actual := make(map[string]*typingWindow)
	reference := make(map[string]*referenceTypingWindow)
	elapsed := make(map[string]int64)
	const count = 10000
	for i := range count {
		client := []string{"a", "b", "c"}[random.IntN(3)]
		elapsed[client] += int64(random.IntN(1000))
		fact := Fact{
			Revision: int64(i + 1), Client: client, Kind: "typing", Delivery: "live",
			Added: random.IntN(100), ElapsedMS: new(elapsed[client]), At: time.Unix(int64(i), 0),
		}
		switch i % 17 {
		case 0:
			fact.Kind = "paste"
		case 1:
			fact.Delivery = "backlog"
		case 2:
			fact.ElapsedMS = nil
		case 3:
			elapsed[client] = 0
			fact.ElapsedMS = new(int64(0))
		}
		got := rapidMarker(actual, fact, policy)
		want := referenceRapidMarker(reference, fact, policy)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fact %d: got %+v, want %+v", i, got, want)
		}
	}
}

type referenceTypingWindow struct {
	entries  []Fact
	total    int
	last     int64
	reported bool
}

// Previous implementation retained as the oracle for queue compaction, expiry,
// client separation, clock rollback and threshold rearming.
func referenceRapidMarker(windows map[string]*referenceTypingWindow, f Fact, p settings.Analytics) *Marker {
	if f.Kind != "typing" || f.Delivery != "live" || f.ElapsedMS == nil || f.Added == 0 {
		delete(windows, f.Client)
		return nil
	}
	w := windows[f.Client]
	ms := *f.ElapsedMS
	if w == nil || ms < w.last {
		w = &referenceTypingWindow{}
		windows[f.Client] = w
	}
	w.last = ms
	for len(w.entries) > 0 && ms-*w.entries[0].ElapsedMS >= p.RapidInputWindow.Milliseconds() {
		w.total -= w.entries[0].Added
		w.entries = w.entries[1:]
	}
	if w.total < p.RapidInputChars {
		w.reported = false
	}
	w.entries = append(w.entries, f)
	w.total += f.Added
	if w.reported || w.total < p.RapidInputChars {
		return nil
	}
	w.reported = true
	return &Marker{"rapid_input", w.entries[0].Revision, f.Revision, f.At, map[string]any{
		"added": w.total, "time_basis": "client_elapsed_ms",
	}}
}
