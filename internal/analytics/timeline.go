package analytics

import "time"

type EditBucket struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Added     int       `json:"added"`
	Deleted   int       `json:"deleted"`
}

type SizePoint struct {
	Revision  int64     `json:"revision"`
	At        time.Time `json:"at"`
	CharCount int       `json:"char_count"`
}

// EditSeries keeps the room's bucket grid even when the response is limited
// to the newest part of a requested window.
func EditSeries(facts []Fact, start, end, windowStart, windowEnd time.Time, step time.Duration, limit int) []EditBucket {
	if start.IsZero() || windowEnd.Before(windowStart) {
		return []EditBucket{}
	}
	first := bucketIndex(windowStart, start, end, step)
	last := bucketIndex(windowEnd, start, end, step)
	first = max(first, last-int64(limit)+1)
	result := make([]EditBucket, last-first+1)
	for i := range result {
		at := start.Add(time.Duration(first+int64(i)) * step)
		until := at.Add(step)
		if end.Before(until) {
			until = end
		}
		result[i] = EditBucket{StartedAt: at, EndedAt: until}
	}
	for _, fact := range facts {
		i := bucketIndex(fact.At, start, end, step) - first
		if i >= 0 && i < int64(len(result)) {
			result[i].Added += fact.Added
			result[i].Deleted += fact.Deleted
		}
	}
	return result
}

func bucketIndex(at, start, end time.Time, step time.Duration) int64 {
	offset := at.Sub(start)
	index := int64(offset / step)
	if at.Equal(end) && offset > 0 && offset%step == 0 {
		return index - 1
	}
	return index
}

// SizeSeries uses revision states independently of the edit-bucket width.
func SizeSeries(facts []Fact, start, end time.Time, initial SizePoint, limit int) []SizePoint {
	if start.IsZero() || end.Before(start) {
		return []SizePoint{}
	}
	initial.At = start
	points := []SizePoint{initial}
	for _, fact := range facts {
		if fact.After != points[len(points)-1].CharCount {
			points = append(points, SizePoint{Revision: fact.Revision, At: fact.At, CharCount: fact.After})
		}
	}
	tail := points[len(points)-1]
	tail.At = end
	if len(facts) > 0 {
		tail.Revision = facts[len(facts)-1].Revision
	}
	if tail != points[len(points)-1] {
		points = append(points, tail)
	}
	const endpoints = 2
	limit = max(endpoints, limit)
	if len(points) <= limit {
		return points
	}
	sampled := make([]SizePoint, limit)
	for i := range sampled {
		sampled[i] = points[i*(len(points)-1)/(limit-1)]
	}
	return sampled
}
