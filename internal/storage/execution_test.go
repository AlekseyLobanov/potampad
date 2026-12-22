package storage

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestExecutionRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			req := StartRunRequest{
				Language: "python", EventSeq: 1,
			}
			type result struct {
				request StartRunRequest
				reply   StartRunReply
				err     error
			}
			results := make(chan result, 2)
			var race sync.WaitGroup
			for range cap(results) {
				attempt := req
				attempt.ClientID = client
				attempt.RequestID = newUUID(time.Now())
				race.Go(func() {
					reply, err := store.StartRun(t.Context(), actor, attempt)
					results <- result{attempt, reply, err}
				})
			}
			race.Wait()
			close(results)
			var winner result
			var accepted int
			for candidate := range results {
				if candidate.err == nil {
					winner = candidate
					accepted++
				} else if !errors.Is(candidate.err, collaboration.ErrStateConflict) {
					t.Fatal(candidate.err)
				}
			}
			if accepted != 1 {
				t.Fatalf("accepted %d starts", accepted)
			}
			retry, err := store.StartRun(t.Context(), actor, winner.request)
			if err != nil || retry.RunID != winner.reply.RunID || retry.FinishToken != winner.reply.FinishToken {
				t.Fatalf("start retry mismatch or error: %v", err)
			}
			winner.request.Language = "go"
			if _, err := store.StartRun(t.Context(), actor, winner.request); !errors.Is(err, collaboration.ErrIdempotencyConflict) {
				t.Fatalf("changed start retry: %v", err)
			}
			assertExecutionEvents(t, store, actor, client, "execution.started")
		})
	}
}

func TestExecutionTerminalRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			for _, terminal := range []string{"stop", "disable", "close"} {
				t.Run(terminal, func(t *testing.T) {
					checkTerminalOrder(t, store, terminal, false)
					checkTerminalOrder(t, store, terminal, true)
				})
			}
		})
	}
}

func checkTerminalOrder(t *testing.T, store *Rooms, terminal string, finishFirst bool) {
	t.Helper()
	actor, client := executionFixture(t, store)
	command := func() Command { return Command{ClientID: client, RequestID: newUUID(time.Now())} }
	start, err := store.StartRun(t.Context(), actor, StartRunRequest{
		Command: command(), Language: "python", EventSeq: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	finish := func() RunTerminalReply {
		reply, err := store.FinishRun(t.Context(), actor, start.RunID, FinishRunRequest{
			Command: command(), FinishToken: start.FinishToken, Status: RunCompleted, Stdout: "ok",
		})
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if finishFirst && finish().Status != RunCompleted {
		t.Fatal("finish did not win")
	}
	events := []string{"execution.started", "execution.finished"}
	switch terminal {
	case "stop":
		_, err = store.StopRun(t.Context(), actor, start.RunID, StopRunRequest{Command: command()})
	case "disable":
		_, err = store.SetExecution(t.Context(), actor, SetExecutionRequest{Command: command(), Enabled: false})
		events = append(events, "execution.changed")
	case "close":
		_, _, err = store.CloseRoom(t.Context(), actor)
		events = append(events, "room.closed")
	}
	if err != nil {
		t.Fatal(err)
	}
	reply := finish()
	if reply.EventSeq != 3 || (reply.Status == RunCompleted) != finishFirst {
		t.Fatalf("terminal result was replaced: %+v", reply)
	}
	assertExecutionEvents(t, store, actor, client, events...)
}

func TestExecutionSettingsReceipt(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor, client := executionFixture(t, store)
			same := SetExecutionRequest{Enabled: true, Command: executionCommandFor(client)}
			prior, err := store.SetExecution(t.Context(), actor, same)
			if err != nil || prior.EventSeq != 1 || !prior.Enabled {
				t.Fatalf("no-op settings receipt: %+v %v", prior, err)
			}
			disabled := same
			disabled.RequestID = newUUID(time.Now())
			disabled.Enabled = false
			if _, err := store.SetExecution(t.Context(), actor, disabled); err != nil {
				t.Fatal(err)
			}
			if repeated, err := store.SetExecution(t.Context(), actor, same); err != nil || repeated != prior {
				t.Fatalf("settings retry reapplied: %+v %v", repeated, err)
			}
			assertExecutionEvents(t, store, actor, client, "execution.changed")
			start := StartRunRequest{EventSeq: 2, Language: "python", Command: executionCommandFor(client)}
			if _, err := store.StartRun(t.Context(), actor, start); !errors.Is(err, ErrExecutionForbidden) {
				t.Fatalf("disabled room accepted a run: %v", err)
			}
			assertExecutionPurge(t, store, actor)
		})
	}
}

