package storage

import (
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGroupFileFinalExpiryFence(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, action := range []string{"put-new", "put-replace", "delete"} {
			t.Run(driver+"/"+action, func(t *testing.T) { checkFileFinalFence(t, driver, action) })
		}
	}
}

func fileExpiryFixture(t *testing.T, driver string) (operationFixture, FileOwner, FileInfo, time.Time) {
	t.Helper()
	f := newOperationFixture(t, driver)
	owner := FileOwner{Scope: fileGroupScope, ID: f.group.ID, Principal: f.actor}
	info, err := f.store.PutFile(t.Context(), owner, "original.dat", strings.NewReader("original private bytes"), "")
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	if _, err := f.store.db.ExecContext(t.Context(), "UPDATE room_groups SET expires_at=$2 WHERE id=$1", f.group.ID, f.store.timestamp(expiry)); err != nil {
		t.Fatal(err)
	}
	return f, owner, info, expiry
}

func checkFileFinalFence(t *testing.T, driver, action string) {
	t.Helper()
	f, owner, info, expiry := fileExpiryFixture(t, driver)
	before := snapshotGroupDatasets(t, f.store)
	var calls atomic.Int32
	f.store.now = func() time.Time {
		if calls.Add(1) <= 2 {
			return expiry.Add(-time.Microsecond)
		}
		return expiry
	}
	if err := mutateExpiryFile(t, f.store, owner, info, action); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("final group fence %s err=%v clock_calls%d", action, err, calls.Load())
	}
	if after := snapshotGroupDatasets(t, f.store); after != before {
		t.Fatalf("expired %s changed bindings/blobs BEFORE=%s AFTER=%s", action, before, after)
	}
}

func mutateExpiryFile(t *testing.T, s *Rooms, owner FileOwner, info FileInfo, action string) error {
	t.Helper()
	if action == "delete" {
		return s.DeleteFile(t.Context(), owner, "original.dat", info.Version)
	}
	name, version := "late.dat", ""
	if action == "put-replace" {
		name, version = "original.dat", info.Version
	}
	_, err := s.PutFile(t.Context(), owner, name, strings.NewReader("late private replacement"), version)
	return err
}

func snapshotGroupDatasets(t *testing.T, s *Rooms) string {
	t.Helper()
	all := make([]any, 0, 2)
	for _, query := range []string{"SELECT group_id,filename,digest,version FROM group_files ORDER BY group_id,filename", "SELECT sha256,codec,raw_size,stored_size,body FROM file_blobs ORDER BY sha256"} {
		rows, err := s.db.QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		var table []any
		for rows.Next() {
			values := make([]any, len(columns))
			args := make([]any, len(columns))
			for i := range values {
				args[i] = &values[i]
			}
			if err := rows.Scan(args...); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			table = append(table, values)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		all = append(all, table)
	}
	encoded, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestGroupFileHeldLockExpiry(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, lock := range []string{"group", "credential"} {
			for _, action := range []string{"put-new", "put-replace", "delete"} {
				t.Run(driver+"/"+lock+"/"+action, func(t *testing.T) { checkFileHeldLockExpiry(t, driver, lock, action) })
			}
		}
	}
}

func checkFileHeldLockExpiry(t *testing.T, driver, lock, action string) {
	t.Helper()
	f, owner, info, expiry := fileExpiryFixture(t, driver)
	ctx := t.Context()
	token, raw, err := f.store.CreateAPIToken(ctx, "file expiry", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	actor, err := f.store.AuthenticateAPI(ctx, raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	owner.Principal = actor
	var nanos atomic.Int64
	nanos.Store(expiry.Add(-time.Microsecond).UnixNano())
	f.store.now = func() time.Time { return time.Unix(0, nanos.Load()).UTC() }
	before := snapshotGroupDatasets(t, f.store)
	holder, err := f.store.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if lock == "group" || driver == sqliteDriver {
		if err := f.store.lockManagedGroup(ctx, holder, f.group.ID, expiry.Add(-time.Microsecond)); err != nil {
			t.Fatal(err)
		}
	} else {
		var id string
		if err := holder.QueryRowContext(ctx, "SELECT id FROM api_tokens WHERE id=$1 FOR UPDATE", token.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	result := make(chan error, 1)
	go func() {
		credentialCtx := WithManagementCredential(ctx, raw)
		if action == "delete" {
			result <- f.store.DeleteFile(credentialCtx, owner, "original.dat", info.Version)
		} else {
			name, version := "late.dat", ""
			if action == "put-replace" {
				name, version = "original.dat", info.Version
			}
			_, err := f.store.PutFile(credentialCtx, owner, name, strings.NewReader("late private replacement"), version)
			result <- err
		}
	}()
	waitOperationLock(t, f.store, holder)
	nanos.Store(expiry.UnixNano())
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("post-%s-lock expiry %s: %v", lock, action, err)
	}
	if after := snapshotGroupDatasets(t, f.store); after != before {
		t.Fatalf("post-lock %s mutated private content", action)
	}
}

func TestGroupDeletingEmptyFileFence(t *testing.T) {
	for _, driver := range []string{"postgres", "sqlite"} {
		for _, action := range []string{"put-new", "delete"} {
			t.Run(driver+"/"+action, func(t *testing.T) {
				f, owner, info, _ := fileExpiryFixture(t, driver)
				before := snapshotGroupDatasets(t, f.store)
				if err := f.store.DeleteManagedGroup(t.Context(), f.actor, f.group.ID, newUUID(time.Now()), DeleteGroupInput{ConfirmID: f.group.ID}); err != nil {
					t.Fatal(err)
				}
				if err := mutateExpiryFile(t, f.store, owner, info, action); !errors.Is(err, ErrGroupNotFound) {
					t.Fatalf("deleting empty group %s: %v", action, err)
				}
				if after := snapshotGroupDatasets(t, f.store); after != before {
					t.Fatal("deleting group mutated datasets")
				}
			})
		}
	}
}
