package storage

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
)

func TestGroupExpiryPostLock(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, action := range []string{"patch", "create"} {
			t.Run(driver+"/"+action, func(t *testing.T) { checkGroupPostLock(t, driver, action) })
		}
	}
}

func checkGroupPostLock(t *testing.T, driver, action string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	expiry := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	if _, err := f.store.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(expiry)); err != nil {
		t.Fatal(err)
	}
	var nanos atomic.Int64
	nanos.Store(expiry.Add(-time.Microsecond).UnixNano())
	f.store.now = func() time.Time { return time.Unix(0, nanos.Load()).UTC() }
	holder, err := f.store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if err := f.store.lockManagedGroup(ctx, holder, f.group.ID, expiry.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		if action == "patch" {
			var patch GroupPatch
			patch.ExpiresAt.Set = true
			patch.ExpectedVersion = 1
			_, err := f.store.PatchRoomGroup(ctx, f.actor, f.group.ID, patch)
			result <- err
		} else {
			_, err := f.store.CreateManagedRoom(ctx, f.actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &f.group.ID, Policy: settings.DefaultPolicy()})
			result <- err
		}
	}()
	waitOperationLock(t, f.store, holder)
	nanos.Store(expiry.UnixNano())
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("post-lock group expiry %s: %v", action, err)
	}
	var version int
	if err := f.store.db.QueryRowContext(ctx, "SELECT version FROM room_groups WHERE id=$1", f.group.ID).Scan(&version); err != nil || version != 1 {
		t.Fatalf("expired group changed %d %v", version, err)
	}
}

func TestGroupDeleteAuthorityPostLock(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		t.Run(driver, func(t *testing.T) {
			f := newOperationFixture(t, driver)
			ctx := t.Context()
			expiry := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
			_, raw, err := f.store.CreateAPIToken(ctx, "delete", &expiry, expiry.Add(-time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			actor, err := f.store.AuthenticateAPI(ctx, raw, expiry.Add(-time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			var nanos atomic.Int64
			nanos.Store(expiry.Add(-time.Microsecond).UnixNano())
			f.store.now = func() time.Time { return time.Unix(0, nanos.Load()).UTC() }
			holder, err := f.store.beginWrite(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback() }()
			if err := f.store.lockManagedGroup(ctx, holder, f.group.ID, expiry.Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			key := newUUID(time.Now())
			result := make(chan error, 1)
			go func() {
				result <- f.store.DeleteManagedGroup(WithManagementCredential(ctx, raw), actor, f.group.ID, key, DeleteGroupInput{ConfirmID: f.group.ID})
			}()
			waitOperationLock(t, f.store, holder)
			nanos.Store(expiry.UnixNano())
			if err := holder.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, access.ErrAPIRequired) {
				t.Fatalf("expired delete authority %v", err)
			}
			var marked any
			if err := f.store.db.QueryRowContext(ctx, "SELECT deleting_at FROM room_groups WHERE id=$1", f.group.ID).Scan(&marked); err != nil || marked != nil {
				t.Fatalf("unauthorized mark %v %v", marked, err)
			}
		})
	}
}

func TestGroupPatchCredentialPostLock(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, boundary := range []string{"group", "token"} {
			t.Run(driver+"/"+boundary, func(t *testing.T) { checkGroupPatchCredentialPostLock(t, driver, boundary) })
		}
	}
}

func checkGroupPatchCredentialPostLock(t *testing.T, driver, boundary string) {
	t.Helper()
	f := newOperationFixture(t, driver)
	ctx := t.Context()
	expiry := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	groupExpiry := expiry
	var tokenExpiry *time.Time
	want := ErrGroupNotFound
	if boundary == "token" {
		groupExpiry = expiry.Add(time.Hour)
		tokenExpiry = &expiry
		want = access.ErrAPIRequired
	}
	if _, err := f.store.db.ExecContext(ctx, "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(groupExpiry)); err != nil {
		t.Fatal(err)
	}
	token, raw, err := f.store.CreateAPIToken(ctx, "patch expiry", tokenExpiry, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	actor, err := f.store.AuthenticateAPI(ctx, raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var nanos atomic.Int64
	nanos.Store(expiry.Add(-time.Microsecond).UnixNano())
	f.store.now = func() time.Time { return time.Unix(0, nanos.Load()).UTC() }
	holder, err := f.store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if driver != sqliteDriver {
		var id string
		if err := holder.QueryRowContext(ctx, "SELECT id FROM api_tokens WHERE id=$1 FOR UPDATE", token.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	// PostgreSQL waits on the token row after locking the group. SQLite's
	// stronger serial write boundary waits at beginWrite instead.
	result := make(chan error, 1)
	go func() {
		var patch GroupPatch
		patch.ExpectedVersion = 1
		patch.ExpiresAt.Set = true
		_, err := f.store.PatchRoomGroup(WithManagementCredential(ctx, raw), actor, f.group.ID, patch)
		result <- err
	}()
	waitOperationLock(t, f.store, holder)
	nanos.Store(expiry.UnixNano())
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, want) {
		t.Errorf("credential wait crossed %s expiry: got %v, want %v", boundary, err, want)
	}
	var storedExpiry *timestampValue
	var version int
	if err := f.store.db.QueryRowContext(ctx, "SELECT expires_at,version FROM room_groups WHERE id=$1", f.group.ID).Scan(&storedExpiry, &version); err != nil {
		t.Fatal(err)
	}
	if storedExpiry == nil || !storedExpiry.Equal(groupExpiry) || version != 1 {
		t.Fatalf("refused PATCH changed expiry/version: expiry=%v version=%d", storedExpiry, version)
	}
}
