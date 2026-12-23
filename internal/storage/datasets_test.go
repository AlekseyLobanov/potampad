package storage

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"go.uber.org/zap"
)

func TestClassroomFiles(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomFiles(t, driver) })
	}
}

func checkClassroomFiles(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	first, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "First"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	owner := FileOwner{Scope: "group", ID: first.ID, Principal: actor}
	info, err := store.PutFile(t.Context(), owner, "Data.csv", strings.NewReader("x,y\n1,2\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	other := FileOwner{Scope: "group", ID: second.ID, Principal: actor}
	if _, err := store.PutFile(t.Context(), other, "data.csv", strings.NewReader("x,y\n1,2\n"), ""); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM file_blobs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedup %d %v", count, err)
	}
	same, err := store.PutFile(t.Context(), owner, "Data.csv", strings.NewReader("x,y\n1,2\n"), "")
	if err != nil || same.Version != info.Version {
		t.Fatalf("identical %+v %v", same, err)
	}
	if _, err := store.PutFile(t.Context(), owner, "Data.csv", strings.NewReader("different"), ""); !errors.Is(err, ErrFileVersion) {
		t.Fatalf("replace missing precondition %v", err)
	}
	if _, err := store.PutFile(t.Context(), owner, "Data.csv", strings.NewReader("x,y\n1,2\n"), "stale"); !errors.Is(err, ErrFileVersion) {
		t.Fatalf("identical stale precondition %v", err)
	}
	for _, name := range []string{"../bad", "bad/name", "bad\\name", "%2e%2e", "a\x00", strings.Repeat("a", 129)} {
		if _, err := store.PutFile(t.Context(), owner, name, strings.NewReader(""), ""); !errors.Is(err, collaboration.ErrInvalidRequest) {
			t.Fatalf("name %q %v", name, err)
		}
	}
	for n := 1; n < 32; n++ {
		if _, err := store.PutFile(t.Context(), owner, fmt.Sprintf("file%d", n), strings.NewReader(""), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.PutFile(t.Context(), owner, "overflow", strings.NewReader(""), ""); !errors.Is(err, ErrFileLimit) {
		t.Fatalf("33rd file %v", err)
	}
	if _, err := store.PutFile(t.Context(), other, "too-large", bytes.NewReader(make([]byte, (50<<20)+1)), ""); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("raw bound %v", err)
	}
	if err := store.DeleteFile(t.Context(), owner, "Data.csv", ""); !errors.Is(err, ErrFileVersion) {
		t.Fatalf("delete missing precondition %v", err)
	}
	if err := store.DeleteFile(t.Context(), owner, "Data.csv", info.Version); err != nil {
		t.Fatal(err)
	}
}

func TestClassroomFilesPreconditions(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomFilePreconditions(t, driver) })
	}
}

