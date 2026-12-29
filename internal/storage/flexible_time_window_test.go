package storage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestFlexibleTimeWindow(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkFlexibleTimeWindow(t, driver) })
	}
}

func checkFlexibleTimeWindow(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.store.now = func() time.Time { return now }
	future := now.Add(time.Hour)
	ctx := t.Context()
	beginOnly, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, BeginAt: &future, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Join(ctx, seatJoin(beginOnly, "too early")); !errors.As(err, new(WindowNotStartedError)) {
		t.Fatalf("begin-only admission: %v", err)
	}
	limit := int64((2 * time.Hour) / time.Millisecond)
	endOnly, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, EndAt: &future, TimeLimitMS: &limit, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Join(ctx, seatJoin(endOnly, "student")); err != nil {
		t.Fatal(err)
	}
	scope := reviewTestScope(t, f.store, f.group.ID, GroupReviewLinkInput{Label: "flexible"})
	detail := requireWindowDetail(t, f, scope, endOnly.ID)
	start := detail.Summary.FirstJoinAt
	if start == nil || detail.BeginAt != nil || detail.Summary.DeadlineAt == nil || !detail.Summary.DeadlineAt.Equal(future) {
		t.Fatalf("end-only active room: %+v", detail)
	}
	checkFlexibleWindowPatches(t, f, scope, detail, now)
	checkFlexibleWindowGroupAction(t, f, scope, endOnly.ID, now, *start)
}

func requireWindowDetail(t *testing.T, f operationFixture, scope GroupReviewScope, roomID string) ManagedRoom {
	t.Helper()
	detail, err := f.store.GetGroupReviewRoom(t.Context(), scope, roomID)
	if err != nil {
		t.Fatal(err)
	}
	return detail.Room
}

func checkFlexibleWindowPatches(t *testing.T, f operationFixture, scope GroupReviewScope, detail ManagedRoom, now time.Time) {
	t.Helper()
	ctx := t.Context()
	start := *detail.Summary.FirstJoinAt
	past := now.Add(-time.Hour)
	patch := GroupReviewPatch{ExpectedVersion: detail.Version, BeginAt: OptionalTime{Set: true, Value: &past}, EndAt: OptionalTime{Set: true}}
	if _, err := f.store.PatchGroupReviewRoom(ctx, scope, detail.ID, patch); err != nil {
		t.Fatal(err)
	}
	detail = requireWindowDetail(t, f, scope, detail.ID)
	if detail.EndAt != nil || detail.BeginAt == nil || !detail.BeginAt.Equal(past) || detail.Summary.DeadlineAt == nil || !detail.Summary.DeadlineAt.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("cleared end with unchanged personal limit: %+v", detail)
	}
	if _, err := f.store.PatchGroupReviewRoom(ctx, scope, detail.ID, GroupReviewPatch{ExpectedVersion: detail.Version, BeginAt: OptionalTime{Set: true}}); err != nil {
		t.Fatal(err)
	}
	detail = requireWindowDetail(t, f, scope, detail.ID)
	if detail.BeginAt != nil || detail.EndAt != nil || detail.Summary.FirstJoinAt == nil || !detail.Summary.FirstJoinAt.Equal(start) {
		t.Fatalf("clear independent start: %+v", detail)
	}
}

func checkFlexibleWindowGroupAction(t *testing.T, f operationFixture, scope GroupReviewScope, roomID string, now, start time.Time) {
	t.Helper()
	ctx := t.Context()
	end := now.Add(30 * time.Minute)
	action := GroupAction{Action: "window", EndAt: OptionalTime{Set: true, Value: &end}, RoomID: roomID}
	key := newUUID(time.Now())
	op, err := f.store.StartGroupReviewAction(ctx, scope, key, action)
	if err != nil {
		t.Fatal(err)
	}
	changed := action
	changed.BeginAt.Set = true
	if _, err := f.store.StartGroupReviewAction(ctx, scope, key, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("omitted and cleared boundaries must differ: %v", err)
	}
	if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 {
		t.Fatalf("partial window: %+v", got)
	}
	deadline := now.Add(45 * time.Minute)
	op, err = f.store.StartGroupReviewAction(ctx, scope, newUUID(time.Now()), GroupAction{Action: deadlineName, DeadlineAt: &deadline, RoomID: roomID})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 {
		t.Fatalf("hard deadline: %+v", got)
	}
	detail := requireWindowDetail(t, f, scope, roomID)
	if detail.BeginAt != nil || detail.EndAt == nil || !detail.EndAt.Equal(deadline) || detail.TimeLimitMS != nil || detail.Summary.FirstJoinAt == nil || !detail.Summary.FirstJoinAt.Equal(start) {
		t.Fatalf("hard deadline preserves actual start and empty begin: %+v", detail)
	}
}

