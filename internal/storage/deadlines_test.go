package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"go.uber.org/zap"
)

func TestClassroomDeadline(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, operation := range []string{"rename", "language", "run", "bootstrap", "join", "observation"} {
				t.Run("late "+operation+" commits closure", func(t *testing.T) {
					checkDeadlineWrite(t, driver, operation)
				})
			}
		})
	}
}

func TestClassroomDeadlineWorker(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, offset := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
				t.Run(offset.String(), func(t *testing.T) {
					checkDeadlineWorker(t, driver, offset)
				})
			}
		})
	}
}

func TestClassroomDeadlineManagement(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			result, changed, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID)
			if err != nil || !changed || result.ClosedBy != "" || result.CloseReason != "admin_closed" {
				t.Fatalf("close=%+v changed=%v err=%v", result, changed, err)
			}
			var before, after []byte
			if err := store.db.QueryRowContext(t.Context(), "SELECT before_state,after_state FROM management_audit WHERE room_id=$1 AND action='room.closed'", room.ID).Scan(&before, &after); err != nil {
				t.Fatal(err)
			}
			var beforeValue map[string]any
			var afterValue CloseResult
			if err := json.Unmarshal(before, &beforeValue); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(after, &afterValue); err != nil {
				t.Fatal(err)
			}
			if beforeValue["status"] != "open" || afterValue.CloseReason != "admin_closed" || afterValue.ClosedBy != "" {
				t.Fatalf("closure audit before=%s after=%s", before, after)
			}
			again, changed, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID)
			if err != nil || changed || again != result {
				t.Fatalf("repeat=%+v changed=%v err=%v", again, changed, err)
			}
		})
	}
}

func checkDeadlineWrite(t *testing.T, driver, operation string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	notifications := 0
	store.notify = func(string) {
		notifications++
		var status string
		if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "closed" {
			t.Errorf("notify before commit: %s %v", status, err)
		}
	}
	in := seatJoin(room, "student")
	if _, err := store.Join(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().UTC().Add(-time.Second)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2,begin_at=$3,end_at=$2 WHERE room_id=$1", room.ID, store.timestamp(deadline), store.timestamp(deadline.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	var err error
	switch operation {
	case "observation":
		err = store.ObserveRoomConnection(t.Context(), room.Alias, "", false, time.Now())
	case "join":
		_, err = store.Join(t.Context(), in)
	case "rename":
		_, err = store.RenameParticipant(t.Context(), actor, "late")
	case "language":
		_, err = store.ChangeLanguage(t.Context(), actor, "go", 1)
	case "run":
		cmd := Command{RequestID: newUUID(time.Now()), ClientID: newUUID(time.Now())}
		req := StartRunRequest{Command: cmd}
		_, err = store.StartRun(t.Context(), actor, req)
	case "bootstrap":
		_, _, err = store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3)
	}
	if operation != "observation" && !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("late operation: %v", err)
	}
	var status string
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT status,(SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed') FROM rooms WHERE id=$1", room.ID).Scan(&status, &count); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Errorf("notifications=%d", notifications)
	}
	if status != "closed" || count != 1 {
		t.Fatalf("closure rolled back: status=%s events=%d", status, count)
	}
}

func checkDeadlineWorker(t *testing.T, driver string, offset time.Duration) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	d := time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET begin_at=$2,end_at=$3,deadline_at=$3 WHERE room_id=$1", room.ID, store.timestamp(d.Add(-time.Hour)), store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d.Add(offset) }
	notifications := 0
	n, err := store.ExpireRooms(t.Context(), d.Add(time.Hour), func(alias string) {
		notifications++
		if alias != room.Alias {
			t.Error(alias)
		}
	})
	want := 1
	if offset < 0 {
		want = 0
	}
	if err != nil || n != want || notifications != want {
		t.Fatalf("n=%d notify=%d err=%v", n, notifications, err)
	}
	if want == 1 {
		checkEmptyDeadlineFinal(t, store, room)
	}
	n, err = store.ExpireRooms(t.Context(), d.Add(time.Hour), nil)
	if err != nil || n != 0 {
		t.Fatalf("repeat=%d %v", n, err)
	}
}

