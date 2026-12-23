package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"go.uber.org/zap"
)

func classroomRuntime(t *testing.T) (fstest.MapFS, string, []byte) {
	t.Helper()
	return classroomRuntimeWorker(t, "worker")
}

func classroomRuntimeWorker(t *testing.T, worker string) (fstest.MapFS, string, []byte) {
	t.Helper()
	files := fstest.MapFS{}
	assets := map[string]webui.RuntimeAsset{}
	for _, key := range []string{"library", "loader", "lock", "module", "wasm", "worker"} {
		data := []byte(key)
		if key == "worker" {
			data = []byte(worker)
		}
		hash := sha256.Sum256(data)
		digest := hex.EncodeToString(hash[:])
		name := key + "-" + digest[:16] + ".js"
		files["runtime/"+name] = &fstest.MapFile{Data: data}
		assets[key] = webui.RuntimeAsset{File: name, SHA256: digest, Bytes: int64(len(data))}
	}
	encoded, _ := json.Marshal(assets)
	body := `{"profile_id":"python-base","python_version":"3.14.2","pyodide_version":"314.0.8","assets":` + string(encoded) + `,"packages":[]}`
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	raw := []byte(body[:len(body)-1] + `,"digest":"` + digest + `"}` + "\n")
	files["runtime/python-base.json"] = &fstest.MapFile{Data: raw}
	files["runtime/manifests/"+digest+".json"] = &fstest.MapFile{Data: raw}
	return files, digest, raw
}

func TestClassroomProfiles(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkClassroomProfiles(t, driver) })
	}
}

func checkClassroomProfiles(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	files, digest, raw := classroomRuntime(t)
	store.runtimes = webui.NewRuntimeRegistry(files)
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	execution.PreloadMode = "before_join"
	execution.MinRunInterval = 0
	policy.CodeExecution = &execution
	actor := Principal{Kind: PrincipalAdmin}
	in := ManagedRoomInput{Title: "secret title", Notes: "secret notes", Runtime: "python-base", Prelude: "private_prepare()", Postlude: "private_check()", Policy: policy}
	room, err := store.CreateManagedRoom(t.Context(), actor, newUUID(time.Now()), in)
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := store.db.QueryRowContext(t.Context(), "SELECT profile_manifest FROM room_extensions WHERE room_id=$1", room.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var pinned pinnedRuntime
	if err := json.Unmarshal(stored, &pinned); err != nil || !bytes.Equal([]byte(pinned.Manifest), raw) || pinned.Runtime.ManifestDigest != digest {
		t.Fatalf("exact pinned bytes %s %v", stored, err)
	}
	availability, err := store.Availability(t.Context(), room.Alias)
	if err != nil {
		t.Fatal(err)
	}
	preload, ok := availability.Runtime.(*PublicPreload)
	if !ok || preload.ManifestDigest != digest || preload.Policy.TimeoutMS != execution.PreloadTimeout.Milliseconds() {
		t.Fatalf("preload %+v", availability)
	}
	joined := seatJoin(room, "profile student")
	if _, err := store.Join(t.Context(), joined); err != nil {
		t.Fatal(err)
	}
	student := collaboration.Actor{Alias: room.Alias, Token: joined.Token}
	state, client, err := store.BootstrapVersion(t.Context(), room.Alias, joined.Token, 3)
	if err != nil || state.Execution.Runtime == nil || state.Execution.Runtime.ManifestDigest != digest {
		t.Fatalf("bootstrap %+v %v", state.Execution, err)
	}
	checkPreparedRun(t, store, student, state, client, digest, in)
	checkMissingPinnedRuntime(t, store, files, room, joined, student, digest)
	if _, _, err := store.CloseManagedRoom(t.Context(), actor, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ExecutionPreparation(t.Context(), student); !errors.Is(err, access.ErrRoomClosed) {
		t.Fatalf("closed preparation %v", err)
	}
}

func checkMissingPinnedRuntime(t *testing.T, store *Rooms, files fstest.MapFS, room ManagedRoom, joined JoinInput, student collaboration.Actor, digest string) {
	t.Helper()
	for name := range files {
		if strings.HasSuffix(name, ".js") {
			delete(files, name)
			break
		}
	}
	if _, err := store.ExecutionPreparation(t.Context(), student); !errors.Is(err, ErrRuntimeUnavailable) {
		t.Fatalf("missing pinned asset %v", err)
	}
	state, _, err := store.BootstrapVersion(t.Context(), room.Alias, joined.Token, 3)
	if err != nil || state.Execution.Runtime == nil || state.Execution.Runtime.ManifestDigest != digest {
		t.Fatal("missing runtime prevented bootstrap", err)
	}
	availability, err := store.Availability(t.Context(), room.Alias)
	if err != nil || availability.Runtime.(*PublicPreload).ManifestDigest != digest {
		t.Fatal("missing runtime changed public descriptor", err)
	}
}

func checkPreparedRun(t *testing.T, store *Rooms, student collaboration.Actor, state RoomAccess, client, digest string, in ManagedRoomInput) {
	t.Helper()
	preparation, err := store.ExecutionPreparation(t.Context(), student)
	if err != nil || preparation.Prelude != in.Prelude || preparation.Postlude != in.Postlude {
		t.Fatalf("preparation %+v %v", preparation, err)
	}
	if _, err := store.ChangeLanguage(t.Context(), student, "go", state.Document.EventSeq); !errors.Is(err, ErrLanguageLocked) {
		t.Fatalf("language lock %v", err)
	}
	req := StartRunRequest{Command: executionCommandFor(client), Revision: state.Document.Revision, Language: "python", EventSeq: state.Document.EventSeq}
	for _, bad := range []string{"", strings.Repeat("a", 64), strings.Repeat("A", 64), "bad"} {
		req.ManifestDigest = bad
		if _, err := store.StartRun(t.Context(), student, req); !errors.Is(err, ErrRuntimeUnavailable) {
			t.Fatalf("bad digest %q %v", bad, err)
		}
	}
	var count int
	if err := store.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM execution_runs WHERE room_id=$1", state.Room.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid digest recorded run %d %v", count, err)
	}
	req.ManifestDigest = digest
	run, err := store.StartRun(t.Context(), student, req)
	if err != nil || run.ManifestDigest != digest {
		t.Fatalf("run %+v %v", run, err)
	}
	tx, err := store.beginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record, err := readRun(t.Context(), tx, state.Room.ID, run.RunID)
	_ = tx.Rollback()
	if err != nil || record.ManifestDigest != digest {
		t.Fatalf("durable run digest %q %v", record.ManifestDigest, err)
	}
}

