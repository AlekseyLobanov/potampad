package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
)

func TestGroupExpiryPrecedesRoomDeadline(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, action := range []string{"edit", "deadline-worker"} {
			t.Run(driver+"/"+action, func(t *testing.T) { checkGroupBeforeDeadline(t, driver, action) })
		}
	}
}

func checkGroupBeforeDeadline(t *testing.T, driver, action string) {
	t.Helper()
	s, room, group := seatRoom(t, driver, nil)
	ctx := t.Context()
	join := seatJoin(room, "Student")
	if _, err := s.Join(ctx, join); err != nil {
		t.Fatal(err)
	}
	_, client, err := s.BootstrapVersion(ctx, room.Alias, join.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	if _, err := s.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, s.timestamp(deadline)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, s.timestamp(deadline)); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return deadline }
	if action == "edit" {
		req := editRequest(client, `[[0,"late"]]`)
		req.ProtocolVersion = 3
		_, err := collaboration.NewService(s).PushBatch(ctx, collaboration.Actor{Alias: room.Alias, Token: join.Token}, req)
		if !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("group access precedence %v", err)
		}
	} else {
		if n, err := s.ExpireRooms(ctx, deadline, nil); err != nil || n != 0 {
			t.Fatalf("group closure worker %d %v", n, err)
		}
	}
	var status string
	var closed int
	if err := s.db.QueryRowContext(ctx, "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("group expiry synthesized close %s %v", status, err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed'", room.ID).Scan(&closed); err != nil || closed != 0 {
		t.Fatalf("group expiry added close %d %v", closed, err)
	}
}

func TestGroupExpiryDoesNotFinishRun(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) { checkGroupActiveRun(t, driver) })
	}
}

func checkGroupActiveRun(t *testing.T, driver string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	files, digest, _ := classroomRuntime(t)
	f.store.runtimes = webui.NewRuntimeRegistry(files)
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	execution.EnabledByDefault = true
	policy.CodeExecution = &execution
	room, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, Runtime: "python-base", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	in := seatJoin(room, "Student")
	if _, err := f.store.Join(ctx, in); err != nil {
		t.Fatal(err)
	}
	_, client, err := f.store.BootstrapVersion(ctx, room.Alias, in.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	command := Command{ClientID: client, RequestID: newUUID(time.Now())}
	run, err := f.store.StartRun(ctx, actor, StartRunRequest{Command: command, Language: "python", ManifestDigest: digest, EventSeq: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(run.Deadline)); err != nil {
		t.Fatal(err)
	}
	f.store.now = func() time.Time { return run.Deadline }
	if n, err := f.store.ExpireRuns(ctx, run.Deadline); err != nil || n != 0 {
		t.Fatalf("expired group changed active run %d %v", n, err)
	}
	var status any
	if err := f.store.db.QueryRowContext(ctx, "SELECT status FROM execution_runs WHERE room_id=$1", room.ID).Scan(&status); err != nil || status != nil {
		t.Fatalf("expiry fabricated run outcome %v %v", status, err)
	}
	if n, err := f.store.PurgeGroups(ctx, run.Deadline, nil); err != nil || n != 1 {
		t.Fatalf("purge waited for active run %d %v", n, err)
	}
}