func TestClassroomDeadlineActiveRunRestart(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			cmd := Command{RequestID: newUUID(time.Now()), ClientID: client}
			run, err := store.StartRun(t.Context(), actor, StartRunRequest{Command: cmd, Language: "python", EventSeq: 1})
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if err := store.db.QueryRowContext(t.Context(), "SELECT id FROM rooms WHERE alias=$1", actor.Alias).Scan(&id); err != nil {
				t.Fatal(err)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,deadline_at,time_limit_ms) VALUES($1,$2,1000)", id, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			restarted := NewRooms(driver, zap.NewNop(), store.db)
			restarted.now = func() time.Time { return d }
			n, err := restarted.ExpireRooms(t.Context(), d, nil)
			if err != nil || n != 1 {
				t.Fatalf("restart n=%d %v", n, err)
			}
			tx, err := restarted.beginRead(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			final, err := readFinalRoom(t.Context(), tx, id)
			if err != nil || final.FinalEventSeq != 4 || final.FinalRevision != 0 || final.ClosedBy != "" || final.CloseReason != "time_limit" {
				t.Fatalf("final=%+v %v", final, err)
			}
			var status string
			if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM execution_runs WHERE room_id=$1 AND id=$2", id, run.RunID).Scan(&status); err != nil || status != RunInterrupted {
				t.Fatalf("run=%s %v", status, err)
			}
			_ = tx.Rollback()
			n, err = restarted.ExpireRooms(t.Context(), d, nil)
			if err != nil || n != 0 {
				t.Fatalf("repeat n=%d %v", n, err)
			}
		})
	}
}

func TestClassroomDeadlineOrdinaryExport(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("null-export-" + newUUID(time.Now()))
			room, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			result, _, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID)
			if err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			cut, err := store.ReadExport(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(cut)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(raw, []byte(`"close_reason":"admin_closed"`)) || !bytes.Contains(raw, []byte(`"closed_by":null`)) {
				t.Fatalf("export lost nullable closure: %s", raw)
			}
			metadata, err := store.ReviewerMetadata(t.Context(), actor)
			if err != nil || metadata.Version != 0 {
				t.Fatalf("ordinary close changed config version: %+v %v", metadata, err)
			}
			updated, err := store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 0, Notes: new("after close")})
			if err != nil || updated.Version != 1 {
				t.Fatalf("postclose notes0→1: %+v %v", updated, err)
			}
			raw, err = json.Marshal(result)
			if err != nil || !bytes.Contains(raw, []byte(`"closed_by":null`)) {
				t.Fatalf("close JSON=%s %v", raw, err)
			}
		})
	}
}

func TestClassroomDeadlinePages(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, first, group := seatRoom(t, driver, nil)
			ids := make([]string, 1, 129)
			ids[0] = first.ID
			for range 128 {
				r, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, r.ID)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$1", store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			n, err := store.ExpireRooms(t.Context(), d, nil)
			if err != nil || n != 129 {
				t.Fatalf("page sweep n=%d %v", n, err)
			}
			var closed int
			if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM rooms WHERE status='closed'").Scan(&closed); err != nil || closed != len(ids) {
				t.Fatalf("closed=%d %v", closed, err)
			}
		})
	}
}

func TestClassroomDeadlineEqualEndLimit(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET begin_at=$2,end_at=$3,deadline_at=$3,time_limit_ms=1000 WHERE room_id=$1", room.ID, store.timestamp(d.Add(-time.Hour)), store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE rooms SET interview_started_at=$2 WHERE id=$1", room.ID, store.timestamp(d.Add(-time.Second))); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			n, err := store.ExpireRooms(t.Context(), d, nil)
			if err != nil || n != 1 {
				t.Fatalf("n=%d %v", n, err)
			}
			var reason string
			if err := store.db.QueryRowContext(t.Context(), "SELECT close_reason FROM room_extensions WHERE room_id=$1", room.ID).Scan(&reason); err != nil || reason != "window_end" {
				t.Fatalf("reason=%s %v", reason, err)
			}
		})
	}
}

func TestClassroomDeadlineAfterLock(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			in := seatJoin(room, "student")
			if _, err := store.Join(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			var late atomic.Bool
			store.now = func() time.Time {
				if late.Load() {
					return d
				}
				return d.Add(-time.Microsecond)
			}
			tx, err := store.beginWrite(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.roomForWrite(t.Context(), tx, room.Alias); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				close(started)
				_, err := store.RenameParticipant(t.Context(), collaboration.Actor{Alias: room.Alias, Token: in.Token}, "late")
				done <- err
			}()
			<-started
			late.Store(true)
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, access.ErrRoomClosed) {
				t.Fatalf("locked late write: %v", err)
			}
			var status string
			if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "closed" {
				t.Fatalf("status=%s %v", status, err)
			}
		})
	}
}

