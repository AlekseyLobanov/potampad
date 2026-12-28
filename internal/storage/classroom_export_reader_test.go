package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/config"
	"github.com/AlekseyLobanov/potampad/internal/webui"

	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"go.uber.org/zap"
)

func TestClassroomArtifactKind(t *testing.T) {
	if _, err := classroomArtifactName("unknown", "python"); err == nil {
		t.Fatal("unknown artifact accepted")
	}
}

func TestClassroomIndividualArtifacts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomIndividualArtifacts(t, driver) })
	}
}

func checkClassroomIndividualArtifacts(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	actor := Principal{Kind: PrincipalAdmin}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{Language: "python", Content: "synthetic source", Policy: settings.DefaultPolicy()})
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
	for _, kind := range []string{"history", "initial", "final", "metadata", "environment", "prelude", "postlude", "solution"} {
		artifact, err := service.PrepareArtifact(t.Context(), actor, room.ID, kind)
		if err != nil {
			t.Fatal(kind, err)
		}
		if artifact.Info().IsFinal {
			t.Fatal("open work marked final")
		}
		reader, err := artifact.Open(t.Context())
		if err != nil {
			t.Fatal(kind, err)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(kind, err)
		}
		if int64(len(body)) != artifact.Info().Size {
			t.Fatal("wrong artifact size")
		}
		if err = artifact.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func classroomReadArtifact(t *testing.T, service *ClassroomExports, actor Principal, id, kind string) []byte {
	t.Helper()
	artifact, err := service.PrepareArtifact(t.Context(), actor, id, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := artifact.Close(); err != nil {
			t.Error(err)
		}
	}()
	reader, err := artifact.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestClassroomExportEnvironment(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomExportEnvironment(t, driver) })
	}
}

func checkClassroomExportEnvironment(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	registry, digest := classroomMLRuntime(t)
	store.runtimes = registry
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	policy.CodeExecution = &execution
	actor := Principal{Kind: PrincipalAdmin}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{Runtime: "python-ml", Prelude: "synthetic_prelude", Postlude: "synthetic_postlude", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err = store.db.QueryRowContext(t.Context(), "SELECT profile_manifest FROM room_extensions WHERE room_id=$1", room.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var pinned pinnedRuntime
	if err = json.Unmarshal(stored, &pinned); err != nil {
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
	var before export.PackEnvironment
	if err = json.Unmarshal(classroomReadArtifact(t, service, actor, room.ID, "environment"), &before); err != nil {
		t.Fatal(err)
	}
	if len(before.Runs) != 0 || before.Runs == nil {
		t.Fatal("fake or null runs")
	}
	joined := seatJoin(room, "synthetic-export-student")
	if _, err = store.Join(t.Context(), joined); err != nil {
		t.Fatal(err)
	}
	student := collaboration.Actor{Alias: room.Alias, Token: joined.Token}
	state, client, err := store.BootstrapVersion(t.Context(), room.Alias, joined.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.StartRun(t.Context(), student, StartRunRequest{Command: executionCommandFor(client), Revision: state.Document.Revision, EventSeq: state.Document.EventSeq, Language: "python", ManifestDigest: digest})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.CloseManagedRoom(t.Context(), actor, room.ID); err != nil {
		t.Fatal(err)
	}
	store.runtimes = webui.NewRuntimeRegistry(fstest.MapFS{})
	assertClassroomEnvironment(t, service, actor, room.ID, pinned.Manifest, run)
}

func assertClassroomEnvironment(t *testing.T, service *ClassroomExports, actor Principal, id, manifest string, run StartRunReply) {
	t.Helper()
	var environment export.PackEnvironment
	if err := json.Unmarshal(classroomReadArtifact(t, service, actor, id, "environment"), &environment); err != nil {
		t.Fatal(err)
	}
	var packages []json.RawMessage
	if err := json.Unmarshal(environment.Packages, &packages); err != nil {
		t.Fatal(err)
	}
	if len(packages) != 5 || environment.AssignedManifest == nil || *environment.AssignedManifest != manifest || len(environment.Runs) != 1 || environment.Runs[0].RunID != run.RunID || environment.Runs[0].ManifestDigest == nil || *environment.Runs[0].ManifestDigest != run.ManifestDigest {
		t.Fatalf("wrong assigned/run environment: %+v", environment)
	}
	history := classroomReadArtifact(t, service, actor, id, "history")
	if bytes.Contains(history, []byte(run.FinishToken)) || bytes.Contains(history, []byte("synthetic_prelude")) || bytes.Contains(history, []byte("synthetic_postlude")) {
		t.Fatal("private execution material in history")
	}
}

func TestClassroomExportCancellation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor := Principal{Kind: PrincipalAdmin}
			group, err := store.CreateRoomGroup(t.Context(), actor, newUUID(time.Now()), GroupInput{Title: "synthetic"})
			if err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(t.TempDir(), "exports")
			stage := export.NewClassroomStager(directory)
			if err = stage.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stage.Stop(); err != nil {
					t.Error(err)
				}
			}()
			service := NewClassroomExports(store, stage)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = service.PrepareGroupPack(ctx, actor, group.ID); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			files, err := os.ReadDir(directory)
			if err != nil || len(files) != 0 {
				t.Fatal(files, err)
			}
			artifact, err := service.PrepareGroupPack(t.Context(), actor, group.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.db.ExecContext(t.Context(), "UPDATE room_groups SET expires_at=$2 WHERE id=$1", group.ID, store.timestamp(time.Now().Add(-time.Second))); err != nil {
				t.Fatal(err)
			}
			if _, err = artifact.Open(t.Context()); !errors.Is(err, ErrGroupNotFound) {
				t.Fatal(err)
			}
		})
	}
}

