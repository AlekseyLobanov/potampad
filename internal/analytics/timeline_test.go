package analytics

import (
	"slices"
	"testing"
	"time"
)

func TestEditSeriesKeepsGridWhenTruncated(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	end := start.Add(3 * time.Minute)
	facts := []Fact{
		{At: start, Added: 1},
		{At: start.Add(time.Minute), Added: 2},
		{At: end, Deleted: 1},
	}
	buckets := EditSeries(facts, start, end, start, end, time.Minute, 2)
	want := []EditBucket{
		{StartedAt: start.Add(time.Minute), EndedAt: start.Add(2 * time.Minute), Added: 2},
		{StartedAt: start.Add(2 * time.Minute), EndedAt: end, Deleted: 1},
	}
	if !slices.Equal(buckets, want) {
		t.Fatalf("bucket grid: %+v", buckets)
	}
	if point := EditSeries(facts[:1], start, start, start, start, time.Minute, 5); len(point) != 1 || point[0].StartedAt != point[0].EndedAt || point[0].Added != 1 {
		t.Fatalf("single edit: %+v", point)
	}
	if got := EditSeries(nil, time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Minute, 5); len(got) != 0 {
		t.Fatalf("empty edits: %+v", got)
	}
}

func TestSizeSeriesKeepsEndpointsAndUsesRevisionOrder(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	end := start.Add(3 * time.Minute)
	facts := []Fact{
		{At: start, Revision: 8, Before: 4, After: 5},
		{At: start.Add(time.Minute), Revision: 9, Before: 5, After: 5},
		{At: start.Add(2 * time.Minute), Revision: 10, Before: 5, After: 2},
	}
	before := SizePoint{Revision: 7, CharCount: 4}
	points := SizeSeries(facts, start, end, before, 10)
	want := []SizePoint{
		{Revision: 7, At: start, CharCount: 4},
		{Revision: 8, At: start, CharCount: 5},
		{Revision: 10, At: start.Add(2 * time.Minute), CharCount: 2},
		{Revision: 10, At: end, CharCount: 2},
	}
	if !slices.Equal(points, want) {
		t.Fatalf("size with unchanged revision: %+v", points)
	}
	if sampled := SizeSeries(facts, start, end, before, 1); !slices.Equal(sampled, []SizePoint{want[0], want[3]}) {
		t.Fatalf("size endpoint sampling: %+v", sampled)
	}
}
