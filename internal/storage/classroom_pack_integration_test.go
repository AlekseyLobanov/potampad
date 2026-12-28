package storage

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/export"
	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"
)

// A per-test driver wraps only export reads; accepted writers keep the original
// pool. Pausing after the first group row pins the production read snapshot.
type packRowGate struct {
	expected         driver.IsolationLevel
	once             sync.Once
	entered, release chan struct{}
}
type packGateDriver struct {
	inner driver.Driver
	gate  *packRowGate
}

func (d packGateDriver) Open(dsn string) (driver.Conn, error) {
	conn, err := d.inner.Open(dsn)
	if err != nil {
		return nil, fmt.Errorf("open gated export connection: %w", err)
	}
	return packGateConn{Conn: conn, gate: d.gate}, nil
}

type packGateConn struct {
	driver.Conn
	gate *packRowGate
}

func (c packGateConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if !opts.ReadOnly || opts.Isolation != c.gate.expected {
		return nil, fmt.Errorf("invalid snapshot transaction options: %w", errors.ErrUnsupported)
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("begin gated snapshot: %w", err)
	}
	return tx, nil
}

func (c packGateConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, fmt.Errorf("query gated snapshot: %w", err)
	}
	if strings.Contains(query, "FROM room_groups WHERE") {
		return packGateRows{Rows: rows, gate: c.gate}, nil
	}
	return rows, nil
}

type packGateRows struct {
	driver.Rows
	gate *packRowGate
}

func (r packGateRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == nil {
		r.gate.once.Do(func() { close(r.gate.entered); <-r.gate.release })
	}
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	if err != nil {
		return fmt.Errorf("read gated group: %w", err)
	}
	return nil
}

// Keep parser diagnostics free of connection credentials.
func packPostgresConfig(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL export test configuration")
	}
	return cfg, nil
}

func TestPackPostgresConfig(t *testing.T) {
	for _, dsn := range []string{
		"postgres://user:synthetic-marker@localhost/db?application_name=pack&sslmode=disable",
		"host=localhost dbname=db user=user password='synthetic-marker with spaces' application_name=pack sslmode=disable",
	} {
		cfg, err := packPostgresConfig(dsn)
		if err != nil || cfg.Database != "db" || cfg.RuntimeParams["application_name"] != "pack" {
			t.Fatal("connection parameters lost", err)
		}
	}
	if _, err := packPostgresConfig("password='synthetic-marker"); err == nil || strings.Contains(err.Error(), "synthetic-marker") {
		t.Fatal("unsafe invalid configuration diagnostic")
	}
}

func gatedPackStore(t *testing.T, store *Rooms) (*Rooms, *packRowGate) {
	t.Helper()
	var dsn string
	if store.driver == sqliteDriver {
		var seq int
		var name, filename string
		if err := store.db.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&seq, &name, &filename); err != nil {
			t.Fatal(err)
		}
		var err error
		dsn, err = sqliteDSN(filename, false)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		cfg, err := packPostgresConfig(os.Getenv("POTAMPAD_TEST_POSTGRES_DSN"))
		if err != nil {
			t.Fatal(err)
		}
		var schema string
		if err = store.db.QueryRowContext(t.Context(), "SHOW search_path").Scan(&schema); err != nil {
			t.Fatal(err)
		}
		cfg.RuntimeParams["search_path"] = schema
		dsn = stdlib.RegisterConnConfig(cfg)
		t.Cleanup(func() { stdlib.UnregisterConnConfig(dsn) })
	}
	gate := &packRowGate{entered: make(chan struct{}), release: make(chan struct{})}
	if store.driver != "sqlite" {
		gate.expected = driver.IsolationLevel(sql.LevelRepeatableRead)
	}
	name := "pack_gate_" + newUUID(time.Now())
	sql.Register(name, packGateDriver{inner: store.db.Driver(), gate: gate})
	db, err := sql.Open(name, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if store.driver != sqliteDriver {
		var original, actual string
		if err := store.db.QueryRowContext(t.Context(), "SELECT current_schema()").Scan(&original); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(t.Context(), "SELECT current_schema()").Scan(&actual); err != nil || actual != original || actual == "public" {
			t.Fatal("gated connection selected wrong schema", err)
		}
	}
	copyStore := *store
	copyStore.db = db
	return &copyStore, gate
}

type groupedPackFixture struct {
	store             *Rooms
	service           *ClassroomExports
	group             RoomGroup
	room, seed        ManagedRoom
	student, reviewer collaboration.Actor
	client            string
	run               StartRunReply
	secrets           []string
}

