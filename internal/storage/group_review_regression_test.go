package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/history"
)

func TestReviewBoundaryProbe(t *testing.T) {
	s := time.Unix(1000, 0)
	got := summarizeIntervals([]reviewInterval{{start: s.Add(-time.Minute), end: s}, {start: s, end: s.Add(time.Minute)}}, s, s.Add(10*time.Minute))
	if got.Count != 0 || got.DurationMS != 60000 || got.RatePerTenMinutes == nil || *got.RatePerTenMinutes != 0 {
		t.Errorf("touching at S: %+v", got)
	}
}

func TestReviewLegacyProbe(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkReviewLegacyProbe(t, driver) })
	}
}

func checkReviewLegacyProbe(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) { in.Policy.ContextTrackingEnabled = true })
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	if _, err := s.Join(ctx, seatJoin(room, "student")); err != nil {
		t.Fatal(err)
	}
	from := now.Add(time.Minute)
	now = now.Add(2 * time.Minute)
	scope := GroupReviewScope{GroupID: group.ID}
	_, err := s.db.ExecContext(ctx, `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student','room_connection_lost','server',$5,$5,NULL,1,NULL)`, room.ID, newUUID(now), newUUID(now), newUUID(now), s.timestamp(from))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE rooms SET review_seq=1 WHERE id=$1", room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseGroupReviewRoom(ctx, scope, room.ID); err != nil {
		t.Fatal(err)
	}
	// Older closures recorded end_seq without ended_at.
	if _, err := s.db.ExecContext(ctx, "UPDATE review_intervals SET ended_at=NULL WHERE room_id=$1", room.ID); err != nil {
		t.Fatal(err)
	}
	data := readGroupContextProbe(t, s, scope, room.ID, nil, nil)
	if len(data.Intervals) != 1 || data.Intervals[0].End == nil || data.Intervals[0].End.Sub(from) != time.Minute {
		t.Fatal("expected a recovered one-minute interval")
	}
	for _, enabled := range []bool{false, true} {
		s.ConfigureAnalyticsCache(cacheFixtureConfig(enabled))
		for range 2 {
			v, err := s.ReviewGroupOverview(ctx, scope, "all")
			if err != nil || len(v.Rows) != 1 {
				t.Fatalf("overview: %+v %v", v, err)
			}
			row := v.Rows[0]
			if row.Disconnected.DurationMS != 60000 || row.Disconnected.Incomplete || row.ContextQuality != groupReviewContextComplete || v.Totals.ContextMeasured != 1 {
				t.Errorf("cache enabled=%t detail=%s overview=%+v quality=%s measured=%d", enabled, data.Intervals[0].End.Sub(from), row.Disconnected, row.ContextQuality, v.Totals.ContextMeasured)
			}
		}
	}
}

func readGroupContextProbe(t *testing.T, s *Rooms, scope GroupReviewScope, roomID string, event, review *int64) history.ReviewData {
	t.Helper()
	v, err := s.GroupReviewHistory(t.Context(), scope, roomID, history.Query{View: history.ReviewDataView, Through: event, ThroughReview: review})
	if err != nil {
		t.Fatal(err)
	}
	return v.(history.ReviewData)
}

func TestReviewBoundaryIntervals(t *testing.T) {
	s := time.Unix(1000, 0)
	e := s.Add(10 * time.Minute)
	for _, tc := range []struct {
		name      string
		intervals []reviewInterval
		count     int
		duration  int64
	}{
		{"ends at S", []reviewInterval{{start: s.Add(-time.Minute), end: s}}, 0, 0},
		{"zero duration", []reviewInterval{{start: s.Add(time.Minute), end: s.Add(time.Minute)}}, 0, 0},
		{"starts at E", []reviewInterval{{start: e, end: e.Add(time.Minute)}}, 0, 0},
		{"overlap and touch", []reviewInterval{{start: s.Add(-2 * time.Minute), end: s}, {start: s.Add(-time.Minute), end: s.Add(time.Minute)}, {start: s.Add(time.Minute), end: s.Add(2 * time.Minute)}}, 0, 120000},
		{"starts at S", []reviewInterval{{start: s, end: s.Add(time.Minute)}}, 1, 60000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarizeIntervals(tc.intervals, s, e)
			if got.Count != tc.count || got.DurationMS != tc.duration || got.RatePerTenMinutes == nil || *got.RatePerTenMinutes != float64(tc.count) {
				t.Fatalf("interval summary: %+v", got)
			}
		})
	}
}

