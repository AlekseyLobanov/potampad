package analytics

import (
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

type Fact struct {
	Revision, EventSeq              int64
	At                              time.Time
	Client, BatchID, Kind, Delivery string
	Added, Deleted, Before, After   int
	ElapsedMS                       *int64
	InternalCopy                    bool
}

type Marker struct {
	Type          string         `json:"type"`
	FirstRevision int64          `json:"first_revision"`
	LastRevision  int64          `json:"last_revision"`
	RecordedAt    time.Time      `json:"recorded_at"`
	Details       map[string]any `json:"details"`
}

type Bucket struct {
	FirstRevision int64     `json:"first_revision"`
	LastRevision  int64     `json:"last_revision"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
	Added         int       `json:"added"`
	Deleted       int       `json:"deleted"`
	CharCount     int       `json:"char_count"`
}

func Buckets(facts []Fact, maxPoints int) []Bucket {
	out := make([]Bucket, 0, min(len(facts), maxPoints))
	if len(facts) == 0 {
		return out
	}
	size := (len(facts)-1)/maxPoints + 1
	for start := 0; start < len(facts); start += size {
		part := facts[start:min(start+size, len(facts))]
		first, last := part[0], part[len(part)-1]
		bucket := Bucket{FirstRevision: first.Revision, LastRevision: last.Revision, StartedAt: first.At, EndedAt: last.At, CharCount: last.After}
		for _, fact := range part {
			bucket.Added += fact.Added
			bucket.Deleted += fact.Deleted
		}
		out = append(out, bucket)
	}
	return out
}

func Markers(facts []Fact, policy settings.Analytics) []Marker {
	out := make([]Marker, 0)
	typing := make(map[string]*typingWindow)
	var previous *Fact
	var lastBacklog string
	for i := range facts {
		f := facts[i]
		out = addEditMarkers(out, f, policy)
		if previous != nil && f.At.Sub(previous.At) >= policy.Inactivity {
			out = append(out, Marker{"inactivity", previous.Revision, f.Revision, f.At, map[string]any{"gap_ms": f.At.Sub(previous.At).Milliseconds()}})
		}
		if f.Delivery == "backlog" && f.BatchID != lastBacklog {
			out = append(out, oneMarker("delivery_backlog", f))
			lastBacklog = f.BatchID
		}
		if mark := rapidMarker(typing, f, policy); mark != nil {
			out = append(out, *mark)
		}
		previous = &facts[i]
	}
	return out
}

func addEditMarkers(out []Marker, f Fact, p settings.Analytics) []Marker {
	if f.Kind == "paste" {
		if f.Added >= p.LargePasteChars {
			out = append(out, oneMarker("large_paste", f))
		}
		if f.InternalCopy {
			out = append(out, oneMarker("internal_paste", f))
		}
	} else if (f.Kind == "typing" || f.Kind == "unknown" || f.Kind == "") && f.Added >= p.LargeAdditionChars {
		out = append(out, oneMarker("large_addition", f))
	}
	if f.Before > 0 && f.Deleted > 0 && float64(f.Deleted)/float64(f.Before) >= p.LargeDeletionRatio {
		out = append(out, oneMarker("large_deletion", f))
		if f.Added > 0 {
			out = append(out, oneMarker("replacement", f))
		}
	}
	return out
}

func oneMarker(kind string, f Fact) Marker {
	return Marker{kind, f.Revision, f.Revision, f.At, map[string]any{"added": f.Added, "deleted": f.Deleted}}
}

type typingWindow struct {
	entries  []typingEntry
	head     int
	total    int
	last     int64
	reported bool
}

type typingEntry struct {
	revision, elapsed int64
	added             int
}

func rapidMarker(windows map[string]*typingWindow, f Fact, p settings.Analytics) *Marker {
	if f.Kind != "typing" || f.Delivery != "live" || f.ElapsedMS == nil || f.Added == 0 {
		delete(windows, f.Client)
		return nil
	}
	w := windows[f.Client]
	ms := *f.ElapsedMS
	if w == nil || ms < w.last {
		w = &typingWindow{}
		windows[f.Client] = w
	}
	w.last = ms
	for w.head < len(w.entries) && ms-w.entries[w.head].elapsed >= p.RapidInputWindow.Milliseconds() {
		w.total -= w.entries[w.head].added
		w.head++
	}
	if w.total < p.RapidInputChars {
		w.reported = false
	}
	if w.head > 0 && len(w.entries) == cap(w.entries) {
		// Reuse expired slots instead of reallocating the window as typing continues.
		remaining := copy(w.entries, w.entries[w.head:])
		w.entries = w.entries[:remaining]
		w.head = 0
	}
	w.entries = append(w.entries, typingEntry{revision: f.Revision, elapsed: ms, added: f.Added})
	w.total += f.Added
	if w.reported || w.total < p.RapidInputChars {
		return nil
	}
	w.reported = true
	return &Marker{"rapid_input", w.entries[w.head].revision, f.Revision, f.At, map[string]any{
		"added": w.total, "time_basis": "client_elapsed_ms",
	}}
}
