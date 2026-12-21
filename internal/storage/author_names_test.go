package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"go.uber.org/zap"
)

func TestEventTimeAuthors(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openCanonicalMigrationDB(t, driver))
			actor, client := executionFixture(t, store)
			start := startNamedRun(t, store, actor, client, 0)
			renameAuthor(t, store, actor, "Sam")
			checkRunAuthorCut(t, store, actor, start.EventSeq, "Creator")
			checkActiveAuthor(t, store, actor)
			renameAuthor(t, store, actor, "Casey <猫>")
			checkActiveAuthor(t, store, actor)

			// Remove the additive field to simulate a start written by an older server.
			removeStoredAuthor(t, store, actor, client, start)
			checkActiveAuthor(t, store, actor)
			checkRunAuthorCut(t, store, actor, start.EventSeq, "Creator")
			checkSyncRunAuthor(t, store, actor, client, "Creator")

			if _, err := store.StopRun(t.Context(), actor, start.ID, StopRunRequest{Command: executionCommandFor(client)}); err != nil {
				t.Fatal(err)
			}
			next := startNamedRun(t, store, actor, client, 0)
			renameAuthor(t, store, actor, "Later")
			closed, _, err := store.CloseRoom(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			first := authorFeed(t, store, actor, history.Query{Limit: 1})
			if !first.HasMore || first.Items[0].Run.RunID != start.ID || runName(t, first.Items[0].Run) != "Creator" {
				t.Fatal("first run lost its original name or cursor")
			}
			second := authorFeed(t, store, actor, history.Query{Limit: 1, After: first.Next.Revision, AfterEvent: first.Next.EventSeq})
			if second.HasMore || second.Through != closed.FinalEventSeq || second.Items[0].Run.RunID != next.ID ||
				runName(t, second.Items[0].Run) != "Casey <猫>" {
				t.Fatal("second run lost its name, result or cursor")
			}
			checkSyncRunAuthor(t, store, actor, client, "Creator")
			checkRunAuthorCut(t, store, actor, start.EventSeq, "Creator")
			var stored string
			if err := store.db.QueryRowContext(t.Context(), "SELECT payload FROM room_events WHERE room_id=$1 AND seq=$2", start.RoomID, start.EventSeq).
				Scan(&stored); err != nil || strings.Contains(stored, "author_display_name") {
				t.Fatal("old journal payload was modified", err)
			}
		})
	}
}

func removeStoredAuthor(t *testing.T, store *Rooms, actor collaboration.Actor, client string, start namedRun) {
	t.Helper()
	state, err := store.ReadSync(t.Context(), actor, client, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(state.Events[0].Payload, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "author_display_name")
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_events SET payload=$1 WHERE event_type='execution.started' AND seq=$2 AND room_id=$3",
		string(raw), start.EventSeq, start.RoomID); err != nil {
		t.Fatal(err)
	}
}

type namedRun struct {
	ID, RoomID string
	EventSeq   int64
}

func startNamedRun(t *testing.T, store *Rooms, actor collaboration.Actor, client string, rev int64) namedRun {
	t.Helper()
	ctx := t.Context()
	state, err := store.readAccount(ctx, store.db, actor)
	if err != nil {
		t.Fatal(err)
	}
	start, err := store.StartRun(ctx, actor, StartRunRequest{
		Command: executionCommandFor(client), EventSeq: state.Document.EventSeq, Revision: rev, Language: "python",
	})
	if err != nil {
		t.Fatal(err)
	}
	return namedRun{ID: start.RunID, RoomID: state.Room.ID, EventSeq: state.Document.EventSeq + 1}
}

func renameAuthor(t *testing.T, store *Rooms, actor collaboration.Actor, name string) {
	t.Helper()
	if _, err := store.RenameParticipant(t.Context(), actor, name); err != nil {
		t.Fatal(err)
	}
}

func serializedName(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return displayNameFromPayload(t, raw)
}

func displayNameFromPayload(t *testing.T, raw []byte) string {
	t.Helper()
	var name struct {
		Value string `json:"author_display_name"`
	}
	if err := json.Unmarshal(raw, &name); err != nil {
		t.Fatal(err)
	}
	return name.Value
}

func authorFeed(t *testing.T, store *Rooms, actor collaboration.Actor, q history.Query) FeedPage {
	t.Helper()
	q.View = history.FeedView
	page, err := store.ReviewHistory(t.Context(), actor, q)
	if err != nil {
		t.Fatal(err)
	}
	if result := page.(FeedPage); len(result.Items) > 0 {
		return result
	}
	t.Fatal("empty history feed")
	return FeedPage{}
}

func runName(t *testing.T, run *HistoryRun) string {
	t.Helper()
	if run == nil {
		t.Fatal("missing history run")
	}
	return serializedName(t, run)
}

func checkRunAuthorCut(t *testing.T, store *Rooms, actor collaboration.Actor, seq int64, want string) {
	t.Helper()
	run := authorFeed(t, store, actor, history.Query{Through: &seq, Limit: 1}).Items[0].Run
	if got := runName(t, run); got != want || run.Result != nil || run.Revision != 0 {
		t.Fatalf("run at its start: name %q, want %q, revision %d, has result %t", got, want, run.Revision, run.Result != nil)
	}
}