func assertExecutionPurge(t *testing.T, store *Rooms, actor collaboration.Actor) {
	t.Helper()
	db := store.db
	state, err := store.account(t.Context(), db, actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.beginWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := purgeRoom(t.Context(), tx, state.Room.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var records int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM execution_commands WHERE room_id=$1", state.Room.ID).
		Scan(&records); err != nil || records != 0 {
		t.Fatalf("purge left %d execution receipts: %v", records, err)
	}
}

func executionCommandFor(client string) Command {
	return Command{ClientID: client, RequestID: newUUID(time.Now())}
}

func executionFixture(t *testing.T, store *Rooms) (collaboration.Actor, string) {
	t.Helper()
	in := roomInput("runs-" + newUUID(time.Now()))
	policy := settings.DefaultExecutionPolicy()
	policy.EnabledByDefault = true
	policy.MinRunInterval = 0
	in.Policy.CodeExecution = &policy
	if _, err := store.Create(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: in.Alias, Token: access.Hash("session-" + in.Alias)}
	_, client, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, collaboration.ExecutionProtocol)
	if err != nil {
		t.Fatal(err)
	}
	return actor, client
}

func assertExecutionEvents(t *testing.T, store *Rooms, actor collaboration.Actor, client string, want ...string) {
	t.Helper()
	page, err := store.ReadSync(t.Context(), actor, client, 1, 10)
	if err != nil || page.HeadRevision != 0 || len(page.Events) != len(want) {
		t.Fatalf("execution journal has wrong boundary: %v", err)
	}
	actual := make([]string, 0, len(page.Events))
	for _, event := range page.Events {
		if strings.Contains(string(event.Payload), "finish_token") {
			t.Fatal("event exposes the finish permission")
		}
		actual = append(actual, event.Type)
	}
	if !slices.Equal(actual, want) {
		t.Fatalf("unexpected events: %v, want %v", actual, want)
	}
}

func TestExecutionRestart(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			db := openRoomContractDB(t, driver)
			store := NewRooms(driver, zap.NewNop(), db)
			actor, client := executionFixture(t, store)
			start, err := store.StartRun(t.Context(), actor, StartRunRequest{
				Command: executionCommandFor(client), EventSeq: 1, Language: "python",
			})
			if err != nil {
				t.Fatal(err)
			}
			restarted := NewRooms(driver, zap.NewNop(), db)
			if _, err := restarted.ExpireRuns(t.Context(), start.Deadline.Add(-time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			state, _, err := restarted.BootstrapVersion(t.Context(), actor.Alias, actor.Token, collaboration.ExecutionProtocol)
			if err != nil || state.Execution.ActiveRun == nil || state.Execution.ActiveRun.RunID != start.RunID {
				t.Fatalf("run expired before deadline: %v", err)
			}
			if count, err := restarted.ExpireRuns(t.Context(), start.Deadline); err != nil || count < 1 {
				t.Fatalf("restart missed deadline: %d %v", count, err)
			}
			reply, err := restarted.FinishRun(t.Context(), actor, start.RunID, FinishRunRequest{
				Command: executionCommandFor(client), FinishToken: start.FinishToken, Status: RunCompleted,
			})
			if err != nil || reply.Status != RunInterrupted || reply.EventSeq != 3 {
				t.Fatalf("late result after restart: %+v %v", reply, err)
			}
			assertExecutionEvents(t, restarted, actor, client, "execution.started", "execution.finished")
		})
	}
}