func groupedPackSetup(t *testing.T, driver string) (*groupedPackFixture, *packRowGate) {
	t.Helper()
	store := NewRooms(driver, zap.NewNop(), openRoomContractDB(t, driver))
	assets, digest, _ := classroomRuntime(t)
	store.runtimes = webui.NewRuntimeRegistry(assets)
	admin := Principal{Kind: PrincipalAdmin}
	group, err := store.CreateRoomGroup(t.Context(), admin, newUUID(time.Now()), GroupInput{Title: "group cut"})
	if err != nil {
		t.Fatal(err)
	}
	policy := settings.DefaultPolicy()
	execution := settings.DefaultExecutionPolicy()
	execution.MinRunInterval = 0
	policy.CodeExecution = &execution
	room, err := store.CreateManagedRoom(t.Context(), admin, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Runtime: "python-base", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := store.CreateManagedRoom(t.Context(), admin, newUUID(time.Now()), ManagedRoomInput{GroupID: &group.ID, Language: "python", Content: "unjoined seed\n", Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.PutFile(t.Context(), FileOwner{Scope: fileGroupScope, ID: group.ID, Principal: admin}, "shared.csv", strings.NewReader("x,y\n1,2\n"), ""); err != nil {
		t.Fatal(err)
	}
	joined := seatJoin(room, "pack student")
	if _, err = store.Join(t.Context(), joined); err != nil {
		t.Fatal(err)
	}
	student := collaboration.Actor{Alias: room.Alias, Token: joined.Token}
	_, client, err := store.BootstrapVersion(t.Context(), room.Alias, joined.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &groupedPackFixture{store: store, group: group, room: room, seed: seed, student: student, client: client}
	fixture.edit(t, 0, `[[0,"old"]]`)
	secret, _, err := store.ManagementReviewerLink(t.Context(), room.ID, admin, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reviewSecret := access.Hash(secret)
	cookie := access.Hash("pack reviewer cookie")
	if _, err = store.Join(t.Context(), JoinInput{Alias: room.Alias, DisplayName: "pack reviewer", Token: cookie, Reviewer: &reviewSecret, ProtocolVersion: 3}); err != nil {
		t.Fatal(err)
	}
	fixture.reviewer = collaboration.Actor{Alias: room.Alias, Token: cookie}
	fixture.note(t, "first review")
	state, client, err := store.BootstrapVersion(t.Context(), room.Alias, joined.Token, 3)
	if err != nil {
		t.Fatal(err)
	}
	fixture.client = client
	fixture.run, err = store.StartRun(t.Context(), student, StartRunRequest{Command: executionCommandFor(client), Revision: state.Document.Revision, EventSeq: state.Document.EventSeq, Language: "python", ManifestDigest: digest})
	if err != nil {
		t.Fatal(err)
	}
	fixture.secrets = []string{secret, fixture.run.FinishToken, hex.EncodeToString(cookie[:]), hex.EncodeToString(joined.Token[:])}
	gated, gate := gatedPackStore(t, store)
	stage := export.NewClassroomStager(filepath.Join(t.TempDir(), "exports"))
	if err = stage.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stage.Stop(); err != nil {
			t.Error(err)
		}
	})
	fixture.service = NewClassroomExports(gated, stage)
	return fixture, gate
}

func (f *groupedPackFixture) edit(t *testing.T, revision int64, changes string) {
	t.Helper()
	batch := editRequest(f.client, changes)
	batch.ProtocolVersion = 3
	batch.BaseRevision = revision
	if _, err := collaboration.NewService(f.store).PushBatch(t.Context(), f.student, batch); err != nil {
		t.Fatal(err)
	}
}

func (f *groupedPackFixture) note(t *testing.T, text string) {
	t.Helper()
	if _, err := f.store.CreateReviewNote(t.Context(), f.reviewer, history.NoteCreate{Live: true, Text: text}); err != nil {
		t.Fatal(err)
	}
}

func TestClassroomPackLiveAndClosed(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) { checkGroupedPackLiveAndClosed(t, driver) })
	}
}

