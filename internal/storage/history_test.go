package storage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestReplayEachRevision(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("history-" + newUUID(time.Now()))
			in.Policy.History.SnapshotEveryRevisions = 2
			if _, err := store.Create(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			edits := collaboration.NewService(store)
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			request := editRequest(client, `[[0,"a"]]`)
			request.Updates = append(request.Updates, collaboration.Edit{Changes: []byte(`[1,[0,"😀"]]`), InputKind: "typing"}, collaboration.Edit{Changes: []byte(`[3,[0,"z"]]`), InputKind: "typing"})
			if _, err := edits.PushBatch(t.Context(), actor, request); err != nil {
				t.Fatal(err)
			}
			if _, err := edits.SetLanguage(t.Context(), actor, "go", 2); err != nil {
				t.Fatal(err)
			}
			checkReplay(t, store, actor)
		})
	}
}

func checkReplay(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	for revision, want := range []string{"", "a", "a😀", "a😀z"} {
		view, err := store.ReviewHistory(ctx, actor, history.Query{View: history.RevisionView, Revision: int64(revision)})
		if err != nil {
			t.Fatal(err)
		}
		doc, ok := view.(collaboration.Document)
		if !ok || doc.Text != want || doc.Language != "python" || doc.Revision != int64(revision) {
			t.Fatalf("revision %d: %+v", revision, view)
		}
	}
	view, err := store.ReviewHistory(ctx, actor, history.Query{View: history.RevisionView, Revision: 3, AtEvent: new(int64(3))})
	if err != nil || view.(collaboration.Document).Language != "go" {
		t.Fatalf("metadata boundary: %+v %v", view, err)
	}
	if _, err := store.ReviewHistory(ctx, actor, history.Query{View: history.RevisionView, Revision: 2, AtEvent: new(int64(3))}); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("unrelated metadata cut accepted: %v", err)
	}
	batch, err := store.ReviewHistory(ctx, actor, history.Query{View: history.RevisionView, Revision: 2, AtEvent: new(int64(2))})
	if err != nil || batch.(collaboration.Document).Text != "a😀" {
		t.Fatalf("in-batch anchor: %+v %v", batch, err)
	}
	checkReviewPages(t, store, actor)
}

