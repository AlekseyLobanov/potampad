package storage

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"

	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomPack(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTestClassroomPack(t, driver) })
	}
}

func checkTestClassroomPack(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Content: "print('synthetic')\n", Language: "python", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	service := NewClassroomExports(store, stage)
	var output bytes.Buffer
	if err = service.WriteGroupPack(t.Context(), actor, group.ID, &output); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, member := range archive.File {
		if member.Name == "rooms/"+room.ID+"/final.py" {
			reader, err := member.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if err = reader.Close(); err != nil {
				t.Fatal(err)
			}
			found = string(body) == "print('synthetic')\n"
		}
	}
	if !found {
		t.Fatal("missing confirmed document")
	}
}

func TestClassroomPackSnapshot(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTestClassroomPackSnapshot(t, driver) })
	}
}

func checkTestClassroomPackSnapshot(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	input := roomInput("export-snapshot-" + newUUID(time.Now()))
	if _, err := store.Create(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: input.Alias, Token: input.SessionDigest}
	_, client, err := store.Bootstrap(t.Context(), actor.Alias, actor.Token)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err = store.db.QueryRowContext(t.Context(), "SELECT id FROM rooms WHERE alias=$1", input.Alias).Scan(&id); err != nil {
		t.Fatal(err)
	}
	service := NewClassroomExports(store, nil)
	tx, err := store.beginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	before, err := service.room(t.Context(), tx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	walBefore := classroomWALSize(t, store)
	started := time.Now()
	writeCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := collaboration.NewService(store).PushBatch(writeCtx, actor, editRequest(client, `[[0,"accepted"]]`))
		result <- err
	}()
	if err = <-result; err != nil {
		t.Fatalf("writer blocked by export snapshot: %v", err)
	}
	t.Logf("accepted edit while snapshot open: %s; WAL growth bytes=%d", time.Since(started), classroomWALSize(t, store)-walBefore)
	after, err := service.room(t.Context(), tx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if before.History.Final.Text != after.History.Final.Text || after.Entry.Revision != 0 {
		t.Fatal("snapshot changed")
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	next, err := store.beginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Rollback() }()
	current, err := service.room(t.Context(), next, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if current.History.Final.Text != "accepted" || current.Entry.Revision != 1 {
		t.Fatal("new snapshot missed committed edit")
	}
	checkPortableExport(t, current.History)
}

func TestClassroomPackDeliveryRevocation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkTestClassroomPackDeliveryRevocation(t, driver) })
	}
}

func checkTestClassroomPackDeliveryRevocation(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	admin := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), admin, newUUID(time.Now()), GroupInput{Title: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	token, raw, err := store.CreateAPIToken(t.Context(), "synthetic", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	actor := Principal{Kind: PrincipalAPI, ID: token.ID}
	ctx := WithManagementCredential(t.Context(), raw)
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	service := NewClassroomExports(store, stage)
	artifact, err := service.PrepareGroupPack(ctx, actor, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if err = store.ChangeAPIToken(t.Context(), token.ID, &disabled, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = artifact.Open(ctx); !errors.Is(err, access.ErrAPIRequired) {
		t.Fatal(err)
	}
	artifact, err = service.PrepareGroupPack(t.Context(), admin, group.ID)
	if err != nil {
		t.Fatal("revoked artifact retained gate", err)
	}
	if _, err = store.db.ExecContext(t.Context(), "UPDATE room_groups SET deleting_at=$2 WHERE id=$1", group.ID, store.timestamp(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err = artifact.Open(t.Context()); !errors.Is(err, ErrGroupNotFound) {
		t.Fatal(err)
	}
}

func TestClassroomPackDatasets(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomPackDatasets(t, driver) })
	}
}

func checkClassroomPackDatasets(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Content: "synthetic", Language: "python", Policy: settings.DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	shared := strings.Repeat("synthetic,csv\n", 20000)
	info, err := store.PutFile(t.Context(), FileOwner{Scope: fileGroupScope, ID: group.ID, Principal: actor}, "shared.csv", strings.NewReader(shared), "")
	if err != nil {
		t.Fatal(err)
	}
	personal := make([]byte, 200000)
	if _, err = rand.New(rand.NewSource(42)).Read(personal); err != nil {
		t.Fatal(err)
	}
	if _, err = store.PutFile(t.Context(), FileOwner{Scope: fileRoomScope, ID: room.ID, Principal: actor}, "personal.csv", bytes.NewReader(personal), ""); err != nil {
		t.Fatal(err)
	}
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	service := NewClassroomExports(store, stage)
	var output bytes.Buffer
	if err = service.WriteGroupPack(t.Context(), actor, group.ID, &output); err != nil {
		t.Fatal(err)
	}
	members := classroomPackMembers(t, output.Bytes())
	if string(members["datasets/shared.csv"]) != shared || !bytes.Equal(members["rooms/"+room.ID+"/datasets/personal.csv"], personal) {
		t.Fatal("wrong raw dataset bytes")
	}
	digest, err := hex.DecodeString(info.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(t.Context(), "UPDATE file_blobs SET body=$2 WHERE sha256=$1", digest, []byte("corrupt")); err != nil {
		t.Fatal(err)
	}
	if err = service.WriteGroupPack(t.Context(), actor, group.ID, io.Discard); err == nil {
		t.Fatal("corruption accepted")
	}
	if _, err = service.PrepareArtifact(t.Context(), actor, room.ID, "final"); err != nil {
		t.Fatal("failed assembly retained staging slot", err)
	}
}

func classroomPackMembers(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	result := map[string][]byte{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err = reader.Close(); err != nil {
			t.Fatal(err)
		}
		result[file.Name] = raw
	}
	return result
}

func classroomWALSize(t *testing.T, store *Rooms) int64 {
	t.Helper()
	var size int64
	if store.driver != "sqlite" {
		if err := store.db.QueryRowContext(t.Context(), "SELECT pg_wal_lsn_diff(pg_current_wal_insert_lsn(),'0/0')::bigint").Scan(&size); err != nil {
			t.Fatal(err)
		}
		return size
	}
	var seq int
	var name, filename string
	if err := store.db.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&seq, &name, &filename); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filename + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