func TestClassroomDeadlineReviewerBeforeBegin(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, _ := executionFixture(t, store)
			begin := time.Now().UTC().Add(time.Hour)
			if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,begin_at,end_at,deadline_at) SELECT id,$2,$3,$3 FROM rooms WHERE alias=$1", actor.Alias, store.timestamp(begin), store.timestamp(begin.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			_, client, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, 3)
			if err != nil {
				t.Fatal(err)
			}
			files, digest, _ := classroomRuntime(t)
			store.runtimes = webui.NewRuntimeRegistry(files)
			cmd := Command{RequestID: newUUID(time.Now()), ClientID: client}
			_, err = store.StartRun(t.Context(), actor, StartRunRequest{ManifestDigest: digest, Command: cmd, Language: "python", EventSeq: 1})
			if err != nil {
				t.Fatalf("reviewer preopening run: %v", err)
			}
			var start *timestampValue
			if err := store.db.QueryRowContext(t.Context(), "SELECT interview_started_at FROM rooms WHERE alias=$1", actor.Alias).Scan(&start); err != nil || start != nil {
				t.Fatalf("reviewer started exam: %v %v", start, err)
			}
		})
	}
}

func TestClassroomDeadlineFailureIsolation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, first, group := seatRoom(t, driver, nil)
			second, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Policy: settings.DefaultPolicy()})
			if err != nil {
				t.Fatal(err)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$1", store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE document_heads SET event_seq=$2 WHERE room_id=$1", first.ID, collaboration.MaxSequence); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			notifications := 0
			n, err := store.ExpireRooms(t.Context(), d, func(alias string) {
				notifications++
				if alias != second.Alias {
					t.Error(alias)
				}
			})
			if err == nil || n != 1 || notifications != 1 {
				t.Fatalf("n=%d notify=%d err=%v", n, notifications, err)
			}
			var status string
			if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", first.ID).Scan(&status); err != nil || status != "open" {
				t.Fatalf("failed room status=%s %v", status, err)
			}
		})
	}
}

func TestClassroomDeadlineAcceptedPrefix(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("deadline-edit-" + newUUID(time.Now()))
			room, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,deadline_at,time_limit_ms) VALUES($1,$2,1000)", room.ID, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			store.now = func() time.Time { return d.Add(-time.Microsecond) }
			_, client, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, 3)
			if err != nil {
				t.Fatal(err)
			}
			edits := collaboration.NewService(store)
			req := editRequest(client, `[[0,"accepted"]]`)
			req.ProtocolVersion = 3
			acceptedResult, err := edits.PushBatchResult(t.Context(), actor, req, func() (func(bool), error) {
				store.now = func() time.Time { return d }
				return func(bool) {}, nil
			})
			accepted := acceptedResult.Receipt
			if err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			late := editRequest(client, `[[8,"late"]]`)
			late.ProtocolVersion = 3
			late.BaseRevision = 1
			raceDeadlineActions(t, store, edits, actor, late, d)
			var cause string
			var closedBy *string
			if err := store.db.QueryRowContext(t.Context(), "SELECT e.close_reason,r.closed_by FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE r.id=$1", room.ID).Scan(&cause, &closedBy); err != nil || cause != "time_limit" || closedBy != nil {
				t.Fatalf("race cause=%s actor=%v err=%v", cause, closedBy, err)
			}
			var text string
			var revision, receipts, closed int
			if err := store.db.QueryRowContext(t.Context(), `SELECT content,revision,(SELECT COUNT(*) FROM edit_batches WHERE room_id=$1),(SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed') FROM document_heads WHERE room_id=$1`, room.ID).Scan(&text, &revision, &receipts, &closed); err != nil {
				t.Fatal(err)
			}
			if text != "accepted" || revision != 1 || receipts != 1 || closed != 1 || accepted.LastRevision != 1 {
				t.Fatalf("accepted prefix text=%q revision=%d receipts=%d closes=%d", text, revision, receipts, closed)
			}
		})
	}
}

