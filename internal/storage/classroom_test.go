package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"

	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomCreate(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomCreate(t, driver) })
	}
}

func checkClassroomCreate(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Exam", Notes: "private"})
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"print('😀')\n", "# Вариант B 😀\nx=2\n"} {
		checkClassroomSeed(t, store, db, group, content)
	}
	normal, err := store.Create(t.Context(), roomInput("ordinary-classroom"))
	if err != nil {
		t.Fatal(err)
	}
	var extensions int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_extensions WHERE room_id=$1", normal.ID).Scan(&extensions); err != nil || extensions != 0 {
		t.Fatalf("ordinary extension %d, %v", extensions, err)
	}
}

func checkClassroomSeed(t *testing.T, store *Rooms, db *sql.DB, group RoomGroup, content string) {
	t.Helper()
	actor := Principal{Kind: PrincipalAdmin}
	in := ManagedRoomInput{GroupID: &group.ID, Title: "Variant 😀", Notes: "private notes", Content: content, Language: "python", Policy: settings.DefaultPolicy()}
	key := newUUID(time.Now())
	room, err := store.CreateManagedRoom(t.Context(), actor, key, in)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := store.CreateManagedRoom(t.Context(), actor, key, in)
	if err != nil || replay.ID != room.ID {
		t.Fatalf("retry = %+v, %v", replay, err)
	}
	in.Content += "# changed"
	if _, err := store.CreateManagedRoom(t.Context(), actor, key, in); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different request = %v", err)
	}
	var text string
	var units, revision int64
	if err := db.QueryRowContext(t.Context(), "SELECT content,length_utf16,revision FROM document_heads WHERE room_id=$1", room.ID).Scan(&text, &units, &revision); err != nil {
		t.Fatal(err)
	}
	if text != content || revision != 0 || units != int64(len([]rune(content))+1) {
		t.Fatalf("initial %q, units %d, revision %d", text, units, revision)
	}
	var snapshot string
	if err := db.QueryRowContext(t.Context(), "SELECT content FROM snapshots WHERE room_id=$1 AND revision=0", room.ID).Scan(&snapshot); err != nil || snapshot != content {
		t.Fatalf("snapshot = %q, %v", snapshot, err)
	}
	tx, err := store.beginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cut := historyCut{event: 1, revision: 0, state: RoomAccess{Room: Room{ID: room.ID, Status: "open"}, Document: Document{Revision: 0, Text: content}}}
	replayed, _, replayErr := readRevisionAndSuffix(t.Context(), tx, room.ID, false, 0, 0)
	if replayErr != nil || replayed != content {
		t.Fatalf("snapshot replay %q %v", replayed, replayErr)
	}
	initial, err := reviewRevision(t.Context(), tx, cut, 0, nil)
	_ = tx.Rollback()
	if err != nil || initial.Text != content || initial.Revision != 0 {
		t.Fatalf("replay initial = %+v, %v", initial, err)
	}
	var participants, sessions, grants int
	for query, target := range map[string]*int{"SELECT COUNT(*) FROM participants WHERE room_id=$1": &participants, "SELECT COUNT(*) FROM sessions WHERE room_id=$1": &sessions, "SELECT COUNT(*) FROM reviewer_grants WHERE room_id=$1": &grants} {
		if err := db.QueryRowContext(t.Context(), query, room.ID).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	if participants+sessions+grants != 0 {
		t.Fatal("management created room identity or grant")
	}
}

func TestClassroomMetadata(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomMetadata(t, driver) })
	}
}

