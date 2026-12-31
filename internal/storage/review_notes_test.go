package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestNoteEditAfterClosePreservesPinnedVersion(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkNoteVersions(t, driver)
		})
	}
}

func TestLiveReviewNoteAnchorsTheCurrentTime(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("live-note-" + newUUID(time.Now()))
			room, err := store.Create(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			before := time.Now().UTC().Truncate(time.Microsecond)
			note, err := store.CreateReviewNote(t.Context(), actor, history.NoteCreate{Text: "Milestone", Live: true})
			if err != nil || note.Revision != room.Revision || note.Event != room.EventSeq ||
				note.AnchorAt.Before(before) || !note.AnchorAt.Equal(note.RecordedAt) {
				t.Fatalf("live note = %+v, %v", note, err)
			}
			if _, err := store.CreateReviewNote(t.Context(), actor, history.NoteCreate{
				Text: "Conflicting anchor", Live: true, Event: &note.Event,
			}); !errors.Is(err, collaboration.ErrInvalidRequest) {
				t.Fatalf("mixed note anchors: %v", err)
			}
		})
	}
}

func checkNoteVersions(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	input := roomInput("notes-" + newUUID(time.Now()))
	if _, err := store.Create(ctx, input); err != nil {
		t.Fatal(err)
	}
	owner := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	digest := access.Digest(input.ReviewerDigest)
	editor := collaboration.Actor{Alias: input.Alias, Token: access.Hash("second-reviewer-" + input.Alias)}
	if _, err := store.Join(ctx, JoinInput{Alias: editor.Alias, Reviewer: &digest, DisplayName: "Second", Token: editor.Token}); err != nil {
		t.Fatal(err)
	}
	first, err := store.CreateReviewNote(ctx, owner, history.NoteCreate{Text: "Initial"})
	if err != nil {
		t.Fatal(err)
	}
	closed, _, err := store.CloseRoom(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.ReadExport(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateReviewNote(ctx, editor, history.NoteCreate{Text: "Late"}); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("create after close: %v", err)
	}
	updated, err := store.UpdateReviewNote(ctx, editor, first.ID, history.NoteUpdate{Text: "Updated", ExpectedVersion: 1})
	if err != nil || updated.Author != first.Author || updated.Editor == first.Editor ||
		updated.Before != "Initial" || updated.Version != 2 {
		t.Fatalf("updated note = %+v, %v", updated, err)
	}
	if _, err := store.UpdateReviewNote(ctx, editor, first.ID, history.NoteUpdate{Text: "Stale", ExpectedVersion: 1}); !errors.Is(err, ErrNoteConflict) {
		t.Fatalf("stale version: %v", err)
	}
	checkConcurrentNoteVersions(t, store, editor, first.ID)
	after, err := store.ReadExport(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	checkCanonicalNoteExport(t, before, after, first, updated)
	old, err := store.ReviewHistory(ctx, owner, history.Query{
		View: history.ReviewListView, Detail: "groups", Filter: "note",
		Limit: 10, Through: &closed.FinalEventSeq, ThroughReview: &first.Seq,
	})
	if err != nil {
		t.Fatal(err)
	}
	page := old.(ReviewPage)
	if len(page.Items) != 1 || page.Items[0].Note.Text != "Initial" || page.Event != closed.FinalEventSeq {
		t.Fatalf("pinned notes changed: %+v", page)
	}
	checkNoteHistoryPages(t, store, owner)
}

func checkNoteHistoryPages(t *testing.T, store *Rooms, owner collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	query := history.Query{View: history.ReviewListView, Detail: "episodes", Filter: history.ReviewFilterNotes, Limit: 1}
	historyPage, err := store.ReviewHistory(ctx, owner, query)
	if err != nil {
		t.Fatal(err)
	}
	latest := historyPage.(ReviewPage)
	if !latest.HasMore || len(latest.Items) != 1 || latest.Items[0].Kind != feedNoteChange {
		t.Fatalf("first page of notes = %+v", latest)
	}
	query.After, query.Through, query.ThroughReview, query.Limit = latest.Next, &latest.Event, &latest.Review, 10
	historyPage, err = store.ReviewHistory(ctx, owner, query)
	if err != nil {
		t.Fatal(err)
	}
	rest := historyPage.(ReviewPage)
	if rest.HasMore || len(rest.Items) != 2 || rest.Items[0].Kind != feedNoteChange || rest.Items[1].Kind != feedNote {
		t.Fatalf("remaining note history = %+v", rest)
	}
}

func checkConcurrentNoteVersions(t *testing.T, store *Rooms, editor collaboration.Actor, id string) {
	t.Helper()
	ctx := t.Context()
	outcomes := make(chan error, 2)
	for _, text := range []string{"Concurrent first", "Concurrent second"} {
		go func() {
			_, err := store.UpdateReviewNote(ctx, editor, id, history.NoteUpdate{Text: text, ExpectedVersion: 2})
			outcomes <- err
		}()
	}
	var saved, conflicts int
	for range 2 {
		err := <-outcomes
		switch {
		case err == nil:
			saved++
		case errors.Is(err, ErrNoteConflict):
			conflicts++
		default:
			t.Fatalf("concurrent edit failed: %v", err)
		}
	}
	if saved != 1 || conflicts != 1 {
		t.Fatalf("concurrent version writes: saved=%d conflicts=%d", saved, conflicts)
	}
}

func checkCanonicalNoteExport(t *testing.T, before, after export.Cut, first, updated history.ReviewNote) {
	t.Helper()
	if after.Initial != before.Initial || after.Final != before.Final ||
		after.Boundary.EventSeq != before.Boundary.EventSeq || after.Boundary.Revision != before.Boundary.Revision || after.Boundary.Status != before.Boundary.Status ||
		after.Boundary.ReviewSeq <= before.Boundary.ReviewSeq || after.Review == nil || after.Review.Review != after.Boundary.ReviewSeq || len(after.Review.Changes) != 2 {
		t.Fatalf("note edit changed the canonical export: %+v", after.Boundary)
	}
	if len(before.Review.NoteVersions) != 1 || len(after.Review.NoteVersions) != 3 ||
		before.Review.NoteVersions[0] != first || after.Review.NoteVersions[0] != first || after.Review.NoteVersions[1] != updated ||
		after.Review.NoteVersions[2] != after.Review.Notes[0] || after.Summary.NoteCount != 1 ||
		after.Review.NoteVersions[2].Seq > after.Boundary.ReviewSeq {
		t.Fatal("export lost original note metadata or the final review boundary")
	}
}
