package storage

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func TestGroupReviewPages(t *testing.T) {
	now := time.Now()
	group := newUUID(now)
	first := newUUID(now)
	second := newUUID(now)
	third := newUUID(now)
	rows := []GroupReviewRow{
		{ID: first, Title: "Same", Alias: "alpha", LastStudentEditAt: &now, RemainingMS: new(int64(10000))},
		{ID: second, Title: "Same", Alias: "beta", LastStudentEditAt: new(now.Add(-time.Second)), RemainingMS: new(int64(2000))},
		{ID: third, Title: "Empty", Alias: "gamma"},
	}
	fixture := func(id string) GroupReviewOverview {
		return GroupReviewOverview{Group: RoomGroup{ID: id}, Rows: slices.Clone(rows), Totals: GroupReviewTotals{Rooms: 3}}
	}
	page := GroupReviewPage{Sort: "remaining", Direction: "asc", Limit: 1}
	result := fixture(group)
	if err := result.Page(page); err != nil || len(result.Rows) != 1 || result.Rows[0].ID != second || result.NextCursor == nil || result.Totals.Rooms != 3 || result.Matched != 3 {
		t.Fatalf("first page: %+v %v", result, err)
	}
	page.Cursor = *result.NextCursor
	foreign := fixture(newUUID(now))
	if err := foreign.Page(page); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("foreign cursor: %v", err)
	}
	result = fixture(group)
	if err := result.Page(page); err != nil || len(result.Rows) != 1 || result.Rows[0].ID != first || result.NextCursor == nil {
		t.Fatalf("second page: %+v %v", result, err)
	}
	page.Cursor = *result.NextCursor
	result = fixture(group)
	if err := result.Page(page); err != nil || len(result.Rows) != 1 || result.Rows[0].ID != third || result.NextCursor != nil {
		t.Fatalf("last page: %+v %v", result, err)
	}
	checkReviewPageFilters(t, fixture(group), first, second, third)
}

func checkReviewPageFilters(t *testing.T, view GroupReviewOverview, first, second, third string) {
	t.Helper()
	result := view
	result.Rows = slices.Clone(view.Rows)
	if err := result.Page(GroupReviewPage{Sort: "remaining", Direction: "desc"}); err != nil || result.Rows[0].ID != first || result.Rows[2].ID != third {
		t.Fatalf("descending and null last: %+v %v", result, err)
	}
	result = view
	result.Rows = slices.Clone(view.Rows)
	if err := result.Page(GroupReviewPage{Search: "BETA"}); err != nil || len(result.Rows) != 1 || result.Rows[0].ID != second || result.Totals.Rooms != 3 || result.Matched != 1 {
		t.Fatalf("filter: %+v %v", result, err)
	}
}