func checkClassroomFilePreconditions(t *testing.T, driver string) {
	t.Helper()
	store, room, group := seatRoom(t, driver, nil)
	owner := FileOwner{Scope: "group", ID: group.ID, Principal: Principal{Kind: PrincipalAdmin}}
	if _, err := store.PutFile(t.Context(), owner, "absent", strings.NewReader("x"), "stale"); !errors.Is(err, ErrFileVersion) {
		t.Fatalf("missing binding precondition %v", err)
	}
	info, err := store.PutFile(t.Context(), owner, "shared", strings.NewReader("shared"), "")
	if err != nil {
		t.Fatal(err)
	}
	personal := FileOwner{Scope: "room", ID: room.ID, Principal: owner.Principal}
	if _, err := store.PutFile(t.Context(), personal, "SHARED", strings.NewReader("different"), ""); !errors.Is(err, ErrFileNameConflict) {
		t.Fatalf("shared collision %v", err)
	}
	if _, err := store.PutFile(t.Context(), personal, "personal", strings.NewReader("personal"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutFile(t.Context(), owner, "PERSONAL", strings.NewReader("different"), ""); !errors.Is(err, ErrFileNameConflict) {
		t.Fatalf("personal collision %v", err)
	}
	got, body, err := store.GetFile(t.Context(), owner, "shared")
	if err != nil || string(body) != "shared" || got.Version != info.Version {
		t.Fatalf("management read %+v %q %v", got, body, err)
	}
	in := seatJoin(room, "student")
	if _, err := store.Join(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	student := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	items, err := store.RoomFiles(t.Context(), student)
	if err != nil || len(items) != 2 || items[0].Name != "personal" {
		t.Fatalf("projection %+v %v", items, err)
	}
	if _, _, err := store.RoomFile(t.Context(), collaboration.Actor{Alias: room.Alias, Token: access.Hash("other room")}, "shared"); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("cross-room %v", err)
	}
	for _, o := range []FileOwner{owner, personal} {
		if _, err := store.PutFile(t.Context(), o, "late", strings.NewReader(""), ""); !errors.Is(err, ErrFilesFrozen) {
			t.Fatalf("frozen %v", err)
		}
	}
	if err := store.RevokeAdmission(t.Context(), owner.Principal, room.ID, func() string {
		account, err := store.Account(t.Context(), student.Alias, student.Token)
		if err != nil {
			t.Fatal(err)
		}
		return account.Session.ParticipantID
	}()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RoomFiles(t.Context(), student); !errors.Is(err, access.ErrSessionRequired) {
		t.Fatalf("revoked %v", err)
	}
}

func TestClassroomFilesJoinRace(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, nil)
			owner := FileOwner{Scope: "group", ID: group.ID, Principal: Principal{Kind: PrincipalAdmin}}
			ready := make(chan struct{})
			results := make(chan error, 2)
			go func() {
				<-ready
				_, err := store.PutFile(t.Context(), owner, "racing", strings.NewReader("x"), "")
				results <- err
			}()
			go func() { <-ready; _, err := store.Join(t.Context(), seatJoin(room, "racer")); results <- err }()
			close(ready)
			for range 2 {
				err := <-results
				if err != nil && !errors.Is(err, ErrFilesFrozen) {
					t.Fatal(err)
				}
			}
			if _, err := store.PutFile(t.Context(), owner, "after", strings.NewReader("x"), ""); !errors.Is(err, ErrFilesFrozen) {
				t.Fatalf("post-admission mutation %v", err)
			}
			if _, _, err := store.CloseManagedRoom(t.Context(), owner.Principal, room.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ListFiles(t.Context(), owner); err != nil {
				t.Fatal("management closed review", err)
			}
		})
	}
}

func TestClassroomFilesAggregate(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, nil)
			owner := FileOwner{Scope: "room", ID: room.ID, Principal: Principal{Kind: PrincipalAdmin}}
			for _, name := range []string{"first", "second"} {
				info, err := store.PutFile(t.Context(), owner, name, io.LimitReader(zeroDatasetReader{}, maxFileRaw), "")
				if err != nil || info.SizeBytes != maxFileRaw {
					t.Fatalf("50MiB boundary %+v %v", info, err)
				}
			}
			if _, err := store.PutFile(t.Context(), FileOwner{Scope: "group", ID: group.ID, Principal: owner.Principal}, "shared", strings.NewReader("x"), ""); !errors.Is(err, ErrFileLimit) {
				t.Fatalf("group member100MiB overflow %v", err)
			}
			large := make([]byte, maxFileStored+1)
			if _, err := rand.Read(large); err != nil {
				t.Fatal(err)
			}
			if _, err := store.PutFile(t.Context(), owner, "stored-overflow", bytes.NewReader(large), ""); !errors.Is(err, ErrFileTooLarge) {
				t.Fatalf("stored10MiB+1 %v", err)
			}
		})
	}
}

type zeroDatasetReader struct{}

func (zeroDatasetReader) Read(buffer []byte) (int, error) { clear(buffer); return len(buffer), nil }

func TestClassroomFilesOrdinaryClosed(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			input := roomInput("ordinary-files")
			room, err := store.Create(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			owner := FileOwner{Scope: "room", ID: room.ID, Principal: Principal{Kind: PrincipalAdmin}}
			if _, err := store.PutFile(t.Context(), owner, "data", strings.NewReader("x"), ""); err != nil {
				t.Fatal(err)
			}
			join := JoinInput{Alias: room.Alias, DisplayName: "Student", Token: access.Hash("ordinary-file-student")}
			if _, err := store.Join(t.Context(), join); err != nil {
				t.Fatal(err)
			}
			reviewer := collaboration.Actor{Alias: room.Alias, Token: input.SessionDigest}
			if _, _, err := store.CloseRoom(t.Context(), reviewer); err != nil {
				t.Fatal(err)
			}
			if _, err := store.RoomFiles(t.Context(), collaboration.Actor{Alias: room.Alias, Token: join.Token}); !errors.Is(err, access.ErrRoomClosed) {
				t.Fatalf("ordinary closed private list %v", err)
			}
			if _, _, err := store.RoomFile(t.Context(), collaboration.Actor{Alias: room.Alias, Token: join.Token}, "data"); !errors.Is(err, access.ErrRoomClosed) {
				t.Fatalf("ordinary closed private body %v", err)
			}
			if _, _, err := store.RoomFile(t.Context(), reviewer, "data"); err != nil {
				t.Fatalf("reviewer closed review %v", err)
			}
		})
	}
}