func checkReviewPages(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	raw, err := store.ReviewHistory(ctx, actor, history.Query{View: history.RevisionsView, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	page := raw.(history.RevisionsPage)
	if len(page.Revisions) != 2 || page.NextAfterRevision != 2 || page.ThroughEventSeq != 3 || !page.HasMore {
		t.Fatalf("wrong revision page: %+v", page)
	}
	raw, err = store.ReviewHistory(ctx, actor, history.Query{View: history.GroupsView, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	groups := raw.(history.GroupsPage)
	if groups.Pending == nil || groups.Pending.LastRevision != 3 {
		t.Fatalf("missing pending group: %+v", groups)
	}
	raw, err = store.ReviewHistory(ctx, actor, history.Query{View: history.DiffView, FromRevision: 1, Revision: 3})
	if err != nil {
		t.Fatal(err)
	}
	diff := raw.(history.DiffResult)
	if len(diff.Chunks) != 2 || !strings.Contains(diff.Chunks[1].Text, "😀z") {
		t.Fatalf("wrong structural diff: %+v", diff)
	}
	guest := collaboration.Actor{Alias: actor.Alias, Token: access.Hash("guest-history-" + actor.Alias)}
	if _, err := store.Join(ctx, JoinInput{Alias: guest.Alias, DisplayName: "Guest", Token: guest.Token}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReviewHistory(ctx, guest, history.Query{View: history.GroupsView, Limit: 20}); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("guest history access: %v", err)
	}
}

func TestFixedTimelineBuckets(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			for _, seconds := range []int{60, 30} {
				in := roomInput("timeline-" + newUUID(time.Now()))
				key := "room_defaults.analytics.edits_bucket_seconds"
				override, _ := json.Marshal(seconds)
				var err error
				in.Policy, err = settings.Resolve(in.Policy, settings.Overrides{key: override})
				if err != nil {
					t.Fatal(err)
				}
				room, err := store.Create(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
				_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
				if err != nil {
					t.Fatal(err)
				}
				start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
				svc := collaboration.NewService(store)
				for i, changes := range []string{`[[0,"a"]]`, `[1,[0,"b"]]`, `[2,[0,"c"]]`} {
					request := editRequest(client, changes)
					request.BaseRevision = int64(i)
					if _, err := svc.PushBatch(t.Context(), actor, request); err != nil {
						t.Fatal(err)
					}
					stamp := start.Add(time.Duration(i) * time.Minute)
					if _, err := db.ExecContext(t.Context(), "UPDATE room_events SET recorded_at=$1 WHERE room_id=$2 AND seq=$3",
						store.timestamp(stamp), room.ID, int64(i+2)); err != nil {
						t.Fatal(err)
					}
				}
				checkFixedTimeline(t, store, actor, start, 120/seconds)
			}
		})
	}
}

func checkFixedTimeline(t *testing.T, store *Rooms, actor collaboration.Actor, start time.Time, wantBuckets int) {
	t.Helper()
	raw, err := store.ReviewHistory(t.Context(), actor, history.Query{View: history.AnalyticsView, MaxPoints: 20})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var timeline struct {
		Start time.Time             `json:"range_start_at"`
		End   time.Time             `json:"range_end_at"`
		Edits []struct{ Added int } `json:"edits"`
		Size  []struct {
			CharCount int `json:"char_count"`
		} `json:"size"`
	}
	if err := json.Unmarshal(data, &timeline); err != nil {
		t.Fatal(err)
	}
	if !timeline.Start.Equal(start) || !timeline.End.Equal(start.Add(2*time.Minute)) || len(timeline.Edits) != wantBuckets {
		t.Fatalf("wrong fixed range or buckets: %s", data)
	}
	wantEdits := []int{1, 2}
	if wantBuckets == 4 {
		wantEdits = []int{1, 0, 1, 1}
	}
	for i, bucket := range timeline.Edits {
		if bucket.Added != wantEdits[i] {
			t.Fatalf("boundary edit placed in wrong bucket: %s", data)
		}
	}
	if len(timeline.Size) != 4 {
		t.Fatalf("missing size points: %s", data)
	}
	for i, point := range timeline.Size {
		if point.CharCount != i {
			t.Fatalf("size point %d: %+v", i, point)
		}
	}
}

func TestReviewListKeepsPendingGroupAtPinnedCut(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("review-cut-" + newUUID(time.Now()))
			if _, err := store.Create(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(client, `[[0,"a"]]`)); err != nil {
				t.Fatal(err)
			}
			query := history.Query{View: history.ReviewListView, Detail: "groups", Limit: 1}
			first := readListCut(t, store, actor, query)
			if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
				t.Fatal(err)
			}
			query.Through, query.ThroughReview = &first.Event, &first.Review
			pinned := readListCut(t, store, actor, query)
			if first.Item != pinned.Item || !strings.Contains(pinned.Item, `"pending_group"`) {
				t.Fatalf("pinned item changed from %s to %s", first.Item, pinned.Item)
			}
			query.Through, query.ThroughReview = nil, nil
			fresh := readListCut(t, store, actor, query)
			if strings.Contains(fresh.Item, `"pending_group"`) || fresh.Review <= pinned.Review {
				t.Fatalf("fresh cut has wrong group: %+v", fresh)
			}
		})
	}
}

type listCut struct {
	Event  int64  `json:"through_event_seq"`
	Review int64  `json:"through_review_seq"`
	Item   string `json:"-"`
}

func readListCut(t *testing.T, store *Rooms, actor collaboration.Actor, q history.Query) listCut {
	t.Helper()
	raw, err := store.ReviewHistory(t.Context(), actor, q)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		listCut
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Event == 0 {
		t.Fatalf("unexpected page: %s", data)
	}
	list.Item = string(list.Items[0])
	return list.listCut
}

