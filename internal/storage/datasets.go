package storage

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
)

var (
	ErrDatasetIntegrity = errors.New("dataset integrity mismatch")
	ErrFileNotFound     = errors.New("file not found")
	ErrFileVersion      = errors.New("file attachment version conflict")
	ErrFileNameConflict = errors.New("file name conflict")
	ErrFileLimit        = errors.New("file limit exceeded")
	ErrFileTooLarge     = errors.New("file too large")
	ErrFilesFrozen      = errors.New("files frozen")
	fileName            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

const (
	maxFileRaw    = 50 << 20
	maxFileStored = 10 << 20
)

// FileOwner binds a management credential to an explicit attachment scope.
type (
	FileOwner struct {
		Scope, ID string
		Principal Principal
	}
	RoomFileInfo struct {
		Name      string `json:"name"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
		Version   string `json:"version"`
	}
)

type FileInfo struct {
	RoomFileInfo
	Scope   string `json:"scope"`
	Created bool   `json:"-"`
}

func fileTable(owner FileOwner) (string, string, error) {
	if !validID(owner.ID) {
		if owner.Scope == fileGroupScope {
			return "", "", ErrGroupNotFound
		}
		if owner.Scope == fileRoomScope {
			return "", "", ErrRoomNotFound
		}
		return "", "", collaboration.ErrInvalidRequest
	}
	switch owner.Scope {
	case fileGroupScope:
		return "group_files", "group_id", nil
	case fileRoomScope:
		return "room_files", "room_id", nil
	}
	return "", "", collaboration.ErrInvalidRequest
}

// PutFile stores a bounded raw stream and changes its binding atomically after
// locking the group before its rooms, just like first admission and close.
func (s *Rooms) PutFile(ctx context.Context, owner FileOwner, name string, src io.Reader, version string) (FileInfo, error) {
	owner.ID = strings.ToLower(owner.ID)
	if !fileName.MatchString(name) {
		return FileInfo{}, collaboration.ErrInvalidRequest
	}
	raw, err := io.ReadAll(io.LimitReader(src, maxFileRaw+1))
	if err != nil {
		return FileInfo{}, fmt.Errorf("read dataset: %w", err)
	}
	if len(raw) > maxFileRaw {
		return FileInfo{}, ErrFileTooLarge
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		return FileInfo{}, fmt.Errorf("compress dataset: %w", err)
	}
	if err := writer.Close(); err != nil {
		return FileInfo{}, fmt.Errorf("finish dataset compression: %w", err)
	}
	body, codec := raw, "identity"
	if compressed.Len() < len(raw) {
		body, codec = compressed.Bytes(), "gzip"
	}
	if len(body) > maxFileStored {
		return FileInfo{}, ErrFileTooLarge
	}
	digest := sha256.Sum256(raw)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return FileInfo{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockFiles(ctx, tx, owner); err != nil {
		return FileInfo{}, err
	}
	items, err := readFiles(ctx, tx, owner)
	if err != nil {
		return FileInfo{}, err
	}
	existing, err := filePrecondition(items, name, version, hex.EncodeToString(digest[:]))
	if err != nil {
		return FileInfo{}, err
	}
	if existing != nil {
		if err := tx.Commit(); err != nil {
			return FileInfo{}, fmt.Errorf("commit unchanged dataset: %w", err)
		}
		return *existing, nil
	}
	next := time.Now().UnixNano()
	info := FileInfo{Name: name, SizeBytes: int64(len(raw)), SHA256: hex.EncodeToString(digest[:]), Version: strconv.FormatInt(next, 36), Scope: owner.Scope, Created: !slices.ContainsFunc(items, func(item FileInfo) bool { return item.Name == name })}
	if err := s.checkFileLimits(ctx, tx, owner, info); err != nil {
		return FileInfo{}, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO file_blobs(sha256,codec,raw_size,stored_size,body) VALUES($1,$2,$3,$4,$5) ON CONFLICT(sha256) DO NOTHING", digest[:], codec, len(raw), len(body), body); err != nil {
		return FileInfo{}, fmt.Errorf("store dataset blob: %w", err)
	}
	if _, err := tx.ExecContext(ctx, filePutSQL(owner.Scope), owner.ID, name, digest[:], next); err != nil {
		return FileInfo{}, fmt.Errorf("bind dataset: %w", err)
	}
	if err := pruneFileBlobs(ctx, tx); err != nil {
		return FileInfo{}, err
	}
	if err := tx.Commit(); err != nil {
		return FileInfo{}, fmt.Errorf("commit dataset: %w", err)
	}
	return info, nil
}

func (s *Rooms) lockFiles(ctx context.Context, tx *sql.Tx, owner FileOwner) error {
	if _, _, err := fileTable(owner); err != nil {
		return err
	}
	if err := s.authorizeManagementMode(ctx, tx, owner.Principal, s.now(), false); err != nil {
		return err
	}
	ids, err := s.fileRoomIDs(ctx, tx, owner)
	if err != nil {
		return err
	}

	locked := make([]Room, 0, len(ids))
	for _, id := range ids {
		var alias string
		if err := tx.QueryRowContext(ctx, "SELECT alias FROM rooms WHERE id=$1", id).Scan(&alias); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrRoomNotFound
			}
			return fmt.Errorf("find dataset room: %w", err)
		}
		room, err := s.roomForWrite(ctx, tx, alias)
		if err != nil {
			return err
		}
		locked = append(locked, room)
	}
	// Acquire current credential row locks before sampling the final decision
	// instant: authorization itself may wait behind token updates.
	now, err := s.fileMutationTime(ctx, tx, owner.Principal)
	if err != nil {
		return err
	}
	if owner.Scope == fileGroupScope {
		if err := s.checkGroupFileState(ctx, tx, owner.ID, now); err != nil {
			return err
		}
	}
	for _, room := range locked {
		state, err := s.closureState(ctx, tx, room)
		if err != nil {
			return err
		}
		changed, err := s.reconcileAllowedAt(ctx, tx, state, now)
		if err != nil {
			return err
		}
		if changed {
			return s.reconciledError(tx, room.Alias, true, ErrFilesFrozen)
		}
		e, err := readExam(ctx, tx, room.ID)
		if err != nil {
			return err
		}
		if e.start != nil || e.status == ManagedClosed {
			return ErrFilesFrozen
		}
	}
	return nil
}

type datasetQueryer interface {
	queryer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readFiles(ctx context.Context, db datasetQueryer, owner FileOwner) ([]FileInfo, error) {
	table, column, err := fileTable(owner)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT f.filename,b.raw_size,b.sha256,f.version FROM "+table+" f JOIN file_blobs b ON b.sha256=f.digest WHERE f."+column+"=$1 ORDER BY LOWER(f.filename)", owner.ID)
	if err != nil {
		return nil, fmt.Errorf("list datasets: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := []FileInfo{}
	for rows.Next() {
		var item FileInfo
		var digest []byte
		var version int64
		if err := rows.Scan(&item.Name, &item.SizeBytes, &digest, &version); err != nil {
			return nil, fmt.Errorf("scan dataset: %w", err)
		}
		item.SHA256 = hex.EncodeToString(digest)
		item.Version = strconv.FormatInt(version, 36)
		item.Scope = owner.Scope
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate datasets: %w", err)
	}
	return items, nil
}

func effectiveFiles(ctx context.Context, db datasetQueryer, id string) ([]FileInfo, error) {
	items, err := readFiles(ctx, db, FileOwner{Scope: fileRoomScope, ID: id})
	if err != nil {
		return nil, err
	}
	var group *string
	err = db.QueryRowContext(ctx, "SELECT group_id FROM room_extensions WHERE room_id=$1", id).Scan(&group)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read dataset group: %w", err)
	}
	if group != nil {
		shared, err := readFiles(ctx, db, FileOwner{Scope: fileGroupScope, ID: *group})
		if err != nil {
			return nil, err
		}
		items = append(items, shared...)
	}
	slices.SortFunc(items, func(a, b FileInfo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return items, nil
}

func (s *Rooms) checkFileLimits(ctx context.Context, tx *sql.Tx, owner FileOwner, info FileInfo) error {
	lists := [][]FileInfo{}
	if owner.Scope == fileRoomScope {
		items, err := effectiveFiles(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		lists = append(lists, items)
	} else {
		own, err := readFiles(ctx, tx, owner)
		if err != nil {
			return err
		}
		lists = append(lists, own)
		rows, err := tx.QueryContext(ctx, "SELECT room_id FROM room_extensions WHERE group_id=$1", owner.ID)
		if err != nil {
			return fmt.Errorf("read group dataset limits: %w", err)
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan group dataset limit: %w", err)
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return fmt.Errorf("iterate group dataset limits: %w", err)
		}
		for _, id := range ids {
			items, err := effectiveFiles(ctx, tx, id)
			if err != nil {
				return err
			}
			lists = append(lists, items)
		}
	}
	for _, items := range lists {
		count, total := 1, info.SizeBytes
		for _, item := range items {
			if strings.EqualFold(item.Name, info.Name) {
				if item.Scope != owner.Scope {
					return ErrFileNameConflict
				}
				continue
			}
			count++
			total += item.SizeBytes
		}
		if count > 32 || total > 100<<20 {
			return ErrFileLimit
		}
	}
	return nil
}

func pruneFileBlobs(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM file_blobs WHERE NOT EXISTS(SELECT 1 FROM group_files WHERE digest=file_blobs.sha256) AND NOT EXISTS(SELECT 1 FROM room_files WHERE digest=file_blobs.sha256)"); err != nil {
		return fmt.Errorf("prune unbound datasets: %w", err)
	}
	return nil
}

func (s *Rooms) DeleteFile(ctx context.Context, owner FileOwner, name, version string) error {
	owner.ID = strings.ToLower(owner.ID)
	if !fileName.MatchString(name) {
		return collaboration.ErrInvalidRequest
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockFiles(ctx, tx, owner); err != nil {
		return err
	}
	items, err := readFiles(ctx, tx, owner)
	if err != nil {
		return err
	}
	found := false
	for _, item := range items {
		if item.Name == name {
			found = true
			if version == "" || version != item.Version {
				return ErrFileVersion
			}
		}
	}
	if !found {
		return ErrFileNotFound
	}
	if _, err := tx.ExecContext(ctx, fileDeleteSQL(owner.Scope), owner.ID, name); err != nil {
		return fmt.Errorf("delete dataset binding: %w", err)
	}
	if err := pruneFileBlobs(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit dataset deletion: %w", err)
	}
	return nil
}

func (s *Rooms) ListFiles(ctx context.Context, owner FileOwner) ([]FileInfo, error) {
	owner.ID = strings.ToLower(owner.ID)
	tx, err := s.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.authorizeFileRead(ctx, tx, owner); err != nil {
		return nil, err
	}
	return readFiles(ctx, tx, owner)
}

func (s *Rooms) authorizeFileRead(ctx context.Context, tx *sql.Tx, owner FileOwner) error {
	if _, _, err := fileTable(owner); err != nil {
		return err
	}
	if err := s.authorizeManagementMode(ctx, tx, owner.Principal, s.now(), false); err != nil {
		return err
	}
	if owner.Scope == fileGroupScope {
		_, err := s.readRoomGroup(ctx, tx, owner.ID, s.now())
		return err
	}
	e, err := readExam(ctx, tx, owner.ID)
	if err != nil {
		return err
	}
	return s.checkExamGroup(ctx, tx, e, s.now())
}

func readFileBody(ctx context.Context, tx *sql.Tx, info FileInfo) ([]byte, error) {
	digest, err := hex.DecodeString(info.SHA256)
	if err != nil {
		return nil, fmt.Errorf("decode dataset digest: %w", err)
	}
	var body []byte
	var codec string
	if err := tx.QueryRowContext(ctx, "SELECT body,codec FROM file_blobs WHERE sha256=$1", digest).Scan(&body, &codec); err != nil {
		return nil, fmt.Errorf("read dataset body: %w", err)
	}
	if codec == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("decode dataset: %w", err)
		}
		defer func() { _ = reader.Close() }()
		body, err = io.ReadAll(io.LimitReader(reader, maxFileRaw+1))
		if err != nil {
			return nil, fmt.Errorf("decompress dataset: %w", err)
		}
	}
	actual := sha256.Sum256(body)
	if int64(len(body)) != info.SizeBytes || hex.EncodeToString(actual[:]) != info.SHA256 {
		return nil, ErrDatasetIntegrity
	}
	return body, nil
}

func (s *Rooms) GetFile(ctx context.Context, owner FileOwner, name string) (FileInfo, []byte, error) {
	owner.ID = strings.ToLower(owner.ID)
	if !fileName.MatchString(name) {
		return FileInfo{}, nil, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return FileInfo{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.authorizeFileRead(ctx, tx, owner); err != nil {
		return FileInfo{}, nil, err
	}
	items, err := readFiles(ctx, tx, owner)
	if err != nil {
		return FileInfo{}, nil, err
	}
	for _, item := range items {
		if item.Name == name {
			body, err := readFileBody(ctx, tx, item)
			return item, body, err
		}
	}
	return FileInfo{}, nil, ErrFileNotFound
}

func (s *Rooms) RoomFiles(ctx context.Context, actor collaboration.Actor) ([]RoomFileInfo, error) {
	tx, err := s.beginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.fileAccount(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	items, err := effectiveFiles(ctx, tx, state.Room.ID)
	if err != nil {
		return nil, err
	}
	result := make([]RoomFileInfo, 0, len(items))
	for _, item := range items {
		result = append(result, item.RoomFileInfo)
	}
	return result, nil
}

func (s *Rooms) RoomFile(ctx context.Context, actor collaboration.Actor, name string) (RoomFileInfo, []byte, error) {
	if !fileName.MatchString(name) {
		return RoomFileInfo{}, nil, collaboration.ErrInvalidRequest
	}
	tx, err := s.beginRead(ctx)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	state, err := s.fileAccount(ctx, tx, actor)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	items, err := effectiveFiles(ctx, tx, state.Room.ID)
	if err != nil {
		return RoomFileInfo{}, nil, err
	}
	for _, item := range items {
		if item.Name == name {
			body, err := readFileBody(ctx, tx, item)
			return item.RoomFileInfo, body, err
		}
	}
	return RoomFileInfo{}, nil, ErrFileNotFound
}

func filePrecondition(items []FileInfo, name, version, digest string) (*FileInfo, error) {
	for _, item := range items {
		if strings.EqualFold(item.Name, name) {
			if item.Name != name {
				return nil, ErrFileNameConflict
			}
			if version != "" && version != item.Version {
				return nil, ErrFileVersion
			}
			if item.SHA256 == digest {
				return &item, nil
			}
			if version == "" {
				return nil, ErrFileVersion
			}
			return nil, nil
		}
	}
	if version != "" {
		return nil, ErrFileVersion
	}
	return nil, nil
}

func filePutSQL(scope string) string {
	if scope == fileGroupScope {
		return "INSERT INTO group_files(group_id,filename,digest,version) VALUES($1,$2,$3,$4) ON CONFLICT(group_id,filename) DO UPDATE SET digest=excluded.digest,version=excluded.version"
	}
	return "INSERT INTO room_files(room_id,filename,digest,version) VALUES($1,$2,$3,$4) ON CONFLICT(room_id,filename) DO UPDATE SET digest=excluded.digest,version=excluded.version"
}

func fileDeleteSQL(scope string) string {
	if scope == fileGroupScope {
		return "DELETE FROM group_files WHERE group_id=$1 AND filename=$2"
	}
	return "DELETE FROM room_files WHERE room_id=$1 AND filename=$2"
}

func (s *Rooms) fileRoomIDs(ctx context.Context, tx *sql.Tx, owner FileOwner) ([]string, error) {
	ids := []string{owner.ID}
	if owner.Scope == fileGroupScope {
		if err := s.lockManagedGroup(ctx, tx, owner.ID, s.now()); err != nil {
			return nil, err
		}
		var frozen *timestampValue
		if err := tx.QueryRowContext(ctx, "SELECT files_frozen_at FROM room_groups WHERE id=$1", owner.ID).Scan(&frozen); err != nil {
			return nil, fmt.Errorf("read dataset freeze: %w", err)
		}
		if frozen != nil {
			return nil, nil
		}
		rows, err := tx.QueryContext(ctx, "SELECT room_id FROM room_extensions WHERE group_id=$1 ORDER BY room_id", owner.ID)
		if err != nil {
			return nil, fmt.Errorf("list dataset rooms: %w", err)
		}
		ids = nil
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan dataset room: %w", err)
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("iterate dataset rooms: %w", err)
		}
	}
	return ids, nil
}

const (
	fileGroupScope = "group"
	fileRoomScope  = "room"
)

func (s *Rooms) fileAccount(ctx context.Context, tx *sql.Tx, actor collaboration.Actor) (RoomAccess, error) {
	state, err := s.account(ctx, tx, actor.Alias, actor.Token)
	if err != nil {
		return RoomAccess{}, err
	}
	if state.Room.Status == access.ClosedStatus && !state.Session.Rights.CanReview {
		return RoomAccess{}, access.ErrRoomClosed
	}
	return state, nil
}

// ValidFileName accepts exactly one decoded flat ASCII attachment name.
func ValidFileName(name string) bool { return fileName.MatchString(name) }

func (s *Rooms) fileMutationTime(ctx context.Context, tx *sql.Tx, actor Principal) (time.Time, error) {
	if actor.Kind == PrincipalAPI {
		if err := s.authorizeManagement(ctx, tx, actor, s.now().UTC().Truncate(time.Microsecond)); err != nil {
			return time.Time{}, err
		}
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	return now, s.authorizeManagement(ctx, tx, actor, now)
}

func (s *Rooms) checkGroupFileState(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	var frozen, expires, deleting *timestampValue
	if err := tx.QueryRowContext(ctx, "SELECT files_frozen_at,expires_at,deleting_at FROM room_groups WHERE id=$1", id).Scan(&frozen, &expires, &deleting); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		return fmt.Errorf("recheck dataset group state: %w", err)
	}
	if deleting != nil || (expires != nil && !now.Before(expires.Time)) {
		return ErrGroupNotFound
	}
	if frozen != nil {
		return ErrFilesFrozen
	}
	return nil
}
