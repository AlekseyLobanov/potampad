package storage

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestHistoryActivityRange(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Run("seed and arrival", func(t *testing.T) {
				checkHistoryArrival(t, driver, false)
			})
			t.Run("reviewer preparation", func(t *testing.T) {
				checkHistoryArrival(t, driver, true)
			})
			t.Run("clock skew before closure", func(t *testing.T) {
				checkHistoryClockSkew(t, driver)
			})
			t.Run("run only", func(t *testing.T) {
				checkHistoryRunOnly(t, driver)
			})
		})
	}
}

func checkHistoryClockSkew(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	in := roomInput("skew-" + newUUID(time.Now()))
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(t.Context(), room.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(client, `[[0,"x"]]`)); err != nil {
		t.Fatal(err)
	}
	closed, _, err := store.CloseRoom(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_events SET recorded_at=$2 WHERE room_id=$1 AND seq=2", room.ID, store.timestamp(closed.ClosedAt.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReviewHistory(t.Context(), actor, history.Query{View: history.AnalyticsView, MaxPoints: 80})
	if err != nil {
		t.Fatal(err)
	}
	view := got.(analyticsResponse)
	checkActivityRange(t, view, closed.ClosedAt, closed.ClosedAt)
	if len(view.Size) != 1 || view.Size[0].Revision != 0 {
		t.Fatalf("future edit leaked into chart: %+v", view.Size)
	}
}

func checkHistoryRunOnly(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor, client := executionFixture(t, store)
	start, err := store.StartRun(t.Context(), actor, StartRunRequest{
		Command: executionCommandFor(client), Language: "python", EventSeq: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var at timestampValue
	if err := store.db.QueryRowContext(t.Context(), "SELECT started_at FROM execution_runs WHERE id=$1", start.RunID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReviewHistory(t.Context(), actor, history.Query{View: history.AnalyticsView, MaxPoints: 80})
	if err != nil {
		t.Fatal(err)
	}
	checkActivityRange(t, got.(analyticsResponse), at.Time, at.Time)
	if _, err := store.FinishRun(t.Context(), actor, start.RunID, FinishRunRequest{
		Command: executionCommandFor(client), FinishToken: start.FinishToken, Status: RunCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	var end timestampValue
	if err := store.db.QueryRowContext(t.Context(), "SELECT e.recorded_at FROM execution_runs r JOIN room_events e ON e.room_id=r.room_id AND e.seq=r.finish_seq WHERE r.id=$1", start.RunID).Scan(&end); err != nil {
		t.Fatal(err)
	}
	got, err = store.ReviewHistory(t.Context(), actor, history.Query{View: history.AnalyticsView, MaxPoints: 80})
	if err != nil {
		t.Fatal(err)
	}
	checkActivityRange(t, got.(analyticsResponse), at.Time, end.Time)
	got, err = store.ReviewHistory(t.Context(), actor, history.Query{View: history.AnalyticsView, MaxPoints: 80, Through: new(int64(2))})
	if err != nil {
		t.Fatal(err)
	}
	checkActivityRange(t, got.(analyticsResponse), at.Time, at.Time)
}

func checkHistoryArrival(t *testing.T, driver string, prepare bool) {
	t.Helper()
	ctx := t.Context()
	store, room, group := seatRoom(t, driver, nil)
	store.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	old := room.CreatedAt.Add(-15 * time.Hour)
	if _, err := store.db.ExecContext(ctx, "UPDATE rooms SET created_at=$2 WHERE id=$1", room.ID, store.timestamp(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE room_events SET recorded_at=$2 WHERE room_id=$1 AND seq=1", room.ID, store.timestamp(old)); err != nil {
		t.Fatal(err)
	}
	admin := Principal{Kind: PrincipalAdmin}
	secret, _, err := store.ManagementReviewerLink(ctx, room.ID, admin, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reviewer := seatJoin(room, "reviewer")
	grant := access.Hash(secret)
	reviewer.Reviewer = &grant
	if _, err := store.Join(ctx, reviewer); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: reviewer.Token}
	scope := GroupReviewScope{GroupID: group.ID}
	read := func(through *int64) analyticsResponse {
		t.Helper()
		query := history.Query{View: history.AnalyticsView, MaxPoints: 80, Through: through}
		raw, err := store.ReviewHistory(ctx, actor, query)
		if err != nil {
			t.Fatal(err)
		}
		other, err := store.GroupReviewHistory(ctx, scope, room.ID, query)
		if err != nil {
			t.Fatal(err)
		}
		result := raw.(analyticsResponse)
		groupResult := other.(analyticsResponse)
		assertActivityResponseEqual(t, result, groupResult)
		return result
	}
	checkActivityRange(t, read(nil), time.Time{}, time.Time{})
	_, client, err := store.BootstrapVersion(ctx, actor.Alias, actor.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(base int64, changes string) time.Time {
		t.Helper()
		req := editRequest(client, changes)
		req.ProtocolVersion, req.BaseRevision = 3, base
		if _, err := collaboration.NewService(store).PushBatch(ctx, actor, req); err != nil {
			t.Fatal(err)
		}
		var stamp timestampValue
		if err := store.db.QueryRowContext(ctx, "SELECT recorded_at FROM room_events WHERE room_id=$1 AND seq=$2", room.ID, base+2).Scan(&stamp); err != nil {
			t.Fatal(err)
		}
		return stamp.Time
	}
	var start time.Time
	var base int64
	if prepare {
		start = edit(0, `[2,[0,"a"]]`)
		checkActivityRange(t, read(nil), start, start)
		base = 1
	}
	arrival := room.CreatedAt.Add(-10 * time.Minute)
	if prepare {
		arrival = start.Add(time.Microsecond)
	}
	store.now = func() time.Time { return arrival }
	if _, err := store.Join(ctx, seatJoin(room, "candidate")); err != nil {
		t.Fatal(err)
	}
	store.now = time.Now
	if !prepare {
		start = arrival
	}
	view := read(nil)
	checkActivityRange(t, view, start, arrival)
	if len(view.Size) == 0 || view.Size[0].CharCount != 2 || view.Size[0].Revision != 0 {
		t.Fatalf("lost initial code size: %+v", view.Size)
	}
	changes := `[2,[0,"b"]]`
	if prepare {
		changes = `[3,[0,"b"]]`
	}
	last := edit(base, changes)
	checkActivityRange(t, read(nil), start, last)
	if prepare {
		checkActivityRange(t, read(new(int64(2))), start, start)
	}
	checkActivityRange(t, read(new(int64(1))), time.Time{}, time.Time{})
}

func assertActivityResponseEqual(t *testing.T, regular, group analyticsResponse) {
	t.Helper()
	left, err := json.Marshal(regular)
	if err != nil {
		t.Fatal(err)
	}
	right, err := json.Marshal(group)
	if err != nil {
		t.Fatal(err)
	}
	if string(left) != string(right) {
		t.Fatalf("group range differs: %s / %s", left, right)
	}
}

func checkActivityRange(t *testing.T, view analyticsResponse, first, last time.Time) {
	t.Helper()
	if first.IsZero() {
		if view.RangeStart != nil || view.RangeEnd != nil || len(view.Size) != 0 || len(view.Edits) != 0 {
			t.Fatalf("unexpected activity: %+v", view)
		}
		return
	}
	if view.RangeStart == nil || view.RangeEnd == nil || !view.RangeStart.Equal(first) || !view.RangeEnd.Equal(last) {
		t.Fatalf("range %v .. %v, want %v .. %v", view.RangeStart, view.RangeEnd, first, last)
	}
}