func TestTimelineWithoutSubstantiveEdits(t *testing.T) {
	store := NewRooms("sqlite", zap.NewNop(), openRoomContractDB(t, "sqlite"))
	ctx := t.Context()
	in := roomInput("empty-timeline")
	if _, err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	query := history.Query{View: history.AnalyticsView, MaxPoints: 20}
	read := func() analyticsResponse {
		t.Helper()
		value, err := store.ReviewHistory(ctx, actor, query)
		if err != nil {
			t.Fatal(err)
		}
		return value.(analyticsResponse)
	}
	if data := read(); data.RangeStart != nil || len(data.Edits) != 0 {
		t.Fatalf("new room has edits: %+v", data)
	}
	service := collaboration.NewService(store)
	if _, err := service.PushBatch(ctx, actor, editRequest(client, `[]`)); err != nil {
		t.Fatal(err)
	}
	if data := read(); data.RangeStart != nil || len(data.Edits) != 0 {
		t.Fatalf("no-op batch started timeline: %+v", data)
	}
	edit := editRequest(client, `[[0,"a"]]`)
	edit.BaseRevision = 1
	if _, err := service.PushBatch(ctx, actor, edit); err != nil {
		t.Fatal(err)
	}
	if data := read(); len(data.Edits) != 1 || data.Edits[0].Added != 1 || !data.RangeStart.Equal(*data.RangeEnd) {
		t.Fatalf("first substantive edit: %+v", data)
	}
}

func TestReviewListWindowAtPinnedCut(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("review-window-" + newUUID(time.Now()))
			if _, err := store.Create(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			input := editRequest(client, `[[0,"a"]]`)
			for range 12 {
				input.Updates = append(input.Updates, collaboration.Edit{Changes: []byte(`[[1,"a"]]`), InputKind: "typing"})
			}
			if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, input); err != nil {
				t.Fatal(err)
			}
			read := func(query history.Query) ReviewPage {
				t.Helper()
				raw, err := store.ReviewHistory(t.Context(), actor, query)
				if err != nil {
					t.Fatal(err)
				}
				return raw.(ReviewPage)
			}
			checkReviewListWindow(t, read)
		})
	}
}

func checkReviewListWindow(t *testing.T, read func(history.Query) ReviewPage) {
	t.Helper()
	query := history.Query{View: history.ReviewListView, Detail: "revisions", Limit: 5}
	first := read(query)
	query.Through, query.ThroughReview = &first.Event, &first.Review
	query.AnchorItem = "4"
	window := read(query)
	if !window.AnchorFound || window.Next != 12 || !window.HasMore || len(window.Items) != 5 || window.Items[2].Revision.Number != 4 {
		t.Fatalf("unexpected anchored page: %+v", window)
	}
	query.AnchorItem, query.After = "", window.Next
	older := read(query)
	if older.HasMore || len(older.Items) != 1 || older.Items[0].Revision.Number != 1 {
		t.Fatalf("unexpected older page: %+v", older)
	}
	query.AnchorItem, query.After = "4", 0
	query.Author = "another-author"
	if missing := read(query); missing.AnchorFound || len(missing.Items) != 0 {
		t.Fatalf("anchor should respect the author filter: %+v", missing)
	}
	query.Author, query.Detail = "", "episodes"
	grouped := read(query)
	if !grouped.AnchorFound || len(grouped.Items) != 1 || grouped.Items[0].Episode.FirstRevision != 1 {
		t.Fatalf("anchor should follow the containing episode: %+v", grouped)
	}
}

