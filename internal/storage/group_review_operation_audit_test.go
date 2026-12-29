package storage

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
)

func TestGroupReviewOperationAudit(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewOperationAudit(t, driver) })
	}
}

func checkGroupReviewOperationAudit(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	room := f.room(t, nil)
	ctx := t.Context()
	link, key, err := f.store.CreateGroupReviewLink(ctx, f.group.ID, GroupReviewLinkInput{Label: "two sessions"})
	if err != nil {
		t.Fatal(err)
	}
	first, token1, err := f.store.ExchangeGroupReviewLink(ctx, link.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	second, token2, err := f.store.ExchangeGroupReviewLink(ctx, link.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	scope1 := GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token1)}}
	scope2 := GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token2)}}
	begin := time.Now().UTC().Truncate(time.Microsecond)
	end := begin.Add(time.Hour)
	action := GroupAction{Action: "window", BeginAt: OptionalTime{Set: true, Value: &begin}, EndAt: OptionalTime{Set: true, Value: &end}}
	request := newUUID(time.Now())
	op, err := f.store.StartGroupReviewAction(ctx, scope1, request, action)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := f.store.StartGroupReviewAction(ctx, scope2, request, action); err != nil || replay.ID != op.ID {
		t.Fatalf("cross-session replay: %+v %v", replay, err)
	}
	if err := f.store.LogoutGroupReview(ctx, *scope1.Credential); err != nil {
		t.Fatal(err)
	}
	if got := f.drain(t, op.ID); got.Counters.Succeeded != 1 {
		t.Fatalf("grant after initiating session logout: %+v", got)
	}
	checkReviewAuditRows(t, f, link.ID, first.ID, room.ID, op.ID, action.Action)
	other, err := f.store.StartGroupReviewAction(ctx, scope2, newUUID(time.Now()), GroupAction{Action: operationAdmission, Enabled: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.drain(t, other.ID); got.Counters.Succeeded != 1 {
		t.Fatalf("second session action: %+v", got)
	}
	checkReviewAuditRows(t, f, link.ID, second.ID, room.ID, other.ID, operationAdmission)
}

func checkReviewAuditRows(t *testing.T, f operationFixture, linkID, sessionID, roomID, operationID, action string) {
	t.Helper()
	rows, err := f.store.db.QueryContext(t.Context(), `SELECT actor_kind,actor_id,room_id,action,after_state FROM management_audit WHERE group_id=$1 AND after_state->>'operation_id'=$2`, f.group.ID, operationID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	events := map[string]int{}
	for rows.Next() {
		var actorKind, actorID, event string
		var target *string
		var data []byte
		if err := rows.Scan(&actorKind, &actorID, &target, &event, &data); err != nil {
			t.Fatal(err)
		}
		var state map[string]string
		if err := json.Unmarshal(data, &state); err != nil {
			t.Fatal(err)
		}
		if actorKind != principalGroupReview || actorID != sessionID || state["session_id"] != sessionID || state["link_id"] != linkID || state["operation_id"] != operationID || state["action"] != action {
			t.Fatalf("incorrect operation attribution: %s %s %v", actorKind, actorID, state)
		}
		if event == "room.group_review_operation_applied" && (target == nil || *target != roomID) {
			t.Fatalf("incorrect audit room: %v", target)
		}
		events[event]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events["group_review_operation.accepted"] != 1 || events["room.group_review_operation_applied"] != 1 {
		t.Fatalf("missing or duplicate operation audit: %v", events)
	}
}