func checkClassroomMetadata(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Exam"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{Title: "Variant", Notes: "private", GroupID: &group.ID, Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.GetManagedRoom(t.Context(), room.ID)
	if err != nil || got.Title != "Variant" || got.Summary.Revision != 0 {
		t.Fatalf("managed read %+v %v", got, err)
	}
	page, err := store.ListManagedRooms(t.Context(), ClassroomPage{Limit: 2, GroupID: group.ID})
	if err != nil || len(page) != 1 {
		t.Fatalf("rooms %+v %v", page, err)
	}
	summary, err := store.RoomGroupSummary(t.Context(), group.ID)
	if err != nil || summary.Total != 1 || summary.Statuses["waiting"] != 1 {
		t.Fatalf("summary %+v %v", summary, err)
	}
	notes := "changed after close"
	if _, err := db.ExecContext(t.Context(), "UPDATE rooms SET status='closed',closed_at=$2,final_revision=0,final_event_seq=1 WHERE id=$1", room.ID, store.timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	metadata, err := store.PatchManagedMetadata(t.Context(), actor, room.ID, MetadataPatch{ExpectedVersion: 1, Notes: &notes})
	if err != nil || metadata.Notes != notes || metadata.Version != 2 {
		t.Fatalf("metadata %+v %v", metadata, err)
	}
	if _, err := store.PatchManagedMetadata(t.Context(), actor, room.ID, MetadataPatch{ExpectedVersion: 1, Notes: &notes}); !errors.Is(err, ErrClassroomVersion) {
		t.Fatalf("stale patch %v", err)
	}
	var seq int64
	if err := db.QueryRowContext(t.Context(), "SELECT event_seq FROM document_heads WHERE room_id=$1", room.ID).Scan(&seq); err != nil || seq != 1 {
		t.Fatalf("event seq %d %v", seq, err)
	}
	checkClassroomGroupPatch(t, store, group)
}

func checkClassroomGroupPatch(t *testing.T, store *Rooms, group RoomGroup) {
	t.Helper()
	actor := Principal{Kind: PrincipalAdmin}
	title := "Updated group"
	patch := MetadataPatch{ExpectedVersion: 1, Title: &title}
	updated, err := store.PatchRoomGroup(t.Context(), actor, group.ID, GroupPatch{MetadataPatch: patch, ExpiresAt: OptionalTime{Set: true}})
	if err != nil || updated.Version != 2 || updated.ExpiresAt != nil {
		t.Fatalf("group patch %+v %v", updated, err)
	}
	groups, err := store.ListRoomGroups(t.Context(), ClassroomPage{Limit: 2})
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups %+v %v", groups, err)
	}
}

func TestClassroomValidationAndReceipts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomValidationAndReceipts(t, driver) })
	}
}

