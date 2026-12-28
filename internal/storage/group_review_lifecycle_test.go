package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/history"
)

func TestGroupReviewLifecycle(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewLifecycle(t, driver) })
	}
}

func reviewTestScope(t *testing.T, s *Rooms, groupID string, input GroupReviewLinkInput) GroupReviewScope {
	t.Helper()
	link, key, err := s.CreateGroupReviewLink(t.Context(), groupID, input)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := s.ExchangeGroupReviewLink(t.Context(), link.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	return GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}}
}

func checkGroupReviewLifecycle(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	s.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	node := NewRooms(driver, s.logger, s.db)
	node.now = s.now
	node.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	expires := now.Add(time.Minute)
	short := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "short", ExpiresAt: &expires})
	long := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "long"})
	query := history.Query{View: history.AnalyticsView, MaxPoints: 80}
	for _, repo := range []*Rooms{s, node} {
		if _, err := repo.ReviewGroupOverview(ctx, short, "15m"); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.GroupReviewHistory(ctx, long, room.ID, query); err != nil {
			t.Fatal(err)
		}
	}
	now = expires
	for _, repo := range []*Rooms{s, node} {
		if _, err := repo.ReviewGroupOverview(ctx, short, "15m"); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("expired session: %v", err)
		}
	}
	other, err := s.CreateRoomGroup(ctx, Principal{Kind: PrincipalAdmin}, newUUID(now), GroupInput{Title: group.Title})
	if err != nil {
		t.Fatal(err)
	}
	otherScope := reviewTestScope(t, s, other.ID, GroupReviewLinkInput{Label: "other"})
	// Model a committed membership transition independently of the current UI.
	if _, err := s.db.ExecContext(ctx, "UPDATE room_extensions SET group_id=$2 WHERE room_id=$1", room.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []*Rooms{s, node} {
		if _, err := repo.GroupReviewHistory(ctx, long, room.ID, query); !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("moved history: %v", err)
		}
		if _, err := repo.PatchGroupReviewRoom(ctx, long, room.ID, GroupReviewPatch{}); !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("moved patch: %v", err)
		}
		old, err := repo.ReviewGroupOverview(ctx, long, "15m")
		if err != nil || len(old.Rows) != 0 {
			t.Fatalf("old group: %d %v", len(old.Rows), err)
		}
		current, err := repo.ReviewGroupOverview(ctx, otherScope, "15m")
		if err != nil || len(current.Rows) != 1 || current.Rows[0].ID != room.ID {
			t.Fatalf("new group: %+v %v", current.Rows, err)
		}
	}
	if err := s.DeleteManagedGroup(ctx, Principal{Kind: PrincipalAdmin}, group.ID, newUUID(now), DeleteGroupInput{ConfirmID: group.ID}); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []*Rooms{s, node} {
		if _, err := repo.ReviewGroupOverview(ctx, long, "15m"); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("deleted group: %v", err)
		}
		if _, err := repo.GroupReviewHistory(ctx, otherScope, room.ID, query); err != nil {
			t.Fatalf("unrelated group: %v", err)
		}
	}
}

func TestGroupReviewConcurrentCommands(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewConcurrentCommands(t, driver) })
	}
}

func checkGroupReviewConcurrentCommands(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	first := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "first"})
	second := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "second", CanClose: true})
	joined, err := s.Join(ctx, seatJoin(room, "student"))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	detail, err := s.GetGroupReviewRoom(ctx, first, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	var patch GroupReviewPatch
	patch.ExpectedVersion = detail.Room.Version
	patch.TimeLimitMS = OptionalInt64{Set: true, Value: new(int64(1))}
	if _, err := s.PatchGroupReviewRoom(ctx, first, room.ID, patch); !errors.Is(err, ErrDeadlineInPast) {
		t.Fatalf("deadline bypass: %v", err)
	}
	patch.TimeLimitMS.Value = new(int64(600000))
	patch.MaxUsers = OptionalInt64{Set: true, Value: new(int64(2))}
	updated, err := s.PatchGroupReviewRoom(ctx, first, room.ID, patch)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := s.GetGroupReviewRoom(ctx, second, room.ID)
	if err != nil || seen.Room.Version != updated.Version || seen.Room.MaxUsers == nil || *seen.Room.MaxUsers != 2 || seen.Room.TimeLimitMS == nil || *seen.Room.TimeLimitMS != 600000 {
		t.Fatalf("limits not visible: %+v %v", seen.Room, err)
	}
	var metadataChange GroupReviewPatch
	metadataChange.ExpectedVersion = updated.Version
	metadataChange.Title = new("Changed")
	metadataChange.Notes = new("Private notes")
	results := make(chan error, 2)
	for _, scope := range []GroupReviewScope{first, second} {
		go func() {
			_, err := s.PatchGroupReviewRoom(ctx, scope, room.ID, metadataChange)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if (a != nil || !errors.Is(b, ErrClassroomVersion)) && (b != nil || !errors.Is(a, ErrClassroomVersion)) {
		t.Fatalf("optimistic concurrency: %v / %v", a, b)
	}
	if _, err := s.CloseGroupReviewRoom(ctx, first, room.ID); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("unauthorized close: %v", err)
	}
	if _, err := s.CloseGroupReviewRoom(ctx, second, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseGroupReviewRoom(ctx, second, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeGroupReviewAdmission(ctx, first, room.ID, joined.Session.ParticipantID); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("closed room admission mutation: %v", err)
	}
}

func TestGroupReviewFailsClosed(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewFailsClosed(t, driver) })
	}
}

func checkGroupReviewFailsClosed(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	s, room, group := seatRoom(t, driver, nil)
	s.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	scope := reviewTestScope(t, s, group.ID, GroupReviewLinkInput{Label: "reader"})
	for range 2 {
		if _, err := s.ReviewGroupOverview(ctx, scope, "15m"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GroupReviewHistory(ctx, scope, room.ID, history.Query{View: history.AnalyticsView, MaxPoints: 80}); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := s.GetGroupReviewRoom(ctx, scope, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	summary := detail.Room.Summary
	if summary.FirstJoinAt != nil || summary.ParticipantCount != 0 || summary.ActiveSeats != 0 || summary.Revision != 0 || detail.Document.EventSeq != 1 {
		t.Fatalf("review changed student state: %+v / %+v", summary, detail.Document)
	}
	before := s.AnalyticsCacheStats()
	if before.Hits == 0 || before.Bytes == 0 {
		t.Fatal("fixture did not warm the cache")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if value, err := s.ReviewGroupOverview(ctx, scope, "15m"); err == nil || len(value.Rows) != 0 {
		t.Fatalf("overview bypassed unavailable DB: %+v %v", value, err)
	}
	if value, err := s.GroupReviewHistory(ctx, scope, room.ID, history.Query{View: history.AnalyticsView, MaxPoints: 80}); err == nil || value != nil {
		t.Fatalf("history bypassed unavailable DB: %+v %v", value, err)
	}
	if s.AnalyticsCacheStats().Hits != before.Hits {
		t.Fatal("unauthorized cache lookup during DB outage")
	}
}
