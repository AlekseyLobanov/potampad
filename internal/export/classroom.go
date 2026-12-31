package export

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	archiveMemberMode = 0o600
	packClosed        = "closed"
	packIDLength      = 36
)

// PackManifest describes uncompressed member bytes, independently of ZIP encoding.
type PackManifest struct {
	Format        string       `json:"format"`
	FormatVersion int          `json:"format_version"`
	GroupID       string       `json:"group_id"`
	AsOf          string       `json:"as_of"`
	IsFinal       bool         `json:"is_final"`
	Counters      PackCounters `json:"counters"`
	Rooms         []PackRoom   `json:"rooms"`
	Members       []PackMember `json:"members"`
}

type PackCounters struct {
	Total     int `json:"total"`
	Scheduled int `json:"scheduled"`
	Waiting   int `json:"waiting"`
	Running   int `json:"running"`
	Closed    int `json:"closed"`
}

type PackRoom struct {
	RoomID          string        `json:"room_id"`
	Status          string        `json:"status"`
	IsFinal         bool          `json:"is_final"`
	EventSeq        int64         `json:"through_event_seq"`
	ReviewSeq       int64         `json:"through_review_seq"`
	Revision        int64         `json:"revision"`
	MetadataVersion int64         `json:"metadata_version"`
	Files           PackFiles     `json:"files"`
	Datasets        []PackDataset `json:"datasets"`
}

type PackFiles struct {
	Metadata    string  `json:"metadata"`
	History     string  `json:"history"`
	Environment string  `json:"environment"`
	Initial     string  `json:"initial"`
	Final       string  `json:"final"`
	Prelude     *string `json:"prelude"`
	Postlude    *string `json:"postlude"`
	Solution    *string `json:"solution"`
}

type PackDataset struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	Path  string `json:"path"`
}

type PackMember struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// PackEnvironment preserves the assigned manifest verbatim; unknown values are null.
type PackEnvironment struct {
	Language         string          `json:"language"`
	ProfileID        *string         `json:"profile_id"`
	ManifestDigest   *string         `json:"manifest_digest"`
	PythonVersion    *string         `json:"python_version"`
	PyodideVersion   *string         `json:"pyodide_version"`
	Packages         json.RawMessage `json:"packages"`
	AssignedManifest *string         `json:"assigned_manifest"`
	Runs             []PackRun       `json:"runs"`
}

type PackRun struct {
	RunID          string  `json:"run_id"`
	Revision       int64   `json:"revision"`
	Language       string  `json:"language"`
	ManifestDigest *string `json:"manifest_digest"`
}

// WriteClassroom writes members sequentially. The producer owns snapshot reads and
// supplies streams, never filesystem paths. Every stream becomes a regular member.
func WriteClassroom(ctx context.Context, dst io.Writer, manifest PackManifest, produce func(func(string, io.Reader) error) error, signers ...*Signer) error {
	return writeClassroom(ctx, dst, &manifest, produce, signers...)
}

