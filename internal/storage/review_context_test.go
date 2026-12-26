package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestContextIntervalsPreserveUnknownBoundariesAndCut(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkContextCuts(t, driver)
		})
	}
}

func checkContextCuts(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	input := roomInput("context-" + newUUID(time.Now()))
	input.Policy.ContextTrackingEnabled = true
	if _, err := store.Create(ctx, input); err != nil {
		t.Fatal(err)
	}
	reviewer := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	guest := collaboration.Actor{Alias: input.Alias, Token: access.Hash("context-participant-" + input.Alias)}
	if _, err := store.Join(ctx, JoinInput{Alias: guest.Alias, DisplayName: "Sam", Token: guest.Token}); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.Bootstrap(ctx, guest.Alias, guest.Token)
	if err != nil {
		t.Fatal(err)
	}
	report := func(signal history.ContextSignal) {
		t.Helper()
		signal.ClientID = client
		if err := store.RecordContext(ctx, guest, signal); err != nil {
			t.Fatal(err)
		}
	}
	report(history.ContextSignal{Sequence: 1})
	report(history.ContextSignal{Sequence: 3, Hidden: true})
	pinned := getContextCut(t, store, reviewer, nil, nil)
	if len(pinned.Intervals) != 1 || pinned.Intervals[0].Start != nil || pinned.Intervals[0].Finished {
		t.Fatalf("missed transition was not represented: %+v", pinned.Intervals)
	}
	report(history.ContextSignal{Sequence: 2})
	report(history.ContextSignal{Sequence: 4, Hidden: false})
	old := getContextCut(t, store, reviewer, &pinned.Event, &pinned.Review)
	if old.Intervals[0].Finished || old.Intervals[0].End != nil {
		t.Fatalf("old cut contains later end: %+v", old.Intervals[0])
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	checkObservedGap(t, store, reviewer, client, now)
	exported, err := store.ReadExport(ctx, reviewer)
	if err != nil || exported.Review == nil || len(exported.Review.Intervals) != 2 ||
		!exported.Review.Intervals[0].Finished || exported.Review.Intervals[0].End == nil {
		t.Fatalf("context export mismatch: %+v, %v", exported.Review, err)
	}
	report(history.ContextSignal{Sequence: 5, Unfocused: true})
	beforeClose := getContextCut(t, store, reviewer, nil, nil)
	if _, _, err := store.CloseRoom(ctx, reviewer); err != nil {
		t.Fatal(err)
	}
	closed := getContextCut(t, store, reviewer, nil, nil)
	if len(closed.Intervals) != 3 || !closed.Intervals[2].Finished || closed.Intervals[2].End == nil {
		t.Fatalf("close omitted the tracking boundary: %+v", closed.Intervals)
	}
	checkClosedContextCut(t, store, reviewer, beforeClose, closed, client)
	if _, err := store.ReviewHistory(ctx, guest, history.Query{View: history.ReviewDataView}); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("guest history access: %v", err)
	}
}

func checkClosedContextCut(t *testing.T, store *Rooms, reviewer collaboration.Actor, beforeClose, closed history.ReviewData, client string) {
	t.Helper()
	if closed.Intervals[0].ClientID != client || closed.Intervals[2].ClientID != client {
		t.Fatal("context intervals lost client identity")
	}
	oldOpen := getContextCut(t, store, reviewer, &beforeClose.Event, &beforeClose.Review)
	if oldOpen.Intervals[2].Finished || oldOpen.Intervals[2].End != nil {
		t.Fatalf("pre-close cut changed: %+v", oldOpen.Intervals[2])
	}
	final, err := store.ReadExport(t.Context(), reviewer)
	if err != nil || final.Review == nil || final.Review.Intervals[2].End == nil ||
		!final.Review.Intervals[2].End.Equal(*closed.Intervals[2].End) {
		t.Fatalf("export lost tracking boundary: %+v, %v", final.Review, err)
	}

	if !final.Review.Intervals[2].End.Equal(final.Events[len(final.Events)-1].RecordedAt) {
		t.Fatal("tracking end does not match room closure")
	}
}

