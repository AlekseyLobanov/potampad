package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func seatRoom(t *testing.T, driver string, change func(*ManagedRoomInput)) (*Rooms, ManagedRoom, RoomGroup) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	group, err := store.CreateRoomGroup(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), GroupInput{Title: "Synthetic exam"})
	if err != nil {
		t.Fatal(err)
	}
	in := ManagedRoomInput{GroupID: &group.ID, MaxUsers: new(1), Policy: settings.DefaultPolicy(), Content: "x\n", Notes: "private"}
	if change != nil {
		change(&in)
	}
	room, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), in)
	if err != nil {
		t.Fatal(err)
	}
	return store, room, group
}

func seatJoin(room ManagedRoom, name string) JoinInput {
	return JoinInput{Alias: room.Alias, DisplayName: name, Token: access.Hash(name), ProtocolVersion: 3}
}

func TestClassroomSeat(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Run("last seat race", func(t *testing.T) { checkSeatRace(t, driver) })
			t.Run("cookie reload and tabs reuse seat", func(t *testing.T) { checkSeatReuse(t, driver) })
			t.Run("lost cookie and manual reset preserve history and start", func(t *testing.T) { checkSeatReset(t, driver) })
			t.Run("reviewer excluded and upgrade frees seat", func(t *testing.T) { checkSeatReviewer(t, driver) })
			t.Run("old client rejected before seat", func(t *testing.T) { checkSeatVersion(t, driver) })
			t.Run("window and deadline", func(t *testing.T) { checkSeatWindow(t, driver) })
		})
	}
}

func checkSeatRace(t *testing.T, driver string) {
	t.Helper()
	store, room, group := seatRoom(t, driver, nil)
	type result struct {
		joined Joined
		err    error
	}
	results := make(chan result, 2)
	for _, name := range []string{"A", "B"} {
		go func() { j, e := store.Join(t.Context(), seatJoin(room, name)); results <- result{j, e} }()
	}
	wins, full := 0, 0
	for range 2 {
		r := <-results
		switch {
		case r.err == nil:
			wins++
		case errors.Is(r.err, ErrAdmissionFull):
			full++
		default:
			t.Fatal(r.err)
		}
	}
	if wins != 1 || full != 1 {
		t.Fatalf("race wins=%d full=%d", wins, full)
	}
	var seats, sessions int
	var frozen *timestampValue
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM room_admissions WHERE room_id=$1 AND revoked_at IS NULL", room.ID).Scan(&seats); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sessions WHERE room_id=$1", room.ID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(t.Context(), "SELECT files_frozen_at FROM room_groups WHERE id=$1", group.ID).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	if seats != 1 || sessions != 1 || frozen == nil {
		t.Fatalf("seats%d sessions%d frozen%v", seats, sessions, frozen)
	}
}

func checkSeatReuse(t *testing.T, driver string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	in := seatJoin(room, "A")
	first, err := store.Join(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE rooms SET admission_locked=true WHERE id=$1", room.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		in.Previous = &in.Token
		j, err := store.Join(t.Context(), in)
		if err != nil || j.Issued || j.Session.ParticipantID != first.Session.ParticipantID {
			t.Fatalf("reuse %+v %v", j, err)
		}
		if _, _, err := store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "B")); !errors.Is(err, access.ErrAdmissionLocked) {
		t.Fatalf("locked %v", err)
	}
}