func writeClassroom(ctx context.Context, dst io.Writer, manifest *PackManifest, produce func(func(string, io.Reader) error) error, signers ...*Signer) error {
	if produce == nil {
		return fmt.Errorf("missing archive producer: %w", errors.ErrUnsupported)
	}
	archive := zip.NewWriter(dst)
	manifest.Members = []PackMember{}
	seen := map[string]bool{"manifest.json": true}
	addOne := func(name string, src io.Reader) error {
		if src == nil || !safeMember(name) || seen[name] {
			return fmt.Errorf("invalid archive member: %w", errors.ErrUnsupported)
		}
		seen[name] = true
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(archiveMemberMode)
		member, err := archive.CreateHeader(header)
		if err != nil {
			return fmt.Errorf("create archive member: %w", err)
		}
		hash := sha256.New()
		size, err := io.Copy(io.MultiWriter(member, hash), contextReader{check: ctx.Err, src: src})
		if err != nil {
			return fmt.Errorf("write archive member: %w", err)
		}
		manifest.Members = append(manifest.Members, PackMember{Path: name, SizeBytes: size, SHA256: hex.EncodeToString(hash.Sum(nil))})
		return nil
	}
	var memberFailure error
	add := func(name string, src io.Reader) error {
		if memberFailure != nil {
			return memberFailure
		}
		memberFailure = addOne(name, src)
		return memberFailure
	}
	if err := errors.Join(produce(add), memberFailure); err != nil {
		return fmt.Errorf("produce classroom archive: %w", err)
	}
	sort.Slice(manifest.Members, func(i, j int) bool { return manifest.Members[i].Path < manifest.Members[j].Path })
	member, err := archive.Create("manifest.json")
	if err != nil {
		return fmt.Errorf("create archive manifest: %w", err)
	}
	if err = writeManifest(member, manifest, signers...); err != nil {
		return fmt.Errorf("write archive manifest: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return fmt.Errorf("finish classroom archive: %w", err)
	}
	if err = archive.Close(); err != nil {
		return fmt.Errorf("close classroom archive: %w", err)
	}
	return nil
}

func writeManifest(dst io.Writer, manifest *PackManifest, signers ...*Signer) error {
	// PackManifest contains only JSON-serializable fields.
	raw, _ := json.Marshal(manifest)
	writer, finish := signedWriter(dst, classroomDomain, signers...)
	if _, err := writer.Write(raw[:len(raw)-1]); err != nil {
		return fmt.Errorf("write archive manifest: %w", err)
	}
	return finish()
}

func safeMember(name string) bool {
	if name == "" || !utf8.ValidString(name) || strings.HasPrefix(name, "/") || path.Clean(name) != name || strings.HasSuffix(name, "/") || strings.ContainsAny(name, "\\\x00:") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

type contextReader struct {
	check func() error
	src   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.check(); err != nil {
		return 0, fmt.Errorf("read member context: %w", err)
	}
	n, err := r.src.Read(p)
	if err == io.EOF {
		return n, io.EOF
	}
	if err != nil {
		return n, fmt.Errorf("read member bytes: %w", err)
	}
	return n, nil
}

// NeutralizeCSV prefixes the original string, preserving its whitespace exactly.
func NeutralizeCSV(cell string) string {
	for _, r := range cell {
		if r == '\t' || r == '\r' || r == '\n' || strings.ContainsRune("=+-@", r) {
			return "'" + cell
		}
		if !unicode.IsSpace(r) && !unicode.IsControl(r) {
			break
		}
	}
	return cell
}

const ClassroomCSVHeader = "room_id,alias,title,notes,status,is_final,created_at,first_join_at,last_edit_at,deadline_at,closed_at,close_reason,participant_count,active_seats,revision,revision_count,run_count,size_bytes,duration_ms,through_event_seq,through_review_seq,metadata_version,as_of"

// WriteClassroomCSV emits validated UTF-8 cells with spreadsheet formula protection.
func WriteClassroomCSV(dst io.Writer, rows [][]string) error {
	writer := csv.NewWriter(dst)
	if err := writer.Write(strings.Split(ClassroomCSVHeader, ",")); err != nil {
		return fmt.Errorf("write summary header: %w", err)
	}
	for _, row := range rows {
		if len(row) != len(strings.Split(ClassroomCSVHeader, ",")) {
			return fmt.Errorf("invalid summary column count: %w", errors.ErrUnsupported)
		}
		cells := make([]string, len(row))
		for i, cell := range row {
			if !utf8.ValidString(cell) {
				return fmt.Errorf("invalid summary UTF-8: %w", errors.ErrUnsupported)
			}
			cells[i] = NeutralizeCSV(cell)
		}
		if err := writer.Write(cells); err != nil {
			return fmt.Errorf("write summary row: %w", err)
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return fmt.Errorf("flush summary: %w", err)
	}
	return nil
}

// ClassroomSolution is text only. Source files are read before any block executes.
const ClassroomSolution = `def _potampad_run(_compile=compile, _execute=exec, _globals=globals):
    from pathlib import Path
    root = Path(__file__).resolve().parent
    blocks = tuple((root.joinpath(file).read_bytes().decode('utf-8'), diagnostic)
                   for file, diagnostic in (('prelude.py', 'prelude.py'),
                                            ('final.py', 'main.py'),
                                            ('postlude.py', 'postlude.py')))
    namespace = _globals()
    for source, filename in blocks:
        _execute(_compile(source, filename, 'exec', dont_inherit=True), namespace)
_potampad_run()
`

const ClassroomREADME = `This archive contains a consistent confirmed snapshot, including unfinished work.
Read manifest.json for each room's finality, boundaries and effective dataset bindings.
Shared datasets are stored once in datasets/; personal datasets are in rooms/<id>/datasets/.
The browser runtime binds effective files at /data/<name> with working directory /data.
Extraction creates no /data directory, installs nothing, mounts nothing and executes nothing.
Bind the listed files deliberately before running code in your chosen environment.
solution.py reads prelude.py, final.py and postlude.py, executing them separately in one
namespace with diagnostic filenames prelude.py, main.py and postlude.py. First error stops.
Environment versions are informational: no CPython/OS portability or reproducibility promise,
and no promise of the browser sandbox's network, timeout or output limits on your computer.
`

// ClassroomFile is a decoded original-byte stream; ownership remains with the
// producer, which closes database/blob resources before advancing to another room.
type ClassroomFile struct {
	Name   string
	Source io.Reader
}

// ClassroomRoom carries one authorized, consistent history plus safe metadata.
// Metadata must be the management projection, never a marshaled storage row.
type ClassroomRoom struct {
	Entry       PackRoom
	Metadata    json.RawMessage
	History     Cut
	Environment PackEnvironment
	Prelude     string
	Postlude    string
	Datasets    []ClassroomFile
	Summary     []string
}

// ClassroomPack consumes one room at a time; Next returns nil,nil at the end.
// It performs serialization only, never authorization or execution of source.
type ClassroomPack struct {
	GroupID  string
	AsOf     string
	Group    json.RawMessage
	Datasets []ClassroomFile
	Next     func(context.Context) (*ClassroomRoom, error)
}

// WriteClassroomPack assembles the canonical tree, deriving counters/finality
// and member paths rather than accepting caller-supplied member inventories.
func WriteClassroomPack(ctx context.Context, dst io.Writer, pack ClassroomPack, signers ...*Signer) error {
	if err := validateClassroomPack(pack); err != nil {
		return err
	}
	manifest := PackManifest{Format: "potampad-classroom", FormatVersion: 1, GroupID: pack.GroupID, AsOf: pack.AsOf, Rooms: []PackRoom{}}
	return writeClassroom(ctx, dst, &manifest, func(add func(string, io.Reader) error) error {
		if !json.Valid(pack.Group) {
			return fmt.Errorf("invalid group JSON: %w", errors.ErrUnsupported)
		}
		if err := add("group.json", strings.NewReader(string(pack.Group))); err != nil {
			return err
		}
		if err := add("README.txt", strings.NewReader(ClassroomREADME)); err != nil {
			return err
		}
		for _, file := range pack.Datasets {
			if err := addDataset(add, "datasets/", file); err != nil {
				return err
			}
		}
		rows := [][]string{}
		for {
			room, err := pack.Next(ctx)
			if err != nil {
				return fmt.Errorf("read classroom room: %w", err)
			}
			if room == nil {
				break
			}
			if err = prepareClassroomRoom(room, pack.Datasets, manifest.Rooms); err != nil {
				return err
			}
			if err = writeClassroomRoom(ctx, add, &manifest, room, signers...); err != nil {
				return err
			}
			rows = append(rows, append([]string(nil), room.Summary...))
		}
		manifest.IsFinal = manifest.Counters.Total > 0 && manifest.Counters.Total == manifest.Counters.Closed
		var summary strings.Builder
		if err := WriteClassroomCSV(&summary, rows); err != nil {
			return err
		}
		return add("summary.csv", strings.NewReader(summary.String()))
	}, signers...)
}

func addDataset(add func(string, io.Reader) error, prefix string, file ClassroomFile) error {
	if !validDataset(file.Name) || file.Source == nil {
		return fmt.Errorf("invalid dataset name: %w", errors.ErrUnsupported)
	}
	return add(prefix+file.Name, file.Source)
}

func writeClassroomRoom(ctx context.Context, add func(string, io.Reader) error, manifest *PackManifest, room *ClassroomRoom, signers ...*Signer) error {
	entry := room.Entry
	if err := validateClassroomRoom(room, manifest); err != nil {
		return err
	}
	if !validPackID(entry.RoomID) {
		return fmt.Errorf("invalid room ID: %w", errors.ErrUnsupported)
	}
	if err := countClassroomStatus(&manifest.Counters, entry.Status); err != nil {
		return err
	}
	entry.IsFinal = entry.Status == packClosed
	entry.EventSeq = room.History.Boundary.EventSeq
	entry.Revision = room.History.Boundary.Revision
	root := "rooms/" + entry.RoomID + "/"
	entry.Files = PackFiles{Metadata: root + "metadata.json", History: root + "history.json", Environment: root + "environment.json", Initial: root + "initial." + classroomExtension(room.History.Initial.Language), Final: root + "final." + classroomExtension(room.History.Final.Language)}
	if !json.Valid(room.Metadata) {
		return fmt.Errorf("invalid room metadata: %w", errors.ErrUnsupported)
	}
	if err := add(entry.Files.Metadata, strings.NewReader(string(room.Metadata))); err != nil {
		return err
	}
	history := room.History
	asOf, err := time.Parse(time.RFC3339Nano, manifest.AsOf)
	history.ExportedAt = asOf
	if err != nil {
		return fmt.Errorf("parse archive timestamp: %w", err)
	}
	// One history is already retained by the caller. A pipe avoids a second full JSON copy.
	if err := addGenerated(ctx, add, entry.Files.History, func(dst io.Writer) error { return Write(ctx, dst, history, signers...) }); err != nil {
		return err
	}
	environment, err := json.Marshal(room.Environment)
	if err != nil {
		return fmt.Errorf("encode room environment: %w", err)
	}
	if err = add(entry.Files.Environment, strings.NewReader(string(environment))); err != nil {
		return err
	}
	if err = add(entry.Files.Initial, strings.NewReader(room.History.Initial.Text)); err != nil {
		return err
	}
	if err = add(entry.Files.Final, strings.NewReader(room.History.Final.Text)); err != nil {
		return err
	}
	for _, file := range room.Datasets {
		if err = addDataset(add, root+"datasets/", file); err != nil {
			return err
		}
	}
	if room.History.Final.Language == "python" {
		prelude, postlude, solution := root+"prelude.py", root+"postlude.py", root+"solution.py"
		entry.Files.Prelude = &prelude
		entry.Files.Postlude = &postlude
		entry.Files.Solution = &solution
		for _, file := range []struct{ name, body string }{{prelude, room.Prelude}, {postlude, room.Postlude}, {solution, ClassroomSolution}} {
			if err = add(file.name, strings.NewReader(file.body)); err != nil {
				return err
			}
		}
	}
	if room.Entry.Files != (PackFiles{}) && !reflect.DeepEqual(room.Entry.Files, entry.Files) {
		return fmt.Errorf("inconsistent artifact references: %w", errors.ErrUnsupported)
	}
	manifest.Rooms = append(manifest.Rooms, entry)
	return nil
}

func addGenerated(ctx context.Context, add func(string, io.Reader) error, name string, write func(io.Writer) error) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() { err := write(writer); _ = writer.CloseWithError(err); done <- err }()
	err := add(name, contextReader{check: ctx.Err, src: reader})
	closeErr := reader.CloseWithError(err)
	return errors.Join(err, closeErr, <-done)
}

func classroomExtension(language string) string {
	switch language {
	case "python":
		return "py"
	case "go":
		return "go"
	case "javascript":
		return "js"
	case "typescript":
		return "ts"
	case "java":
		return "java"
	case "cpp":
		return "cpp"
	case "sql":
		return "sql"
	case "json":
		return "json"
	case "markdown":
		return "md"
	default:
		return "txt"
	}
}

func validPackID(id string) bool {
	if len(id) != packIDLength {
		return false
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validDataset(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i, c := range name {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '.' && c != '_' && c != '-') {
			return false
		}
	}
	return true
}

func validateClassroomPack(pack ClassroomPack) error {
	var group struct {
		ID string `json:"id"`
	}
	_, err := time.Parse(time.RFC3339Nano, pack.AsOf)
	if !validPackID(pack.GroupID) || pack.Next == nil || err != nil || json.Unmarshal(pack.Group, &group) != nil || group.ID != pack.GroupID {
		return fmt.Errorf("invalid classroom pack: %w", errors.ErrUnsupported)
	}
	return nil
}

func validateClassroomRoom(room *ClassroomRoom, manifest *PackManifest) error {
	entry := room.Entry
	if err := validateClassroomText(room); err != nil {
		return err
	}
	cut := room.History.Boundary
	if room.History.Final.Revision != cut.Revision || room.History.Initial.Revision != 0 || entry.EventSeq != cut.EventSeq || entry.Revision != cut.Revision || entry.ReviewSeq != cut.ReviewSeq || entry.ReviewSeq < 0 || entry.MetadataVersion < 0 || cut.Revision < 0 || cut.EventSeq < 0 {
		return fmt.Errorf("inconsistent room cut: %w", errors.ErrUnsupported)
	}
	if review := room.History.Review; review != nil && (review.Event != cut.EventSeq || review.Review != cut.ReviewSeq) {
		return fmt.Errorf("inconsistent room review cut: %w", errors.ErrUnsupported)
	}
	expected := map[string]any{"id": entry.RoomID, "status": entry.Status, "version": entry.MetadataVersion, "as_of": manifest.AsOf, "is_final": entry.Status == packClosed, "through_event_seq": entry.EventSeq, "through_review_seq": entry.ReviewSeq}
	var metadata map[string]json.RawMessage
	if json.Unmarshal(room.Metadata, &metadata) != nil {
		return fmt.Errorf("invalid metadata object: %w", errors.ErrUnsupported)
	}
	for key, value := range expected {
		actual, ok := metadata[key]
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode metadata comparison: %w", err)
		}
		if !ok || string(actual) != string(encoded) {
			return fmt.Errorf("inconsistent room metadata: %w", errors.ErrUnsupported)
		}
	}
	if err := validateManagementSummaryRevision(metadata["summary"], cut.Revision); err != nil {
		return err
	}
	return validateClassroomSummary(room, manifest)
}

func validateClassroomSummary(room *ClassroomRoom, manifest *PackManifest) error {
	entry := room.Entry
	if len(room.Summary) != len(strings.Split(ClassroomCSVHeader, ",")) || room.Summary[0] != entry.RoomID || room.Summary[4] != entry.Status || room.Summary[5] != strconv.FormatBool(entry.Status == packClosed) || room.Summary[14] != strconv.FormatInt(entry.Revision, 10) || room.Summary[15] != room.Summary[14] || room.Summary[19] != strconv.FormatInt(entry.EventSeq, 10) || room.Summary[20] != strconv.FormatInt(entry.ReviewSeq, 10) || room.Summary[21] != strconv.FormatInt(entry.MetadataVersion, 10) || room.Summary[22] != manifest.AsOf {
		return fmt.Errorf("inconsistent room summary: %w", errors.ErrUnsupported)
	}
	return nil
}

func bindClassroomDatasets(room *ClassroomRoom, shared []ClassroomFile) error {
	names := map[string]bool{}
	bindings := []PackDataset{}
	appendFile := func(file ClassroomFile, scope, prefix string) error {
		key := strings.ToLower(file.Name)
		if !validDataset(file.Name) || names[key] {
			return fmt.Errorf("conflicting dataset binding: %w", errors.ErrUnsupported)
		}
		names[key] = true
		bindings = append(bindings, PackDataset{Name: file.Name, Scope: scope, Path: prefix + file.Name})
		return nil
	}
	for _, file := range shared {
		if err := appendFile(file, "group", "datasets/"); err != nil {
			return err
		}
	}
	for _, file := range room.Datasets {
		if err := appendFile(file, "room", "rooms/"+room.Entry.RoomID+"/datasets/"); err != nil {
			return err
		}
	}
	if room.Entry.Datasets != nil {
		given, _ := json.Marshal(room.Entry.Datasets)
		expected, _ := json.Marshal(bindings)
		if string(given) != string(expected) {
			return fmt.Errorf("inconsistent dataset references: %w", errors.ErrUnsupported)
		}
	}
	room.Entry.Datasets = bindings
	return nil
}

func countClassroomStatus(counters *PackCounters, status string) error {
	switch status {
	case "scheduled":
		counters.Scheduled++
	case "waiting":
		counters.Waiting++
	case "running":
		counters.Running++
	case packClosed:
		counters.Closed++
	default:
		return fmt.Errorf("invalid room status: %w", errors.ErrUnsupported)
	}
	counters.Total++
	return nil
}

func prepareClassroomRoom(room *ClassroomRoom, shared []ClassroomFile, previous []PackRoom) error {
	if len(previous) > 0 && previous[len(previous)-1].RoomID >= room.Entry.RoomID {
		return fmt.Errorf("unordered room IDs: %w", errors.ErrUnsupported)
	}
	return bindClassroomDatasets(room, shared)
}

func validateClassroomText(room *ClassroomRoom) error {
	for _, text := range []string{room.History.Initial.Text, room.History.Final.Text, room.Prelude, room.Postlude, string(room.Metadata)} {
		if !utf8.ValidString(text) {
			return fmt.Errorf("invalid classroom UTF-8: %w", errors.ErrUnsupported)
		}
	}
	return nil
}

func validateManagementSummaryRevision(raw json.RawMessage, revision int64) error {
	var summary struct {
		Revision *int64 `json:"revision"`
	}
	if json.Unmarshal(raw, &summary) != nil || summary.Revision == nil || *summary.Revision != revision {
		return fmt.Errorf("inconsistent management summary revision: %w", errors.ErrUnsupported)
	}
	return nil
}