func TestReviewBoundaryOverview(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkReviewBoundaryOverview(t, driver) })
	}
}

func checkReviewBoundaryOverview(t *testing.T, driver string) {
	t.Helper()
	s, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) { in.Policy.ContextTrackingEnabled = true })
	start := time.Now().UTC().Truncate(time.Microsecond)
	now := start
	s.now = func() time.Time { return now }
	if _, err := s.Join(t.Context(), seatJoin(room, "student")); err != nil {
		t.Fatal(err)
	}
	now = start.Add(10 * time.Minute)
	for _, fixture := range []struct {
		kind     string
		from, to time.Duration
	}{
		{"page_hidden", -time.Minute, 0},
		{"page_hidden", 0, time.Minute},
		{"window_unfocused", time.Minute, 2 * time.Minute},
		{"page_hidden", 3 * time.Minute, 3 * time.Minute},
		{"page_hidden", 10 * time.Minute, 11 * time.Minute},
		{"room_connection_lost", 4 * time.Minute, 4*time.Minute + time.Second},
		{"room_connection_lost", 5 * time.Minute, 5*time.Minute + 2*time.Second},
	} {
		from, to := start.Add(fixture.from), start.Add(fixture.to)
		if _, err := s.db.ExecContext(t.Context(), `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student',$5,'browser',$6,$6,$7,1,2)`, room.ID, newUUID(now), newUUID(now), newUUID(now), fixture.kind, s.timestamp(from), s.timestamp(to)); err != nil {
			t.Fatal(err)
		}
	}
	checkReviewOverviewCached(t, s, GroupReviewScope{GroupID: group.ID}, func(row GroupReviewRow, totals GroupReviewTotals) {
		if row.Hidden.Count != 0 || row.Hidden.DurationMS != 60000 || row.Hidden.RatePerTenMinutes == nil || *row.Hidden.RatePerTenMinutes != 0 {
			t.Errorf("left boundary summary: %+v", row.Hidden)
		}
		if row.OutsideFocus.Count != 0 || row.OutsideFocus.DurationMS != 120000 || row.Unfocused.Count != 1 || row.Unfocused.DurationMS != 60000 {
			t.Errorf("union across kinds: %+v %+v", row.OutsideFocus, row.Unfocused)
		}
		if row.Disconnected.Count != 1 || row.Disconnected.DurationMS != 2000 || totals.ContextMeasured != 1 {
			t.Errorf("connection threshold/denominator: %+v %+v", row.Disconnected, totals)
		}
	})
}

func checkReviewOverviewCached(t *testing.T, s *Rooms, scope GroupReviewScope, check func(GroupReviewRow, GroupReviewTotals)) {
	t.Helper()
	for _, enabled := range []bool{false, true} {
		s.ConfigureAnalyticsCache(cacheFixtureConfig(enabled))
		for range 2 {
			v, err := s.ReviewGroupOverview(t.Context(), scope, "all")
			if err != nil || len(v.Rows) != 1 {
				t.Fatalf("cache enabled=%t overview: %+v %v", enabled, v, err)
			}
			check(v.Rows[0], v.Totals)
		}
		if enabled && s.AnalyticsCacheStats().Hits != 1 {
			t.Fatalf("expected warmed overview cache: %+v", s.AnalyticsCacheStats())
		}
	}
}

func TestReviewLegacyClosureWitness(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkReviewLegacyClosureWitness(t, driver) })
	}
}

