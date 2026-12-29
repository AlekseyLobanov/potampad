package storage

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestCloseRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			edits := collaboration.NewService(store)
			in := roomInput("close-" + newUUID(time.Now()))
			created, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			checkCloseRace(t, store, edits, actor, client)
			var snapshots, closings, pending int
			err = db.QueryRowContext(t.Context(), `
SELECT (SELECT COUNT(*) FROM snapshots WHERE room_id=$1 AND revision=(SELECT final_revision FROM rooms WHERE id=$1)),
       (SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed'),
       (SELECT COUNT(*) FROM history_groups WHERE room_id=$1 AND ended_at IS NULL)`, created.ID).Scan(&snapshots, &closings, &pending)
			if err != nil || snapshots != 1 || closings != 1 || pending != 0 {
				t.Fatalf("close persisted inconsistently: %d %d %d %v", snapshots, closings, pending, err)
			}
		})
	}
}

func checkCloseRace(t *testing.T, store *Rooms, edits *collaboration.Service, actor collaboration.Actor, client string) {
	t.Helper()
	ctx := t.Context()
	var calls sync.WaitGroup
	results := make(chan CloseResult, 2)
	errs := make(chan error, 5)
	editAccepted := make(chan bool, 1)
	for range 2 {
		calls.Go(func() {
			result, _, err := store.CloseRoom(ctx, actor)
			if err == nil {
				results <- result
			}
			errs <- err
		})
	}
	calls.Go(func() {
		_, err := edits.PushBatch(ctx, actor, editRequest(client, `[[0,"draft"]]`))
		editAccepted <- err == nil
		errs <- err
	})
	calls.Go(func() { _, err := edits.Rename(ctx, actor, "Taylor"); errs <- err })
	calls.Go(func() { _, err := edits.SetLanguage(ctx, actor, "go", 1); errs <- err })
	calls.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, access.ErrRoomClosed) && !errors.Is(err, collaboration.ErrStateConflict) {
			t.Fatal(err)
		}
	}
	if len(results) != 2 {
		t.Fatalf("close success count: %d", len(results))
	}
	first, second := <-results, <-results
	if first != second {
		t.Fatalf("duplicate close changed result: %+v %+v", first, second)
	}
	want := ""
	if <-editAccepted {
		want = "draft"
	}
	head, err := edits.Document(ctx, actor)
	if err != nil || head.Revision != first.FinalRevision || head.EventSeq != first.FinalEventSeq || head.Text != want {
		t.Fatalf("head outside final cut: %+v %v", head, err)
	}
	cut, err := store.ReadExport(ctx, actor)
	if err != nil || cut.Final.Text != want || cut.Final.Revision != first.FinalRevision {
		t.Fatal("closed export lost accepted edit", err)
	}
	checkPortableExport(t, cut)
}

func TestPersistedHistoryBoundaries(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			in := roomInput("group-" + newUUID(time.Now()))
			created, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			advanceHistory(t, store, actor, client)
			rows, err := db.QueryContext(t.Context(), "SELECT end_reason FROM history_groups WHERE room_id=$1 ORDER BY first_revision", created.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			var reasons []string
			for rows.Next() {
				var reason string
				if err := rows.Scan(&reason); err != nil {
					t.Fatal(err)
				}
				reasons = append(reasons, reason)
			}
			if err := rows.Err(); err != nil || !slices.Equal(reasons, []string{"cursor_move", "disconnect", "idle"}) {
				t.Fatalf("persisted end reasons %v %v", reasons, err)
			}
		})
	}
}

func advanceHistory(t *testing.T, store *Rooms, actor collaboration.Actor, client string) {
	t.Helper()
	ctx := t.Context()
	edits := collaboration.NewService(store)
	inputs := []string{`[[0,"a"]]`, `[1,[0,"b"]]`, `[2,[0,"c"]]`}
	for i, raw := range inputs {
		req := editRequest(client, raw)
		req.BaseRevision = int64(i)
		if _, err := edits.PushBatch(ctx, actor, req); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			if err := store.MarkHistoryBoundary(ctx, actor, HistoryBoundary{ClientID: client, ThroughRevision: 0, Reason: "cursor_move"}); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkHistoryBoundary(ctx, actor, HistoryBoundary{ClientID: client, ThroughRevision: 1, Reason: "cursor_move"}); err != nil {
				t.Fatal(err)
			}
		case 1:
			if err := store.DisconnectHistory(ctx, actor, client, 1); err != nil {
				t.Fatal(err)
			}
			if err := store.DisconnectHistory(ctx, actor, client, 2); err != nil {
				t.Fatal(err)
			}
		case 2:
			if err := store.ExpireHistory(ctx, time.Now().Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestIdleDisconnectDoesNotWaitForSQLiteWriter(t *testing.T) {
	store := NewRooms("sqlite", zap.NewNop(), openRoomContractDB(t, "sqlite"))
	ctx := t.Context()
	in := roomInput("idle-disconnect")
	if _, err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.Bootstrap(ctx, in.Alias, in.SessionDigest)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	running, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := store.DisconnectHistory(running, collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}, client, 0); err != nil {
		t.Fatalf("idle disconnect competed with a room writer: %v", err)
	}
}
