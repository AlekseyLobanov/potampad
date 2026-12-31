package storage

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/export"
)

const (
	artifactHistory     = "history"
	artifactMetadata    = "metadata"
	artifactEnvironment = "environment"
	artifactInitial     = "initial"
	classroomGzipCodec  = "gzip"
)

var (
	ErrArtifactNotFound    = errors.New("artifact_not_found")
	ErrArtifactUnavailable = errors.New("artifact_unavailable")
)

type ClassroomArtifactInfo struct {
	Filename, ContentType                          string
	Size                                           int64
	AsOf                                           time.Time
	IsFinal                                        bool
	EventSeq, ReviewSeq, Revision, MetadataVersion int64
}
type PreparedClassroomArtifact struct {
	service         *ClassroomExports
	principal       Principal
	groupID, roomID string
	staged          *export.StagedClassroom
	info            ClassroomArtifactInfo
}

// Open rechecks storage authority after staging; HTTP session checks remain external.
func (a *PreparedClassroomArtifact) Open(ctx context.Context) (io.ReadCloser, error) {
	tx, err := a.service.rooms.beginRead(ctx)
	if err != nil {
		return nil, errors.Join(err, a.Close())
	}
	defer func() { _ = tx.Rollback() }()
	now := a.service.rooms.now().UTC()
	err = a.service.rooms.authorizeManagementMode(ctx, tx, a.principal, now, false)
	if err == nil && a.groupID != "" {
		_, err = a.service.rooms.readRoomGroup(ctx, tx, a.groupID, now)
	}
	if err == nil && a.roomID != "" {
		_, err = scanManagedRoom(tx.QueryRowContext(ctx, managedRoomColumns+" WHERE "+managedRoomVisible+" AND r.id=$2", a.service.rooms.timestamp(now), a.roomID), now)
	}
	if err != nil {
		return nil, errors.Join(err, a.Close())
	}
	if err = tx.Commit(); err != nil {
		return nil, errors.Join(fmt.Errorf("release delivery check: %w", err), a.Close())
	}
	return a.staged, nil
}
func (a *PreparedClassroomArtifact) Info() ClassroomArtifactInfo { return a.info }

func (a *PreparedClassroomArtifact) Close() error {
	if err := a.staged.Close(); err != nil {
		return fmt.Errorf("close prepared artifact: %w", err)
	}
	return nil
}

func (s *ClassroomExports) WriteGroupPack(ctx context.Context, p Principal, id string, dst io.Writer) (err error) {
	artifact, err := s.PrepareGroupPack(ctx, p, strings.ToLower(id))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, artifact.Close()) }()
	reader, err := artifact.Open(ctx)
	if err != nil {
		return err
	}
	if _, err = io.Copy(dst, reader); err != nil {
		return fmt.Errorf("deliver group archive: %w", err)
	}
	return nil
}

func classroomArtifactName(kind, language string) (string, error) {
	switch kind {
	case artifactHistory, artifactMetadata, artifactEnvironment:
		return kind + ".json", nil
	case artifactInitial, "final":
		extension := map[string]string{"python": "py", "go": "go", "javascript": "js", "typescript": "ts", "java": "java", "cpp": "cpp", "sql": "sql", "json": "json", "markdown": "md"}[language]
		if extension == "" {
			extension = "txt"
		}
		return kind + "." + extension, nil
	case "prelude", "postlude", "solution":
		if language != "python" {
			return "", ErrArtifactUnavailable
		}
		return kind + ".py", nil
	default:
		return "", ErrArtifactNotFound
	}
}