func checkSeatReset(t *testing.T, driver string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, func(in *ManagedRoomInput) { in.TimeLimitMS = new(int64(60000)) })
	in := seatJoin(room, "A")
	first, err := store.Join(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	state, client, err := store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.ExamState(t.Context(), actor)
	if err != nil || before.FirstJoinAt == nil || before.DeadlineAt == nil {
		t.Fatalf("start %+v %v", before, err)
	}
	svc := collaboration.NewService(store)
	_, err = svc.PushBatch(t.Context(), actor, collaboration.BatchRequest{ProtocolVersion: 3, ClientID: client, BatchID: newUUID(time.Now()), BaseRevision: 0, Updates: []collaboration.Edit{{Changes: []byte(`[[0,"y"],2]`)}}})
	if err != nil {
		t.Fatal(err)
	}
	if state.Document.Text != "x\n" {
		t.Fatal("wrong seed")
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "lost")); !errors.Is(err, ErrAdmissionFull) {
		t.Fatalf("lost cookie %v", err)
	}
	finishSeatReset(t, store, room, in, first, client, before)
}

func finishSeatReset(t *testing.T, store *Rooms, room ManagedRoom, in JoinInput, first Joined, client string, before ExamState) {
	t.Helper()
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	if err := store.RevokeAdmission(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, first.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeAdmission(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, first.Session.ParticipantID); err != nil {
		t.Fatal(err)
	}
	var audit string
	if err := store.db.QueryRowContext(t.Context(), "SELECT after_state FROM management_audit WHERE room_id=$1 AND action='room.admission_revoked'", room.ID).Scan(&audit); err != nil || !strings.Contains(audit, "participant_id") {
		t.Fatalf("reset audit %s %v", audit, err)
	}
	if _, err := store.ReadDocument(t.Context(), actor); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("old read %v", err)
	}
	if _, err := store.ReadSync(t.Context(), actor, client, 1, 100); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("old stream %v", err)
	}
	if _, err := collaboration.NewService(store).PushBatch(t.Context(), actor, collaboration.BatchRequest{ProtocolVersion: 3, ClientID: client, BatchID: newUUID(time.Now()), BaseRevision: 1, Updates: []collaboration.Edit{{Changes: []byte(`[3,[0,"z"]]`)}}}); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("old write %v", err)
	}
	next := seatJoin(room, "B")
	j, err := store.Join(t.Context(), next)
	if err != nil || j.Session.ParticipantID == first.Session.ParticipantID {
		t.Fatalf("fresh %+v %v", j, err)
	}
	after, err := store.ExamState(t.Context(), collaboration.Actor{Alias: room.Alias, Token: next.Token})
	if err != nil || !after.FirstJoinAt.Equal(*before.FirstJoinAt) || !after.DeadlineAt.Equal(*before.DeadlineAt) {
		t.Fatalf("reset time %+v %v", after, err)
	}
	doc, err := store.ReadDocument(t.Context(), collaboration.Actor{Alias: room.Alias, Token: next.Token})
	if err != nil || doc.Text != "yx\n" || doc.Revision != 1 {
		t.Fatalf("lost history %+v %v", doc, err)
	}
}

func checkSeatReviewer(t *testing.T, driver string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	grant := access.Hash("reviewer-grant")
	if _, err := store.db.ExecContext(t.Context(), "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", room.ID, grant[:], store.timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	reviewer := seatJoin(room, "Reviewer")
	reviewer.Reviewer = &grant
	r, err := store.Join(t.Context(), reviewer)
	if err != nil {
		t.Fatal(err)
	}
	student := seatJoin(room, "A")
	j, err := store.Join(t.Context(), student)
	if err != nil {
		t.Fatal(err)
	}
	student.Previous = &student.Token
	student.Reviewer = &grant
	promoted, err := store.Join(t.Context(), student)
	if err != nil || promoted.Session.ParticipantID != j.Session.ParticipantID || promoted.Session.Role != access.Reviewer {
		t.Fatalf("upgrade %+v %v", promoted, err)
	}
	if err := store.RevokeAdmission(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, promoted.Session.ParticipantID); !errors.Is(err, ErrAdmissionNotFound) {
		t.Fatalf("reviewer targeted by seat reset %v", err)
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "B")); err != nil {
		t.Fatalf("upgrade did not free seat %v", err)
	}
	ctx := WithReviewerCredential(t.Context(), reviewer.Token)
	list, err := store.ListAdmissions(ctx, Principal{Kind: PrincipalReviewer, ID: r.Session.ID}, room.ID, ClassroomPage{Limit: 51})
	if err != nil || len(list) != 2 || list[0].RevokedAt == nil {
		t.Fatalf("admissions %+v %v", list, err)
	}
	if err := store.RevokeAdmission(ctx, Principal{Kind: PrincipalReviewer, ID: r.Session.ID}, room.ID, list[1].ParticipantID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListAdmissions(t.Context(), Principal{Kind: PrincipalReviewer, ID: r.Session.ID}, room.ID, ClassroomPage{Limit: 51}); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("fake actor %v", err)
	}
}