func raceDeadlineActions(t *testing.T, store *Rooms, edits *collaboration.Service, actor collaboration.Actor, late collaboration.BatchRequest, d time.Time) {
	t.Helper()
	var calls sync.WaitGroup
	errorsOut := make(chan error, 3)
	calls.Go(func() {
		_, err := edits.PushBatch(t.Context(), actor, late)
		if !errors.Is(err, access.ErrRoomClosed) {
			errorsOut <- fmt.Errorf("late edit returned %w, want room_closed", err)
		}
	})
	calls.Go(func() {
		_, _, err := store.CloseRoom(t.Context(), actor)
		if err != nil {
			errorsOut <- err
		}
	})
	calls.Go(func() {
		_, err := store.ExpireRooms(t.Context(), d, nil)
		if err != nil {
			errorsOut <- err
		}
	})
	calls.Wait()
	close(errorsOut)
	for err := range errorsOut {
		t.Error(err)
	}
}

func TestClassroomDeadlineRunSweep(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			cmd := Command{RequestID: newUUID(time.Now()), ClientID: client}
			if _, err := store.StartRun(t.Context(), actor, StartRunRequest{Command: cmd, Language: "python", EventSeq: 1}); err != nil {
				t.Fatal(err)
			}
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,deadline_at,time_limit_ms) SELECT id,$2,1000 FROM rooms WHERE alias=$1", actor.Alias, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			if _, err := store.ExpireRuns(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			var status string
			if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE alias=$1", actor.Alias).Scan(&status); err != nil || status != "closed" {
				t.Fatalf("room deadline lost to run timer: %s %v", status, err)
			}
		})
	}
}

func checkEmptyDeadlineFinal(t *testing.T, store *Rooms, room ManagedRoom) {
	t.Helper()
	var start, frozen *timestampValue
	var content string
	if err := store.db.QueryRowContext(t.Context(), `SELECT r.interview_started_at,g.files_frozen_at,s.content FROM rooms r JOIN room_extensions e ON e.room_id=r.id JOIN room_groups g ON g.id=e.group_id JOIN snapshots s ON s.room_id=r.id AND s.revision=r.final_revision WHERE r.id=$1`, room.ID).Scan(&start, &frozen, &content); err != nil {
		t.Fatal(err)
	}
	if start != nil || frozen == nil || content != "x\n" {
		t.Fatalf("empty room final start=%v frozen=%v content=%q", start, frozen, content)
	}
}

func TestClassroomDeadlineStaleScan(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			n, err := store.ExpireRooms(t.Context(), d.Add(-time.Microsecond), nil)
			if err != nil || n != 0 {
				t.Fatalf("stale scan=%d %v", n, err)
			}
			n, err = store.ExpireRooms(t.Context(), d, nil)
			if err != nil || n != 1 {
				t.Fatalf("next scan=%d %v", n, err)
			}
		})
	}
}

func TestClassroomDeadlineAllowedWrites(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, operation := range []string{"reviewer metadata", "managed metadata", "annotation update", "reviewer grant", "management grant", "admission reset", "new annotation rejected", "metadata conflict"} {
				t.Run(operation, func(t *testing.T) { checkAllowedDeadlineWrite(t, driver, operation) })
			}
		})
	}
}

func checkAllowedDeadlineWrite(t *testing.T, driver, operation string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	in := roomInput("allowed-" + newUUID(time.Now()))
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,begin_at,end_at,deadline_at,max_users) VALUES($1,$2,$3,$3,1)", room.ID, store.timestamp(d.Add(-time.Hour)), store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d.Add(-time.Microsecond) }
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	note, err := store.CreateReviewNote(t.Context(), actor, history.NoteCreate{Text: "before"})
	if err != nil {
		t.Fatal(err)
	}
	joined, err := store.Join(t.Context(), JoinInput{Alias: in.Alias, DisplayName: "Student", Token: access.Hash("student"), ProtocolVersion: 3})
	if err != nil {
		t.Fatal(err)
	}
	notifications := 0
	store.notify = func(string) { notifications++; checkClosedDeadlineRow(t, store, room.ID) }
	store.now = func() time.Time { return d }
	var wantErr error
	switch operation {
	case "reviewer metadata":
		_, err = store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 1, Notes: new("privateafter")})
	case "managed metadata":
		_, err = store.PatchManagedMetadata(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, MetadataPatch{ExpectedVersion: 1, Notes: new("privateafter")})
	case "new annotation rejected":
		wantErr = access.ErrRoomClosed
		_, err = store.CreateReviewNote(t.Context(), actor, history.NoteCreate{Text: "privateafter"})
	case "metadata conflict":
		wantErr = ErrClassroomVersion
		_, err = store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 99, Notes: new("privateafter")})
	case "annotation update":
		_, err = store.UpdateReviewNote(t.Context(), actor, note.ID, history.NoteUpdate{ExpectedVersion: 1, Text: "privateafter"})
	case "management grant":
		_, _, err = store.ManagementReviewerLink(t.Context(), room.ID, Principal{Kind: PrincipalAdmin}, "", d)
	case "reviewer grant":
		err = store.IssueReviewerGrant(t.Context(), in.Alias, in.SessionDigest, access.Hash("newgrant"))
	case "admission reset":
		err = store.RevokeAdmission(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, joined.Session.ParticipantID)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("allowed action err=%v want=%v", err, wantErr)
	}
	checkAllowedDeadlineFinal(t, store, room.ID, notifications)
}

