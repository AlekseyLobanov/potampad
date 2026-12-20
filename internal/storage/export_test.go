package storage

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"go.uber.org/zap"
)

func TestPortableExportContract(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			ctx := t.Context()
			in := roomInput("export-" + newUUID(time.Now()))
			if _, err := store.Create(ctx, in); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			edits := collaboration.NewService(store)
			_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			batch := editRequest(client, `[[0,"😀"]]`)
			if _, err := edits.PushBatch(ctx, actor, batch); err != nil {
				t.Fatal(err)
			}
			cut, err := store.ReadExport(ctx, actor)
			if err != nil || cut.Pending == nil || cut.Final.Text != "😀" {
				t.Fatalf("open export: %+v %v", cut.Boundary, err)
			}
			checkClosedExport(t, store, edits, actor, client, in.ReviewerDigest)
			checkConcurrentExport(t, store)
		})
	}
}

func checkClosedExport(t *testing.T, store *Rooms, edits *collaboration.Service, actor collaboration.Actor, client string, reviewer access.Digest) {
	t.Helper()
	ctx := t.Context()
	changed := editRequest(client, `[[2,"x","y"]]`)
	changed.BaseRevision = 1
	if _, err := edits.PushBatch(ctx, actor, changed); err != nil {
		t.Fatal(err)
	}
	if _, err := edits.Rename(ctx, actor, "Taylor"); err != nil {
		t.Fatal(err)
	}
	if _, err := edits.SetLanguage(ctx, actor, "go", 4); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CloseRoom(ctx, actor); err != nil {
		t.Fatal(err)
	}
	late := access.Hash("reader-" + actor.Alias)
	if _, err := store.Join(ctx, JoinInput{Alias: actor.Alias, DisplayName: "Late Reviewer", Token: late, Reviewer: &reviewer}); err != nil {
		t.Fatal(err)
	}
	cut, err := store.ReadExport(ctx, collaboration.Actor{Alias: actor.Alias, Token: late})
	if err != nil {
		t.Fatal(err)
	}
	if cut.Boundary.Status != "closed" || cut.Pending != nil || len(cut.Groups) != 2 || len(cut.Participants) != 1 ||
		cut.Participants[0].DisplayNameAtCut != "Taylor" || cut.Final.Text != "x\ny" || cut.Final.Language != "go" {
		t.Fatalf("wrong closed export: %+v", cut)
	}
	checkPortableExport(t, cut)
}

func checkPortableExport(t *testing.T, cut export.Cut) {
	t.Helper()
	units := utf16.Encode([]rune(cut.Initial.Text))
	for _, event := range cut.Events {
		for _, update := range event.Updates {
			for _, op := range slices.Backward(update.Changes) {
				next := append([]uint16(nil), units[:op.From]...)
				next = append(next, utf16.Encode([]rune(op.Insert))...)
				units = append(next, units[op.To:]...)
			}
		}
	}
	if replay := string(utf16.Decode(units)); replay != cut.Final.Text {
		t.Fatalf("replayed %q, want %q", replay, cut.Final.Text)
	}
	var encoded bytes.Buffer
	if err := export.Write(t.Context(), &encoded, cut); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encoded.String(), "Late Reviewer") || strings.Contains(encoded.String(), "token_hash") {
		t.Fatal("late reviewer or token information in export")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := export.Write(cancelled, &encoded, cut); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func checkConcurrentExport(t *testing.T, store *Rooms) {
	t.Helper()
	ctx := t.Context()
	in := roomInput("cut-race-" + newUUID(time.Now()))
	if _, err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(ctx, actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	type readResult struct {
		cut export.Cut
		err error
	}
	result := make(chan readResult, 1)
	go func() { cut, err := store.ReadExport(ctx, actor); result <- readResult{cut, err} }()
	edits := collaboration.NewService(store)
	if _, err := edits.PushBatch(ctx, actor, editRequest(client, `[[0,"😀"]]`)); err != nil {
		t.Fatal(err)
	}
	snapshot := <-result
	if snapshot.err != nil {
		t.Fatal(snapshot.err)
	}
	cut := snapshot.cut
	if cut.Boundary.Revision != cut.Final.Revision || cut.Boundary.EventSeq != int64(len(cut.Events)) {
		t.Fatalf("mixed concurrent export cut: %+v", cut.Boundary)
	}
	checkPortableExport(t, cut)
}
