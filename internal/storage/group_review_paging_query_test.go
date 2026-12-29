package storage

import (
	"reflect"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupReviewPagedQueryBound(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewPagedQueryBound(t, driver) })
	}
}

func checkGroupReviewPagedQueryBound(t *testing.T, driver string) {
	t.Helper()
	store, _, group := seatRoom(t, driver, nil)
	ctx := t.Context()
	scope := GroupReviewScope{GroupID: group.ID}
	clock := time.Now().UTC().Truncate(time.Microsecond)
	store.now = func() time.Time { return clock }
	for n := 2; n <= 50; n++ {
		if _, err := store.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(clock), ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
		if n != 10 && n != 50 {
			continue
		}
		cfg := cacheFixtureConfig(true)
		cfg.OverviewTTL = time.Minute
		store.ConfigureAnalyticsCache(cfg)
		request := GroupReviewPage{Limit: 50, Window: "15m"}
		cold := assertPagedOverviewQueries(t, store, scope, request, n, 10)
		request.Order = *cold.Order
		_ = assertPagedOverviewQueries(t, store, scope, request, n, 5)
		request.Order = ""
		_ = assertPagedOverviewQueries(t, store, scope, request, n, 7)
	}
}

func assertPagedOverviewQueries(t *testing.T, store *Rooms, scope GroupReviewScope, request GroupReviewPage, size int, queries uint64) GroupReviewOverview {
	t.Helper()
	before := store.AnalyticsCacheStats()
	overview, err := store.ReviewGroupPage(t.Context(), scope, request)
	if err != nil || len(overview.Rows) != size || overview.Order == nil {
		t.Fatalf("rows=%d order=%v err=%v", len(overview.Rows), overview.Order, err)
	}
	after := store.AnalyticsCacheStats()
	if delta := after.OverviewQueries - before.OverviewQueries; delta != queries {
		t.Fatalf("%d rooms: %d SQL queries, want %d", size, delta, queries)
	}
	t.Logf("rooms=%d SQL queries=%d rows=%d", size, queries, after.OverviewRows-before.OverviewRows)
	return overview
}

func TestGroupReviewMixedClosureWindowRead(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewMixedClosureWindowRead(t, driver) })
	}
}

func checkGroupReviewMixedClosureWindowRead(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	store, closed, group := seatRoom(t, driver, func(input *ManagedRoomInput) { input.Policy.ContextTrackingEnabled = true })
	start := time.Now().UTC().Truncate(time.Microsecond)
	now := start
	store.now = func() time.Time { return now }
	policy := settings.DefaultPolicy()
	policy.ContextTrackingEnabled = true
	active, err := store.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), ManagedRoomInput{GroupID: &group.ID, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range []ManagedRoom{active, closed} {
		if _, err := store.Join(ctx, seatJoin(room, "student-"+room.Alias)); err != nil {
			t.Fatal(err)
		}
	}
	const historicalIntervals = 120
	for i := range historicalIntervals {
		at := start.Add(time.Duration(i+1) * 30 * time.Second)
		insertReviewWindowInterval(t, store, active.ID, at, at.Add(15*time.Second))
	}
	insertReviewWindowInterval(t, store, closed.ID, start.Add(time.Minute), start.Add(2*time.Minute))
	now = start.Add(10 * time.Minute)
	scope := GroupReviewScope{GroupID: group.ID}
	if _, err := store.CloseGroupReviewRoom(ctx, scope, closed.ID); err != nil {
		t.Fatal(err)
	}
	now = start.Add(2 * time.Hour)
	insertReviewWindowInterval(t, store, active.ID, now.Add(-2*time.Minute), now.Add(-time.Minute))
	if _, err := store.db.ExecContext(ctx, "UPDATE review_intervals SET started_at=NULL WHERE room_id=$1 AND ended_at=$2", active.ID, store.timestamp(start.Add(45*time.Second))); err != nil {
		t.Fatal(err)
	}
	mixed, mixedRows := readMixedClosureOverview(t, store, scope)
	assertMixedClosureMetrics(t, mixed, active.ID, closed.ID)
	other, err := store.CreateRoomGroup(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), GroupInput{Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_extensions SET group_id=$2 WHERE room_id=$1`, closed.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	activeOnly, activeRows := readMixedClosureOverview(t, store, scope)
	if len(activeOnly.Rows) != 1 || activeOnly.Rows[0].ID != active.ID || activeOnly.Rows[0].Hidden.DurationMS != 60000 || activeOnly.Rows[0].Hidden.Count != 1 || activeOnly.Rows[0].ContextQuality != groupReviewContextComplete || activeOnly.Totals.ContextMeasured != 1 {
		t.Fatalf("active-only window: %+v", activeOnly.Rows)
	}
	// The mixed cut should read exactly one additional room and its
	// interval, regardless of out-of-window history in the active room.
	t.Logf("historical active intervals=%d mixed rows=%d active-only rows=%d", historicalIntervals, mixedRows, activeRows)
	if mixedRows != activeRows+2 {
		t.Fatalf("mixed closed room expanded active-window reads: mixed=%d active-only=%d", mixedRows, activeRows)
	}
	checkMixedClosureUnknownBounds(t, store, scope, other.ID, active.ID, closed.ID, now)
}

func insertReviewWindowInterval(t *testing.T, store *Rooms, roomID string, from, to time.Time) {
	t.Helper()
	if _, err := store.db.ExecContext(t.Context(), `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student','page_hidden','browser',$5,$5,$6,1,2)`, roomID, newUUID(from), newUUID(from), newUUID(from), store.timestamp(from), store.timestamp(to)); err != nil {
		t.Fatal(err)
	}
}