func TestClassroomDeadlinePassiveReads(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			checkPassiveDeadlineReads(t, driver)
		})
	}
}

func checkPassiveDeadlineReads(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	in := roomInput("passive-" + newUUID(time.Now()))
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "INSERT INTO room_extensions(room_id,begin_at,end_at,deadline_at) VALUES($1,$2,$3,$3)", room.ID, store.timestamp(d.Add(-time.Hour)), store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d.Add(-time.Microsecond) }
	participant := JoinInput{Alias: in.Alias, DisplayName: "Student", Token: access.Hash("passive-student"), ProtocolVersion: 3}
	if _, err := store.Join(t.Context(), participant); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.BootstrapVersion(t.Context(), in.Alias, participant.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d }
	if _, err := store.ReadExport(t.Context(), collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}); err != nil {
		t.Fatal(err)
	}
	available, err := store.Availability(t.Context(), in.Alias)
	if err != nil || available.State != "closed" {
		t.Fatalf("availability=%+v %v", available, err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: participant.Token}
	if _, err := store.ReadDocument(t.Context(), actor); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("late document: %v", err)
	}
	if _, err := store.ReadSync(t.Context(), actor, client, 1, 10); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("late sync: %v", err)
	}
	if _, err := store.ReadReceipt(t.Context(), actor, client, newUUID(time.Now())); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("late receipt: %v", err)
	}
	var status string
	if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("passive read mutated status=%s %v", status, err)
	}
}

func checkClosedDeadlineRow(t *testing.T, store *Rooms, id string) {
	t.Helper()
	var status string
	if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", id).Scan(&status); err != nil || status != "closed" {
		t.Fatalf("expected committed closure: %s %v", status, err)
	}
}

func TestClassroomDeadlineMaintenanceWrites(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, kind := range []string{"history group", "disconnect confirmation"} {
				t.Run(kind, func(t *testing.T) {
					store, room, _ := seatRoom(t, driver, nil)
					d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
					if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
						t.Fatal(err)
					}
					store.now = func() time.Time { return d }
					var err error
					if kind == "history group" {
						err = store.expireGroup(t.Context(), room.ID, d)
					} else {
						err = store.confirmReviewDisconnect(t.Context(), room.ID, newUUID(time.Now()))
					}
					if err != nil {
						t.Fatal(err)
					}
					checkClosedDeadlineRow(t, store, room.ID)
				})
			}
		})
	}
}

func TestClassroomDeadlineClosedGroupVisibility(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, nil)
			secret, _, err := store.ManagementReviewerLink(t.Context(), room.ID, Principal{Kind: PrincipalAdmin}, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			grant := access.Hash(secret)
			token := access.Hash("closed-reviewer")
			if _, err := store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "Reviewer", Reviewer: &grant, Token: token, ProtocolVersion: 3}); err != nil {
				t.Fatal(err)
			}
			actor := collaboration.Actor{Alias: room.Alias, Token: token}
			if _, _, err := store.CloseRoom(t.Context(), actor); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, store.timestamp(time.Now().Add(-time.Hour))); err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.CloseRoom(t.Context(), actor); !errors.Is(err, ErrRoomNotFound) {
				t.Errorf("reviewer repeated close after group expiry: %v", err)
			}
			if _, _, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID); !errors.Is(err, ErrRoomNotFound) {
				t.Errorf("management repeated close after group expiry: %v", err)
			}
		})
	}
}

func TestClassroomDeadlineVersionMigration(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkDeadlineVersionMigration(t, driver) })
	}
}