func TestClassroomProfilesRetained(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkRetainedProfile(t, driver) })
	}
}

func checkRetainedProfile(t *testing.T, driver string) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	old, oldDigest, _ := classroomRuntime(t)
	store.runtimes = webui.NewRuntimeRegistry(old)
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	policy.CodeExecution = &execution
	room, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), ManagedRoomInput{Prelude: "prepare()", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	in := seatJoin(room, "retained student")
	if _, err := store.Join(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	actor := collaboration.Actor{Alias: room.Alias, Token: in.Token}
	next, nextDigest, _ := classroomRuntimeWorker(t, "updated-worker")
	for name, file := range old {
		if name != "runtime/python-base.json" {
			next[name] = file
		}
	}
	store.runtimes = webui.NewRuntimeRegistry(next)
	if current, _, ok := store.runtimes.Current("python-base"); !ok || current.ManifestDigest != nextDigest {
		t.Fatal("new current build")
	}
	prep, err := store.ExecutionPreparation(t.Context(), actor)
	if err != nil || prep.Runtime.ManifestDigest != oldDigest {
		t.Fatalf("retained pin %s %v", prep.Runtime.ManifestDigest, err)
	}
	for name := range old {
		if strings.HasPrefix(name, "runtime/worker-") {
			delete(next, name)
		}
	}
	store.runtimes = webui.NewRuntimeRegistry(next)
	if _, err := store.ExecutionPreparation(t.Context(), actor); !errors.Is(err, ErrRuntimeUnavailable) {
		t.Fatalf("missing retained substituted current %v", err)
	}
	var stored []byte
	if err := store.db.QueryRowContext(t.Context(), "SELECT profile_manifest FROM room_extensions WHERE room_id=$1", room.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var envelope pinnedRuntime
	if err := json.Unmarshal(stored, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope.Runtime.ManifestDigest = nextDigest
	corrupt, _ := json.Marshal(envelope)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE room_extensions SET profile_manifest=$2 WHERE room_id=$1", room.ID, string(corrupt)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.BootstrapVersion(t.Context(), room.Alias, in.Token, 3); !errors.Is(err, ErrRuntimeUnavailable) {
		t.Fatalf("corrupt descriptor envelope %v", err)
	}
}

func TestClassroomRuntimeV2Compatibility(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
			actor, client := executionFixture(t, store)
			req := StartRunRequest{Command: executionCommandFor(client), Language: "python", EventSeq: 1, ManifestDigest: strings.Repeat("a", 64)}
			if _, err := store.StartRun(t.Context(), actor, req); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Fatalf("supplied v2 digest %v", err)
			}
			req.ManifestDigest = ""
			reply, err := store.StartRun(t.Context(), actor, req)
			if err != nil || reply.ManifestDigest != "" {
				t.Fatalf("legacy v2 fallback %+v %v", reply, err)
			}
			encoded, _ := json.Marshal(reply)
			if strings.Contains(string(encoded), "manifest_digest") {
				t.Fatal("legacy v2 reply shape changed")
			}
			req.ManifestDigest = strings.Repeat("b", 64)
			if _, err := store.StartRun(t.Context(), actor, req); !errors.Is(err, collaboration.ErrIdempotencyConflict) {
				t.Fatalf("changed digest request replay %v", err)
			}
		})
	}
}

