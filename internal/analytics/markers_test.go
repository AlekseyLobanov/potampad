package analytics

import (
	"slices"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestMarkers(t *testing.T) {
	cfg := settings.DefaultPolicy().Analytics
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	excluded := []string{"paste", "ime", "completion", "unknown", "undo", "typing"}
	facts := make([]Fact, 0, 3+len(excluded))
	facts = append(facts,
		Fact{Revision: 1, Client: "a", Kind: "typing", Delivery: "live", ElapsedMS: new(int64(0)), Added: 79, At: start},
		Fact{Revision: 2, Client: "a", Kind: "typing", Delivery: "live", ElapsedMS: new(int64(100)), Added: 1, At: start.Add(time.Millisecond)},
		Fact{Revision: 3, Client: "a", Kind: "typing", Delivery: "live", ElapsedMS: new(int64(150)), Added: 1, At: start.Add(2 * time.Millisecond)},
	)
	for i, kind := range excluded {
		facts = append(facts, Fact{Revision: int64(i + 4), Client: kind, Kind: kind, Delivery: "backlog", BatchID: "offline", ElapsedMS: new(int64(100)), Added: 300, At: start.Add(time.Second)})
	}
	var rapid []int64
	for _, mark := range Markers(facts, cfg) {
		if mark.Type == "rapid_input" {
			rapid = append(rapid, mark.LastRevision)
		}
	}
	if !slices.Equal(rapid, []int64{2}) {
		t.Fatalf("rapid signals = %v, want one at threshold 80", rapid)
	}
}

func TestTimelineAndReviewSignals(t *testing.T) {
	cfg := settings.DefaultPolicy().Analytics
	now := time.Now()
	facts := []Fact{
		{Revision: 1, Kind: "paste", Added: cfg.LargePasteChars, InternalCopy: true, At: now, After: 300},
		{Revision: 2, Kind: "typing", Added: 20, Deleted: 150, Before: 300, At: now.Add(cfg.Inactivity), After: 170},
	}
	buckets := Buckets(facts, 1)
	if len(buckets) != 1 || buckets[0].FirstRevision != 1 || buckets[0].LastRevision != 2 || buckets[0].Deleted != 150 || buckets[0].CharCount != 170 {
		t.Fatalf("bad bucket: %+v", buckets)
	}
	for i, kind := range []string{"large_paste", "internal_paste", "large_deletion", "replacement", "inactivity"} {
		markers := Markers(facts, cfg)
		if len(markers) != 5 || markers[i].Type != kind {
			t.Fatalf("marker sequence: %+v", markers)
		}
	}
}