func TestReviewListVersionTracksFilteredRowsAcrossCuts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("list-version-" + newUUID(time.Now()))
			if _, err := store.Create(ctx, input); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			edits := collaboration.NewService(store)
			if _, err := edits.PushBatch(ctx, actor, editRequest(client, `[[0,"a"]]`)); err != nil {
				t.Fatal(err)
			}
			read := func(query history.Query) ReviewPage {
				t.Helper()
				raw, err := store.ReviewHistory(ctx, actor, query)
				if err != nil {
					t.Fatal(err)
				}
				return raw.(ReviewPage)
			}
			checkFilteredReviewVersion(t, read, func(text string) history.ReviewNote {
				t.Helper()
				note, err := store.CreateReviewNote(ctx, actor, history.NoteCreate{Text: text, Live: true})
				if err != nil {
					t.Fatal(err)
				}
				return note
			}, func(note history.ReviewNote) {
				t.Helper()
				if _, err := store.UpdateReviewNote(ctx, actor, note.ID, history.NoteUpdate{
					Text: "Updated first note", ExpectedVersion: note.Version,
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func checkFilteredReviewVersion(
	t *testing.T, read func(history.Query) ReviewPage, addNote func(string) history.ReviewNote, editNote func(history.ReviewNote),
) {
	t.Helper()
	q := history.Query{View: history.ReviewListView, Detail: "revisions", Limit: 1, ListVersion: true}
	unfiltered := read(q)
	q.Filter = "edit"
	edits := read(q)
	note := addNote("First")
	updatedEdits := read(q)
	if updatedEdits.Review <= edits.Review || edits.ListVersion == "" || updatedEdits.ListVersion != edits.ListVersion {
		t.Fatalf("out-of-filter note changed the edit projection: before %+v, after %+v", edits, updatedEdits)
	}
	q.Filter = ""
	withNote := read(q)
	if withNote.ListVersion == unfiltered.ListVersion || !withNote.HasMore {
		t.Fatalf("unfiltered list did not reflect the note: %+v", withNote)
	}
	q.Through, q.ThroughReview, q.After = &withNote.Event, &withNote.Review, withNote.Next
	older := read(q)
	if older.ListVersion != withNote.ListVersion || len(older.Items) != 1 || older.Items[0].Revision == nil || older.Items[0].Revision.Number != 1 {
		t.Fatalf("version changed with the page: %+v", older)
	}
	q.Through, q.ThroughReview, q.After = nil, nil, 0
	addNote("Second")
	fresh := read(q)
	if fresh.ListVersion == withNote.ListVersion {
		t.Fatal("visible note did not change the full list version")
	}
	q.Start, q.End = nil, &fresh.Items[0].At
	editNote(note)
	edited := read(q)
	if edited.ListVersion == fresh.ListVersion || edited.Items[0].Note.ID != fresh.Items[0].Note.ID {
		t.Fatal("editing an older note should change the version without replacing the head")
	}
	q.CompactRuns = true
	if compact := read(q); compact.ListVersion == edited.ListVersion {
		t.Fatal("compact and full projections must use different versions")
	}
}

func TestFilteredReviewVersionTracksChangesOutsideTheFirstPage(t *testing.T) {
	t.Parallel()
	items := []ReviewItem{
		{Kind: feedNote, Note: &history.ReviewNote{Text: "old"}},
		{Kind: feedEdit, Revision: &history.Revision{Number: 1}},
	}
	before, err := filteredReviewVersion(items, true)
	if err != nil {
		t.Fatal(err)
	}
	items[0].Note.Text = "edited"
	after, err := filteredReviewVersion(items, true)
	if err != nil || after == before {
		t.Fatalf("changing a row outside the head kept the version: %v", err)
	}
	removed, err := filteredReviewVersion(items[1:], true)
	if err != nil || removed == after {
		t.Fatalf("removing a row outside the head kept the version: %v", err)
	}
}

func TestReviewListVersionChangesWhenOlderRunFinishes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			run, err := store.StartRun(ctx, actor, StartRunRequest{
				Command: executionCommandFor(client), EventSeq: 1, Language: "python",
			})
			if err != nil {
				t.Fatal(err)
			}
			edit := editRequest(client, `[[0,"a"]]`)
			edit.ProtocolVersion = collaboration.ExecutionProtocol
			if _, err := collaboration.NewService(store).PushBatch(ctx, actor, edit); err != nil {
				t.Fatal(err)
			}
			read := func(query history.Query) ReviewPage {
				t.Helper()
				raw, err := store.ReviewHistory(ctx, actor, query)
				if err != nil {
					t.Fatal(err)
				}
				return raw.(ReviewPage)
			}
			query := history.Query{
				View: history.ReviewListView, Detail: "revisions", Limit: 1, ListVersion: true, CompactRuns: true,
			}
			before := read(query)
			checkRunBehindReviewPage(t, read, query, before, run.RunID, "")
			if _, err := store.FinishRun(ctx, actor, run.RunID, FinishRunRequest{
				Command: executionCommandFor(client), FinishToken: run.FinishToken, Status: RunCompleted, Stdout: "hi",
			}); err != nil {
				t.Fatal(err)
			}
			after := read(query)
			if before.ListVersion == "" || after.ListVersion == "" || before.ListVersion == after.ListVersion ||
				before.Items[0].Revision.Number != after.Items[0].Revision.Number {
				t.Fatalf("run completion changed the head or did not change the version: %+v then %+v", before, after)
			}
			checkRunBehindReviewPage(t, read, query, after, run.RunID, RunCompleted)
			checkRunBehindReviewPage(t, read, query, before, run.RunID, "")
		})
	}
}