func (s *ClassroomExports) PrepareArtifact(ctx context.Context, p Principal, id, kind string) (*PreparedClassroomArtifact, error) {
	if !s.Ready() {
		return nil, export.ErrArchiveStorage
	}
	id = strings.ToLower(id)
	info := ClassroomArtifactInfo{}
	groupID := ""
	staged, err := s.stages.BuildContext(ctx, func(ctx context.Context, dst io.Writer) error {
		tx, err := s.rooms.beginRead(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		now := s.rooms.now().UTC().Truncate(time.Microsecond)
		if err = s.rooms.authorizeManagementMode(ctx, tx, p, now, false); err != nil {
			return err
		}
		room, err := s.room(ctx, tx, id, now)
		if err != nil {
			return err
		}
		var parent sql.NullString
		if err = tx.QueryRowContext(ctx, "SELECT group_id FROM room_extensions WHERE room_id=$1", id).Scan(&parent); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read artifact parent: %w", err)
		}
		groupID = parent.String
		language := room.History.Final.Language
		if kind == artifactInitial {
			language = room.History.Initial.Language
		}
		name, err := classroomArtifactName(kind, language)
		if err != nil {
			return err
		}
		contentType := "text/plain; charset=utf-8"
		if kind == artifactHistory || kind == artifactMetadata || kind == artifactEnvironment {
			contentType = "application/json"
		}
		filename := "potampad-room-" + id + "-" + name
		if kind == artifactHistory {
			filename = export.HistoryFilename(room.History)
		}
		info = ClassroomArtifactInfo{Filename: filename, ContentType: contentType, AsOf: now, IsFinal: room.Entry.IsFinal, EventSeq: room.Entry.EventSeq, ReviewSeq: room.Entry.ReviewSeq, Revision: room.Entry.Revision, MetadataVersion: room.Entry.MetadataVersion}
		if err = writeClassroomArtifact(ctx, dst, kind, room, s.signer); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("release artifact snapshot: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("prepare room artifact: %w", err)
	}
	info.Size = staged.Size()
	return &PreparedClassroomArtifact{service: s, principal: p, groupID: groupID, roomID: id, staged: staged, info: info}, nil
}

func writeClassroomArtifact(ctx context.Context, dst io.Writer, kind string, room *export.ClassroomRoom, signer *export.Signer) error {
	var err error
	switch kind {
	case artifactHistory:
		if err := export.Write(ctx, dst, room.History, signer); err != nil {
			return fmt.Errorf("write artifact history: %w", err)
		}
		return nil
	case artifactMetadata:
		_, err = dst.Write(room.Metadata)
	case artifactEnvironment:
		err = json.NewEncoder(dst).Encode(room.Environment)
	case artifactInitial:
		_, err = io.WriteString(dst, room.History.Initial.Text)
	case "final":
		_, err = io.WriteString(dst, room.History.Final.Text)
	case "prelude":
		_, err = io.WriteString(dst, room.Prelude)
	case "postlude":
		_, err = io.WriteString(dst, room.Postlude)
	case "solution":
		_, err = io.WriteString(dst, export.ClassroomSolution)
	default:
		return ErrArtifactNotFound
	}
	if err != nil {
		return fmt.Errorf("write individual artifact: %w", err)
	}
	return nil
}

func (s *ClassroomExports) environment(ctx context.Context, tx *sql.Tx, id string, cut historyCut) (export.PackEnvironment, string, string, error) {
	environment := export.PackEnvironment{Language: cut.state.Document.Language, Runs: []export.PackRun{}}
	_, prelude, postlude, err := readPinned(ctx, tx, id)
	if err != nil {
		return environment, "", "", err
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT profile_manifest FROM room_extensions WHERE room_id=$1", id).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return environment, "", "", fmt.Errorf("read export profile: %w", err)
	}
	if len(raw) > 0 {
		var pinned pinnedRuntime
		if err = json.Unmarshal(raw, &pinned); err != nil {
			return environment, "", "", fmt.Errorf("decode export profile: %w", err)
		}
		var manifest struct{ ProfileID, PythonVersion, PyodideVersion, Digest string }
		var fields map[string]json.RawMessage
		if err = json.Unmarshal([]byte(pinned.Manifest), &fields); err != nil {
			return environment, "", "", fmt.Errorf("decode assigned manifest: %w", err)
		}
		for key, target := range map[string]*string{"profile_id": &manifest.ProfileID, "python_version": &manifest.PythonVersion, "pyodide_version": &manifest.PyodideVersion, "digest": &manifest.Digest} {
			if err = json.Unmarshal(fields[key], target); err != nil {
				return environment, "", "", fmt.Errorf("decode assigned version: %w", err)
			}
		}
		environment.ProfileID = &manifest.ProfileID
		environment.PythonVersion = &manifest.PythonVersion
		environment.PyodideVersion = &manifest.PyodideVersion
		environment.ManifestDigest = &manifest.Digest
		environment.Packages = fields["packages"]
		environment.AssignedManifest = &pinned.Manifest
	}
	rows, err := tx.QueryContext(ctx, "SELECT seq,payload,archive_first FROM room_events WHERE room_id=$1 AND event_type='execution.started' AND seq<=$2 ORDER BY seq", id, cut.event)
	if err != nil {
		return environment, "", "", fmt.Errorf("read export runs: %w", err)
	}
	type start struct {
		seq   int64
		raw   []byte
		first sql.NullInt64
	}
	starts := []start{}
	for rows.Next() {
		var item start
		if err = rows.Scan(&item.seq, &item.raw, &item.first); err != nil {
			_ = rows.Close()
			return environment, "", "", fmt.Errorf("scan export run: %w", err)
		}
		starts = append(starts, item)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return environment, "", "", fmt.Errorf("finish export runs: %w", err)
	}
	for _, item := range starts {
		archive, err := loadEventArchive(ctx, tx, cut.state.Room.Status == ManagedClosed, id, item.seq, item.seq, archiveByEvent)
		if err != nil {
			return environment, "", "", err
		}
		payload, err := archive.payload(item.first, item.seq, item.raw)
		if err != nil {
			return environment, "", "", err
		}
		var run struct {
			RunID    string  `json:"run_id"`
			Revision int64   `json:"revision"`
			Language string  `json:"language"`
			Digest   *string `json:"manifest_digest"`
		}
		if err = json.Unmarshal(payload, &run); err != nil {
			return environment, "", "", fmt.Errorf("decode exported run: %w", err)
		}
		environment.Runs = append(environment.Runs, export.PackRun{RunID: run.RunID, Revision: run.Revision, Language: run.Language, ManifestDigest: run.Digest})
	}
	return environment, prelude, postlude, nil
}

func (s *ClassroomExports) files(ctx context.Context, tx *sql.Tx, owner FileOwner) ([]export.ClassroomFile, error) {
	files, err := readFiles(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	result := make([]export.ClassroomFile, 0, len(files))
	for _, info := range files {
		digest, err := hex.DecodeString(info.SHA256)
		if err != nil {
			return nil, fmt.Errorf("decode export blob key: %w", err)
		}
		reader := &classroomBlob{ctxCheck: ctx.Err, info: info, load: func(offset int64) ([]byte, error) {
			var chunk []byte
			if err := tx.QueryRowContext(ctx, "SELECT substr(body,$2,65536) FROM file_blobs WHERE sha256=$1", digest, offset+1).Scan(&chunk); err != nil {
				return nil, fmt.Errorf("read export blob chunk: %w", err)
			}
			return chunk, nil
		}, open: func() (string, error) {
			var codec string
			if err := tx.QueryRowContext(ctx, "SELECT codec FROM file_blobs WHERE sha256=$1", digest).Scan(&codec); err != nil {
				return "", fmt.Errorf("read blob codec: %w", err)
			}
			return codec, nil
		}}
		result = append(result, export.ClassroomFile{Name: info.Name, Source: reader})
	}
	return result, nil
}

type classroomBlob struct {
	ctxCheck func() error
	load     func(int64) ([]byte, error)
	open     func() (string, error)
	info     FileInfo
	reader   io.Reader
	hash     hash.Hash
	size     int64
}

func (b *classroomBlob) Read(p []byte) (int, error) {
	if err := b.ctxCheck(); err != nil {
		return 0, fmt.Errorf("read export blob context: %w", err)
	}
	if b.reader == nil {
		codec, err := b.open()
		if err != nil {
			return 0, err
		}
		var raw io.Reader = &classroomBlobChunks{load: b.load}
		switch codec {
		case classroomGzipCodec:
			decoder, err := gzip.NewReader(raw)
			if err != nil {
				return 0, fmt.Errorf("decode blob gzip: %w", err)
			}
			raw = decoder
		case "identity":
		default:
			return 0, ErrDatasetIntegrity
		}
		b.reader = io.LimitReader(raw, maxFileRaw+1)
		b.hash = sha256.New()
	}
	n, err := b.reader.Read(p)
	b.size += int64(n)
	_, _ = b.hash.Write(p[:n])
	if b.size > maxFileRaw {
		return n, ErrDatasetIntegrity
	}
	if err == io.EOF {
		if b.size != b.info.SizeBytes || hex.EncodeToString(b.hash.Sum(nil)) != b.info.SHA256 {
			return n, ErrDatasetIntegrity
		}
		return n, io.EOF
	}
	if err != nil {
		return n, fmt.Errorf("read decoded blob: %w", err)
	}
	return n, nil
}

type classroomBlobChunks struct {
	load   func(int64) ([]byte, error)
	offset int64
	buffer []byte
}

func (b *classroomBlobChunks) Read(p []byte) (int, error) {
	if len(b.buffer) == 0 {
		chunk, err := b.load(b.offset)
		if err != nil {
			return 0, err
		}
		if len(chunk) == 0 {
			return 0, io.EOF
		}
		b.buffer = chunk
	}
	n := copy(p, b.buffer)
	b.buffer = b.buffer[n:]
	b.offset += int64(n)
	return n, nil
}

// Validate checks staged-file lifetime immediately before delivery headers.
func (a *PreparedClassroomArtifact) Validate(ctx context.Context) error {
	if err := a.staged.Validate(ctx); err != nil {
		return fmt.Errorf("validate prepared artifact: %w", err)
	}
	return nil
}