func checkGroupedPackLiveAndClosed(t *testing.T, driver string) {
	t.Helper()
	fixture, gate := groupedPackSetup(t, driver)
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	type prepared struct {
		artifact *PreparedClassroomArtifact
		err      error
	}
	ready := make(chan prepared, 1)
	done := make(chan struct{})
	defer func() { release(); <-done }()
	go func() {
		defer close(done)
		artifact, err := fixture.service.PrepareGroupPack(t.Context(), Principal{Kind: PrincipalAdmin}, fixture.group.ID)
		ready <- prepared{artifact, err}
	}()
	select {
	case <-gate.entered:
	case result := <-ready:
		t.Fatal("export failed before read gate", result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("group snapshot gate not reached")
	}
	fixture.edit(t, 1, `[3,[0,"NEW"]]`)
	fixture.note(t, "second review")
	release()
	result := <-ready
	if result.err != nil {
		t.Fatal(result.err)
	}
	reader, err := result.artifact.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var old bytes.Buffer
	first := make([]byte, 1)
	if _, err = io.ReadFull(reader, first); err != nil {
		t.Fatal(err)
	}
	old.Write(first)
	fixture.edit(t, 2, `[6,[0,"LAST"]]`)
	if _, err = io.Copy(&old, reader); err != nil {
		t.Fatal(err)
	}
	if err = result.artifact.Close(); err != nil {
		t.Fatal(err)
	}
	firstCut := assertGroupedPack(t, fixture, old.Bytes(), 1, "old", false)
	var next bytes.Buffer
	if err = fixture.service.WriteGroupPack(t.Context(), Principal{Kind: PrincipalAdmin}, fixture.group.ID, &next); err != nil {
		t.Fatal(err)
	}
	later := assertGroupedPack(t, fixture, next.Bytes(), 3, "oldNEWLAST", false)
	if later <= firstCut {
		t.Fatal("next pack did not include new review boundary")
	}
	for _, id := range []string{fixture.room.ID, fixture.seed.ID} {
		if _, _, err = fixture.store.CloseManagedRoom(t.Context(), Principal{Kind: PrincipalAdmin}, id); err != nil {
			t.Fatal(err)
		}
	}
	var closed bytes.Buffer
	if err = fixture.service.WriteGroupPack(t.Context(), Principal{Kind: PrincipalAdmin}, fixture.group.ID, &closed); err != nil {
		t.Fatal(err)
	}
	assertGroupedPack(t, fixture, closed.Bytes(), 3, "oldNEWLAST", true)
}

type packHistoryWire struct {
	Cut     export.Boundary     `json:"cut"`
	Initial export.Document     `json:"initial_document"`
	Final   export.Document     `json:"final_document"`
	Events  []export.Event      `json:"events"`
	Review  *history.ReviewData `json:"review"`
	AsOf    string              `json:"exported_at"`
}
type packMetadataWire struct {
	ManagedRoom
	AsOf   string `json:"as_of"`
	Final  bool   `json:"is_final"`
	Event  int64  `json:"through_event_seq"`
	Review int64  `json:"through_review_seq"`
}

type groupedPackInspection struct {
	manifest export.PackManifest
	members  map[string][]byte
	rows     map[string][]string
}

func inspectGroupedPack(t *testing.T, fixture *groupedPackFixture, body []byte, closed bool) groupedPackInspection {
	t.Helper()
	members := classroomPackMembers(t, body)
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != len(archive.File) {
		t.Fatal("duplicate ZIP paths")
	}
	var manifest export.PackManifest
	if err = json.Unmarshal(members["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Rooms) != 2 || manifest.Counters.Total != 2 || manifest.IsFinal != closed || len(manifest.Members) != len(members)-1 {
		t.Fatal("wrong group inventory", manifest)
	}
	assertGroupMemberHashes(t, manifest, members)
	csvRows, err := csv.NewReader(bytes.NewReader(members["summary.csv"])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(csvRows) != 3 {
		t.Fatal(csvRows)
	}
	rows := map[string][]string{}
	for _, row := range csvRows[1:] {
		rows[row[0]] = row
	}

	shared := 0
	for path, raw := range members {
		if strings.HasSuffix(path, "/shared.csv") {
			shared++
		}
		for _, secret := range fixture.secrets {
			if secret != "" && bytes.Contains(raw, []byte(secret)) {
				t.Fatal("credential in member", path)
			}
		}
	}
	if shared != 1 || string(members["datasets/shared.csv"]) != "x,y\n1,2\n" {
		t.Fatal("shared dataset duplicated or changed")
	}
	return groupedPackInspection{manifest, members, rows}
}

func assertGroupedPack(t *testing.T, fixture *groupedPackFixture, body []byte, revision int64, text string, closed bool) int64 {
	t.Helper()
	inspection := inspectGroupedPack(t, fixture, body, closed)
	var primaryReview int64
	for _, entry := range inspection.manifest.Rooms {
		review := assertGroupedRoom(t, fixture, inspection, entry, revision, text, closed)
		if review > 0 {
			primaryReview = review
		}
	}
	return primaryReview
}

func assertGroupedRoom(t *testing.T, fixture *groupedPackFixture, inspection groupedPackInspection, entry export.PackRoom, revision int64, text string, closed bool) int64 {
	t.Helper()
	var metadata packMetadataWire
	var wire packHistoryWire
	var environment export.PackEnvironment
	decodeGroupMember(t, inspection.members[entry.Files.Metadata], &metadata)
	decodeGroupMember(t, inspection.members[entry.Files.History], &wire)
	decodeGroupMember(t, inspection.members[entry.Files.Environment], &environment)
	row := inspection.rows[entry.RoomID]
	if len(row) != 23 {
		t.Fatal("wrong CSV row length")
	}
	groupedEqual(t, "snapshot boundaries", [][2]any{{metadata.ID, entry.RoomID}, {metadata.AsOf, inspection.manifest.AsOf}, {wire.AsOf, inspection.manifest.AsOf}, {row[22], inspection.manifest.AsOf}, {metadata.Final, closed}, {entry.IsFinal, closed}, {metadata.Summary.Revision, entry.Revision}, {wire.Cut.Revision, entry.Revision}, {wire.Final.Revision, entry.Revision}, {wire.Cut.EventSeq, entry.EventSeq}, {metadata.Event, entry.EventSeq}, {metadata.Review, entry.ReviewSeq}, {metadata.Version, entry.MetadataVersion}})
	assertGroupCSV(t, row, entry, metadata)
	groupedEqual(t, "final text", [][2]any{{string(inspection.members[entry.Files.Final]), wire.Final.Text}, {metadata.Summary.SizeBytes, int64(len(wire.Final.Text))}, {metadata.Summary.ClosedAt != nil, closed}})
	checkPortableExport(t, export.Cut{Initial: wire.Initial, Final: wire.Final, Events: wire.Events})
	if len(entry.Datasets) != 1 {
		t.Fatal("wrong effective dataset count")
	}
	groupedEqual(t, "shared reference", [][2]any{{entry.Datasets[0].Scope, "group"}, {entry.Datasets[0].Path, "datasets/shared.csv"}})
	if entry.RoomID == fixture.room.ID {
		return assertPrimaryGroupRoom(t, fixture, entry, wire, environment, revision, text)
	}
	groupedEqual(t, "no-show seed", [][2]any{{entry.Revision, int64(0)}, {wire.Final.Text, "unjoined seed\n"}, {metadata.Summary.FirstJoinAt, (*time.Time)(nil)}, {len(environment.Runs), 0}, {row[18], ""}})
	return 0
}

func assertPrimaryGroupRoom(t *testing.T, fixture *groupedPackFixture, entry export.PackRoom, wire packHistoryWire, environment export.PackEnvironment, revision int64, text string) int64 {
	t.Helper()
	if wire.Review == nil {
		t.Fatal("missing nonzero review cut")
	}
	if len(environment.Runs) != 1 {
		t.Fatal("missing recorded run")
	}
	if environment.Runs[0].ManifestDigest == nil {
		t.Fatal("missing run digest")
	}
	groupedEqual(t, "primary room cut/run", [][2]any{{entry.Revision, revision}, {wire.Final.Text, text}, {entry.ReviewSeq > 0, true}, {wire.Review.Review, entry.ReviewSeq}, {wire.Review.Event, entry.EventSeq}, {environment.Runs[0].RunID, fixture.run.RunID}, {*environment.Runs[0].ManifestDigest, fixture.run.ManifestDigest}})
	return entry.ReviewSeq
}

func assertGroupCSV(t *testing.T, row []string, entry export.PackRoom, metadata packMetadataWire) {
	t.Helper()
	for index, value := range map[int]int64{14: entry.Revision, 15: entry.Revision, 19: entry.EventSeq, 20: entry.ReviewSeq, 21: entry.MetadataVersion, 16: metadata.Summary.RunCount, 17: metadata.Summary.SizeBytes} {
		groupedEqual(t, "CSV boundary/counter", [][2]any{{row[index], strconv.FormatInt(value, 10)}})
	}
	groupedEqual(t, "CSV identity/status", [][2]any{{row[0], entry.RoomID}, {row[1], metadata.Alias}, {row[2], metadata.Title}, {row[3], metadata.Notes}, {row[4], entry.Status}, {row[5], strconv.FormatBool(entry.IsFinal)}})
}

func decodeGroupMember(t *testing.T, body []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(body, dst); err != nil {
		t.Fatal(err)
	}
}

func groupedEqual(t *testing.T, label string, pairs [][2]any) {
	t.Helper()
	for _, pair := range pairs {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			t.Fatalf("%s: got %v want %v", label, pair[0], pair[1])
		}
	}
}

func assertGroupMemberHashes(t *testing.T, manifest export.PackManifest, members map[string][]byte) {
	t.Helper()
	for _, member := range manifest.Members {
		raw, ok := members[member.Path]
		sum := sha256.Sum256(raw)
		if !ok || member.SizeBytes != int64(len(raw)) || member.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("member raw hash/size", member.Path)
		}
	}
}
