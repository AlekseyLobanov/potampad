package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupReviewOperations(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkReviewOperations(t, driver) })
	}
}

func checkReviewOperations(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	first := f.room(t, new(int64(600000)))
	second := f.room(t, new(int64(600000)))
	limited := reviewTestScope(t, f.store, f.group.ID, GroupReviewLinkInput{Label: "limited"})
	closer := reviewTestScope(t, f.store, f.group.ID, GroupReviewLinkInput{Label: "closer", CanClose: true})
	ctx := t.Context()
	if _, err := f.store.StartGroupReviewAction(ctx, limited, newUUID(time.Now()), GroupAction{Action: "close"}); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("close authorization: %v", err)
	}
	if _, err := f.store.StartGroupReviewAction(ctx, limited, newUUID(time.Now()), GroupAction{Action: "admission", Enabled: new(false), RoomID: newUUID(time.Now())}); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("foreign room action: %v", err)
	}
	key := newUUID(time.Now())
	action := GroupAction{Action: "admission", Enabled: new(false), RoomID: first.ID}
	op, err := f.store.StartGroupReviewAction(ctx, limited, key, action)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := f.store.StartGroupReviewAction(ctx, limited, key, action); err != nil || replay.ID != op.ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if _, err := f.store.ReadGroupReviewOperation(ctx, closer, op.ID, 50, ""); !errors.Is(err, ErrOperationNotFound) {
		t.Fatalf("foreign link read: %v", err)
	}
	if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 || got.Counters.Total != 1 {
		t.Fatalf("single room outcome: %+v", got)
	}
	if _, err := f.store.Join(ctx, seatJoin(first, "locked")); !errors.Is(err, access.ErrAdmissionLocked) {
		t.Fatalf("admission lock: %v", err)
	}
	if _, err := f.store.Join(ctx, seatJoin(second, "student")); err != nil {
		t.Fatal(err)
	}
	checkReviewAbsoluteDeadline(t, f, limited, first, second)
	checkReviewRevokedGrant(t, f, closer)
}

func checkReviewAbsoluteDeadline(t *testing.T, f operationFixture, limited GroupReviewScope, first, second ManagedRoom) {
	t.Helper()
	ctx := t.Context()
	deadline := time.Now().UTC().Add(20 * time.Minute).Truncate(time.Microsecond)
	op, err := f.store.StartGroupReviewAction(ctx, limited, newUUID(time.Now()), GroupAction{Action: "deadline", DeadlineAt: &deadline})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.drain(t, op.ID); got.Counters.Succeeded != 2 {
		t.Fatalf("deadline operation: %+v", got)
	}
	for _, room := range []ManagedRoom{first, second} {
		detail, err := f.store.GetGroupReviewRoom(ctx, limited, room.ID)
		if err != nil || detail.Room.TimeLimitMS != nil || detail.Room.EndAt == nil || !detail.Room.EndAt.Equal(deadline) || detail.Room.Summary.DeadlineAt == nil || !detail.Room.Summary.DeadlineAt.Equal(deadline) {
			t.Fatalf("absolute deadline: %+v %v", detail.Room, err)
		}
	}
}

func checkReviewRevokedGrant(t *testing.T, f operationFixture, closer GroupReviewScope) {
	t.Helper()
	ctx := t.Context()
	op, err := f.store.StartGroupReviewAction(ctx, closer, newUUID(time.Now()), GroupAction{Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := f.worker.ApplyNext(ctx, op.ID); !applied || err != nil {
		t.Fatalf("first closure: %t %v", applied, err)
	}
	if err := f.store.RevokeGroupReviewLink(ctx, f.group.ID, closer.Credential.LinkID); err != nil {
		t.Fatal(err)
	}
	got := f.drain(t, op.ID)
	if got.State != "failed" || got.Counters.Succeeded != 1 || got.Counters.Stopped != 1 {
		t.Fatalf("revoked grant outcome: %+v", got)
	}
	if _, err := f.store.ReadGroupReviewOperation(ctx, closer, op.ID, 50, ""); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked status: %v", err)
	}
	if _, err := f.store.ReadGroupReviewOperation(ctx, GroupReviewScope{GroupID: f.group.ID}, op.ID, 50, ""); err != nil {
		t.Fatal(err)
	}
}

func TestGroupReviewExecutionOperation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) {
				policy := settings.DefaultExecutionPolicy()
				policy.EnabledByDefault = true
				in.Policy.CodeExecution = &policy
			})
			f := operationFixture{store: store, group: group, actor: Principal{Kind: PrincipalAdmin}, worker: NewOperations(store, func() bool { return true })}
			scope := reviewTestScope(t, store, group.ID, GroupReviewLinkInput{Label: "reviewer"})
			for _, enabled := range []bool{false, true} {
				op, err := store.StartGroupReviewAction(t.Context(), scope, newUUID(time.Now()), GroupAction{Action: "execution", Enabled: &enabled})
				if err != nil {
					t.Fatal(err)
				}
				if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 {
					t.Fatalf("execution action: %+v", got)
				}
				var state bool
				if err := store.db.QueryRowContext(t.Context(), `SELECT enabled FROM room_execution WHERE room_id=$1`, room.ID).Scan(&state); err != nil || state != enabled {
					t.Fatalf("execution state: %t %v", state, err)
				}
			}
		})
	}
}

func TestGroupReviewExecutionPolicy(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) {
				policy := settings.DefaultExecutionPolicy()
				policy.EnabledByDefault = true
				policy.ReviewerCanToggle = false
				in.Policy.CodeExecution = &policy
			})
			f := operationFixture{store: store, group: group, actor: Principal{Kind: PrincipalAdmin}, worker: NewOperations(store, func() bool { return true })}
			scope := reviewTestScope(t, store, group.ID, GroupReviewLinkInput{Label: "reviewer"})
			for _, current := range []GroupReviewScope{scope, {GroupID: group.ID}} {
				op, err := store.StartGroupReviewAction(t.Context(), current, newUUID(time.Now()), GroupAction{Action: "execution", Enabled: new(false)})
				if err != nil {
					t.Fatal(err)
				}
				got := f.drain(t, op.ID)
				if current.Credential != nil {
					if got.Counters.Skipped != 1 || got.Items[0].Code == nil || *got.Items[0].Code != "execution_unavailable" {
						t.Fatalf("reviewer bypassed execution policy: %+v", got)
					}
				} else if got.Counters.Succeeded != 1 {
					t.Fatalf("admin execution: %+v", got)
				}
				var enabled bool
				if err := store.db.QueryRowContext(t.Context(), "SELECT enabled FROM room_execution WHERE room_id=$1", room.ID).Scan(&enabled); err != nil || enabled != (current.Credential != nil) {
					t.Fatalf("execution state: %t %v", enabled, err)
				}
			}
		})
	}
}