func checkActiveAuthor(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	boot, _, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, collaboration.ExecutionProtocol)
	if err != nil {
		t.Fatal(err)
	}
	if got := serializedName(t, boot.Execution.ActiveRun); got != "Creator" {
		t.Fatalf("active run author: got %q, want Creator", got)
	}
}

func checkSyncRunAuthor(t *testing.T, store *Rooms, actor collaboration.Actor, client, want string) {
	t.Helper()
	page, err := store.ReadSync(t.Context(), actor, client, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := displayNameFromPayload(t, page.Events[0].Payload); got != want {
		t.Fatalf("sync start author: got %q, want %q", got, want)
	}
}

func TestEditGroupEventTimeAuthor(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openCanonicalMigrationDB(t, driver))
			actor, client := executionFixture(t, store)
			ctx := t.Context()
			req := editRequest(client, `[[0,"`+strings.Repeat("a", 1600)+`"]]`)
			req.ProtocolVersion = collaboration.ExecutionProtocol
			req.Updates = append(req.Updates, collaboration.Edit{Changes: []byte(`[1600,[0,"b"]]`), InputKind: "typing"})
			reply, err := collaboration.NewService(store).PushBatch(ctx, actor, req)
			if err != nil {
				t.Fatal(err)
			}
			renameAuthor(t, store, actor, "New name")
			pending := authorFeed(t, store, actor, history.Query{Limit: 10, Through: &reply.EventSeq}).Items[0].Open
			if pending == nil || pending.LastRevision != 2 || serializedName(t, pending) != "Creator" {
				t.Fatal("pending group lost its first edit author")
			}

			guest := collaboration.Actor{Alias: actor.Alias, Token: access.Hash("guest-" + actor.Alias)}
			if _, err := store.Join(ctx, JoinInput{Alias: guest.Alias, DisplayName: "Creator", Token: guest.Token}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ReviewHistory(ctx, guest, history.Query{View: history.FeedView, Limit: 10}); !errors.Is(err, access.ErrReviewerRequired) {
				t.Fatalf("guest history access: %v", err)
			}
			if _, _, err := store.CloseRoom(ctx, actor); err != nil {
				t.Fatal(err)
			}
			cfg := config.Archive{Events: true, StepsPerSweep: 1, BlockBytes: 2048, BlockEvents: 4, MinSavingsPercent: 15}
			drainArchive(t, store, cfg)
			state, err := store.readAccount(ctx, store.db, actor)
			if err != nil {
				t.Fatal(err)
			}
			if countArchive(t, store.db, countBlocks, state.Room.ID) == 0 {
				t.Fatal("fixture did not archive accepted edits")
			}
			group := authorFeed(t, store, actor, history.Query{Limit: 1}).Items[0].Group
			if group == nil || serializedName(t, group) != "Creator" {
				t.Fatal("sealed archived group lost its first edit author")
			}
		})
	}
}

func TestAuthorNamesOnLongFeed(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openCanonicalMigrationDB(t, driver))
			actor, client := executionFixture(t, store)
			const revisions = 1024
			const renamedAt = revisions - 7
			seedAuthorGroups(t, store, actor, client, revisions, renamedAt)
			renameAuthor(t, store, actor, "After the edits")
			first := authorFeed(t, store, actor, history.Query{After: renamedAt - 2, Limit: 5})
			if !first.HasMore || len(first.Items) != 5 {
				t.Fatal("expected a full page and a continuation")
			}
			next := authorFeed(t, store, actor, history.Query{After: first.Next.Revision, AfterEvent: first.Next.EventSeq, Limit: 5})
			if next.HasMore || len(next.Items) != 4 {
				t.Fatal("expected exactly four groups on the second page")
			}
			for _, item := range append(first.Items, next.Items...) {
				group := item.Group
				if group == nil {
					t.Fatal("expected a sealed edit group")
				}
				want := "Creator"
				if group.FirstRevision > renamedAt {
					want = "New name"
				}
				if got := serializedName(t, group); got != want {
					t.Fatalf("group %d: name %q, want %q", group.FirstRevision, got, want)
				}
			}
		})
	}
}

func seedAuthorGroups(t *testing.T, store *Rooms, actor collaboration.Actor, client string, revisions, renamedAt int) {
	t.Helper()
	svc := collaboration.NewService(store)
	for i := range revisions {
		if i == renamedAt {
			renameAuthor(t, store, actor, "New name")
		}
		req := editRequest(client, `[[0,"x"]]`)
		req.ProtocolVersion = collaboration.ExecutionProtocol
		req.BaseRevision = int64(i)
		req.Updates[0].InputKind = "paste"
		if i > 0 {
			req.Updates[0].Changes = json.RawMessage(fmt.Sprintf(`[%d,[0,"x"]]`, i))
		}
		if _, err := svc.PushBatch(t.Context(), actor, req); err != nil {
			t.Fatal(err)
		}
	}
}