func readMixedClosureOverview(t *testing.T, store *Rooms, scope GroupReviewScope) (GroupReviewOverview, uint64) {
	t.Helper()
	var cold GroupReviewOverview
	var coldRows uint64
	for _, enabled := range []bool{false, true} {
		cfg := cacheFixtureConfig(enabled)
		// This fixture advances the repository clock two hours while the
		// cache accounts for idle time using the process clock.
		cfg.IdleTTL = 3 * time.Hour
		cfg.OverviewTTL = time.Minute
		store.ConfigureAnalyticsCache(cfg)
		request := GroupReviewPage{Window: "15m", Limit: 50}
		for attempt := range 2 {
			before := store.AnalyticsCacheStats()
			overview, err := store.ReviewGroupPage(t.Context(), scope, request)
			if err != nil || overview.Order == nil {
				t.Fatalf("cache enabled=%t: %v", enabled, err)
			}
			after := store.AnalyticsCacheStats()
			wantQueries := uint64(10)
			if attempt == 1 {
				wantQueries = 8
				if enabled {
					wantQueries = 5
				}
			}
			if delta := after.OverviewQueries - before.OverviewQueries; delta != wantQueries {
				t.Fatalf("cache enabled=%t query count=%d, want %d", enabled, delta, wantQueries)
			}
			if attempt == 0 {
				cold, coldRows = overview, after.OverviewRows-before.OverviewRows
				request.Order = *overview.Order
			}
			assertOverviewDetailContexts(t, store, scope, overview)
		}
		if enabled && store.AnalyticsCacheStats().Hits != 1 {
			t.Fatalf("expected warmed overview cache: %+v", store.AnalyticsCacheStats())
		}
	}
	return cold, coldRows
}

func assertOverviewDetailContexts(t *testing.T, store *Rooms, scope GroupReviewScope, overview GroupReviewOverview) {
	t.Helper()
	measured := 0
	for _, row := range overview.Rows {
		detail, err := store.GetGroupReviewRoomWindow(t.Context(), scope, row.ID, "15m")
		if err != nil || detail.Metrics == nil {
			t.Fatalf("room detail: %v", err)
		}
		metric := detail.Metrics
		if row.ContextQuality != metric.ContextQuality || !reflect.DeepEqual(row.Hidden, metric.Hidden) || !reflect.DeepEqual(row.Unfocused, metric.Unfocused) || !reflect.DeepEqual(row.OutsideFocus, metric.OutsideFocus) || !reflect.DeepEqual(row.Disconnected, metric.Disconnected) {
			t.Fatalf("group quality=%s hidden=%+v, detail quality=%s hidden=%+v", row.ContextQuality, row.Hidden, metric.ContextQuality, metric.Hidden)
		}
		if metric.ContextQuality == groupReviewContextComplete && metric.Hidden.Fraction != nil {
			measured++
		}
	}
	if overview.Totals.ContextMeasured != measured || overview.Totals.Context.Hidden.Measured != measured {
		t.Fatalf("group denominator=%+v, detail measured=%d", overview.Totals, measured)
	}
}

