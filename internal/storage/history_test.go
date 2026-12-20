package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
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
