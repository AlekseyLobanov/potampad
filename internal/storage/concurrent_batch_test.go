package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestConcurrentBatchReplay(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Run("identical", func(t *testing.T) { checkConcurrentReplay(t, driver, false) })
			t.Run("conflicting", func(t *testing.T) { checkConcurrentReplay(t, driver, true) })
		})
	}
}

func checkConcurrentReplay(t *testing.T, driver string, conflict bool) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	svc := collaboration.NewService(store)
	ctx := t.Context()

	in := roomInput("retry-" + newUUID(time.Now()))
	if _, err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.BootstrapVersion(ctx, actor.Alias, actor.Token, collaboration.ClassroomProtocol)
	if err != nil {
		t.Fatal(err)
	}
	a := editRequest(client, `[[0,"a"]]`)
	b := editRequest(client, `[[0,"a"]]`)
	if conflict {
		b = editRequest(client, `[[0,"b"]]`)
	}
	a.ProtocolVersion, b.ProtocolVersion = collaboration.ClassroomProtocol, collaboration.ClassroomProtocol
	b.BatchID = a.BatchID
	type outcome struct {
		r    collaboration.Receipt
		err  error
		text string
	}
	ch := make(chan outcome, 2)
	start := make(chan struct{})
	for i, req := range []collaboration.BatchRequest{a, b} {
		go func() {
			<-start
			r, e := svc.PushBatch(ctx, actor, req)
			text := "a"
			if conflict && i == 1 {
				text = "b"
			}
			ch <- outcome{r, e, text}
		}()
	}
	close(start)
	first, second := <-ch, <-ch
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.r.LastRevision != 1 || first.r.EventSeq != 2 {
		t.Fatalf("first %v %v", first, second)
	}
	if conflict {
		if !errors.Is(second.err, collaboration.ErrIdempotencyConflict) {
			t.Fatalf("conflict %v", second)
		}
	} else if second.err != nil || first.r != second.r {
		t.Fatalf("retry %v %v", first, second)
	}
	checkSingleReplayEvent(t, svc, actor, client, first.text)
	retry := a
	if first.text == "b" {
		retry = b
	}
	receipt, err := svc.PushBatch(ctx, actor, retry)
	if err != nil || receipt != first.r {
		t.Fatal("retry after sync changed receipt", err)
	}
	checkSingleReplayEvent(t, svc, actor, client, first.text)
	var batches int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM edit_batches").Scan(&batches); err != nil || batches != 1 {
		t.Fatal("duplicate persisted batch", err)
	}
}

func checkSingleReplayEvent(t *testing.T, svc *collaboration.Service, actor collaboration.Actor, client, want string) {
	t.Helper()
	ctx := t.Context()
	head, err := svc.Document(ctx, actor)
	if err != nil || head.Text != want || head.Revision != 1 || head.EventSeq != 2 {
		t.Fatalf("head %v %v", head, err)
	}
	page, err := svc.Sync(ctx, actor, client, 1, 100)
	if err != nil || len(page.Events) != 1 || page.Events[0].EventSeq != 2 {
		t.Fatalf("unexpected sync page %v %v", page, err)
	}
}