func checkSeatVersion(t *testing.T, driver string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	for _, version := range []int{0, 1, 2, 4} {
		in := seatJoin(room, "A")
		in.ProtocolVersion = version
		if _, err := store.Join(t.Context(), in); !errors.Is(err, collaboration.ErrUpgradeRequired) {
			t.Fatalf("version%d %v", version, err)
		}
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sessions WHERE room_id=$1", room.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("old allocated %d %v", count, err)
	}
	ordinary := roomInput("ordinary-metadata-seat")
	r, err := store.Create(t.Context(), ordinary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PatchReviewerMetadata(t.Context(), collaboration.Actor{Alias: r.Alias, Token: ordinary.SessionDigest}, MetadataPatch{ExpectedVersion: 0, Notes: new("private")}); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{1, 2} {
		if _, _, err := store.BootstrapVersion(t.Context(), r.Alias, ordinary.SessionDigest, version); err != nil {
			t.Fatalf("ordinary version%d %v", version, err)
		}
	}
}

func checkSeatWindow(t *testing.T, driver string) {
	t.Helper()
	now := time.Now().UTC()
	begin := now.Add(time.Hour)
	end := begin.Add(time.Hour)
	store, room, _ := seatRoom(t, driver, func(in *ManagedRoomInput) { in.BeginAt = &begin; in.EndAt = &end })
	availability, err := store.Availability(t.Context(), room.Alias)
	if err != nil || availability.State != "scheduled" || availability.OpensAt == nil {
		t.Fatalf("availability %+v %v", availability, err)
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "A")); !errors.As(err, new(WindowNotStartedError)) {
		t.Fatalf("early %v", err)
	}
	begin = now.Add(-time.Hour)
	end = now.Add(-time.Microsecond)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET begin_at=$2,end_at=$3,deadline_at=$3 WHERE room_id=$1", room.ID, store.timestamp(begin), store.timestamp(end)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Join(t.Context(), seatJoin(room, "A")); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("ended %v", err)
	}
}

func TestClassroomSeatLockTime(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			begin := time.Now().UTC().Add(-time.Hour)
			end := time.Now().UTC().Add(400 * time.Millisecond)
			store, room, _ := seatRoom(t, driver, func(in *ManagedRoomInput) { in.BeginAt = &begin; in.EndAt = &end })
			tx, err := store.beginWrite(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := store.roomForWrite(t.Context(), tx, room.Alias); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := store.Join(t.Context(), seatJoin(room, "blocked")); done <- err }()
			<-time.After(time.Until(end.Add(20 * time.Millisecond)))
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, access.ErrRoomClosed) {
				t.Fatalf("join accepted using time before write lock: %v", err)
			}
		})
	}
}

func TestClassroomSeatReviewerAfterDeadline(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			student := seatJoin(room, "Student")
			first, err := store.Join(t.Context(), student)
			if err != nil {
				t.Fatal(err)
			}
			grant := access.Hash("after-deadline-reviewer")
			if _, err := store.db.ExecContext(t.Context(), "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", room.ID, grant[:], store.timestamp(time.Now())); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(time.Now().Add(-time.Second))); err != nil {
				t.Fatal(err)
			}
			student.Previous = &student.Token
			student.Reviewer = &grant
			promoted, err := store.Join(t.Context(), student)
			if err != nil || promoted.Session.ParticipantID != first.Session.ParticipantID || promoted.Session.Role != access.Reviewer {
				t.Fatalf("valid reviewer grant must allow postdeadline review %+v %v", promoted, err)
			}
		})
	}
}

