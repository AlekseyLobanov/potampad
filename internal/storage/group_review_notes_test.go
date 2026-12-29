package storage

import (
	"testing"
	"time"
)

func TestGroupReviewOverviewNotes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewOverviewNotes(t, driver) })
	}
}

func checkGroupReviewOverviewNotes(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	s.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	node := NewRooms(driver, s.logger, s.db)
	node.now = s.now
	admin := GroupReviewScope{GroupID: group.ID}
	reviewer := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "reader"})
	checkNotes := func(repo *Rooms, scope GroupReviewScope, want string) {
		t.Helper()
		overview, err := repo.ReviewGroupOverview(ctx, scope, "15m")
		if err != nil || len(overview.Rows) != 1 || overview.Rows[0].ID != room.ID || overview.Rows[0].Notes != want {
			t.Fatalf("room notes: %+v %v, want %q", overview, err, want)
		}
	}
	checkNotes(s, reviewer, "private")
	before := s.AnalyticsCacheStats()
	if before.Builds != 1 || before.Bytes == 0 {
		t.Fatalf("overview was not cached: %+v", before)
	}
	notes := "fresh notes from the other node"
	metadata, err := node.PatchManagedMetadata(ctx, Principal{Kind: PrincipalAdmin}, room.ID, MetadataPatch{ExpectedVersion: room.Version, Notes: &notes})
	if err != nil {
		t.Fatal(err)
	}
	checkNotes(s, reviewer, notes)
	checkNotes(s, admin, notes)
	checkNotes(node, reviewer, notes)
	after := s.AnalyticsCacheStats()
	if after.Hits != before.Hits+2 || after.Builds != before.Builds || after.Bytes != before.Bytes {
		t.Fatalf("notes changed cached facts: before=%+v after=%+v", before, after)
	}
	empty := ""
	if _, err := node.PatchManagedMetadata(ctx, Principal{Kind: PrincipalAdmin}, room.ID, MetadataPatch{ExpectedVersion: metadata.Version, Notes: &empty}); err != nil {
		t.Fatal(err)
	}
	checkNotes(s, reviewer, empty)
	checkNotes(node, admin, empty)
}