func checkDeadlineVersionMigration(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openFreshRoomContractDB(t, driver))
	if err := MigrateTo(t.Context(), store.db, driver, 15, false); err != nil {
		t.Fatal(err)
	}
	configured, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{Notes: "configured", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	in := roomInput("reason-version-" + newUUID(time.Now()))
	room, err := store.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
	_, client, err := store.Bootstrap(t.Context(), in.Alias, in.SessionDigest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, editRequest(client, `[[0,"preserved"]]`)); err != nil {
		t.Fatal(err)
	}
	before := classroomFixtureRows(t, store)
	if err := Migrate(t.Context(), store.db, driver); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	if _, _, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID); err != nil {
		t.Fatal(err)
	}
	closedRows := classroomFixtureRows(t, store)
	if err := MigrateTo(t.Context(), store.db, driver, 15, false); err == nil {
		t.Fatal("downgrade rewrote reason-only version0")
	}
	assertClassroomFixture(t, store, closedRows)
	metadata, err := store.ReviewerMetadata(t.Context(), actor)
	if err != nil || metadata.Version != 0 {
		t.Fatalf("failed down changed version: %+v %v", metadata, err)
	}
	checkReasonOnlyVersionConstraints(t, store, room.ID, configured.ID)
	patched, err := store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 0, Notes: new("postclose")})
	if err != nil || patched.Version != 1 {
		t.Fatalf("patch0→1=%+v %v", patched, err)
	}
	before = classroomFixtureRows(t, store)
	if err := MigrateTo(t.Context(), store.db, driver, 15, false); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	if err := Migrate(t.Context(), store.db, driver); err != nil {
		t.Fatal(err)
	}
	assertClassroomFixture(t, store, before)
	patched, err = store.ReviewerMetadata(t.Context(), actor)
	if err != nil || patched.Version != 1 || patched.Notes != "postclose" {
		t.Fatalf("roundtrip metadata=%+v %v", patched, err)
	}
	checkConfiguredDeadlineVersion(t, store, configured.ID)
}

func TestClassroomDeadlineOrdinaryAPIVersion(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			in := roomInput("ordinary-api-" + newUUID(time.Now()))
			room, err := store.Create(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			token, raw, err := store.CreateAPIToken(t.Context(), "Synthetic", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			result, _, err := store.CloseManagedRoom(WithManagementCredential(t.Context(), raw), Principal{Kind: PrincipalAPI, ID: token.ID}, room.ID)
			if err != nil || result.CloseReason != "api_closed" || result.ClosedBy != "" {
				t.Fatalf("API close=%+v %v", result, err)
			}
			actor := collaboration.Actor{Alias: in.Alias, Token: in.SessionDigest}
			metadata, err := store.ReviewerMetadata(t.Context(), actor)
			if err != nil || metadata.Version != 0 {
				t.Fatalf("API close changed configuration: %+v %v", metadata, err)
			}
			patched, err := store.PatchReviewerMetadata(t.Context(), actor, MetadataPatch{ExpectedVersion: 0, Notes: new("postclose")})
			if err != nil || patched.Version != 1 {
				t.Fatalf("API postclose notes0→1=%+v %v", patched, err)
			}
		})
	}
}

func checkAllowedDeadlineFinal(t *testing.T, store *Rooms, roomID string, notifications int) {
	t.Helper()
	var status, reason string
	var count int
	if err := store.db.QueryRowContext(t.Context(), `SELECT r.status,COALESCE(e.close_reason,''),(SELECT COUNT(*) FROM room_events v WHERE v.room_id=r.id AND v.event_type='room.closed') FROM rooms r JOIN room_extensions e ON e.room_id=r.id WHERE r.id=$1`, roomID).Scan(&status, &reason, &count); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || reason != "window_end" || count != 1 || notifications != 1 {
		t.Fatalf("status=%s reason=%s closeevents=%d notifications=%d", status, reason, count, notifications)
	}
	var payload string
	if err := store.db.QueryRowContext(t.Context(), "SELECT payload FROM room_events WHERE room_id=$1 AND event_type='room.closed'", roomID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "privateafter") {
		t.Fatal("private fields in close event")
	}
}