func TestClassroomSeatAuthorization(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkSeatAuthorization(t, driver) })
	}
}

func checkSeatAuthorization(t *testing.T, driver string) {
	t.Helper()
	store, room, _ := seatRoom(t, driver, nil)
	in := seatJoin(room, "Student")
	student, err := store.Join(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	token, raw, err := store.CreateAPIToken(t.Context(), "seat operator", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p := Principal{Kind: PrincipalAPI, ID: token.ID}
	ctx := WithManagementCredential(t.Context(), raw)
	if list, err := store.ListAdmissions(ctx, p, room.ID, ClassroomPage{Limit: 2}); err != nil || len(list) != 1 {
		t.Fatalf("API list %+v %v", list, err)
	}
	if err := store.ChangeAPIToken(t.Context(), token.ID, new(true), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeAdmission(ctx, p, room.ID, student.Session.ParticipantID); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("revoked token reset %v", err)
	}
	if _, err := store.ListAdmissions(ctx, p, room.ID, ClassroomPage{Limit: 2}); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatalf("revoked token list %v", err)
	}
	delegated := access.Hash("seat-delegate")
	delegate, err := store.DelegateReview(t.Context(), room.ID, delegated, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	dctx := WithReviewerCredential(t.Context(), delegated)
	actor := Principal{Kind: PrincipalReviewer, ID: delegate.Session.ID}
	if _, err := store.ListAdmissions(dctx, actor, room.ID, ClassroomPage{Limit: 2}); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeAdmission(dctx, actor, room.ID, student.Session.ParticipantID); !errors.Is(err, access.ErrReviewerRequired) {
		t.Fatalf("delegate reset %v", err)
	}
	if _, err := store.ListAdmissions(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, ClassroomPage{Limit: 2, Cursor: "bad"}); !errors.Is(err, collaboration.ErrInvalidCursor) {
		t.Fatalf("invalid cursor %v", err)
	}
	if err := store.RevokeAdmission(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID, "bad"); !errors.Is(err, ErrAdmissionNotFound) {
		t.Fatalf("bad participant %v", err)
	}
}

func TestClassroomSeatDeadlineMinimum(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, limit := range []int64{1000, 3600000} {
			t.Run(driver+time.Duration(limit).String(), func(t *testing.T) {
				begin := time.Now().UTC().Add(-time.Hour)
				end := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
				store, room, _ := seatRoom(t, driver, func(in *ManagedRoomInput) { in.BeginAt = &begin; in.EndAt = &end; in.TimeLimitMS = &limit })
				student := seatJoin(room, "Student")
				if _, err := store.Join(t.Context(), student); err != nil {
					t.Fatal(err)
				}
				state, err := store.ExamState(t.Context(), collaboration.Actor{Alias: room.Alias, Token: student.Token})
				if err != nil {
					t.Fatal(err)
				}
				if limit == 1000 {
					if state.DeadlineAt.Sub(*state.FirstJoinAt) != time.Second {
						t.Fatalf("limit deadline %v start%v", state.DeadlineAt, state.FirstJoinAt)
					}
				} else if !state.DeadlineAt.Equal(end) {
					t.Fatalf("window deadline %v want%v", state.DeadlineAt, end)
				}
			})
		}
	}
}

func TestClassroomSeatLogout(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			in := seatJoin(room, "Student")
			if _, err := store.Join(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			if err := store.Logout(t.Context(), room.Alias, in.Token); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Join(t.Context(), seatJoin(room, "Lost")); !errors.Is(err, ErrAdmissionFull) {
				t.Fatalf("logout released lifetime seat: %v", err)
			}
		})
	}
}