func checkRunBehindReviewPage(
	t *testing.T, read func(history.Query) ReviewPage, query history.Query, head ReviewPage, id, status string,
) {
	t.Helper()
	if len(head.Items) != 1 || head.Items[0].Revision == nil || !head.HasMore {
		t.Fatalf("expected a revision before the run: %+v", head)
	}
	query.Through, query.ThroughReview, query.After = &head.Event, &head.Review, head.Next
	page := read(query)
	if len(page.Items) != 1 || page.Items[0].Run == nil ||
		page.Items[0].Run.RunID != id || page.Items[0].Run.Status != status ||
		page.ListVersion != head.ListVersion {
		t.Fatalf("expected run %s with status %q and version %q, got %+v", id, status, head.ListVersion, page)
	}
}

func TestFilteredReviewVersionDetectsRevisionOrderAndEpisodeGrowth(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 18, 30, 0, 0, time.UTC)
	revision := ReviewItem{Kind: feedEdit, Revision: &history.Revision{Number: 3}, At: at, Event: 3}
	first := history.GroupSummary{FirstRevision: 1, LastRevision: 1, StartedAt: at}
	next := history.GroupSummary{FirstRevision: 2, LastRevision: 2, StartedAt: at.Add(time.Second)}
	before := []ReviewItem{
		{Kind: feedEdit, Group: &history.SealedGroup{GroupSummary: first}, At: at, Event: 1, author: "same"},
	}
	after := append(append([]ReviewItem{}, before...), ReviewItem{
		Kind: feedEdit, Group: &history.SealedGroup{GroupSummary: next},
		At: at.Add(time.Second), Event: 2, author: "same",
	})
	original, merged := combineEpisodes(before, nil), combineEpisodes(after, nil)
	if len(merged) != 1 || merged[0].Episode.FirstRevision != original[0].Episode.FirstRevision ||
		merged[0].Episode.LastRevision != 2 {
		t.Fatalf("expected an extension to the same episode: %+v", merged)
	}
	for _, tc := range []struct {
		name          string
		before, after []ReviewItem
	}{
		{"episode grows behind the head", append(original, revision), append(merged, revision)},
		{"revision order changes", []ReviewItem{revision, {Kind: feedEdit, Revision: &history.Revision{Number: 4}}}, []ReviewItem{{Kind: feedEdit, Revision: &history.Revision{Number: 4}}, revision}},
		{"same revision number with a different event", []ReviewItem{revision}, []ReviewItem{{Kind: feedEdit, Revision: revision.Revision, At: at, Event: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldVersion, err := filteredReviewVersion(tc.before, true)
			if err != nil {
				t.Fatal(err)
			}
			newVersion, err := filteredReviewVersion(tc.after, true)
			if err != nil || oldVersion == newVersion {
				t.Fatalf("projection change did not change version: %v", err)
			}
		})
	}
}
