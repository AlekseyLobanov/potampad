package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestEditContract(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, scenario := range []string{"canonical retry and stale base", "metadata and revision floors", "rollback after an intermediate snapshot"} {
				t.Run(scenario, func(t *testing.T) {
					db := openRoomContractDB(t, driver)
					store := NewRooms(driver, zap.NewNop(), db)
					svc := collaboration.NewService(store)
					in := roomInput("edits-" + newUUID(time.Now()))
					if _, err := store.Create(t.Context(), in); err != nil {
						t.Fatal(err)
					}
					owner := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
					guest := collaboration.Actor{Alias: in.Alias, Token: access.Hash("guest-edit-" + in.Alias)}
					if _, err := store.Join(t.Context(), JoinInput{Alias: in.Alias, DisplayName: "Guest", Token: guest.Token}); err != nil {
						t.Fatal(err)
					}
					switch scenario {
					case "canonical retry and stale base":
						checkEdits(t, store, svc, owner, guest)
					case "metadata and revision floors":
						checkEdits(t, store, svc, owner, guest)
						checkEditMetadata(t, store, svc, owner, guest)
					case "rollback after an intermediate snapshot":
						checkEditRollback(t, store, svc, db)
					}
				})
			}
		})
	}
}

func editRequest(client, changes string) collaboration.BatchRequest {
	return collaboration.BatchRequest{
		ProtocolVersion: 1, ClientID: client, BatchID: newUUID(time.Now()),
		Updates: []collaboration.Edit{{Changes: json.RawMessage(changes), InputKind: "typing"}},
	}
}

func checkEdits(t *testing.T, store *Rooms, svc *collaboration.Service, owner, guest collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	_, ownerClient, err := store.Bootstrap(ctx, owner.Alias, owner.Token)
	if err != nil {
		t.Fatal(err)
	}
	_, guestClient, err := store.Bootstrap(ctx, guest.Alias, guest.Token)
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.PushBatch(ctx, owner, editRequest(ownerClient, `[[0,"A😀"]]`))
	if err != nil || first.LastRevision != 1 || first.EventSeq != 2 {
		t.Fatalf("first update: %+v %v", first, err)
	}
	req := editRequest(guestClient, `[[0,"b"]]`)
	second, err := svc.PushBatch(ctx, guest, req)
	if err != nil || second.OriginalBaseRevision != 0 || second.BaseRevision != 1 || second.LastRevision != 2 || second.EventSeq != 3 {
		t.Fatalf("rebased update: %+v %v", second, err)
	}
	checkBatchRetry(t, svc, guest, req, second)
	checkCanonicalHead(t, svc, owner, guest, guestClient)
}

func checkBatchRetry(t *testing.T, svc *collaboration.Service, guest collaboration.Actor, req collaboration.BatchRequest, second collaboration.Receipt) {
	t.Helper()
	ctx := t.Context()
	req.Updates[0].Changes = json.RawMessage(` [ [ 0, "b" ] ] `)
	retry, err := svc.PushBatch(ctx, guest, req)
	if err != nil || retry != second {
		t.Fatalf("retry changed receipt: %+v %v", retry, err)
	}
	if fetched, err := svc.Receipt(ctx, guest, req.ClientID, req.BatchID); err != nil || fetched != second {
		t.Fatalf("read receipt: %+v %v", fetched, err)
	}
	req.Updates[0].Changes = json.RawMessage(`[[0,"c"]]`)
	if _, err := svc.PushBatch(ctx, guest, req); !errors.Is(err, collaboration.ErrIdempotencyConflict) {
		t.Fatalf("changed duplicate: %v", err)
	}
}

