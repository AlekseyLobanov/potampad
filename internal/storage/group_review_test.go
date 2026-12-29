package storage

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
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
	if result.Count != 1 || result.DurationMS != 120000 || result.Fraction == nil || *result.Fraction != 0.2 || result.RatePerTenMinutes == nil || *result.RatePerTenMinutes != 1 {
		t.Fatalf("hidden: %+v", result)
	}
	focus := summarizeIntervals([]reviewInterval{{start: at(50), end: at(120)}}, start, at(600))
	if focus.DurationMS != 70000 {
		t.Fatalf("focus: %+v", focus)
	}
	zero := summarizeIntervals(nil, start, at(600))
	if zero.Fraction == nil || *zero.Fraction != 0 || zero.RatePerTenMinutes == nil || *zero.RatePerTenMinutes != 0 {
		t.Fatalf("measured zero: %+v", zero)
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

func TestGroupReviewIntervalEdges(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	row := GroupReviewRow{end: at(600)}
	if _, ok := normalizeGroupInterval(&row, "room_connection_lost", timestampValue{at(599)}, nil, nil, false); ok {
		t.Fatal("one-second server gap counted")
	}
	gap, ok := normalizeGroupInterval(&row, "room_connection_lost", timestampValue{at(590)}, nil, nil, false)
	ongoing := summarizeIntervals([]reviewInterval{gap}, start, at(600))
	if !ok || ongoing.CurrentMS != 10000 || ongoing.Count != 1 {
		t.Fatalf("pending server gap: %+v", ongoing)
	}
	row.ClosedAt = new(at(600))
	closed, ok := normalizeGroupInterval(&row, "page_hidden", timestampValue{at(590)}, &timestampValue{at(590)}, nil, false)
	clipped := summarizeIntervals([]reviewInterval{closed}, start, at(600))
	if !ok || clipped.DurationMS != 10000 || clipped.CurrentMS != 0 {
		t.Fatalf("closed context episode: %+v", clipped)
	}
	unknown := summarizeIntervals([]reviewInterval{{start: at(590), unknown: true}}, start, at(600))
	if !unknown.Incomplete || unknown.Count != 1 || unknown.DurationMS != 0 || unknown.Fraction != nil || unknown.RatePerTenMinutes != nil {
		t.Fatalf("incomplete context: %+v", unknown)
	}
}

func TestGroupReviewQueryBound(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewQueryBound(t, driver) })
	}
}

func checkGroupReviewQueryBound(t *testing.T, driver string) {
	t.Helper()
	store, _, group := seatRoom(t, driver, nil)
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

func TestGroupReviewCoalescing(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupReviewCoalescing(t, driver) })
	}
}

func checkGroupReviewCoalescing(t *testing.T, driver string) {
	t.Helper()
	s, _, group := seatRoom(t, driver, nil)
	for range 9 {
		if _, err := s.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	s.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	scope := GroupReviewScope{GroupID: group.ID}
	const readers = 10
	start := make(chan struct{})
	results := make(chan error, readers)
	for range readers {
		go func() {
			<-start
			_, err := s.ReviewGroupOverview(t.Context(), scope, "15m")
			results <- err
		}()
	}
	close(start)
	for range readers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	stats := s.AnalyticsCacheStats()
	// One six-query builder. A cold follower reads authorization before waiting
	// and then performs the three-query warm path on a fresh transaction.
	const maxQueries = 6 + (readers-1)*4
	if stats.Builds != 1 || stats.Hits != readers-1 || stats.OverviewQueries > maxQueries {
		t.Fatalf("coalescing: %+v", stats)
	}
}

func TestGroupReviewAtTimeLanguage(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, func(in *ManagedRoomInput) { in.Language = "python" })
			ctx := t.Context()
			input := seatJoin(room, "student")
			if _, err := store.Join(ctx, input); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: room.Alias, Token: input.Token}
			before, err := store.ReadDocument(ctx, actor)
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.ChangeLanguage(ctx, actor, "go", before.EventSeq)
			if err != nil {
				t.Fatal(err)
			}
			scope := GroupReviewScope{GroupID: group.ID}
			current, err := store.GroupReviewRevisionAtTime(ctx, scope, room.ID, nil, time.Now().Add(time.Second))
			if err != nil || current.Language != "go" || current.EventSeq != after.EventSeq || current.Revision != before.Revision {
				t.Fatalf("historical language and event: %+v, %v", current, err)
			}
		})
	}
}