func checkObservedGap(t *testing.T, store *Rooms, actor collaboration.Actor, client string, now time.Time) {
	t.Helper()
	observe := func(connected bool, at time.Time) {
		t.Helper()
		if err := store.ObserveRoomConnection(t.Context(), actor.Alias, client, connected, at); err != nil {
			t.Fatal(err)
		}
	}
	observe(false, now)
	observe(true, now.Add(time.Second))
	if intervals := getContextCut(t, store, actor, nil, nil).Intervals; len(intervals) != 1 {
		t.Fatalf("fast fallback produced an interval: %+v", intervals)
	}
	observe(false, now.Add(3*time.Second))
	if err := store.ConfirmReviewDisconnects(t.Context(), now.Add(7*time.Second)); err != nil {
		t.Fatal(err)
	}
	open := getContextCut(t, store, actor, nil, nil)
	if len(open.Intervals) != 2 || open.Intervals[1].End != nil {
		t.Fatalf("missing open connection gap: %+v", open.Intervals)
	}
	observe(true, now.Add(8*time.Second))
	observe(false, now.Add(6*time.Second))
}

func getContextCut(t *testing.T, store *Rooms, actor collaboration.Actor, event, review *int64) history.ReviewData {
	t.Helper()
	raw, err := store.ReviewHistory(t.Context(), actor, history.Query{
		View: history.ReviewDataView, Through: event, ThroughReview: review,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw.(history.ReviewData)
}

func TestReviewContextConcurrentWrites(t *testing.T) {
	requireSQLiteTestGate(t)
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			input := roomInput("context-" + newUUID(time.Now()))
			input.Policy.ContextTrackingEnabled = true
			if _, err := store.Create(ctx, input); err != nil {
				t.Fatal(err)
			}
			reviewer := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			client, at := startConcurrentContextGap(t, store, input.Alias)

			writeWhileReading := func() {
				t.Helper()
				created := make(chan error, 1)
				go func() {
					_, err := store.Create(ctx, roomInput(input.Alias+"-writer"))
					created <- err
				}()
				if err := store.ConfirmReviewDisconnects(ctx, at.Add(3*time.Second)); err != nil {
					t.Error(err)
				}
				if err := <-created; err != nil {
					t.Error(err)
				}
			}
			if driver == "sqlite" {
				cancelSQLiteContextRead(t, db, writeWhileReading)
			} else {
				writeWhileReading()
			}
			if err := store.ObserveRoomConnection(ctx, input.Alias, client, true, at.Add(4*time.Second)); err != nil {
				t.Fatal(err)
			}
			intervals := getContextCut(t, store, reviewer, nil, nil).Intervals
			if len(intervals) != 1 || !intervals[0].Finished {
				t.Fatalf("expected one finished connection interval, got %+v", intervals)
			}
			for _, suffix := range []string{"a", "b", "c", "d", "e"} {
				if _, err := store.Create(ctx, roomInput(input.Alias+"-"+suffix)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func startConcurrentContextGap(t *testing.T, store *Rooms, alias string) (string, time.Time) {
	t.Helper()
	ctx := t.Context()
	token := access.Hash("context-concurrent-guest-" + alias)
	if _, err := store.Join(ctx, JoinInput{Alias: alias, DisplayName: "Sam", Token: token}); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.Bootstrap(ctx, alias, token)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.ObserveRoomConnection(ctx, alias, client, false, at); err != nil {
		t.Fatal(err)
	}
	return client, at
}

func cancelSQLiteContextRead(t *testing.T, db *sql.DB, writeWhileReading func()) {
	t.Helper()
	lease, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	cancelSQLiteAtGate(t, func(ctx context.Context, gate string) error {
		var id string
		if err := lease.QueryRowContext(ctx, `
SELECT id FROM review_intervals WHERE potampad_query_gate($1) = 0`, gate).Scan(&id); err != nil {
			return fmt.Errorf("scan cancelled interval read: %w", err)
		}
		return nil
	}, writeWhileReading, true)
	// Reuse the affected connection for the next writes and reads.
	db.SetMaxIdleConns(0)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
}

func TestLegacyClosureContextDoesNotExtendEarlierUnknownEnds(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, reviewer, client := legacyContextRoom(t, driver)
			checkLegacyContextCut(t, store, reviewer, client)
		})
	}
}

func legacyContextRoom(t *testing.T, driver string) (*Rooms, collaboration.Actor, string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	input := roomInput("legacy-context-" + newUUID(time.Now()))
	input.Policy.ContextTrackingEnabled = true
	if _, err := store.Create(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	reviewer := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	guest := collaboration.Actor{Alias: input.Alias, Token: access.Hash("legacy-guest-" + input.Alias)}
	if _, err := store.Join(t.Context(), JoinInput{Alias: input.Alias, DisplayName: "Sam", Token: guest.Token}); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.Bootstrap(t.Context(), guest.Alias, guest.Token)
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range []history.ContextSignal{
		{ClientID: client, Sequence: 1, Unfocused: true},
		{ClientID: client, Sequence: 3}, // Recovery after a lost signal: true end unknown.
		{ClientID: client, Sequence: 4, Unfocused: true},
	} {
		if err := store.RecordContext(t.Context(), guest, signal); err != nil {
			t.Fatal(err)
		}
	}
	return store, reviewer, client
}

func checkLegacyContextCut(t *testing.T, store *Rooms, reviewer collaboration.Actor, client string) {
	t.Helper()
	observed := time.Now().UTC().Truncate(time.Microsecond).Add(-3 * time.Second)
	if err := store.ObserveRoomConnection(t.Context(), reviewer.Alias, client, false, observed); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmReviewDisconnects(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	pinned := getContextCut(t, store, reviewer, nil, nil)
	closed, _, err := store.CloseRoom(t.Context(), reviewer)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the legacy closure representation, including an earlier unknown finish.
	if _, err := store.db.ExecContext(t.Context(), "UPDATE review_intervals SET ended_at=NULL WHERE room_id=$1", closed.RoomID); err != nil {
		t.Fatal(err)
	}
	intervals := getContextCut(t, store, reviewer, nil, nil).Intervals
	if len(intervals) != 3 {
		t.Fatalf("interval count: %d", len(intervals))
	}
	if !intervals[0].Finished || intervals[0].End != nil {
		t.Fatalf("earlier uncertain finish grew: %+v", intervals[0])
	}
	for _, interval := range intervals[1:] {
		if interval.End == nil || !interval.End.Equal(closed.ClosedAt) {
			t.Fatalf("legacy closure boundary missing: %+v", interval)
		}
	}
	old := getContextCut(t, store, reviewer, &pinned.Event, &pinned.Review)
	for _, interval := range old.Intervals[1:] {
		if interval.Finished || interval.End != nil {
			t.Fatalf("closure leaked into pinned cut: %+v", interval)
		}
	}
	checkLegacyReadBoundaries(t, store, reviewer, closed.RoomID, pinned.Event)
}

func checkLegacyReadBoundaries(t *testing.T, store *Rooms, reviewer collaboration.Actor, roomID string, event int64) {
	t.Helper()
	beforeEvent := getContextCut(t, store, reviewer, &event, nil)
	for _, interval := range beforeEvent.Intervals {
		if interval.End != nil {
			t.Fatalf("closure leaked before its room event: %+v", interval)
		}
	}
	var persisted int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM review_intervals WHERE room_id=$1 AND ended_at IS NOT NULL", roomID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatal("legacy read rewrote stored intervals")
	}
}

func TestUnknownContextEndsWithoutClosureWitness(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, reviewer, _ := legacyContextRoom(t, driver)
			closed, _, err := store.CloseRoom(t.Context(), reviewer)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE review_intervals SET ended_at=NULL WHERE room_id=$1", closed.RoomID); err != nil {
				t.Fatal(err)
			}
			intervals := getContextCut(t, store, reviewer, nil, nil).Intervals
			if len(intervals) != 2 {
				t.Fatalf("interval count: %d", len(intervals))
			}
			for _, interval := range intervals {
				if !interval.Finished || interval.End != nil {
					t.Fatalf("missing evidence was replaced with a guessed end: %+v", interval)
				}
			}
		})
	}
}