func classroomMLRuntime(t *testing.T) (*webui.RuntimeRegistry, string) {
	t.Helper()
	files, _, raw := classroomRuntime(t)
	var manifest webui.RuntimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.ProfileID = "python-ml"
	for name, version := range map[string]string{"numpy": "2.4.6", "scipy": "1.18.0", "scikit-learn": "1.8.0", "joblib": "1.5.3", "threadpoolctl": "3.6.0"} {
		data := []byte(name)
		hash := sha256.Sum256(data)
		digest := hex.EncodeToString(hash[:])
		file := digest + "/" + name + ".whl"
		files["runtime/"+file] = &fstest.MapFile{Data: data}
		manifest.Packages = append(manifest.Packages, webui.RuntimePackage{File: file, SHA256: digest, Bytes: int64(len(data)), Name: name, Version: version})
	}
	encoded, _ := json.Marshal(manifest)
	body, _, _ := strings.Cut(string(encoded), `,"digest":`)
	body += "}"
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	encoded = []byte(body[:len(body)-1] + `,"digest":"` + digest + `"}`)
	files["runtime/python-ml.json"] = &fstest.MapFile{Data: encoded}
	files["runtime/manifests/"+digest+".json"] = &fstest.MapFile{Data: encoded}
	return webui.NewRuntimeRegistry(files), digest
}

func TestClassroomProfilesMLPolicy(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			registry, _ := classroomMLRuntime(t)
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver), registry)
			policy := settings.DefaultPolicy()
			execution := settings.DefaultExecutionPolicy()
			execution.RuntimeLoadTimeout = time.Second
			policy.CodeExecution = &execution
			in := ManagedRoomInput{Runtime: "python-ml", Policy: policy}
			room, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), in)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := store.db.QueryRowContext(t.Context(), "SELECT policy_json FROM room_settings WHERE room_id=$1", room.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var snapshot settings.Policy
			if err := json.Unmarshal(raw, &snapshot); err != nil {
				t.Fatal(err)
			}
			if snapshot.DefaultLanguage != "python" || len(snapshot.AllowedLanguages) != 1 || snapshot.CodeExecution.RuntimeLoadTimeout < snapshot.CodeExecution.PreloadTimeout || !snapshot.CodeExecution.EnabledByDefault || policy.CodeExecution.RuntimeLoadTimeout != time.Second {
				t.Fatalf("ML snapshot or global mutation %+v", snapshot)
			}
			in.Language = "go"
			if _, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), in); !errors.Is(err, ErrLanguageLocked) {
				t.Fatalf("conflicting language %v", err)
			}
			in.Language = ""
			in.Runtime = "unknown"
			if _, err := store.CreateManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, newUUID(time.Now()), in); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Fatalf("unknown profile %v", err)
			}
		})
	}
}

func TestClassroomRuntimeV2Prepared(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			files, digest, _ := classroomRuntime(t)
			store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver), webui.NewRuntimeRegistry(files))
			actor, client := executionFixture(t, store)
			req := StartRunRequest{Command: executionCommandFor(client), Language: "python", EventSeq: 1, ManifestDigest: digest}
			result, err := store.StartRun(t.Context(), actor, req)
			if err != nil || result.ManifestDigest != digest {
				t.Fatalf("prepared v2 run %+v %v", result, err)
			}
			for name := range files {
				if strings.HasSuffix(name, ".js") {
					delete(files, name)
					break
				}
			}
			state, _, err := store.BootstrapVersion(t.Context(), actor.Alias, actor.Token, 2)
			if err != nil || state.Execution.Runtime == nil || state.Execution.Runtime.ManifestDigest != digest {
				t.Fatalf("missing current bytes hid descriptor %+v %v", state.Execution.Runtime, err)
			}
			if _, err := store.ExecutionPreparation(t.Context(), actor); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Fatalf("missing current runtime preparation %v", err)
			}
		})
	}
}
