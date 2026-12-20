package storage

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestPurgeRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			ctx := t.Context()
			in := roomInput("purge-" + newUUID(time.Now()))
			in.Policy.TTL = time.Second
			expired, err := store.Create(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			keep := roomInput("keep-" + newUUID(time.Now()))
			keep.Policy.TTL = time.Second
			active, err := store.Create(ctx, keep)
			if err != nil {
				t.Fatal(err)
			}
			isActive := func(alias string) bool { return alias == active.Alias }
			expires := expired.CreatedAt.Add(time.Second)
			count, err := store.PurgeExpired(ctx, expires.Add(-time.Nanosecond), isActive)
			if err != nil || count != 0 {
				t.Fatalf("purge before expiry: count=%d error=%v", count, err)
			}
			count, err = store.PurgeExpired(ctx, expires, isActive)
			if err != nil || count != 1 {
				t.Fatalf("purge count=%d error=%v", count, err)
			}
			if _, err := store.Account(ctx, active.Alias, keep.SessionDigest); err != nil {
				t.Fatalf("active room lost: %v", err)
			}
			if _, err := store.Account(ctx, expired.Alias, in.SessionDigest); !errors.Is(err, access.ErrSessionRequired) {
				t.Fatalf("deleted session remained: %v", err)
			}
			if _, err := store.Create(ctx, in); !errors.Is(err, ErrAliasTaken) {
				t.Fatalf("deleted alias not reserved: %v", err)
			}
			checkDeleteDuringEdit(t, store, active, keep)
		})
	}
}

func checkDeleteDuringEdit(t *testing.T, store *Rooms, target Room, input CreateInput) {
	t.Helper()
	ctx := t.Context()
	_, client, err := store.Bootstrap(ctx, target.Alias, input.SessionDigest)
	if err != nil {
		t.Fatal(err)
	}
	other := roomInput("unrelated-" + newUUID(time.Now()))
	if _, err := store.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	const concurrentOperations = 3
	results := make(chan error, concurrentOperations)
	start := make(chan struct{})
	running.Go(func() {
		<-start
		_, err := collaboration.NewService(store).PushBatch(ctx, collaboration.Actor{Alias: target.Alias, Token: input.SessionDigest}, editRequest(client, `[[0,"draft"]]`))
		if errors.Is(err, ErrRoomNotFound) {
			err = nil
		}
		results <- err
	})
	running.Go(func() {
		<-start
		_, err := store.ReadExport(ctx, collaboration.Actor{Alias: target.Alias, Token: input.SessionDigest})
		if errors.Is(err, access.ErrSessionRequired) {
			err = nil
		}
		results <- err
	})
	running.Go(func() {
		<-start
		_, err := store.DeleteRoom(ctx, target.ID)
		results <- err
	})
	close(start)
	running.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if deleted, err := store.DeleteRoom(ctx, target.ID); err != nil || deleted != "" {
		t.Fatalf("repeated delete: %q %v", deleted, err)
	}
	if _, err := store.Account(ctx, other.Alias, other.SessionDigest); err != nil {
		t.Fatalf("unrelated room lost: %v", err)
	}
}