func checkReviewLegacyClosureWitness(t *testing.T, driver string) {
	t.Helper()
	s, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) { in.Policy.ContextTrackingEnabled = true })
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Microsecond)
	now := start
	s.now = func() time.Time { return now }
	if _, err := s.Join(ctx, seatJoin(room, "student")); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		kind, source string
		startAt      time.Time
		startSeq     int64
		endSeq       *int64
	}{
		{"page_hidden", "browser", start.Add(10 * time.Second), 1, new(int64(2))},
		{"page_hidden", "browser", start.Add(time.Minute), 3, nil},
		{"room_connection_lost", "server", start.Add(time.Minute), 4, nil},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student',$5,$6,$7,$7,NULL,$8,$9)`, room.ID, newUUID(now), newUUID(now), newUUID(now), fixture.kind, fixture.source, s.timestamp(fixture.startAt), fixture.startSeq, fixture.endSeq); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE rooms SET review_seq=4 WHERE id=$1`, room.ID); err != nil {
		t.Fatal(err)
	}
	scope := GroupReviewScope{GroupID: group.ID}
	pinned := readGroupContextProbe(t, s, scope, room.ID, nil, nil)
	now = start.Add(2 * time.Minute)
	if _, err := s.CloseGroupReviewRoom(ctx, scope, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE review_intervals SET ended_at=NULL WHERE room_id=$1`, room.ID); err != nil {
		t.Fatal(err)
	}
	checkReviewLegacyWitnessHistory(t, s, scope, room.ID, pinned, now)
	checkReviewOverviewCached(t, s, scope, func(row GroupReviewRow, totals GroupReviewTotals) {
		if row.Hidden.DurationMS != 60000 || !row.Hidden.Incomplete || row.Hidden.Count != 2 || row.Disconnected.DurationMS != 60000 || row.Disconnected.Incomplete || row.ContextQuality != "incomplete" || totals.ContextMeasured != 0 {
			t.Errorf("known closure and earlier unknown finish: %+v %+v %+v", row.Hidden, row.Disconnected, totals)
		}
	})
}

func checkReviewLegacyWitnessHistory(t *testing.T, s *Rooms, scope GroupReviewScope, roomID string, pinned history.ReviewData, closed time.Time) {
	t.Helper()
	latest := readGroupContextProbe(t, s, scope, roomID, nil, nil)
	if len(latest.Intervals) != 3 || !latest.Intervals[0].Finished || latest.Intervals[0].End != nil {
		t.Fatalf("earlier unknown interval: %+v", latest.Intervals)
	}
	for _, interval := range latest.Intervals[1:] {
		if interval.End == nil || !interval.End.Equal(closed) {
			t.Fatalf("same closure group missing recovered endpoint: %+v", interval)
		}
	}
	old := readGroupContextProbe(t, s, scope, roomID, &pinned.Event, &pinned.Review)
	for _, interval := range old.Intervals[1:] {
		if interval.Finished || interval.End != nil {
			t.Fatalf("pinned before closure leaked end: %+v", interval)
		}
	}
	eventOnly := readGroupContextProbe(t, s, scope, roomID, &pinned.Event, nil)
	for _, interval := range eventOnly.Intervals {
		if interval.End != nil {
			t.Fatalf("end visible before final event: %+v", interval)
		}
	}
}

func TestReviewBoundaryUnknownBounds(t *testing.T) {
	start := time.Unix(1000, 0)
	end := start.Add(10 * time.Minute)
	for _, tc := range []struct {
		name       string
		interval   reviewInterval
		incomplete bool
		count      int
	}{
		{"unknown start, known past end", reviewInterval{end: start.Add(-time.Second), unknown: true}, false, 0},
		{"unknown start, known end at S", reviewInterval{end: start, unknown: true}, false, 0},
		{"unknown start, known end within window", reviewInterval{end: start.Add(time.Second), unknown: true}, true, 0},
		{"unknown end, known past start", reviewInterval{start: start.Add(-time.Second), unknown: true}, true, 0},
		{"unknown end, known start at S", reviewInterval{start: start, unknown: true}, true, 1},
		{"unknown end, known start at E", reviewInterval{start: end, unknown: true}, false, 0},
		{"unknown end, known future start", reviewInterval{start: end.Add(time.Second), unknown: true}, false, 0},
		{"both bounds unknown", reviewInterval{unknown: true}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarizeIntervals([]reviewInterval{tc.interval}, start, end)
			if got.Incomplete != tc.incomplete || got.Count != tc.count || got.DurationMS != 0 || (got.Fraction == nil) != tc.incomplete || (got.RatePerTenMinutes == nil) != tc.incomplete {
				t.Fatalf("window summary: %+v", got)
			}
		})
	}
}
