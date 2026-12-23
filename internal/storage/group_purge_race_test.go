package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupPurgeOperationRace(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupOperationRace(t, driver) })
	}
}

func checkGroupOperationRace(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	for range 3 {
		_ = f.room(t, nil)
	}
	op := f.start(t, GroupAction{Action: "close"})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := newUUID(time.Now())
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 3)
	var work sync.WaitGroup
	work.Go(func() {
		<-start
		for {
			more, err := f.worker.ApplyNext(ctx, op.ID)
			if errors.Is(err, ErrOperationNotFound) {
				err = nil
				more = false
			}
			if err != nil || !more {
				results <- err
				return
			}
		}
	})
	for range 2 {
		work.Go(func() { <-start; _, err := f.store.PurgeGroups(ctx, time.Now(), nil); results <- err })
	}
	close(start)
	work.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.PurgeGroups(ctx, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var rooms int
	if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms").Scan(&rooms); err != nil || rooms != 0 {
		t.Fatalf("race members %d %v", rooms, err)
	}
	if err := f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatalf("race receipt %v", err)
	}
}

func TestGroupDeletionCreationRace(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			start := make(chan struct{})
			results := make(chan error, 2)
			var work sync.WaitGroup
			work.Go(func() {
				<-start
				_, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, Policy: settings.DefaultPolicy()})
				if errors.Is(err, ErrGroupNotFound) {
					err = nil
				}
				results <- err
			})
			work.Go(func() {
				<-start
				results <- f.store.DeleteManagedGroup(ctx, f.actor, f.group.ID, newUUID(time.Now()), DeleteGroupInput{ConfirmID: f.group.ID})
			})
			close(start)
			work.Wait()
			close(results)
			for err := range results {
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.store.PurgeGroups(ctx, time.Now(), nil); err != nil {
				t.Fatal(err)
			}
			var rooms int
			if err := f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM rooms").Scan(&rooms); err != nil || rooms != 0 {
				t.Fatalf("created member escaped deletion %d %v", rooms, err)
			}
		})
	}
}