func checkClassroomValidationAndReceipts(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	now := time.Now().UTC()
	later := now.Add(time.Hour)
	invalidEnd := now.Add(-time.Hour)
	tinyBegin := now.Truncate(time.Microsecond)
	tinyEnd := tinyBegin.Add(time.Nanosecond)
	cases := []ManagedRoomInput{
		{Title: "ok", Notes: strings.Repeat("x", maxNotesBytes+1)},
		{Title: strings.Repeat("😀", maxTitleRunes+1)},
		{Title: "ok", Content: "\xff"},
		{Title: "ok", Content: "a\r\nb"},
		{Title: "ok", Content: "a\x00b"},
		{Title: "ok", BeginAt: &now},
		{Title: "ok", EndAt: &later},
		{Title: "ok", BeginAt: &now, EndAt: &invalidEnd},
		{BeginAt: &tinyBegin, EndAt: &tinyEnd},
		{Title: "ok", TimeLimitMS: new(int64(0))},
		{Title: "ok", TimeLimitMS: new(maxTimeLimitMS + 1)},
		{Title: "ok", MaxUsers: new(0)},
		{Title: "ok", MaxUsers: new(33)},
		{Title: "ok", Language: "unknown"},
		{Title: "ok", GroupID: new("not-an-id")},
	}
	for i, in := range cases {
		in.Policy = settings.DefaultPolicy()
		if _, err := store.CreateManagedRoom(t.Context(), actor, newUUID(now), in); !errors.Is(err, collaboration.ErrInvalidRequest) {
			t.Fatalf("case%d: %v", i, err)
		}
	}
	for _, in := range []ManagedRoomInput{{Title: "ok", Runtime: "python-base"}, {Title: "ok", Prelude: "pass"}, {Title: "ok", Postlude: "pass"}} {
		in.Policy = settings.DefaultPolicy()
		if _, err := store.CreateManagedRoom(t.Context(), actor, newUUID(now), in); !errors.Is(err, ErrRuntimeUnavailable) {
			t.Fatalf("runtime %v", err)
		}
	}
	key := newUUID(now)
	input := ManagedRoomInput{Title: "corrected", Policy: settings.DefaultPolicy()}
	if _, err := store.CreateManagedRoom(t.Context(), actor, "invalid", input); !errors.Is(err, collaboration.ErrInvalidRequest) {
		t.Fatalf("invalid key %v", err)
	}
	if _, err := store.CreateManagedRoom(t.Context(), Principal{}, key, input); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("missing actor %v", err)
	}
	token, raw, err := store.CreateAPIToken(t.Context(), "operator", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	api := Principal{Kind: PrincipalAPI, ID: token.ID}
	ctx := WithManagementCredential(t.Context(), raw)
	created, err := store.CreateManagedRoom(ctx, api, key, input)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateManagedRoom(t.Context(), actor, key, input)
	if err != nil || other.ID == created.ID {
		t.Fatalf("principal scope %+v %v", other, err)
	}
	if err := store.ChangeAPIToken(t.Context(), token.ID, new(true), now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateManagedRoom(ctx, api, key, input); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("revoked replay %v", err)
	}
	if _, err := store.PatchManagedMetadata(ctx, api, created.ID, MetadataPatch{ExpectedVersion: 1, Notes: new("changed")}); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("revoked patch %v", err)
	}
}

func TestClassroomReviewerMetadata(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomReviewerMetadata(t, driver) })
	}
}

func checkClassroomReviewerMetadata(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	in := roomInput("private-metadata")
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := collaboration.Actor{Alias: room.Alias, Token: in.SessionDigest}
	metadata, err := store.ReviewerMetadata(t.Context(), reviewer)
	if err != nil || metadata.Version != 0 {
		t.Fatalf("initial metadata %+v %v", metadata, err)
	}
	metadata, err = store.PatchReviewerMetadata(t.Context(), reviewer, MetadataPatch{ExpectedVersion: 0, Title: new("Private title"), Notes: new("Private notes")})
	if err != nil || metadata.Version != 1 {
		t.Fatalf("reviewer patch %+v %v", metadata, err)
	}
	guestToken := access.Hash("synthetic-guest")
	if _, err := store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "Student", Token: guestToken}); err != nil {
		t.Fatal(err)
	}
	guest := collaboration.Actor{Alias: room.Alias, Token: guestToken}
	if _, err := store.ReviewerMetadata(t.Context(), guest); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("student read %v", err)
	}
	if _, err := store.PatchReviewerMetadata(t.Context(), guest, MetadataPatch{ExpectedVersion: 1, Notes: new("intrusion")}); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("student write %v", err)
	}
	delegatedToken := access.Hash("synthetic-delegate")
	if _, err := store.DelegateReview(t.Context(), room.ID, delegatedToken, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	delegate := collaboration.Actor{Alias: room.Alias, Token: delegatedToken}
	if _, err := store.ReviewerMetadata(t.Context(), delegate); err != nil {
		t.Fatalf("delegate read %v", err)
	}
	if _, err := store.PatchReviewerMetadata(t.Context(), delegate, MetadataPatch{ExpectedVersion: 1, Notes: new("intrusion")}); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("delegate write %v", err)
	}
	closed, _, err := store.CloseRoom(t.Context(), reviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PatchReviewerMetadata(t.Context(), reviewer, MetadataPatch{ExpectedVersion: 1, Notes: new("After close")}); err != nil {
		t.Fatalf("closed metadata %v", err)
	}
	if _, err := store.ReviewerMetadata(t.Context(), delegate); err != nil {
		t.Fatalf("closed delegate %v", err)
	}
	var seq int64
	if err := db.QueryRowContext(t.Context(), "SELECT event_seq FROM document_heads WHERE room_id=$1", room.ID).Scan(&seq); err != nil || seq != closed.FinalEventSeq {
		t.Fatalf("metadata moved final seq %d %v", seq, err)
	}
	checkClassroomExportPrivacy(t, store, reviewer)
}