func checkReasonOnlyVersionConstraints(t *testing.T, store *Rooms, zeroID, configuredID string) {
	t.Helper()
	var version int
	if err := store.db.QueryRowContext(t.Context(), "SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=true").Scan(&version); err != nil || version != 16 {
		t.Fatalf("failed down changed migration version=%d %v", version, err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET version=-1 WHERE room_id=$1", zeroID); err == nil {
		t.Fatal("negative version accepted")
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET version=0 WHERE room_id=$1", configuredID); err == nil {
		t.Fatal("configured row version0 accepted")
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET title='forbidden' WHERE room_id=$1", zeroID); err == nil {
		t.Fatal("reason-only version0 accepted configuration")
	}
}

func checkConfiguredDeadlineVersion(t *testing.T, store *Rooms, id string) {
	t.Helper()
	final, err := store.GetManagedRoom(t.Context(), id)
	if err != nil || final.Version != 1 || final.Notes != "configured" {
		t.Fatalf("configured default1 changed: %+v %v", final, err)
	}
}

func TestClassroomDeadlineStepClock(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, operation := range []string{"edit", "run", "bootstrap", "join"} {
				t.Run(operation, func(t *testing.T) {
					for _, at := range []bool{false, true} {
						t.Run(fmt.Sprint(at), func(t *testing.T) { checkSteppedDeadline(t, driver, operation, at) })
					}
				})
			}
		})
	}
}

func checkSteppedDeadline(t *testing.T, driver, operation string, at bool) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, func(in *ManagedRoomInput) {
		policy := settings.DefaultExecutionPolicy()
		policy.EnabledByDefault = true
		policy.MinRunInterval = 0
		in.Policy.CodeExecution = &policy
	})
	in := seatJoin(room, "Student")
	if _, err := store.Join(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	_, client, err := store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	files, digest, _ := classroomRuntime(t)
	store.runtimes = webui.NewRuntimeRegistry(files)
	d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	var samples atomic.Int32
	store.now = func() time.Time {
		if samples.Add(1) == 1 && !at {
			return d.Add(-time.Microsecond)
		}
		return d
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	switch operation {
	case "edit":
		req := editRequest(client, `[[2,"accepted"]]`)
		req.ProtocolVersion = 3
		_, err = collaboration.NewService(store).PushBatch(t.Context(), actor, req)
	case "run":
		cmd := Command{RequestID: newUUID(time.Now()), ClientID: client}
		_, err = store.StartRun(t.Context(), actor, StartRunRequest{ManifestDigest: digest, Command: cmd, Language: "python", EventSeq: 1})
	case "join":
		in.Previous = &in.Token
		_, err = store.Join(t.Context(), in)
	case "bootstrap":
		_, _, err = store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3)
	}
	if at {
		if !errors.Is(err, access.ErrRoomClosed) {
			t.Fatalf("at-D admission: %v", err)
		}
	} else if err != nil {
		t.Fatalf("pre-D admission rejected: %v", err)
	}
	var status string
	var closes int
	if err := store.db.QueryRowContext(t.Context(), "SELECT status,(SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed') FROM rooms WHERE id=$1", room.ID).Scan(&status, &closes); err != nil {
		t.Fatal(err)
	}
	wantStatus, wantCloses := "open", 0
	if at {
		wantStatus, wantCloses = "closed", 1
	}
	if status != wantStatus || closes != wantCloses {
		t.Fatalf("admission outcome status=%s closes=%d", status, closes)
	}
}

func TestClassroomDeadlineReviewerPrevious(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, role := range []access.Role{access.Reviewer, access.Delegated} {
				t.Run(string(role), func(t *testing.T) { checkReviewerPreviousDeadline(t, driver, role) })
			}
		})
	}
}