func TestClassroomArtifactJSONSourceMIME(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor := Principal{Kind: PrincipalAdmin}
			room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), ManagedRoomInput{Language: "json", Content: "{}", Policy: settings.DefaultPolicy()})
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
			for _, kind := range []string{"initial", "final"} {
				artifact, err := service.PrepareArtifact(t.Context(), actor, room.ID, kind)
				if err != nil {
					t.Fatal(err)
				}
				if artifact.Info().ContentType != "text/plain; charset=utf-8" {
					t.Errorf("%s JSON-language source MIME=%s", kind, artifact.Info().ContentType)
				}
				if err = artifact.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestClassroomExportArchived(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			_, id, _ := archiveFixture(t, store, true)
			now := time.Now().UTC().Truncate(time.Microsecond)
			store.now = func() time.Time { return now }
			stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
			if err := stage.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stage.Stop(); err != nil {
					t.Error(err)
				}
			}()
			service := NewClassroomExports(store, stage)
			actor := Principal{Kind: PrincipalAdmin}
			before := classroomReadArtifact(t, service, actor, id, "history")
			drainArchive(t, store, config.Archive{Events: true, Snapshots: true, StepsPerSweep: 1, BlockBytes: 2048, BlockEvents: 4, SnapshotMinBytes: 64, MinSavingsPercent: 15})
			after := classroomReadArtifact(t, service, actor, id, "history")
			if !bytes.Equal(before, after) {
				t.Fatal("archive compaction changed exported history")
			}
		})
	}
}

func TestClassroomExportSQLCancellation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomSQLCancellation(t, driver) })
	}
}

func checkClassroomSQLCancellation(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := stage.BuildContext(t.Context(), func(ctx context.Context, _ io.Writer) error {
			tx, err := store.beginRead(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			query := "WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<1000000000) SELECT x FROM n"
			if driver == "postgres" {
				query = "SELECT generate_series(1,1000000000)"
			}
			return runClassroomCancellationQuery(ctx, tx, query, entered)
		})
		result <- err
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatal("query did not start", err)
	case <-time.After(5 * time.Second):
		t.Fatal("query did not become active")
	}
	if err := stage.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := store.db.PingContext(ctx); err != nil {
		t.Fatal("pool unavailable after cancellation", err)
	}
	if store.db.Stats().InUse != 0 {
		t.Fatal("canceled export retained a connection")
	}
}

func runClassroomCancellationQuery(ctx context.Context, tx *sql.Tx, query string, entered chan<- struct{}) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("start cancellation query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return fmt.Errorf("missing cancellation row: %w", rows.Err())
	}
	close(entered)
	for rows.Next() {
		var value int64
		if err = rows.Scan(&value); err != nil {
			return fmt.Errorf("read cancellation row: %w", err)
		}
	}
	if err = ctx.Err(); err != nil {
		return fmt.Errorf("canceled snapshot: %w", err)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("finish canceled rows: %w", err)
	}
	return nil
}

func TestClassroomMissingStorageDependency(t *testing.T) {
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	}()
	service := NewClassroomExports(nil, stage)
	if service.Ready() {
		t.Error("nil Rooms advertised ready")
	}
	held, err := stage.Build(t.Context(), func(io.Writer) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := held.Close(); err != nil {
			t.Error(err)
		}
	}()
	healthy := NewClassroomExports(NewRooms("sqlite", zap.NewNop(), openRoomContractDB(t, "sqlite")), stage)
	if !healthy.Ready() {
		t.Fatal("busy but usable service not ready")
	}
	for _, kind := range []string{"group", "final"} {
		var err error
		if kind == "group" {
			_, err = service.PrepareGroupPack(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()))
		} else {
			_, err = service.PrepareArtifact(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), kind)
		}
		if !errors.Is(err, export.ErrArchiveStorage) {
			t.Errorf("%s dependency precheck: %v", kind, err)
		}
	}
	if err = held.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = service.PrepareGroupPack(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now())); !errors.Is(err, export.ErrArchiveStorage) {
		t.Fatal(err)
	}
}
