package storage

import (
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
	if len(activeOnly.Rows) != 1 || activeOnly.Rows[0].ID != active.ID || activeOnly.Rows[0].Hidden.DurationMS != 60000 || activeOnly.Rows[0].Hidden.Count != 1 {
		t.Fatalf("active-only window: %+v", activeOnly.Rows)
	}
	// The mixed cut should read exactly one additional room and its
	// interval, regardless of out-of-window history in the active room.
	t.Logf("historical active intervals=%d mixed rows=%d active-only rows=%d", historicalIntervals, mixedRows, activeRows)
	if mixedRows != activeRows+2 {
		t.Fatalf("mixed closed room expanded active-window reads: mixed=%d active-only=%d", mixedRows, activeRows)
	}
}

func insertReviewWindowInterval(t *testing.T, store *Rooms, roomID string, from, to time.Time) {
	t.Helper()
	if _, err := store.db.ExecContext(t.Context(), `INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at,started_at,ended_at,start_seq,end_seq) VALUES($1,$2,$3,$4,'student','page_hidden','browser',$5,$5,$6,1,2)`, roomID, newUUID(from), newUUID(from), newUUID(from), store.timestamp(from), store.timestamp(to)); err != nil {
		t.Fatal(err)
	}
}

func readMixedClosureOverview(t *testing.T, store *Rooms, scope GroupReviewScope) (GroupReviewOverview, uint64) {
	t.Helper()
	store.ConfigureAnalyticsCache(cacheFixtureConfig(false))
	before := store.AnalyticsCacheStats()
	overview, err := store.ReviewGroupPage(t.Context(), scope, GroupReviewPage{Window: "15m", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	after := store.AnalyticsCacheStats()
	if delta := after.OverviewQueries - before.OverviewQueries; delta != 10 {
		t.Fatalf("mixed closure query count=%d, want 10", delta)
	}
	return overview, after.OverviewRows - before.OverviewRows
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
		if row.Hidden.DurationMS != 60000 || row.Hidden.Count != 1 || row.Hidden.Incomplete {
			t.Fatalf("mixed closure window: %+v", row.Hidden)
		}
	}
}