func checkReviewerPreviousDeadline(t *testing.T, driver string, role access.Role) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	token := access.Hash("previous-reviewer")
	var previous Joined
	var err error
	if role == access.Delegated {
		previous, err = store.DelegateReview(t.Context(), room.ID, token, time.Now().Add(time.Hour))
	} else {
		var secret string
		secret, _, err = store.ManagementReviewerLink(t.Context(), room.ID, Principal{Kind: PrincipalAdmin}, "", time.Now())
		if err == nil {
			grant := access.Hash(secret)
			previous, err = store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "Reviewer", Reviewer: &grant, Token: token, ProtocolVersion: 3})
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d }
	joined, err := store.Join(t.Context(), JoinInput{Alias: room.Alias, Previous: &token, Token: access.Hash("unused"), ProtocolVersion: 3})
	if err != nil {
		t.Fatalf("existing review credential rejected: %v", err)
	}
	wantRights := access.Rights{CanReview: true}
	if role == access.Reviewer {
		wantRights.CanIssueReviewerLink = true
	}
	if joined.Issued || joined.Renewed || joined.Room.Status != "closed" || joined.Session.Role != role || joined.Session.ParticipantID != previous.Session.ParticipantID || joined.Session.Rights != wantRights {
		t.Fatalf("review rejoin changed identity/rights: %+v", joined)
	}
	var sessions, seats int
	var start *timestampValue
	if err := store.db.QueryRowContext(t.Context(), "SELECT interview_started_at,(SELECT COUNT(*) FROM sessions WHERE room_id=$1),(SELECT COUNT(*) FROM room_admissions WHERE room_id=$1) FROM rooms WHERE id=$1", room.ID).Scan(&start, &sessions, &seats); err != nil || start != nil || sessions != 1 || seats != 0 {
		t.Fatalf("review rejoin allocated exam state: start=%v sessions=%d seats=%d %v", start, sessions, seats, err)
	}
}

func TestClassroomDeadlineLogout(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, closed := range []bool{false, true} {
				t.Run(fmt.Sprint(closed), func(t *testing.T) { checkDeadlineLogout(t, driver, closed) })
			}
		})
	}
}

func checkDeadlineLogout(t *testing.T, driver string, alreadyClosed bool) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	in := seatJoin(room, "Logout")
	joined, err := store.Join(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return d }
	if alreadyClosed {
		if _, err := store.ExpireRooms(t.Context(), d, nil); err != nil {
			t.Fatal(err)
		}
	}
	notifications := 0
	store.notify = func(string) { notifications++; checkClosedDeadlineRow(t, store, room.ID) }
	if err := store.Logout(t.Context(), room.Alias, in.Token); err != nil {
		t.Fatal(err)
	}
	checkClosedDeadlineRow(t, store, room.ID)
	var revoked, seats, closes int
	if err := store.db.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM sessions WHERE id=$1 AND revoked_at IS NOT NULL),(SELECT COUNT(*) FROM room_admissions WHERE room_id=$2 AND revoked_at IS NULL),(SELECT COUNT(*) FROM room_events WHERE room_id=$2 AND event_type='room.closed')`, joined.Session.ID, room.ID).Scan(&revoked, &seats, &closes); err != nil || revoked != 1 || seats != 1 || closes != 1 {
		t.Fatalf("logout state revoked=%d seats=%d closes=%d %v", revoked, seats, closes, err)
	}
	for range 2 {
		if err := store.Logout(t.Context(), room.Alias, in.Token); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Logout(t.Context(), room.Alias, access.Hash("invalid")); err != nil {
		t.Fatal(err)
	}
	if err := store.Logout(t.Context(), "missing-room", in.Token); err != nil {
		t.Fatal(err)
	}
	wantNotify := 1
	if alreadyClosed {
		wantNotify = 0
	}
	if notifications != wantNotify {
		t.Fatalf("logout notifications=%d want%d", notifications, wantNotify)
	}
}

func TestClassroomDeadlineDelegateIssuance(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			d := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(d)); err != nil {
				t.Fatal(err)
			}
			store.now = func() time.Time { return d }
			notifications := 0
			store.notify = func(string) { notifications++; checkClosedDeadlineRow(t, store, room.ID) }
			joined, err := store.DelegateReview(t.Context(), room.ID, access.Hash("delegate-at-D"), d.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if joined.Room.Status != "closed" || joined.Session.Role != access.Delegated || joined.Session.Rights != (access.Rights{CanReview: true}) || notifications != 1 {
				t.Fatalf("delegate issuance inconsistent: %+v notify=%d", joined, notifications)
			}
			var start *timestampValue
			var seats, closes int
			var actor *string
			if err := store.db.QueryRowContext(t.Context(), "SELECT interview_started_at,closed_by,(SELECT COUNT(*) FROM room_admissions WHERE room_id=$1),(SELECT COUNT(*) FROM room_events WHERE room_id=$1 AND event_type='room.closed') FROM rooms WHERE id=$1", room.ID).Scan(&start, &actor, &seats, &closes); err != nil || start != nil || actor != nil || seats != 0 || closes != 1 {
				t.Fatalf("delegate created exam state start=%v actor=%v seats=%d closes=%d %v", start, actor, seats, closes, err)
			}
		})
	}
}