func checkClassroomExportPrivacy(t *testing.T, store *Rooms, reviewer collaboration.Actor) {
	t.Helper()
	cut, err := store.ReadExport(t.Context(), reviewer)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Private title") || strings.Contains(string(raw), "After close") {
		t.Fatal("metadata leaked in public history export")
	}
}

func TestClassroomCanonicalUUIDs(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			groupKey := "019b3f00-aaaa-7000-8000-000000000001"
			group, err := store.CreateRoomGroup(t.Context(), actor, groupKey, GroupInput{Title: "Canonical"})
			if err != nil {
				t.Fatal(err)
			}
			replay, err := store.CreateRoomGroup(t.Context(), actor, strings.ToUpper(groupKey), GroupInput{Title: "Canonical"})
			if err != nil || replay.ID != group.ID {
				t.Fatalf("case replay %+v %v", replay, err)
			}
			input := ManagedRoomInput{Title: "Variant", GroupID: new(strings.ToUpper(group.ID)), Policy: settings.DefaultPolicy()}
			room, err := store.CreateManagedRoom(t.Context(), actor, groupKey, input)
			if err != nil {
				t.Fatal(err)
			}
			input.GroupID = &group.ID
			retry, err := store.CreateManagedRoom(t.Context(), actor, strings.ToUpper(groupKey), input)
			if err != nil || retry.ID != room.ID {
				t.Fatalf("case body replay %+v %v", retry, err)
			}
			items, err := store.ListManagedRooms(t.Context(), ClassroomPage{Limit: 2, GroupID: strings.ToUpper(group.ID)})
			if err != nil || len(items) != 1 {
				t.Fatalf("case filter %+v %v", items, err)
			}
			if _, err := store.GetManagedRoom(t.Context(), strings.ToUpper(room.ID)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClassroomOrdinaryMetadataWithoutTitle(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			in := roomInput("metadata-untitled")
			room, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: room.Alias, Token: in.SessionDigest}
			metadata, err := store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 0, Notes: new("Notes without title")})
			if err != nil || metadata.Title != "" {
				t.Fatalf("notes-only %+v %v", metadata, err)
			}
			if _, err := store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 1, Title: new("temporary")}); err != nil {
				t.Fatal(err)
			}
			closed, _, err := store.CloseRoom(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			metadata, err = store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 2, Title: new("")})
			if err != nil || metadata.Title != "" || metadata.Notes != "Notes without title" {
				t.Fatalf("clear closed title %+v %v", metadata, err)
			}
			var seq int64
			if err := db.QueryRowContext(t.Context(), "SELECT event_seq FROM document_heads WHERE room_id=$1", room.ID).Scan(&seq); err != nil || seq != closed.FinalEventSeq {
				t.Fatalf("metadata eventseq %d %v", seq, err)
			}
		})
	}
}

func TestClassroomCanonicalTimes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			begin := time.Now().Add(time.Hour).In(time.FixedZone("operator", 3*60*60))
			end := begin.Add(time.Hour)
			room, err := store.CreateManagedRoom(t.Context(), actor, "019b3f00-0000-7000-8000-000000000001", ManagedRoomInput{BeginAt: &begin, EndAt: &end, Policy: settings.DefaultPolicy()})
			if err != nil {
				t.Fatal(err)
			}
			if room.BeginAt.Location() != time.UTC || room.EndAt.Location() != time.UTC || room.BeginAt.Nanosecond()%1000 != 0 {
				t.Fatalf("noncanonical timestamps %v %v", room.BeginAt, room.EndAt)
			}
		})
	}
}