func assertMixedClosureMetrics(t *testing.T, overview GroupReviewOverview, activeID, closedID string) {
	t.Helper()
	if len(overview.Rows) != 2 || overview.Totals.ContextMeasured != 2 {
		t.Fatalf("mixed closure overview: %+v", overview.Totals)
	}
	for _, row := range overview.Rows {
		if row.ID != activeID && row.ID != closedID {
			t.Fatalf("unexpected room ID: %s", row.ID)
		}
		if row.Hidden.DurationMS != 60000 || row.Hidden.Count != 1 || row.Hidden.Incomplete || row.ContextQuality != groupReviewContextComplete {
			t.Fatalf("mixed closure window: %+v", row.Hidden)
		}
	}
}

// Exercise the Go overlap rule even when SQL must keep the row: an end at S
// may touch a known episode and a NULL end may be legacy or still open.
func checkMixedClosureUnknownBounds(t *testing.T, store *Rooms, scope GroupReviewScope, otherID, activeID, closedID string, now time.Time) {
	t.Helper()
	start := now.Add(-15 * time.Minute)
	insertUnknownReviewWindowInterval(t, store, activeID, nil, &start)
	insertUnknownReviewWindowInterval(t, store, activeID, &now, nil)
	insertReviewWindowInterval(t, store, activeID, start.Add(-time.Minute), start)
	insertReviewWindowInterval(t, store, activeID, start, start.Add(time.Minute))
	activeOnly, _ := readMixedClosureOverview(t, store, scope)
	assertReviewBoundsRoom(t, activeOnly, activeID, false, 1)
	move := func(groupID string) {
		t.Helper()
		if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET group_id=$2 WHERE room_id=$1", closedID, groupID); err != nil {
			t.Fatal(err)
		}
	}
	move(scope.GroupID)
	mixed, _ := readMixedClosureOverview(t, store, scope)
	assertReviewBoundsRoom(t, mixed, activeID, false, 2)
	inside := start.Add(5 * time.Minute)
	insertUnknownReviewWindowInterval(t, store, activeID, nil, &inside)
	insertUnknownReviewWindowInterval(t, store, activeID, &inside, nil)
	mixed, _ = readMixedClosureOverview(t, store, scope)
	assertReviewBoundsRoom(t, mixed, activeID, true, 1)
	move(otherID)
	activeOnly, _ = readMixedClosureOverview(t, store, scope)
	assertReviewBoundsRoom(t, activeOnly, activeID, true, 0)
}

func insertUnknownReviewWindowInterval(t *testing.T, store *Rooms, roomID string, from, to *time.Time) {
	t.Helper()
	now := store.now()
	if _, err := store.db.ExecContext(t.Context(), `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student','page_hidden','browser',$5,$6,$7,1,2)`, roomID, newUUID(now), newUUID(now), newUUID(now), store.timestamp(now), store.optionalTimestamp(from), store.optionalTimestamp(to)); err != nil {
		t.Fatal(err)
	}
}

func assertReviewBoundsRoom(t *testing.T, overview GroupReviewOverview, id string, incomplete bool, measured int) {
	t.Helper()
	if overview.Totals.ContextMeasured != measured {
		t.Fatalf("denominator=%d want %d", overview.Totals.ContextMeasured, measured)
	}
	for _, row := range overview.Rows {
		if row.ID != id {
			continue
		}
		wantQuality := groupReviewContextComplete
		wantCount := 1
		if incomplete {
			wantQuality = "incomplete"
			wantCount = 2
		}
		if row.ContextQuality != wantQuality || row.Hidden.Incomplete != incomplete || row.Hidden.DurationMS != 120000 || row.Hidden.Count != wantCount {
			t.Fatalf("quality=%s hidden=%+v", row.ContextQuality, row.Hidden)
		}
		return
	}
	t.Fatal("active room missing")
}
