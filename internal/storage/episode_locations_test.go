package storage

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestEpisodeLocationsAtPinnedAndArchivedCuts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("episode-spatial")
			if _, err := store.Create(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
			_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
			if err != nil {
				t.Fatal(err)
			}
			service := collaboration.NewService(store)
			first := editRequest(client, `[[0,"top","1","2","3","4","5","6","bottom"]]`)
			first.Updates[0].InputKind = "paste"
			first.Updates = append(first.Updates,
				collaboration.Edit{Changes: []byte(`[22,[0,"a"]]`), InputKind: "typing"},
				collaboration.Edit{Changes: []byte(`[[0,"b"],23]`), InputKind: "typing"},
				collaboration.Edit{Changes: []byte(`[1,[0,"😀"],23]`), InputKind: "typing"})
			if _, err := service.PushBatch(t.Context(), actor, first); err != nil {
				t.Fatal(err)
			}
			checkEpisodeCuts(t, store, actor, client)
		})
	}
}

func checkEpisodeCuts(t *testing.T, store *Rooms, actor collaboration.Actor, client string) {
	t.Helper()
	ctx := t.Context()
	query := history.Query{View: history.ReviewListView, Detail: "episodes", Filter: "edit", Limit: 10, ListVersion: true}
	read := func(q history.Query) ReviewPage {
		t.Helper()
		value, err := store.ReviewHistory(ctx, actor, q)
		if err != nil {
			t.Fatal(err)
		}
		return value.(ReviewPage)
	}
	first := read(query)
	assertEpisodeRanges(t, first, [][2]int64{{3, 4}, {1, 2}})
	query.Through, query.ThroughReview = &first.Event, &first.Review
	query.AnchorItem = "2"
	if anchor := read(query); !anchor.AnchorFound || anchor.ListVersion != first.ListVersion {
		t.Fatal("pinned anchor or list version changed")
	}
	query.AnchorItem = ""
	store.ConfigureAnalyticsCache(cacheFixtureConfig(true))
	if cached := read(query); !reflect.DeepEqual(first, cached) {
		t.Fatal("cache changed the pinned list")
	}
	// Push past the archive read page boundary, then jump back to the top.
	service := collaboration.NewService(store)
	size := 26
	for start := int64(4); start < archiveReadRevisions; {
		batch := editRequest(client, `[]`)
		batch.BaseRevision, batch.Updates = start, nil
		for range min(int64(40), archiveReadRevisions-start) {
			batch.Updates = append(batch.Updates, collaboration.Edit{Changes: json.RawMessage(fmt.Sprintf(`[%d,[0,"x"]]`, size)), InputKind: "typing"})
			size++
		}
		if _, err := service.PushBatch(ctx, actor, batch); err != nil {
			t.Fatal(err)
		}
		start += int64(len(batch.Updates))
	}
	last := editRequest(client, fmt.Sprintf(`[[0,"z"],%d]`, size))
	last.BaseRevision = archiveReadRevisions
	if _, err := service.PushBatch(ctx, actor, last); err != nil {
		t.Fatal(err)
	}
	if pinned := read(query); !reflect.DeepEqual(first, pinned) {
		t.Fatal("advancing head changed the pinned list")
	}
	head := query
	head.Through, head.ThroughReview = nil, nil
	current := read(head)
	if current.Items[0].Episode.FirstRevision != archiveReadRevisions+1 {
		t.Fatal("distant final edit merged across the archive page boundary")
	}
	if pinned := read(query); !reflect.DeepEqual(first, pinned) {
		t.Fatal("reading an old cut after the advancing cache changed the list")
	}
	if cached := read(head); !reflect.DeepEqual(current, cached) {
		t.Fatal("reading an older cut displaced the newer projection")
	}
	store.ConfigureAnalyticsCache(cacheFixtureConfig(false))
	if cold := read(head); !reflect.DeepEqual(current, cold) {
		t.Fatal("incremental replay differs from full replay")
	}
	if _, _, err := store.CloseRoom(ctx, actor); err != nil {
		t.Fatal(err)
	}
	closed := read(head)
	drainArchive(t, store, config.Archive{
		Events: true, Snapshots: true, StepsPerSweep: 1,
		BlockBytes: 16384, BlockEvents: 4, SnapshotMinBytes: 1, MinSavingsPercent: 1,
	})
	if archived := read(head); !reflect.DeepEqual(closed, archived) {
		t.Fatal("archive changed episode projection")
	}
	if pinned := read(query); !reflect.DeepEqual(first, pinned) {
		t.Fatal("archive changed the pinned episode projection")
	}
}

func assertEpisodeRanges(t *testing.T, page ReviewPage, expected [][2]int64) {
	t.Helper()
	ranges := make([][2]int64, 0, len(page.Items))
	for _, item := range page.Items {
		if item.Episode == nil {
			t.Fatal("expected episodes")
		}
		ranges = append(ranges, [2]int64{item.Episode.FirstRevision, item.Episode.LastRevision})
	}
	if !reflect.DeepEqual(ranges, expected) {
		t.Fatalf("episode ranges %v, want %v", ranges, expected)
	}
}

func TestEpisodeSpatialCoverage(t *testing.T) {
	// Every revision belongs to exactly one episode.
	store, actor := seedEpisodeListBenchmark(t, "sqlite", 50)
	query := history.Query{View: history.ReviewListView, Detail: "episodes", Filter: "edit", Limit: 100}
	raw, err := store.ReviewHistory(t.Context(), actor, query)
	if err != nil {
		t.Fatal(err)
	}
	page := raw.(ReviewPage)
	if len(page.Items) < 3 {
		t.Fatal("expected several spatial episodes")
	}
	for i := 1; i < len(page.Items); i++ {
		if page.Items[i-1].Episode.FirstRevision != page.Items[i].Episode.LastRevision+1 {
			t.Fatal("missing or overlapping revisions")
		}
	}
}