func TestClassroomCreateConcurrent(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			input := ManagedRoomInput{Policy: settings.DefaultPolicy(), Content: "😀\n"}
			const key = "019b3f00-0000-7000-8000-000000000001"
			type outcome struct {
				room ManagedRoom
				err  error
			}
			results := make(chan outcome, 2)
			for range 2 {
				go func() {
					room, err := store.CreateManagedRoom(t.Context(), actor, key, input)
					results <- outcome{room, err}
				}()
			}
			first, second := <-results, <-results
			if first.err != nil || second.err != nil || first.room.ID != second.room.ID {
				t.Fatalf("concurrent receipts: %+v %+v", first, second)
			}
			var rooms, events, receipts, audits int
			for query, target := range map[string]*int{"SELECT COUNT(*) FROM rooms": &rooms, "SELECT COUNT(*) FROM room_events": &events, "SELECT COUNT(*) FROM operations": &receipts, "SELECT COUNT(*) FROM management_audit": &audits} {
				if err := db.QueryRowContext(t.Context(), query).Scan(target); err != nil {
					t.Fatal(err)
				}
			}
			if rooms != 1 || events != 1 || receipts != 1 || audits != 1 {
				t.Fatalf("duplicate action rooms=%d events=%d receipts=%d audits=%d", rooms, events, receipts, audits)
			}
		})
	}
}

func TestClassroomAlias(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Group"})
			if err != nil {
				t.Fatal(err)
			}
			in := ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()}
			type result struct {
				room ManagedRoom
				err  error
				key  string
			}
			results := make(chan result, 2)
			for range 2 {
				go func() {
					key := newUUID(time.Now())
					room, err := store.CreateManagedRoom(t.Context(), actor, key, in)
					results <- result{room, err, key}
				}()
			}
			first, second := <-results, <-results
			if first.err != nil || second.err != nil {
				t.Fatalf("create: %v / %v", first.err, second.err)
			}
			a, b := strings.Split(first.room.Alias, "-"), strings.Split(second.room.Alias, "-")
			if len(a) != 4 || len(b) != 4 || a[0] != b[0] || first.room.Alias == second.room.Alias {
				t.Fatalf("expected shared word and unique suffix: %s / %s", first.room.Alias, second.room.Alias)
			}
			replay, err := store.CreateManagedRoom(t.Context(), actor, first.key, in)
			if err != nil || replay.Alias != first.room.Alias {
				t.Fatalf("replay alias: %s, %v", replay.Alias, err)
			}
		})
	}
}

func TestClassroomAliasReserved(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor := Principal{Kind: PrincipalAdmin}
			group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Reserved"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), "UPDATE room_groups SET alias_prefix='word' WHERE id=$1", group.ID); err != nil {
				t.Fatal(err)
			}
			words, err := os.ReadFile("../alias/words/en-common-v1.txt")
			if err != nil {
				t.Fatal(err)
			}
			tx, err := store.beginWrite(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for word := range strings.FieldsSeq(string(words)) {
				if err := reserveAlias(t.Context(), tx, "word-"+word); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			rules := alias.DefaultRules()
			rules.WordCount = 1
			in := ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy(), AliasRules: &rules}
			if _, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in); !errors.Is(err, ErrAliasTaken) {
				t.Fatalf("expected collision, got %v", err)
			}
			rules.MaxLength = 5
			if _, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in); !errors.Is(err, alias.ErrInvalidAlias) {
				t.Fatalf("expected length error, got %v", err)
			}
		})
	}
}

func TestClassroomRoomSort(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomRoomSort(t, driver) })
	}
}

