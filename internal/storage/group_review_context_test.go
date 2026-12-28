package storage

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupReviewContextFacts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewContextFacts(t, driver) })
	}
}

func checkGroupReviewContextFacts(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, func(input *ManagedRoomInput) { input.Policy.ContextTrackingEnabled = true })
	start := time.Now().UTC().Truncate(time.Microsecond)
	now := start
	s.now = func() time.Time { return now }
	if _, err := s.Join(ctx, seatJoin(room, "student")); err != nil {
		t.Fatal(err)
	}
	policy := settings.DefaultPolicy()
	policy.ContextTrackingEnabled = true
	quiet, err := s.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), ManagedRoomInput{GroupID: &group.ID, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join(ctx, seatJoin(quiet, "quiet")); err != nil {
		t.Fatal(err)
	}
	policy.ContextTrackingEnabled = false
	if _, err := s.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), ManagedRoomInput{GroupID: &group.ID, Policy: policy}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		kind       string
		start, end int
	}{
		{"page_hidden", 60, 120}, {"page_hidden", 90, 180}, {"window_unfocused", 50, 120}, {"room_connection_lost", -10, 20}, {"room_connection_lost", 300, 301},
	} {
		from, to := start.Add(time.Duration(x.start)*time.Second), start.Add(time.Duration(x.end)*time.Second)
		if _, err := s.db.ExecContext(ctx, `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student',$5,'browser',$6,$6,$7,1,2)`, room.ID, newUUID(now), newUUID(now), newUUID(now), x.kind, s.timestamp(from), s.timestamp(to)); err != nil {
			t.Fatal(err)
		}
	}
	now = start.Add(10 * time.Minute)
	scope := GroupReviewScope{GroupID: group.ID}
	a, err := s.ReviewGroupOverview(ctx, scope, "15m")
	if err != nil {
		t.Fatal(err)
	}
	checkContextRows(t, a, room.ID, quiet.ID)
	s.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	for range 2 {
		b, err := s.ReviewGroupOverview(ctx, scope, "15m")
		if err != nil {
			t.Fatal(err)
		}
		x, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		y, err := json.Marshal(b)
		if err != nil || string(x) != string(y) {
			t.Fatalf("cached group context differs: %v", err)
		}
	}
}

func checkContextRows(t *testing.T, view GroupReviewOverview, active, quiet string) {
	t.Helper()
	if view.Totals.ContextMeasured != 2 || len(view.Rows) != 3 {
		t.Fatalf("context denominator: %+v", view.Totals)
	}
	checkContextMedian(t, view.Totals.Context.Hidden)
	for _, row := range view.Rows {
		switch row.ID {
		case active:
			checkContextControlRow(t, row)
		case quiet:
			if row.Hidden.Fraction == nil || *row.Hidden.Fraction != 0 || row.Hidden.RatePerTenMinutes == nil || *row.Hidden.RatePerTenMinutes != 0 {
				t.Fatalf("measured zero: %+v", row.Hidden)
			}
		default:
			if row.ContextQuality != "disabled" || row.Hidden.Fraction != nil {
				t.Fatalf("disabled context: %+v", row.GroupReviewFacts)
			}
		}
	}
}

func checkContextMedian(t *testing.T, stats GroupReviewContextAggregate) {
	t.Helper()
	if stats.Measured != 2 || stats.Rooms != 1 || stats.Fraction == nil || *stats.Fraction != 0.5 || stats.MedianDurationMS == nil || *stats.MedianDurationMS != 60000 {
		t.Fatalf("group context statistics: %+v", stats)
	}
}

func checkContextControlRow(t *testing.T, row GroupReviewRow) {
	t.Helper()
	if row.Hidden.DurationMS != 120000 || row.Hidden.Count != 1 || row.Hidden.Fraction == nil || *row.Hidden.Fraction != 0.2 || row.Unfocused.DurationMS != 70000 || row.OutsideFocus.DurationMS != 130000 || row.Disconnected.DurationMS != 20000 || row.Disconnected.Count != 0 {
		t.Fatalf("control example: %+v", row.GroupReviewFacts)
	}
	if len(row.Edits) != 10 || !row.Edits[0].Disconnected || !row.Edits[0].Unfocused || row.Edits[0].Hidden || !row.Edits[1].Hidden || !row.Edits[2].Hidden || row.Edits[2].Unfocused || row.Edits[5].Disconnected {
		t.Fatalf("context buckets: %+v", row.Edits)
	}
}