func checkCanonicalHead(t *testing.T, svc *collaboration.Service, owner, guest collaboration.Actor, guestClient string) {
	t.Helper()
	ctx := t.Context()
	future := editRequest(guestClient, `[[0,"f"]]`)
	future.BaseRevision = 3
	if _, err := svc.PushBatch(ctx, guest, future); !errors.Is(err, collaboration.ErrStaleRevision) {
		t.Fatalf("future base accepted: %v", err)
	}
	if _, err := svc.PushBatch(ctx, owner, editRequest(guestClient, `[[0,"f"]]`)); !errors.Is(err, access.ErrClientForbidden) {
		t.Fatalf("foreign editor client used for push: %v", err)
	}
	head, err := svc.Document(ctx, guest)
	if err != nil || head.Text != "A😀b" || head.Revision != 2 || head.EventSeq != 3 {
		t.Fatalf("unexpected head: %+v %v", head, err)
	}
	page, err := svc.Sync(ctx, guest, guestClient, 1, 100)
	if err != nil || page.HasMore || len(page.Events) != 2 || page.Events[0].EventSeq != 2 || page.Events[1].EventSeq != 3 ||
		strings.Contains(string(page.Events[1].Payload), "input_kind") {
		t.Fatalf("guest sync exposed private edit details or had gaps: %+v %v", page, err)
	}
}

func checkEditMetadata(t *testing.T, store *Rooms, svc *collaboration.Service, owner, guest collaboration.Actor) {
	t.Helper()
	ctx := t.Context()
	_, client, err := store.Bootstrap(ctx, guest.Alias, guest.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Sync(ctx, guest, client, 2, 100); !errors.Is(err, collaboration.ErrBeforeJoin) {
		t.Fatalf("sync leaked history below floor: %v", err)
	}
	head, err := svc.SetLanguage(ctx, owner, "go", 3)
	if err != nil || head.Revision != 2 || head.EventSeq != 4 || head.Language != "go" {
		t.Fatalf("language event: %+v %v", head, err)
	}
	if _, err := svc.SetLanguage(ctx, owner, "python", 3); !errors.Is(err, collaboration.ErrStateConflict) {
		t.Fatalf("stale metadata accepted: %v", err)
	}
	renamed, err := svc.Rename(ctx, guest, "Taylor")
	if err != nil || renamed.EventSeq != 5 || renamed.DisplayName != "Taylor" {
		t.Fatalf("rename event: %+v %v", renamed, err)
	}
	page, err := svc.Sync(ctx, guest, client, 3, 1)
	if err != nil || !page.HasMore || page.NextEventSeq != 4 || page.HeadRevision != 2 || page.HeadEventSeq != 5 ||
		len(page.Events) != 1 || page.Events[0].Type != "document.language_changed" {
		t.Fatalf("metadata page: %+v %v", page, err)
	}
}

func checkEditRollback(t *testing.T, store *Rooms, svc *collaboration.Service, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	in := roomInput("snapshots-" + newUUID(time.Now()))
	in.Policy.History.SnapshotEveryRevisions = 1
	created, err := store.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(ctx, in.Alias, in.SessionDigest)
	if err != nil {
		t.Fatal(err)
	}
	req := editRequest(client, `[[0,"😀"]]`)
	req.Updates = append(req.Updates, collaboration.Edit{Changes: json.RawMessage(`[1,[1]]`)})
	if _, err := svc.PushBatch(ctx, actor, req); !errors.Is(err, collaboration.ErrInvalidChanges) {
		t.Fatalf("batch splitting a surrogate pair: %v", err)
	}
	var snapshots int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM snapshots WHERE room_id=$1", created.ID).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("partial snapshot survived rollback: %d %v", snapshots, err)
	}
	req.Updates[1].Changes = json.RawMessage(`[2,[0,"next"]]`)
	receipt, err := svc.PushBatch(ctx, actor, req)
	if err != nil || receipt.LastRevision != 2 || receipt.EventSeq != 2 {
		t.Fatalf("retry after rollback: %+v %v", receipt, err)
	}
	var text string
	if err := db.QueryRowContext(ctx, "SELECT content FROM snapshots WHERE room_id=$1 AND revision=1", created.ID).Scan(&text); err != nil || text != "😀" {
		t.Fatalf("intermediate revision snapshot: %q %v", text, err)
	}
}