func checkClassroomRoomSort(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Sort"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 51 {
		title := "same"
		if i == 50 {
			title = "AAA"
		}
		if _, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Title: title, Policy: settings.DefaultPolicy()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, direction := range []string{"asc", "desc"} {
		p := ClassroomPage{Limit: 50, GroupID: group.ID, Sort: "title", Direction: direction}
		first, err := store.ListManagedRooms(t.Context(), p)
		if err != nil || len(first) != 50 {
			t.Fatalf("first page: %d %v", len(first), err)
		}
		if direction == "asc" && first[0].Title != "AAA" || direction == "desc" && first[0].Title != "same" {
			t.Fatal("incorrect title order")
		}
		p.Cursor = ManagedRoomCursor(p, first[len(first)-1])
		second, err := store.ListManagedRooms(t.Context(), p)
		if err != nil || len(second) != 1 {
			t.Fatalf("second page: %d %v", len(second), err)
		}
		for _, r := range first {
			if r.ID == second[0].ID {
				t.Fatal("duplicate room")
			}
		}
		p.Sort = "activity"
		if _, err := store.ListManagedRooms(t.Context(), p); !errors.Is(err, collaboration.ErrInvalidCursor) {
			t.Fatalf("stale cursor: %v", err)
		}
	}
}

func TestClassroomRoomSortActivityStatus(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomRoomSortActivityStatus(t, driver) })
	}
}

func checkClassroomRoomSortActivityStatus(t *testing.T, driver string) {
	t.Helper()
	db := openRoomContractDB(t, driver)
	store := NewRooms(driver, zap.NewNop(), db)
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Activity"})
	if err != nil {
		t.Fatal(err)
	}
	begin, end := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	inputs := []ManagedRoomInput{
		{GroupID: &group.ID, Policy: settings.DefaultPolicy(), BeginAt: &begin, EndAt: &end},
		{GroupID: &group.ID, Policy: settings.DefaultPolicy()},
		{GroupID: &group.ID, Policy: settings.DefaultPolicy()},
	}
	rooms := make([]ManagedRoom, 0, len(inputs))
	for _, in := range inputs {
		room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in)
		if err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, room)
	}
	join := seatJoin(rooms[2], "sort student")
	if _, err := store.Join(t.Context(), join); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.BootstrapVersion(t.Context(), join.Alias, join.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	req := editRequest(client, `[[0,"edited"]]`)
	req.ProtocolVersion = 3
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), collaboration.Actor{Alias: join.Alias, Token: join.Token}, req); err != nil {
		t.Fatal(err)
	}
	checkActivityStatusPages(t, store, group.ID, rooms)
}

func checkActivityStatusPages(t *testing.T, store *Rooms, groupID string, rooms []ManagedRoom) {
	t.Helper()
	for _, direction := range []string{"asc", "desc"} {
		for _, sort := range []string{"activity", "status"} {
			page := ClassroomPage{GroupID: groupID, Limit: 1, Sort: sort, Direction: direction}
			first, err := store.ListManagedRooms(t.Context(), page)
			if err != nil || len(first) != 1 {
				t.Fatalf("first %v %v", first, err)
			}
			want := rooms[2].ID
			if sort == "status" && direction == "asc" {
				want = rooms[0].ID
			}
			if first[0].ID != want {
				t.Fatalf("%s %s first got %s want %s", sort, direction, first[0].ID, want)
			}
			page.Cursor = ManagedRoomCursor(page, first[0])
			second, err := store.ListManagedRooms(t.Context(), page)
			if err != nil || len(second) != 1 || second[0].ID == first[0].ID {
				t.Fatalf("second %v %v", second, err)
			}
			page.Cursor = ManagedRoomCursor(page, second[0])
			third, err := store.ListManagedRooms(t.Context(), page)
			if err != nil || len(third) != 1 || third[0].ID == first[0].ID || third[0].ID == second[0].ID {
				t.Fatalf("third %v %v", third, err)
			}
		}
	}
}
