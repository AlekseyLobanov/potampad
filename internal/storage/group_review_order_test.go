package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"
)

func TestGroupReviewStableOrder(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewStableOrder(t, driver) })
	}
}

func checkGroupReviewStableOrder(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	db := openRoomContractDB(t, driver)
	first := NewRooms(driver, zap.NewNop(), db)
	second := NewRooms(driver, zap.NewNop(), secondReviewOrderPool(t, driver, db))
	now := time.Now().UTC().Truncate(time.Microsecond)
	first.now = func() time.Time { return now }
	second.now = first.now
	actor := Principal{Kind: PrincipalAdmin}
	group, err := first.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Order"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := first.CreateRoomGroup(ctx, actor, newUUID(now), GroupInput{Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	scope := GroupReviewScope{GroupID: group.ID}
	create := func(i int) ManagedRoom {
		t.Helper()
		r, err := first.CreateManagedRoom(ctx, actor, newUUID(now), ManagedRoomInput{GroupID: &group.ID, Title: fmt.Sprintf("Room %03d", i), Policy: settings.DefaultPolicy()})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	page := func(store *Rooms, scope GroupReviewScope, p GroupReviewPage) GroupReviewOverview {
		t.Helper()
		result, err := store.ReviewGroupPage(ctx, scope, p)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	request := GroupReviewPage{Sort: sortTitle, Limit: 50}
	var rooms []ManagedRoom
	for _, size := range []int{0, 1, 50, 51, 101} {
		for len(rooms) < size {
			rooms = append(rooms, create(len(rooms)))
		}
		result := page(first, scope, request)
		checkReviewOrderSize(t, result, size)
	}
	start := page(first, scope, request)
	if start.NextCursor == nil {
		t.Fatal("first page has no continuation")
	}
	request.Order = *start.Order
	request.Cursor = *start.NextCursor
	// Reorder one boundary row and one future row, move the boundary out of
	// the group, and add a new matching room that sorts first.
	now = now.Add(time.Second)
	for _, change := range []struct{ id, title string }{{rooms[49].ID, "ZZZ"}, {rooms[75].ID, "AAA"}} {
		if _, err := db.ExecContext(ctx, `UPDATE room_extensions SET title=$2 WHERE room_id=$1`, change.id, change.title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE room_extensions SET group_id=$2 WHERE room_id=$1`, rooms[49].ID, other.ID); err != nil {
		t.Fatal(err)
	}
	added := create(-1)
	next := page(second, scope, request)
	checkReviewOrderContinuation(t, first, scope, request, next, rooms, added)
	request.Cursor = ""
	refreshed := page(second, scope, request)
	if slices.ContainsFunc(refreshed.Rows, func(r GroupReviewRow) bool { return r.ID == rooms[49].ID }) || len(refreshed.Rows) != 49 || refreshed.NextCursor == nil || *refreshed.NextCursor != *start.NextCursor {
		t.Fatal("departed boundary room retained")
	}
	changed := request
	changed.Search = "AAA"
	if _, err := second.ReviewGroupPage(ctx, scope, changed); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("mismatched order: %v", err)
	}
	changed.Order = ""
	result := page(first, scope, changed)
	if len(result.Rows) != 1 || result.Rows[0].ID != rooms[75].ID || result.Actions.OpenRooms != 101 {
		t.Fatal("selection altered whole-group summary")
	}
	checkReviewOrderRoomMetadata(t, second, scope, rooms[100].ID)
	checkReviewOrderOperationLabels(t, first, second, scope, other.ID)
	checkReviewOrderAuthorization(t, first, second, group, other, request)
	_ = page(first, GroupReviewScope{GroupID: other.ID}, GroupReviewPage{Limit: 50})
	now = now.Add(reviewOrderTTL + time.Second)
	request.Order = *start.Order
	if _, err := second.ReviewGroupPage(ctx, scope, request); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("expired order: %v", err)
	}
	checkReviewOrderPruning(t, second, now)
}

func checkReviewOrderAuthorization(t *testing.T, first, second *Rooms, group, other RoomGroup, request GroupReviewPage) {
	t.Helper()
	ctx := t.Context()
	if _, err := second.ReviewGroupPage(ctx, GroupReviewScope{GroupID: other.ID}, request); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("foreign order: %v", err)
	}
	link, key, err := first.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: "Reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	reviewerScope := func() GroupReviewScope {
		t.Helper()
		_, token, err := first.ExchangeGroupReviewLink(ctx, link.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		return GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}}
	}
	reviewer := reviewerScope()
	another := reviewerScope()
	if _, err := second.ReviewGroupPage(ctx, reviewer, request); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("admin order reused by reviewer: %v", err)
	}
	request.Order = ""
	reviewerOrder, err := first.ReviewGroupPage(ctx, reviewer, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Order = *reviewerOrder.Order
	if _, err := second.ReviewGroupPage(ctx, another, request); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("foreign session order: %v", err)
	}
	if err := first.RevokeGroupReviewLink(ctx, group.ID, link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ReviewGroupPage(ctx, reviewer, request); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked order: %v", err)
	}
}

func checkReviewOrderRoomMetadata(t *testing.T, second *Rooms, scope GroupReviewScope, roomID string) {
	t.Helper()
	ctx := t.Context()
	if detail, err := second.GetGroupReviewRoomWindow(ctx, scope, roomID, "60m"); err != nil || detail.Metrics == nil || detail.Metrics.ID != roomID {
		t.Fatalf("independent details: %+v %v", detail, err)
	}
	if links, err := second.GetGroupReviewRoomLinks(ctx, scope.GroupID); err != nil || len(links.Rooms) != 101 {
		t.Fatalf("full room links: %d %v", len(links.Rooms), err)
	}
}

func checkReviewOrderSize(t *testing.T, result GroupReviewOverview, size int) {
	t.Helper()
	if result.Order == nil || result.Matched != size || result.Totals.Rooms != size || result.Actions.OpenRooms != size || len(result.Rows) != min(size, 50) || (result.NextCursor != nil) != (size > 50) {
		t.Fatalf("size %d: matched=%d rows=%d next=%v actions=%+v", size, result.Matched, len(result.Rows), result.NextCursor, result.Actions)
	}
}

func checkReviewOrderContinuation(t *testing.T, first *Rooms, scope GroupReviewScope, request GroupReviewPage, next GroupReviewOverview, rooms []ManagedRoom, added ManagedRoom) {
	t.Helper()
	if len(next.Rows) != 50 || next.Rows[0].ID != rooms[50].ID || next.Rows[25].ID != rooms[75].ID || next.Matched != 101 || next.NewMatches != 1 || next.PageStart != 49 || next.NextCursor == nil {
		t.Fatalf("second page: %d %d %d", len(next.Rows), next.Matched, next.NewMatches)
	}
	request.Cursor = *next.NextCursor
	last, err := first.ReviewGroupPage(t.Context(), scope, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Rows) != 2 || last.Rows[0].ID != rooms[100].ID || last.Rows[1].ID != added.ID || last.NextCursor != nil || last.PageStart != 99 {
		t.Fatalf("last page: %+v", last.Rows)
	}
}

func TestGroupReviewEmptyOrdinalPage(t *testing.T) {
	// A previously issued page remains valid even when every room in it has
	// left the filter. Its neighbors never fill the gaps or overlap.
	order := reviewOrder{ids: []string{"first", "second", "third", "fourth", "fifth"}, initialCount: 4}
	matches := []GroupReviewRow{{ID: "third"}, {ID: "fourth"}, {ID: "fifth"}}
	var overview GroupReviewOverview
	rows := order.page(matches, 0, 2, &overview, "order")
	if len(rows) != 0 || overview.PageStart != 0 || overview.NextCursor == nil || *overview.NextCursor != reviewOrderCursor("order", 2) {
		t.Fatalf("empty page: %+v %+v", rows, overview)
	}
	overview = GroupReviewOverview{}
	rows = order.page(matches, 2, 2, &overview, "order")
	if len(rows) != 2 || rows[0].ID != "third" || overview.PageStart != 0 || overview.NextCursor == nil || *overview.NextCursor != reviewOrderCursor("order", 4) {
		t.Fatalf("middle page: %+v %+v", rows, overview)
	}
	overview = GroupReviewOverview{}
	rows = order.page(matches, 4, 2, &overview, "order")
	if len(rows) != 1 || rows[0].ID != "fifth" || overview.PageStart != 2 || overview.NextCursor != nil || overview.NewMatches != 1 {
		t.Fatalf("last page: %+v %+v", rows, overview)
	}
}

func TestGroupReviewOrderReentry(t *testing.T) {
	order := reviewOrder{ids: []string{"first", "second", "third"}, initialCount: 3}
	if !order.reconcile([]GroupReviewRow{{ID: "second"}, {ID: "third"}, {ID: "new"}}) {
		t.Fatal("new room must append")
	}
	if order.reconcile([]GroupReviewRow{{ID: "new"}, {ID: "first"}, {ID: "third"}}) {
		t.Fatal("known rooms must retain their original slots")
	}
	if !slices.Equal(order.ids, []string{"first", "second", "third", "new"}) {
		t.Fatalf("known order: %v", order.ids)
	}
	var overview GroupReviewOverview
	rows := order.page([]GroupReviewRow{{ID: "first"}, {ID: "third"}, {ID: "new"}}, 0, 2, &overview, "order")
	if len(rows) != 1 || rows[0].ID != "first" || overview.NewMatches != 1 || overview.PageStart != 0 {
		t.Fatalf("rejoined room: %+v %+v", rows, overview)
	}
}

func checkReviewOrderOperationLabels(t *testing.T, first, second *Rooms, scope GroupReviewScope, otherID string) {
	t.Helper()
	ctx := t.Context()
	op, err := first.StartGroupReviewAction(ctx, scope, newUUID(first.now()), GroupAction{Action: operationAdmission, Enabled: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	page, err := second.ReadGroupReviewOperation(ctx, scope, op.ID, 50, "")
	if err != nil || len(page.Items) != 50 || page.NextCursor == nil {
		t.Fatalf("operation first page: %d %v", len(page.Items), err)
	}
	cursor := *page.NextCursor
	page, err = second.ReadGroupReviewOperation(ctx, scope, op.ID, 50, cursor)
	if err != nil || len(page.Items) != 50 || page.Items[0].Title == nil || page.Items[0].Alias == nil {
		t.Fatalf("operation labels outside first page: %d %v", len(page.Items), err)
	}
	departed := page.Items[0].RoomID
	if _, err := first.db.ExecContext(ctx, `UPDATE room_extensions SET group_id=$2 WHERE room_id=$1`, departed, otherID); err != nil {
		t.Fatal(err)
	}
	page, err = second.ReadGroupReviewOperation(ctx, scope, op.ID, 50, cursor)
	if err != nil || len(page.Items) != 50 || page.Items[0].RoomID != departed || page.Items[0].Title != nil || page.Items[0].Alias != nil {
		t.Fatalf("out-of-scope label: %d %v", len(page.Items), err)
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE room_extensions SET group_id=$2 WHERE room_id=$1`, departed, scope.GroupID); err != nil {
		t.Fatal(err)
	}
}

func secondReviewOrderPool(t *testing.T, driver string, db *sql.DB) *sql.DB {
	t.Helper()
	ctx := t.Context()
	var second *sql.DB
	if driver == sqliteDriver {
		var seq int
		var name, path string
		if err := db.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
			t.Fatal(err)
		}
		var err error
		second, err = Open(ctx, config.Database{Driver: driver, SQLitePath: path})
		if err != nil {
			t.Fatal(err)
		}
	} else {
		var schema string
		if err := db.QueryRowContext(ctx, "SHOW search_path").Scan(&schema); err != nil {
			t.Fatal(err)
		}
		cfg, err := pgx.ParseConfig(os.Getenv("POTAMPAD_TEST_POSTGRES_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.RuntimeParams["search_path"] = schema
		second = stdlib.OpenDB(*cfg)
	}
	t.Cleanup(func() { _ = second.Close() })
	return second
}

func checkReviewOrderPruning(t *testing.T, store *Rooms, now time.Time) {
	t.Helper()
	ctx := t.Context()
	if err := store.PruneGroupReviewOrders(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_review_orders").Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired orders across groups: %d %v", count, err)
	}
}
