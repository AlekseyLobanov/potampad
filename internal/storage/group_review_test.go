package storage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupReviewIsolation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkGroupReviewIsolation(t, driver)
		})
	}
}

func checkGroupReviewIsolation(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	store, room, group := seatRoom(t, driver, nil)
	other, err := store.CreateRoomGroup(ctx, Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), GroupInput{Title: group.Title})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{GroupID: &other.ID, Title: "Other", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureAnalyticsCache(config.AnalyticsCache{Enabled: true, MaxMemoryBytes: 10000000, IdleTTL: time.Minute, OverviewTTL: 5 * time.Second})
	create := func(label string, canClose bool) (GroupReviewLink, GroupReviewScope, string) {
		t.Helper()
		link, key, err := store.CreateGroupReviewLink(ctx, group.ID, GroupReviewLinkInput{Label: label, CanClose: canClose})
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := store.ExchangeGroupReviewLink(ctx, link.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		return link, GroupReviewScope{Credential: &GroupReviewCredential{LinkID: link.ID, Token: access.Hash(token)}}, key
	}
	first, scope, key := create("first", false)
	_, second, _ := create("second", true)
	joined, err := store.Join(ctx, seatJoin(room, "student"))
	if err != nil {
		t.Fatal(err)
	}
	overview, err := store.ReviewGroupOverview(ctx, scope, "15m")
	if err != nil || len(overview.Rows) != 1 || overview.Rows[0].ID != room.ID {
		t.Fatalf("overview: %+v %v", overview, err)
	}
	if _, err := store.GetGroupReviewRoom(ctx, scope, foreign.ID); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("foreign room: %v", err)
	}
	if _, err := store.GroupReviewHistory(ctx, scope, foreign.ID, history.Query{View: history.AnalyticsView, MaxPoints: 80}); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("foreign history: %v", err)
	}
	detail, err := store.GetGroupReviewRoom(ctx, scope, room.ID)
	if err != nil || detail.Document.Text != "x\n" || detail.CanClose {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	checkGroupReviewCache(t, store, scope, second, room.ID)
	if _, err := store.CloseGroupReviewRoom(ctx, scope, room.ID); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("close without permission: %v", err)
	}
	title := "Changed"
	patch := GroupReviewPatch{
		ExpectedVersion: detail.Room.Version,
		Title:           &title,
	}
	_, err = store.PatchGroupReviewRoom(ctx, scope, room.ID, patch)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeGroupReviewAdmission(ctx, scope, room.ID, joined.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	checkGroupReviewRevocation(t, store, group, room, first, scope, second, key)
}

func checkGroupReviewCache(t *testing.T, store *Rooms, scope, second GroupReviewScope, roomID string) {
	t.Helper()
	ctx := t.Context()
	query := history.Query{View: history.AnalyticsView, MaxPoints: 80}
	a, err := store.GroupReviewHistory(ctx, scope, roomID, query)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.GroupReviewHistory(ctx, second, roomID, query)
	if err != nil {
		t.Fatal(err)
	}
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(x) != string(y) {
		t.Fatalf("cached result differs")
	}
}

func checkGroupReviewRevocation(t *testing.T, store *Rooms, group RoomGroup, room ManagedRoom, first GroupReviewLink, scope, second GroupReviewScope, key string) {
	t.Helper()
	ctx := t.Context()
	if err := store.RevokeGroupReviewLink(ctx, group.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate another backend node with an independent cache and shared database.
	node := NewRooms(store.driver, store.logger, store.db)
	for _, s := range []*Rooms{store, node} {
		if _, err := s.ReviewGroupOverview(ctx, scope, "15m"); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("revoked link: %v", err)
		}
		if _, _, err := s.ExchangeGroupReviewLink(ctx, first.ID, key); !errors.Is(err, access.ErrSessionRequired) {
			t.Fatalf("revoked exchange: %v", err)
		}
	}
	if _, err := node.CloseGroupReviewRoom(ctx, second, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CloseGroupReviewRoom(ctx, second, room.ID); err != nil {
		t.Fatal(err)
	}
	if store.AnalyticsCacheStats().Hits == 0 {
		t.Fatal("cache hit missing")
	}
}

func TestGroupReviewIntervals(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	hidden := make([]reviewInterval, 0, 3)
	hidden = append(hidden, reviewInterval{start: at(60), end: at(120)}, reviewInterval{start: at(90), end: at(180)})
	result := summarizeIntervals(hidden, start, at(600))
	if result.Count != 1 || result.DurationMS != 120000 {
		t.Fatalf("hidden: %+v", result)
	}
	combined := summarizeIntervals(append(hidden, reviewInterval{start: at(50), end: at(120)}), start, at(600))
	if combined.DurationMS != 130000 {
		t.Fatalf("outside focus: %+v", combined)
	}
	disconnected := summarizeIntervals([]reviewInterval{{start: at(-10), end: at(20)}}, start, at(600))
	if disconnected.DurationMS != 20000 || disconnected.Count != 0 {
		t.Fatalf("disconnect: %+v", disconnected)
	}
}

func TestGroupReviewQueryBound(t *testing.T) {
	store, _, group := seatRoom(t, "sqlite", nil)
	ctx := t.Context()
	scope := GroupReviewScope{GroupID: group.ID}
	for n := 2; n <= 50; n++ {
		if _, err := store.CreateManagedRoom(ctx, Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
		if n != 10 && n != 50 {
			continue
		}
		before := store.AnalyticsCacheStats()
		overview, err := store.ReviewGroupOverview(ctx, scope, "15m")
		if err != nil || len(overview.Rows) != n {
			t.Fatalf("rows=%d err=%v", len(overview.Rows), err)
		}
		if delta := store.AnalyticsCacheStats().OverviewQueries - before.OverviewQueries; delta != 6 {
			t.Fatalf("%d rooms: %d SQL queries, want 6", n, delta)
		}
	}
	store.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	if _, err := store.ReviewGroupOverview(ctx, scope, "15m"); err != nil {
		t.Fatal(err)
	}
	before := store.AnalyticsCacheStats()
	if _, err := store.ReviewGroupOverview(ctx, scope, "15m"); err != nil {
		t.Fatal(err)
	}
	if delta := store.AnalyticsCacheStats().OverviewQueries - before.OverviewQueries; delta != 3 {
		t.Fatalf("warm queries=%d, want 3", delta)
	}
}
