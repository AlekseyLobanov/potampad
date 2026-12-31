package export

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassroomSerialization(t *testing.T) {
	var output bytes.Buffer
	manifest := PackManifest{Format: "potampad-classroom", FormatVersion: 1, Rooms: []PackRoom{}, Members: []PackMember{}}
	err := WriteClassroom(context.Background(), &output, manifest, func(add func(string, io.Reader) error) error {
		return add("group.json", strings.NewReader("{}\n"))
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 2 {
		t.Fatal(len(archive.File))
	}
	reader, err := archive.File[1].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var got PackManifest
	if err = json.NewDecoder(reader).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.Members) != 1 || got.Members[0].SizeBytes != 3 || len(got.Members[0].SHA256) != 64 {
		t.Fatalf("%+v", got)
	}
}

func TestClassroomCSV(t *testing.T) {
	for _, cell := range []string{"=SUM(1)", "\u2003=1", "\ttext", "\ntext", " -1", "\u0085@x"} {
		if got := NeutralizeCSV(cell); got != "'"+cell {
			t.Errorf("%q => %q", cell, got)
		}
	}
	if NeutralizeCSV("ordinary") != "ordinary" {
		t.Fatal("ordinary changed")
	}
}

func TestClassroomRejectMembers(t *testing.T) {
	for _, name := range []string{"../x", "/x", "a/../x", "a\\x", "manifest.json", "a//x", string([]byte{255})} {
		err := WriteClassroom(context.Background(), io.Discard, PackManifest{}, func(add func(string, io.Reader) error) error { return add(name, strings.NewReader("x")) })
		if err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestClassroomSummaryAndFailures(t *testing.T) {
	row := make([]string, len(strings.Split(ClassroomCSVHeader, ",")))
	row[1] = "\u2003=1"
	row[2] = "a,\"b\n"
	var csv bytes.Buffer
	if err := WriteClassroomCSV(&csv, [][]string{row}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(csv.String(), "'\u2003=1") {
		t.Fatal(csv.String())
	}
	if err := WriteClassroomCSV(io.Discard, [][]string{{"x"}}); err == nil {
		t.Fatal("wrong columns accepted")
	}
	row[0] = string([]byte{255})
	if err := WriteClassroomCSV(io.Discard, [][]string{row}); err == nil {
		t.Fatal("invalid UTF8 accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WriteClassroom(ctx, io.Discard, PackManifest{}, func(add func(string, io.Reader) error) error { return add("x", strings.NewReader("x")) }); err == nil {
		t.Fatal("cancellation ignored")
	}
	if err := WriteClassroom(context.Background(), io.Discard, PackManifest{}, func(add func(string, io.Reader) error) error {
		if err := add("x", strings.NewReader("x")); err != nil {
			return err
		}
		return add("x", strings.NewReader("x"))
	}); err == nil {
		t.Fatal("duplicate accepted")
	}
	for _, fragment := range []string{"_compile=compile", "_execute=exec", "_globals=globals", "dont_inherit=True", "('final.py', 'main.py')", "namespace = _globals()"} {
		if !strings.Contains(ClassroomSolution, fragment) {
			t.Fatal(fragment)
		}
	}
}

func TestClassroomCanonicalTree(t *testing.T) {
	for _, language := range []string{"python", "go", "javascript", "typescript", "java", "cpp", "sql", "json", "markdown", "plaintext"} {
		t.Run(language, func(t *testing.T) {
			delivered := false
			pack := ClassroomPack{GroupID: testGroupID, AsOf: "2026-12-23T00:00:00Z", Group: json.RawMessage(`{"id":"` + testGroupID + `"}`), Datasets: []ClassroomFile{{Name: "shared.csv", Source: strings.NewReader("x")}}, Next: func(context.Context) (*ClassroomRoom, error) {
				if delivered {
					return nil, nil
				}
				delivered = true
				return &ClassroomRoom{Entry: PackRoom{RoomID: testRoomID, Status: "closed", Datasets: []PackDataset{{Name: "shared.csv", Scope: "group", Path: "datasets/shared.csv"}}}, Metadata: testRoomMetadata(), History: Cut{Initial: Document{Language: language}, Final: Document{Language: language}}, Environment: PackEnvironment{Language: language, Runs: []PackRun{}}, Summary: testRoomSummary()}, nil
			}}
			var output bytes.Buffer
			if err := WriteClassroomPack(context.Background(), &output, pack); err != nil {
				t.Fatal(err)
			}
			assertClassroomTree(t, output.Bytes(), language)
		})
	}
}

func assertClassroomTree(t *testing.T, output []byte, language string) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(output), int64(len(output)))
	if err != nil {
		t.Fatal(err)
	}
	members := map[string]bool{}
	for _, file := range archive.File {
		members[file.Name] = true
		if strings.HasSuffix(file.Name, "/history.json") {
			assertClassroomHistoryTime(t, file)
		}
		if file.Name == "manifest.json" {
			reader, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			var got PackManifest
			if err = json.NewDecoder(reader).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if err = reader.Close(); err != nil {
				t.Fatal(err)
			}
			if !got.IsFinal || got.Counters.Closed != 1 || len(got.Members) != len(archive.File)-1 {
				t.Fatalf("%+v", got)
			}
		}
	}
	for _, name := range []string{"manifest.json", "group.json", "summary.csv", "README.txt", "datasets/shared.csv", "rooms/" + testRoomID + "/history.json", "rooms/" + testRoomID + "/final." + classroomExtension(language)} {
		if !members[name] {
			t.Fatal(name)
		}
	}
	if members["rooms/"+testRoomID+"/solution.py"] != (language == "python") {
		t.Fatal("wrong Python files")
	}
}

func TestClassroomStructuralInputs(t *testing.T) {
	for _, group := range []string{`[]`, `null`, `{"id":"wrong"}`} {
		err := WriteClassroomPack(context.Background(), io.Discard, ClassroomPack{GroupID: "not-a-uuid", Group: json.RawMessage(group), Next: func(context.Context) (*ClassroomRoom, error) { return nil, nil }})
		if err == nil {
			t.Errorf("accepted %s", group)
		}
	}
	for _, name := range []string{"ümlaut.csv", ".hidden", "a b.csv", "a\t.csv"} {
		err := addDataset(func(string, io.Reader) error { return nil }, "datasets/", ClassroomFile{Name: name, Source: strings.NewReader("x")})
		if err == nil {
			t.Errorf("accepted dataset %q", name)
		}
	}
}

const (
	testGroupID = "11111111-1111-4111-8111-111111111111"
	testRoomID  = "22222222-2222-4222-8222-222222222222"
)

func testRoomMetadata() json.RawMessage {
	return json.RawMessage(`{"id":"` + testRoomID + `","status":"closed","version":0,"as_of":"2026-12-23T00:00:00Z","is_final":true,"through_event_seq":0,"through_review_seq":0,"summary":{"revision":0}}`)
}

func testRoomSummary() []string {
	row := make([]string, 23)
	row[0] = testRoomID
	row[4] = "closed"
	row[5] = "true"
	for _, i := range []int{14, 15, 19, 20, 21} {
		row[i] = "0"
	}
	row[22] = "2026-12-23T00:00:00Z"
	return row
}

func TestClassroomSyntheticSolution(t *testing.T) {
	for _, fixture := range []struct {
		name, prelude, main, postlude, want string
		failed                              bool
	}{
		{name: "captured", prelude: "value=40\ncompile=None\nexec=None\nglobals=None", main: "value+=2", postlude: "print(value)", want: "42"},
		{name: "mainfuture", main: "from __future__ import annotations\ndef f(x: Missing): pass\nassert f.__annotations__['x']=='Missing'", postlude: "print('ok')", want: "ok"},
		{name: "futureisolation", prelude: "from __future__ import annotations", main: "def f(x: Missing): pass\nf.__annotations__", postlude: "print('SHOULD_NOT_RUN')", want: "main.py", failed: true},
		{name: "preludeerror", prelude: "raise ValueError('synthetic')", main: "print('SHOULD_NOT_RUN')", want: "prelude.py", failed: true},
		{name: "mainerror", main: "raise ValueError('synthetic')", postlude: "print('SHOULD_NOT_RUN')", want: "main.py", failed: true},
		{name: "postludeerror", postlude: "raise ValueError('synthetic')", want: "postlude.py", failed: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			directory := t.TempDir()
			for file, body := range map[string]string{"solution.py": ClassroomSolution, "prelude.py": fixture.prelude, "final.py": fixture.main, "postlude.py": fixture.postlude} {
				if err := os.WriteFile(filepath.Join(directory, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.CommandContext(context.Background(), "python3", "solution.py")
			command.Dir = directory
			output, err := command.CombinedOutput()
			if (err != nil) != fixture.failed || !strings.Contains(string(output), fixture.want) || strings.Contains(string(output), "SHOULD_NOT_RUN\n") {
				t.Fatalf("%v: %s", err, output)
			}
		})
	}
}

type brokenArchiveReader struct{}

func (brokenArchiveReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestClassroomProducerFault(t *testing.T) {
	err := WriteClassroom(context.Background(), io.Discard, PackManifest{}, func(add func(string, io.Reader) error) error { return add("file", brokenArchiveReader{}) })
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}

func TestClassroomCanonicalDisagreements(t *testing.T) {
	for _, mutate := range []func(*ClassroomRoom){
		func(r *ClassroomRoom) { r.Entry.Files.History = "elsewhere.json" },
		func(r *ClassroomRoom) {
			r.Entry.Datasets = []PackDataset{{Name: "missing", Scope: "room", Path: "missing"}}
		},
		func(r *ClassroomRoom) {
			r.Datasets = []ClassroomFile{{Name: "Shared.csv", Source: strings.NewReader("x")}}
		},
		func(r *ClassroomRoom) { r.Entry.Revision = 1 },
		func(r *ClassroomRoom) { r.Metadata = json.RawMessage(`[]`) },
		func(r *ClassroomRoom) { r.Summary[14] = "10" },
	} {
		room := &ClassroomRoom{Entry: PackRoom{RoomID: testRoomID, Status: "closed"}, Metadata: testRoomMetadata(), History: Cut{}, Summary: testRoomSummary()}
		mutate(room)
		delivered := false
		pack := ClassroomPack{GroupID: testGroupID, AsOf: "2026-12-23T00:00:00Z", Group: json.RawMessage(`{"id":"` + testGroupID + `"}`), Datasets: []ClassroomFile{{Name: "shared.csv", Source: strings.NewReader("x")}}, Next: func(context.Context) (*ClassroomRoom, error) {
			if delivered {
				return nil, nil
			}
			delivered = true
			return room, nil
		}}
		if err := WriteClassroomPack(context.Background(), io.Discard, pack); err == nil {
			t.Error("canonical disagreement accepted")
		}
	}
}

func TestClassroomRawMemberDigests(t *testing.T) {
	var output bytes.Buffer
	if err := WriteClassroom(context.Background(), &output, PackManifest{}, func(add func(string, io.Reader) error) error {
		return add("source.py", strings.NewReader("print('synthetic')\n"))
	}); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string][]byte{}
	for _, file := range archive.File {
		reader, err := file.Open()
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
		bodies[file.Name] = body
	}
	var manifest PackManifest
	if err = json.Unmarshal(bodies["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	for _, member := range manifest.Members {
		body := bodies[member.Path]
		hash := sha256.Sum256(body)
		if member.SizeBytes != int64(len(body)) || member.SHA256 != hex.EncodeToString(hash[:]) {
			t.Fatal(member)
		}
	}
}

func TestClassroomEmptyGroup(t *testing.T) {
	pack := ClassroomPack{GroupID: testGroupID, AsOf: "2026-12-23T00:00:00Z", Group: json.RawMessage(`{"id":"` + testGroupID + `"}`), Next: func(context.Context) (*ClassroomRoom, error) { return nil, nil }}
	var output bytes.Buffer
	if err := WriteClassroomPack(context.Background(), &output, pack); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 4 {
		t.Fatal(len(archive.File))
	}
	reader, err := archive.File[3].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var manifest PackManifest
	if err = json.NewDecoder(reader).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.IsFinal || manifest.Counters.Total != 0 || len(manifest.Rooms) != 0 {
		t.Fatal(manifest)
	}
}

func TestClassroomIgnoredMemberFailure(t *testing.T) {
	err := WriteClassroom(context.Background(), io.Discard, PackManifest{}, func(add func(string, io.Reader) error) error { _ = add("file", brokenArchiveReader{}); return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}

func TestClassroomInvalidSourceUTF8(t *testing.T) {
	room := &ClassroomRoom{Entry: PackRoom{RoomID: testRoomID, Status: "closed"}, Metadata: testRoomMetadata(), History: Cut{Final: Document{Text: string([]byte{255})}}, Summary: testRoomSummary()}
	delivered := false
	pack := ClassroomPack{GroupID: testGroupID, AsOf: "2026-12-23T00:00:00Z", Group: json.RawMessage(`{"id":"` + testGroupID + `"}`), Next: func(context.Context) (*ClassroomRoom, error) {
		if delivered {
			return nil, nil
		}
		delivered = true
		return room, nil
	}}
	if err := WriteClassroomPack(context.Background(), io.Discard, pack); err == nil {
		t.Fatal("invalid source UTF8 accepted")
	}
}

func assertClassroomHistoryTime(t *testing.T, file *zip.File) {
	t.Helper()
	reader, err := file.Open()
	if err != nil {
		t.Fatal(err)
	}
	var header struct {
		ExportedAt string `json:"exported_at"`
	}
	if err = json.NewDecoder(reader).Decode(&header); err != nil {
		t.Fatal(err)
	}
	if err = reader.Close(); err != nil {
		t.Fatal(err)
	}
	if header.ExportedAt != "2026-12-23T00:00:00Z" {
		t.Errorf("history export time: %s", header.ExportedAt)
	}
}

func fixRoundPack(room *ClassroomRoom) ClassroomPack {
	sent := false
	return ClassroomPack{GroupID: testGroupID, AsOf: "2026-12-23T00:00:00Z", Group: json.RawMessage(`{"id":"` + testGroupID + `"}`), Next: func(context.Context) (*ClassroomRoom, error) {
		if sent {
			return nil, nil
		}
		sent = true
		return room, nil
	}}
}

func fixRoundRoom() *ClassroomRoom {
	return &ClassroomRoom{Entry: PackRoom{RoomID: testRoomID, Status: "closed"}, Metadata: testRoomMetadata(), History: Cut{}, Summary: testRoomSummary()}
}

func TestClassroomFinalRevisionMismatch(t *testing.T) {
	room := fixRoundRoom()
	room.History.Final.Revision = 99
	if err := WriteClassroomPack(context.Background(), io.Discard, fixRoundPack(room)); err == nil {
		t.Fatal("accepted contradictory final revision")
	}
}

func TestClassroomReviewBoundaryMismatch(t *testing.T) {
	room := fixRoundRoom()
	room.History.Boundary.ReviewSeq = 1
	if err := WriteClassroomPack(context.Background(), io.Discard, fixRoundPack(room)); err == nil {
		t.Fatal("accepted contradictory review sequence")
	}
	room = fixRoundRoom()
	room.History.Review = &ReviewData{}
	room.History.Review.Event = 1
	if err := WriteClassroomPack(context.Background(), io.Discard, fixRoundPack(room)); err == nil {
		t.Fatal("accepted contradictory review event boundary")
	}
}

func TestClassroomMetadataSummaryRevisionMismatch(t *testing.T) {
	room := fixRoundRoom()
	room.Metadata = json.RawMessage(strings.Replace(string(room.Metadata), `"summary":{"revision":0}`, `"summary":{"revision":99}`, 1))
	if err := WriteClassroomPack(context.Background(), io.Discard, fixRoundPack(room)); err == nil {
		t.Fatal("accepted contradictory metadata summary revision")
	}
}

func TestClassroomReusedSummaryBuffer(t *testing.T) {
	room := fixRoundRoom()
	pack := fixRoundPack(room)
	count := 0
	const secondID = "33333333-3333-4333-8333-333333333333"
	pack.Next = func(context.Context) (*ClassroomRoom, error) {
		count++
		if count > 2 {
			return nil, nil
		}
		if count == 2 {
			room.Entry.RoomID = secondID
			room.Entry.Datasets = nil
			room.Metadata = json.RawMessage(strings.ReplaceAll(string(room.Metadata), testRoomID, secondID))
			room.Summary[0] = secondID
		}
		return room, nil
	}
	var output bytes.Buffer
	if err := WriteClassroomPack(context.Background(), &output, pack); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range archive.File {
		if file.Name == "summary.csv" {
			reader, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			rows, err := csv.NewReader(reader).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 3 || rows[1][0] != testRoomID || rows[2][0] != secondID {
				t.Fatalf("reused producer buffer changed CSV rows: %v", rows)
			}
			return
		}
	}
	t.Fatal("missing summary")
}
