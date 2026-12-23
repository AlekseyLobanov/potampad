package storage

import (
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
)

func TestGroupPurgeChildGraph(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupPurgeGraph(t, driver) })
	}
}

func checkGroupPurgeGraph(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	s := f.store
	files, _, _ := classroomRuntime(t)
	s.runtimes = webui.NewRuntimeRegistry(files)
	archived, archiveID, client := archiveFixture(t, s, false)
	if _, err := s.CreateReviewNote(ctx, archived, history.NoteCreate{Text: "Private review", Revision: 0}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CloseRoom(ctx, archived); err != nil {
		t.Fatal(err)
	}
	drainArchive(t, s, config.Archive{Events: true, Snapshots: true, StepsPerSweep: 1, BlockBytes: 2048, BlockEvents: 4, SnapshotMinBytes: 64, MinSavingsPercent: 15})
	active, activeClient := executionFixture(t, s)
	cmd := Command{RequestID: newUUID(time.Now()), ClientID: activeClient}
	if _, err := s.StartRun(ctx, active, StartRunRequest{Command: cmd, Language: "python", EventSeq: 1}); err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(ctx, active.Alias, active.Token)
	if err != nil {
		t.Fatal(err)
	}
	seedPurgeGraphLeaves(t, s, archiveID, client, account)
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	policy.CodeExecution = &execution
	profile, err := s.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, Runtime: "python-base", Prelude: "private preparation", Postlude: "private check", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	// Membership is seeded only for FK cleanup coverage of existing legacy archive
	// and execution fixtures; this does not add a public membership mutation path.
	for _, id := range []string{archiveID, account.Room.ID} {
		if _, err := s.db.ExecContext(ctx, "INSERT INTO room_extensions(room_id,group_id,version) VALUES($1,$2,1) ON CONFLICT(room_id) DO UPDATE SET group_id=$2,version=1", id, f.group.ID); err != nil {
			t.Fatal(err)
		}
	}
	aliases := []string{archived.Alias, active.Alias, profile.Alias}
	if err := s.DeleteManagedGroup(ctx, f.actor, f.group.ID, newUUID(time.Now()), DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PurgeGroups(ctx, time.Now(), nil); err != nil || n != 1 {
		t.Fatalf("purge graph %d %v", n, err)
	}
	assertPurgeGraphEmpty(t, s)
	for _, alias := range aliases {
		var reserved bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reserved_aliases WHERE alias=$1)", alias).Scan(&reserved); err != nil || !reserved {
			t.Fatalf("alias %s lost %v", alias, err)
		}
	}
}

func seedPurgeGraphLeaves(t *testing.T, s *Rooms, archiveID, client string, account RoomAccess) {
	t.Helper()
	ctx := t.Context()
	now := s.timestamp(time.Now())
	if _, err := s.db.ExecContext(ctx, "INSERT INTO room_admissions(room_id,participant_id,admitted_at,revoked_at) VALUES($1,$2,$3,$3)", account.Room.ID, account.Session.ParticipantID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO review_intervals(room_id,id,client_id,participant_id,display_name,kind,source,observed_at) SELECT $1,$2,id,participant_id,'Reviewer','connection','server',$4 FROM clients WHERE room_id=$1 AND id=$3", archiveID, newUUID(time.Now()), client, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"edit_batches", "snapshots", "room_events", "room_archive_blocks", "room_archive_progress", "review_note_versions", "review_intervals", "execution_runs", "execution_commands", "room_admissions"} {
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil || n == 0 {
			t.Fatalf("graph fixture %s count%d %v", table, n, err)
		}
	}
}

func assertPurgeGraphEmpty(t *testing.T, s *Rooms) {
	t.Helper()
	for _, table := range []string{"rooms", "room_extensions", "participants", "sessions", "clients", "document_heads", "room_settings", "reviewer_grants", "history_groups", "edit_batches", "snapshots", "room_events", "room_archive_blocks", "room_archive_progress", "review_note_versions", "review_intervals", "execution_runs", "execution_commands", "room_execution", "room_admissions", "management_audit", "operation_items", "room_files", "group_files", "file_blobs", "room_groups"} {
		var n int
		if err := s.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("purged graph %s count%d %v", table, n, err)
		}
	}
}