func TestExecutionCut(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			withExecutionHistory(t, store, actor, client)
		})
	}
}

func withExecutionHistory(t *testing.T, store *Rooms, actor collaboration.Actor, client string) {
	t.Helper()
	ctx := t.Context()
	start := func(seq int64) StartRunReply {
		t.Helper()
		reply, err := store.StartRun(ctx, actor, StartRunRequest{
			Command: executionCommandFor(client), Revision: 0, Language: "python", EventSeq: seq,
		})
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	finish := func(run StartRunReply) {
		t.Helper()
		if _, err := store.FinishRun(ctx, actor, run.RunID, FinishRunRequest{
			Command: executionCommandFor(client), FinishToken: run.FinishToken, Status: RunCompleted, Stdout: "hi",
		}); err != nil {
			t.Fatal(err)
		}
	}
	a := start(1)
	finish(a)
	b := start(3)
	checkReverseRunCut(t, store, actor, a, b, func() { finish(b) })
	assertExecutionCut(t, store, actor, 2, []string{a.RunID}, 0)
	assertExecutionCut(t, store, actor, 4, []string{a.RunID, b.RunID}, 1)
	assertExecutionCut(t, store, actor, 5, []string{a.RunID, b.RunID}, 2)
	if _, _, err := store.CloseRoom(ctx, actor); err != nil {
		t.Fatal(err)
	}
	archive, err := store.ReadExport(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(archive)
	if err != nil || strings.Contains(string(encoded), a.FinishToken) ||
		!strings.Contains(string(encoded), "execution.started") || !strings.Contains(string(encoded), "execution.finished") {
		t.Fatal("execution data missing from export or secret present", err)
	}
}

func checkReverseRunCut(t *testing.T, store *Rooms, actor collaboration.Actor, earlier, later StartRunReply, betweenPages func()) {
	t.Helper()
	ctx := t.Context()
	at := store.timestamp(time.Now().UTC().Truncate(time.Microsecond))
	if _, err := store.db.ExecContext(ctx, "UPDATE execution_runs SET started_at=$1 WHERE id IN ($2,$3)",
		at, earlier.RunID, later.RunID); err != nil {
		t.Fatal(err)
	}
	query := history.Query{View: history.ReviewListView, Filter: feedRun, Detail: "revisions", Limit: 1}
	value, err := store.ReviewHistory(ctx, actor, query)
	if err != nil {
		t.Fatal(err)
	}
	page := value.(ReviewPage)
	if len(page.Items) != 1 || !page.HasMore || page.Items[0].Run.RunID != later.RunID || page.Items[0].Run.Result != nil {
		t.Fatalf("wrong initial reverse page: %+v", page)
	}
	betweenPages()
	query.Through, query.ThroughReview, query.After = &page.Event, &page.Review, page.Next
	value, err = store.ReviewHistory(ctx, actor, query)
	if err != nil {
		t.Fatal(err)
	}
	last := value.(ReviewPage)
	if len(last.Items) != 1 || last.HasMore || last.Items[0].Run.RunID != earlier.RunID || last.Event != page.Event {
		t.Fatalf("wrong final reverse page: %+v", last)
	}
	query.After = 0
	value, err = store.ReviewHistory(ctx, actor, query)
	if err != nil || value.(ReviewPage).Items[0].Run.Result != nil {
		t.Fatalf("late result leaked into old page: %+v %v", value, err)
	}
	checkCompactRunCut(t, store, actor, query, later.RunID)
}

func checkCompactRunCut(t *testing.T, store *Rooms, actor collaboration.Actor, query history.Query, runID string) {
	t.Helper()
	query.CompactRuns = true
	raw, err := store.ReviewHistory(t.Context(), actor, query)
	if err != nil {
		t.Fatal(err)
	}
	pinned := raw.(ReviewPage).Items[0].Run
	if pinned.RunID != runID || pinned.Status != "" || pinned.FinishedAt != nil || pinned.Result != nil {
		t.Fatalf("compact pinned run = %+v", pinned)
	}
	query.Through, query.ThroughReview = nil, nil
	raw, err = store.ReviewHistory(t.Context(), actor, query)
	if err != nil {
		t.Fatal(err)
	}
	fresh := raw.(ReviewPage).Items[0].Run
	if fresh.RunID != runID || fresh.Status != "completed" || fresh.FinishedAt == nil || fresh.Result != nil {
		t.Fatalf("compact completed run = %+v", fresh)
	}
}

func assertExecutionCut(t *testing.T, store *Rooms, actor collaboration.Actor, through int64, ids []string, finals int) {
	t.Helper()
	query := history.Query{View: history.FeedView, Through: &through, Limit: 1, RunsOnly: true}
	var actual []string
	var completed int
	for {
		raw, err := store.ReviewHistory(t.Context(), actor, query)
		if err != nil {
			t.Fatal(err)
		}
		page := raw.(FeedPage)
		if len(page.Items) != 1 || page.Through != through {
			t.Fatalf("wrong page size or cut: %+v", page)
		}
		for _, item := range page.Items {
			actual = append(actual, item.Run.RunID)
			if item.Run.Result != nil && item.Run.Result.Stdout == "hi" {
				completed++
			}
		}
		if !page.HasMore {
			break
		}
		query.After, query.AfterEvent = page.Next.Revision, page.Next.EventSeq
	}
	if !slices.Equal(actual, ids) || completed != finals {
		t.Fatalf("run ordering or finish cut mismatch: %v, %d", actual, completed)
	}
}

func TestExecutionBootstrapAfterLanguageChange(t *testing.T) {
	store := NewRooms("sqlite", zap.NewNop(), openRoomContractDB(t, "sqlite"))
	actor, client := executionFixture(t, store)
	start, err := store.StartRun(t.Context(), actor, StartRunRequest{
		Command: executionCommandFor(client), EventSeq: 1, Language: "python",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, language := range []string{"go", "python"} {
		if _, err := store.ChangeLanguage(t.Context(), actor, language, int64(i)+2); err != nil {
			t.Fatal(err)
		}
	}
	state, _, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, collaboration.ExecutionProtocol)
	if err != nil || state.Execution.ActiveRun == nil || state.Execution.ActiveRun.RunID != start.RunID ||
		state.Execution.ShowActive {
		t.Fatalf("late join exposed old run output: %v", err)
	}
}

func TestExecutionOutputNUL(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			start, err := store.StartRun(t.Context(), actor, StartRunRequest{
				Command: executionCommandFor(client), EventSeq: 1, Language: "python",
			})
			if err != nil {
				t.Fatal(err)
			}
			finish := FinishRunRequest{
				Command: executionCommandFor(client), FinishToken: start.FinishToken, Status: RunCompleted,
				Stdout: "out\x00put\n", Stderr: "\x00error\x00\n",
			}
			outcome, err := store.FinishRun(t.Context(), actor, start.RunID, finish)
			if err != nil || outcome.Status != RunCompleted {
				t.Fatalf("run with NUL did not finish: %+v %v", outcome, err)
			}
			retry, err := store.FinishRun(t.Context(), actor, start.RunID, finish)
			if err != nil || retry != outcome {
				t.Fatalf("duplicate finish was not idempotent: %+v %v", retry, err)
			}
			page, err := store.ReadSync(t.Context(), actor, client, 2, 1)
			if err != nil || len(page.Events) != 1 || page.Events[0].Type != "execution.finished" {
				t.Fatalf("expected a single terminal event: %+v %v", page, err)
			}
			var result RunFinished
			if err := json.Unmarshal(page.Events[0].Payload, &result); err != nil {
				t.Fatal(err)
			}
			if result.Stdout != "output\n" || result.Stderr != "error\n" {
				t.Fatalf("terminal event did not preserve the surrounding output: %q, %q", result.Stdout, result.Stderr)
			}
		})
	}
}
