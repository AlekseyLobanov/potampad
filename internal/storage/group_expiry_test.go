package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

func TestGroupExpiryRoles(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, role := range []string{"participant", "reviewer", "delegate"} {
			t.Run(driver+"/"+role, func(t *testing.T) { checkGroupExpiryRole(t, driver, role) })
		}
	}
}

func checkGroupExpiryRole(t *testing.T, driver, role string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	room := f.room(t, nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	expiry := now.Add(time.Hour)
	f.store.now = func() time.Time { return now }
	token := access.Hash(role)
	if role == "delegate" {
		if _, err := f.store.DelegateReview(ctx, room.ID, token, expiry.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	} else {
		in := seatJoin(room, role)
		if role == "reviewer" {
			grant := access.Hash("grant")
			if _, err := f.store.db.ExecContext(ctx, "INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)", room.ID, grant[:], f.store.timestamp(now)); err != nil {
				t.Fatal(err)
			}
			in.Reviewer = &grant
		}
		if _, err := f.store.Join(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(expiry)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Account(ctx, room.Alias, token); err != nil {
		t.Fatalf("before expiry %v", err)
	}
	now = expiry
	if _, err := f.store.Account(ctx, room.Alias, token); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("equality account %v", err)
	}
	if _, err := f.store.ExamState(ctx, collaboration.Actor{Alias: room.Alias, Token: token}); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("equality exam %v", err)
	}
	if _, err := f.store.Availability(ctx, room.Alias); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("equality availability %v", err)
	}
	var deleting any
	if err := f.store.db.QueryRowContext(ctx, "SELECT deleting_at FROM room_groups WHERE id=$1", f.group.ID).Scan(&deleting); err != nil || deleting != nil {
		t.Fatalf("access check waited for worker %v %v", deleting, err)
	}
}