func TestPartialWindowActionJSON(t *testing.T) {
	for _, input := range []string{`{"action":"window","begin_at":null}`, `{"action":"window","end_at":"2031-01-01T00:00:00Z"}`, `{"action":"window","begin_at":null,"end_at":null}`} {
		var action GroupAction
		if err := json.Unmarshal([]byte(input), &action); err != nil || !validGroupAction(action) {
			t.Fatalf("parse %s: %+v %v", input, action, err)
		}
		encoded, err := json.Marshal(action)
		if err != nil || string(encoded) != input {
			t.Fatalf("preserve omitted boundaries: %s %v", encoded, err)
		}
	}
	if validGroupAction(GroupAction{Action: "window"}) {
		t.Fatal("empty window accepted")
	}
	if !errors.Is(mergeTemporal(&examConfig{}, ManagedRoomPatch{BeginAt: OptionalTime{Set: true, Value: new(time.Now().Add(time.Hour))}, EndAt: OptionalTime{Set: true, Value: new(time.Now())}}, time.Now()), collaboration.ErrInvalidRequest) {
		t.Fatal("inverted window accepted")
	}
}

func TestFlexibleTimeWindowExistingAdmission(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkRescheduledAdmission(t, driver) })
	}
}

func checkRescheduledAdmission(t *testing.T, driver string) {
	t.Helper()
	store, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) { in.TimeLimitMS = new(int64(3600000)) })
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	store.now = func() time.Time { return now }
	in := seatJoin(room, "admitted")
	joined, err := store.Join(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	before, err := store.ExamState(ctx, actor)
	if err != nil || before.FirstJoinAt == nil || before.DeadlineAt == nil {
		t.Fatalf("initial exam: %+v %v", before, err)
	}
	future := now.Add(30 * time.Minute)
	scope := reviewTestScope(t, store, group.ID, GroupReviewLinkInput{Label: "reschedule"})
	if _, err := store.PatchGroupReviewRoom(ctx, scope, room.ID, GroupReviewPatch{ExpectedVersion: before.Version, BeginAt: OptionalTime{Set: true, Value: &future}}); err != nil {
		t.Fatal(err)
	}
	availability, err := store.Availability(ctx, room.Alias)
	if err != nil || availability.State != ManagedScheduled || availability.OpensAt == nil || !availability.OpensAt.Equal(future) {
		t.Fatalf("new admission availability: %+v %v", availability, err)
	}
	if _, err := store.Join(ctx, seatJoin(room, "new candidate")); !errors.As(err, new(WindowNotStartedError)) {
		t.Fatalf("new admission bypassed rescheduled begin: %v", err)
	}
	checkContinuedAdmission(t, store, room, in, joined, before)
	if err := store.RevokeGroupReviewAdmission(ctx, scope, room.ID, joined.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Account(ctx, room.Alias, in.Token); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked session still admitted: %v", err)
	}
	in.Previous = &in.Token
	if _, err := store.Join(ctx, in); !errors.As(err, new(WindowNotStartedError)) {
		t.Fatalf("revoked previous token bypassed new admission gate: %v", err)
	}
}

func checkContinuedAdmission(t *testing.T, store *Rooms, room ManagedRoom, in JoinInput, joined Joined, before ExamState) {
	t.Helper()
	ctx := t.Context()
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	after, err := store.ExamState(ctx, actor)
	if err != nil || after.State != ManagedRunning || after.FirstJoinAt == nil || !after.FirstJoinAt.Equal(*before.FirstJoinAt) || after.DeadlineAt == nil || !after.DeadlineAt.Equal(*before.DeadlineAt) {
		t.Fatalf("rescheduling changed active exam: %+v %v", after, err)
	}
	in.Previous = &in.Token
	resumed, err := store.Join(ctx, in)
	if err != nil || resumed.Issued || resumed.Session.ID != joined.Session.ID {
		t.Fatalf("admitted session could not resume: %+v %v", resumed, err)
	}
	_, client, err := store.BootstrapVersion(ctx, room.Alias, in.Token, collaboration.ClassroomProtocol)
	if err != nil {
		t.Fatal(err)
	}
	_, err = collaboration.NewService(store).PushBatch(ctx, actor, collaboration.BatchRequest{ProtocolVersion: collaboration.ClassroomProtocol, ClientID: client, BatchID: newUUID(time.Now()), BaseRevision: 0, Updates: []collaboration.Edit{{Changes: []byte(`[[0,"y"],2]`)}}})
	if err != nil {
		t.Fatalf("active participant could not edit: %v", err)
	}
	current, err := store.GetManagedRoom(ctx, room.ID)
	if err != nil || current.Status != ManagedRunning {
		t.Fatalf("managed room status: %+v %v", current, err)
	}
}