func TestClassroomFilesAPICredential(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, _ := seatRoom(t, driver, nil)
			token, raw, err := store.CreateAPIToken(t.Context(), "Synthetic dataset operator", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			owner := FileOwner{Scope: "room", ID: room.ID, Principal: Principal{Kind: PrincipalAPI, ID: token.ID}}
			ctx := WithManagementCredential(t.Context(), raw)
			info, err := store.PutFile(ctx, owner, "data", strings.NewReader("x"), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.ListFiles(ctx, owner); err != nil {
				t.Fatal("API read transaction", err)
			}
			if _, _, err := store.GetFile(ctx, owner, "data"); err != nil {
				t.Fatal("API body read transaction", err)
			}
			disabled := true
			if err := store.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ListFiles(ctx, owner); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatalf("disabled API read %v", err)
			}
			if err := store.DeleteFile(ctx, owner, "data", info.Version); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatalf("disabled API mutation %v", err)
			}
		})
	}
}

func TestClassroomFilesEmptyCloseAndDeadline(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			for _, expired := range []bool{false, true} {
				store, room, group := seatRoom(t, driver, nil)
				actor := Principal{Kind: PrincipalAdmin}
				if expired {
					past := time.Now().UTC().Add(-time.Second)
					if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET deadline_at=$2 WHERE room_id=$1", room.ID, store.timestamp(past)); err != nil {
						t.Fatal(err)
					}
				} else {
					if _, _, err := store.CloseManagedRoom(t.Context(), actor, room.ID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := store.PutFile(t.Context(), FileOwner{Scope: "group", ID: group.ID, Principal: actor}, "late", strings.NewReader("x"), ""); !errors.Is(err, ErrFilesFrozen) {
					t.Fatalf("empty closed/expired shared mutation %v", err)
				}
				var status string
				if err := store.db.QueryRowContext(t.Context(), "SELECT status FROM rooms WHERE id=$1", room.ID).Scan(&status); err != nil || status != "closed" {
					t.Fatalf("deadline closure durable %s %v", status, err)
				}
			}
		})
	}
}

func TestClassroomFilesOwners(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, nil)
			for _, owner := range []FileOwner{{Scope: "room", ID: room.ID, Principal: Principal{Kind: PrincipalAdmin}}, {Scope: "group", ID: group.ID, Principal: Principal{Kind: PrincipalAdmin}}} {
				upper := owner
				upper.ID = strings.ToUpper(upper.ID)
				info, err := store.PutFile(t.Context(), upper, "data", strings.NewReader("x"), "")
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := store.GetFile(t.Context(), upper, "data"); err != nil {
					t.Fatal("uppercase owner read", err)
				}
				if err := store.DeleteFile(t.Context(), upper, "data", info.Version); err != nil {
					t.Fatal("uppercase owner delete", err)
				}
				for _, bad := range []string{"bad-id", "00000000-0000-0000-0000-00000000000z"} {
					owner.ID = bad
					_, err := store.ListFiles(t.Context(), owner)
					expected := ErrRoomNotFound
					if owner.Scope == "group" {
						expected = ErrGroupNotFound
					}
					if !errors.Is(err, expected) {
						t.Fatalf("malformed owner %s %v", bad, err)
					}
				}
			}
		})
	}
}

func TestClassroomFilesFrozenReauthorizes(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store, room, group := seatRoom(t, driver, nil)
			if _, _, err := store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, room.ID); err != nil {
				t.Fatal(err)
			}
			expires := time.Now().UTC().Add(time.Hour)
			token, raw, err := store.CreateAPIToken(t.Context(), "Synthetic expiring operator", &expires, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			samples := 0
			store.now = func() time.Time {
				samples++
				if samples == 1 {
					return expires.Add(-time.Microsecond)
				}
				return expires
			}
			owner := FileOwner{Scope: "group", ID: group.ID, Principal: Principal{Kind: PrincipalAPI, ID: token.ID}}
			if _, err := store.PutFile(WithManagementCredential(t.Context(), raw), owner, "late", strings.NewReader("x"), ""); !errors.Is(err, access.ErrAPIRequired) {
				t.Fatalf("frozen path bypassed post-lock credential expiry %v", err)
			}
		})
	}
}
