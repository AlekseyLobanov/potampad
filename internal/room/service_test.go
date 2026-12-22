package room_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/alias"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/room"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"go.uber.org/zap"
)

func testService(t *testing.T) *room.Service {
	t.Helper()
	return testServiceFrom(t, "../../config.example.toml")
}

func testServiceFrom(t *testing.T, path string) *room.Service {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "rooms.db")
	db, err := storage.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := storage.Migrate(t.Context(), db, cfg.Database.Driver); err != nil {
		t.Fatal(err)
	}
	svc, err := room.NewService(room.Config{
		Alias: cfg.Alias, ResolveSettings: cfg.ResolveSettings,
	}, zap.NewNop(), storage.NewRooms(cfg.Database.Driver, zap.NewNop(), db))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestRoomCreation(t *testing.T) {
	svc := testService(t)
	ctx := t.Context()
	public, err := svc.PublicCreation(ctx)
	if err != nil || !public {
		t.Fatalf("public creation: %t %v", public, err)
	}
	created, token, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex", Alias: "  Blue-Room ", SessionMode: "bearer"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	if created.Room.Alias != "blue-room" || created.Session.Token != token || !access.ValidReviewerSecret(created.Secret) {
		t.Fatalf("invalid create response: room=%+v", created.Room)
	}
	if _, _, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex", Alias: "blue-room"}, "local"); !errors.Is(err, storage.ErrAliasTaken) {
		t.Fatalf("expected alias conflict: %v", err)
	}
	if _, _, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex", Alias: "blue room"}, "local"); !errors.Is(err, alias.ErrInvalidAlias) {
		t.Fatalf("accepted invalid alias: %v", err)
	}
	generated, _, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex"}, "local")
	if err != nil || len(strings.Split(generated.Room.Alias, "-")) != 3 {
		t.Fatalf("generate: %q, %v", generated.Room.Alias, err)
	}
}

func TestExecutionPolicySnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`[database]
driver = "sqlite"
[room_defaults]
allowed_languages = ["python", "plaintext"]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := testServiceFrom(t, path)
	_, token, err := svc.Create(t.Context(), room.CreateRequest{DisplayName: "Alex", Alias: "run-policy"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := svc.Bootstrap(t.Context(), "run-policy", token)
	if err != nil {
		t.Fatal(err)
	}
	value := snapshot.Settings["code_execution"]
	raw, err := json.Marshal(value)
	if err != nil || !strings.Contains(string(raw), `"allowed_languages":["python"]`) {
		t.Fatalf("expected intersection of room and execution languages: %s %v", raw, err)
	}
	var old settings.Policy
	if err := json.Unmarshal([]byte(`{"PolicyID":"legacy"}`), &old); err != nil {
		t.Fatal(err)
	}
	if _, ok := settings.ProjectPolicy(old, true)["code_execution"]; ok {
		t.Fatal("enabled execution projection for a legacy snapshot")
	}
}

func TestRoomSessions(t *testing.T) {
	svc := testService(t)
	ctx := t.Context()
	created, owner, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex", Alias: "demo"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	guest, token, err := svc.Enter(ctx, "demo", "", "local", room.JoinRequest{DisplayName: "  Sam  "}, false)
	if err != nil || guest.Session.Role != access.Participant || guest.Session.DisplayName != "Sam" {
		t.Fatalf("join: %+v %v", guest.Room, err)
	}
	bootstrap, err := svc.Bootstrap(ctx, "demo", token)
	if err != nil || bootstrap.InitialEventSeq != 1 || bootstrap.InitialRevision != 0 ||
		bootstrap.Settings["analytics"] != nil {
		t.Fatalf("guest bootstrap: %+v %v", bootstrap, err)
	}
	if _, err := svc.CheckClient(ctx, "demo", bootstrap.ClientID, owner); !errors.Is(err, access.ErrClientForbidden) {
		t.Fatalf("foreign editor client accepted: %v", err)
	}
	if _, err := svc.CheckClient(ctx, "demo", bootstrap.ClientID, token); err != nil {
		t.Fatal(err)
	}
	checkPromotion(t, svc, created, guest, token)
}

func checkPromotion(t *testing.T, svc *room.Service, created room.Created, guest room.SessionResult, token string) {
	t.Helper()
	ctx := t.Context()
	exchanged, secondToken, err := svc.Enter(ctx, "demo", token, "local",
		room.JoinRequest{Secret: created.Secret, SessionMode: "bearer"}, true)
	if err != nil || secondToken != "" || exchanged.Session.ParticipantID != guest.Session.ParticipantID ||
		exchanged.Session.Token != token || exchanged.Session.Role != access.Reviewer {
		t.Fatalf("expected promotion in place: %v", err)
	}
	bootstrap, err := svc.Bootstrap(ctx, "demo", token)
	if err != nil || bootstrap.Settings["analytics"] == nil {
		t.Fatalf("missing reviewer projection: %v", err)
	}
	link, err := svc.IssueReviewerLink(ctx, "demo", token)
	if err != nil || link.Secret == created.Secret || !strings.HasPrefix(link.URL, "/r/demo#reviewer=") {
		t.Fatal("reviewer link was not renewed")
	}
	if err := svc.Logout(ctx, "demo", token); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Account(ctx, "demo", token); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("session survived logout: %v", err)
	}
}

func TestUncredentialedRoomRequests(t *testing.T) {
	svc := testService(t)
	ctx := t.Context()
	if _, err := svc.Account(ctx, "demo", ""); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatal(err)
	}
	if err := svc.Logout(ctx, "demo", ""); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatal(err)
	}
	if _, err := svc.Bootstrap(ctx, "demo", ""); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatal(err)
	}
	if _, err := svc.CheckClient(ctx, "demo", "client", ""); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatal(err)
	}
	if _, _, err := svc.Enter(ctx, "demo", "", "local", room.JoinRequest{DisplayName: "bad\x00name"}, false); !errors.Is(err, room.ErrInvalidName) {
		t.Fatal(err)
	}
	if _, _, err := svc.Enter(ctx, "demo", "", "local", room.JoinRequest{Secret: "unknown"}, true); !errors.Is(err, access.ErrInvalidReviewer) {
		t.Fatal(err)
	}
}

func TestSessionLifetime(t *testing.T) {
	svc := testService(t)
	before := time.Now().Add(access.SessionLifetime)
	created, _, err := svc.Create(t.Context(), room.CreateRequest{DisplayName: "Alex"}, "local")
	if err != nil || created.Session.ExpiresAt.Before(before.Truncate(time.Millisecond)) {
		t.Fatalf("missing expiry: %v %v", created.Session.ExpiresAt, err)
	}
}

func TestReviewerAttemptsRate(t *testing.T) {
	svc := testService(t)
	for range 30 {
		_, _, err := svc.Enter(t.Context(), "demo", "", "remote", room.JoinRequest{Secret: "unknown"}, true)
		if !errors.Is(err, access.ErrInvalidReviewer) {
			t.Fatalf("unexpected reviewer response before rate limit: %v", err)
		}
	}
	if _, _, err := svc.Enter(t.Context(), "demo", "", "remote", room.JoinRequest{Secret: "unknown"}, true); !errors.Is(err, room.ErrRateLimited) {
		t.Fatalf("reviewer attempts were not rate limited: %v", err)
	}
}

func TestExecutionService(t *testing.T) {
	svc := testService(t)
	ctx := t.Context()
	_, token, err := svc.Create(ctx, room.CreateRequest{DisplayName: "Alex", Alias: "run-service"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := svc.BootstrapVersion(ctx, "run-service", token, collaboration.ExecutionProtocol)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: "run-service", Token: access.Hash(token)}
	command := func(which int) storage.Command {
		return storage.Command{ClientID: snapshot.ClientID, RequestID: fmt.Sprintf("019b3f00-0000-7000-8000-%012d", which)}
	}
	if _, err := svc.SetExecution(ctx, actor, storage.SetExecutionRequest{Command: command(1), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	run, err := svc.StartRun(ctx, actor, storage.StartRunRequest{Command: command(2), Language: "python", EventSeq: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StopRun(ctx, actor, run.RunID, storage.StopRunRequest{Command: command(3)}); err != nil {
		t.Fatal(err)
	}
	finish, err := svc.FinishRun(ctx, actor, run.RunID, storage.FinishRunRequest{
		Command: command(4), FinishToken: run.FinishToken, Status: storage.RunCompleted,
	})
	if err != nil || finish.Status != storage.RunStopped {
		t.Fatalf("unexpected run outcome: %+v %v", finish, err)
	}
}

func TestReviewAndAdmissionService(t *testing.T) {
	svc := testService(t)
	ctx := t.Context()
	created, token, err := svc.Create(ctx, room.CreateRequest{Alias: "room-review", DisplayName: "Owner"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: created.Room.Alias, Token: access.Hash(token)}
	if err := svc.SetAdmission(ctx, actor, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Enter(ctx, actor.Alias, "", "local", room.JoinRequest{DisplayName: "New"}, false); !errors.Is(err, access.ErrAdmissionLocked) {
		t.Fatalf("newcomer admission: %v", err)
	}
	note, err := svc.CreateReviewNote(ctx, actor, history.NoteCreate{Text: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateReviewNote(ctx, actor, note.ID, history.NoteUpdate{Text: "Changed", ExpectedVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateReviewNote(ctx, actor, note.ID, history.NoteUpdate{Text: "Stale", ExpectedVersion: 1}); !errors.Is(err, storage.ErrNoteConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	if _, err := svc.CreateReviewNote(ctx, actor, history.NoteCreate{}); !errors.Is(err, collaboration.ErrInvalidRequest) {
		t.Fatalf("empty note: %v", err)
	}
	if err := svc.RecordContext(ctx, actor, history.ContextSignal{}); !errors.Is(err, collaboration.ErrInvalidRequest) {
		t.Fatalf("invalid context: %v", err)
	}
	if err := svc.ObserveRoomConnection(ctx, actor.Alias, "", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Close(ctx, actor); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAdmission(ctx, actor, false); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("closed room admission: %v", err)
	}
	returning, _, err := svc.Enter(ctx, actor.Alias, token, "local", room.JoinRequest{}, false)
	if err != nil || returning.Session.Role != access.Reviewer {
		t.Fatalf("closed-room reviewer return: %+v %v", returning, err)
	}
}
