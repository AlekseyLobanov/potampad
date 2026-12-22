package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
	if _, _, err := store.CloseRoom(ctx, reviewer); err != nil {
		t.Fatal(err)
	}
	closed := getContextCut(t, store, reviewer, nil, nil)
	if len(closed.Intervals) != 3 || !closed.Intervals[2].Finished || closed.Intervals[2].End != nil {
		t.Fatalf("close guessed the context end: %+v", closed.Intervals)
	}
	if _, err := store.ReviewHistory(ctx, guest, history.Query{View: history.ReviewDataView}); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("guest history access: %v", err)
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	ready, release := make(chan error, 1), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lease.Raw(func(raw any) error {
			conn := raw.(sqliteQueryConnection)
			// Pause after SQLite opened its cursor but before handing it to database/sql.
			_, err := sqliteQueryRows(ctx, func(stepCtx context.Context) (driver.Rows, error) {
				rows, err := conn.sqliteConnection.QueryContext(stepCtx, "SELECT id FROM review_intervals", nil)
				ready <- err
				<-release
				if err != nil {
					return nil, fmt.Errorf("open context interval cursor: %w", err)
				}
				return rows, nil
			})
			return err
		})
	}()
	if err := <-ready; err != nil {
		close(release)
		t.Fatal(err)
	}
	writeWhileReading()
	cancel()
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled cursor handoff, got %v", err)
	}
	// Reuse the affected connection for the next writes and reads.
	db.SetMaxIdleConns(0)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
}
