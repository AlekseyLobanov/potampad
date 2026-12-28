package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/settings"
	"github.com/AlekseyLobanov/potampad/internal/webui"
	"go.uber.org/zap"
)

var (
	ErrAliasTaken   = errors.New("room alias is taken")
	ErrInvalidRoom  = errors.New("invalid room properties")
	ErrRoomNotFound = errors.New("room not found")
)

type Rooms struct {
	overviewMetrics     *groupOverviewMetrics
	analyticsCache      *analyticsCache
	runtimes            *webui.RuntimeRegistry
	notify              func(string)
	now                 func() time.Time
	driver              string
	logger              *zap.Logger
	db                  *sql.DB
	snapshotCompression SnapshotCompression
	metricsObserver     func(string, time.Duration, error)
}

func NewRooms(driver string, logger *zap.Logger, db *sql.DB, registries ...*webui.RuntimeRegistry) *Rooms {
	store := NewRoomsWithSnapshotCompression(driver, logger, db, SnapshotCompression{})
	if len(registries) > 0 && registries[0] != nil {
		store.runtimes = registries[0]
	}
	return store
}

// NewRoomsWithSnapshotCompression selects encoding for snapshots written with edits.
func NewRoomsWithSnapshotCompression(driver string, logger *zap.Logger, db *sql.DB, compression SnapshotCompression, notify ...func(string)) *Rooms {
	store := &Rooms{overviewMetrics: &groupOverviewMetrics{}, runtimes: webui.DefaultRuntimeRegistry(), now: time.Now, driver: driver, logger: logger.Named("rooms"), db: db, snapshotCompression: compression}
	if len(notify) > 0 {
		store.notify = notify[0]
	}
	return store
}

type CreateInput struct {
	Alias, Language, DisplayName  string
	Policy                        settings.Policy
	ResolvePolicy                 func(settings.Overrides) (settings.Policy, error)
	ReviewerDigest, SessionDigest [sha256.Size]byte
	SessionTTL                    time.Duration
}

type Room struct {
	ID, Alias, Status     string
	ReviewerID, SessionID string
	ReviewerSecret        string `json:"-"`
	CreatedAt             time.Time
	SessionExpiresAt      time.Time
	AdmissionLocked       bool
	Revision, EventSeq    int64
}

func (s *Rooms) AliasReserved(ctx context.Context, alias string) (bool, error) {
	var reserved bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reserved_aliases WHERE alias=$1)", alias).Scan(&reserved); err != nil {
		return false, fmt.Errorf("check whether room alias is reserved: %w", err)
	}
	return reserved, nil
}

// Create stores the alias reservation, complete policy snapshot, creator
// access, initial head, and creation event atomically.
func (s *Rooms) Create(ctx context.Context, in CreateInput) (_ Room, metricsErr error) {
	defer s.observeStorage("create", time.Now(), &metricsErr)
	now := time.Now().UTC().Truncate(time.Microsecond)
	room := Room{
		ID: newUUID(now), Alias: in.Alias, Status: access.OpenStatus, ReviewerID: newUUID(now), SessionID: newUUID(now),
		CreatedAt: now, EventSeq: 1,
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Room{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if in.ResolvePolicy != nil {
		overrides, err := s.loadOverrides(ctx, tx, true)
		if err != nil {
			return Room{}, err
		}
		in.Policy, err = in.ResolvePolicy(overrides)
		if err != nil {
			return Room{}, fmt.Errorf("resolve current room policy: %w", err)
		}
	}
	policy, err := settings.Resolve(in.Policy, nil)
	if err != nil {
		return Room{}, fmt.Errorf("validate room policy: %w", err)
	}
	if policy.CodeExecution != nil {
		execution := policy.CodeExecution.ForLanguages(policy.AllowedLanguages)
		policy.CodeExecution = &execution
	}
	if in.Language == "" {
		in.Language = policy.DefaultLanguage
	}
	if in.Alias == "" || in.DisplayName == "" || in.SessionTTL < 0 || !slices.Contains(policy.AllowedLanguages, in.Language) {
		return Room{}, ErrInvalidRoom
	}
	if in.ReviewerDigest == ([sha256.Size]byte{}) {
		room.ReviewerSecret = access.ReviewerSecret(policy.ReviewerSecretLength)
		in.ReviewerDigest = access.Hash(room.ReviewerSecret)
	}
	ttl := policy.EffectiveSessionTTL()
	if in.SessionTTL > 0 {
		ttl = min(ttl, in.SessionTTL)
	}
	room.SessionExpiresAt = room.CreatedAt.Add(ttl)
	policyJSON, err := json.Marshal(policy)
	if err != nil {
		return Room{}, fmt.Errorf("encode policy snapshot: %w", err)
	}
	if err := reserveAlias(ctx, tx, room.Alias); err != nil {
		return Room{}, err
	}
	if err := s.persistRoom(ctx, tx, room, in, string(policyJSON)); err != nil {
		return Room{}, err
	}
	if policy.CodeExecution != nil {
		if _, err := tx.ExecContext(ctx, "INSERT INTO room_execution(room_id,enabled,requires_v2) VALUES($1,$2,$2)",
			room.ID, policy.CodeExecution.EnabledByDefault); err != nil {
			return Room{}, fmt.Errorf("store initial execution setting: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Room{}, fmt.Errorf("commit room creation: %w", err)
	}
	s.logger.Debug("room data committed", zap.String("room_id", room.ID))
	return room, nil
}

func (s *Rooms) beginWrite(ctx context.Context) (*sql.Tx, error) {
	var options *sql.TxOptions
	if s.driver != sqliteDriver {
		options = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("begin room write: %w", err)
	}
	return tx, nil
}

func reserveAlias(ctx context.Context, tx *sql.Tx, alias string) error {
	result, err := tx.ExecContext(ctx, "INSERT INTO reserved_aliases(alias) VALUES($1) ON CONFLICT(alias) DO NOTHING", alias)
	if err != nil {
		return fmt.Errorf("reserve alias: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check alias reservation: %w", err)
	}
	if count == 0 {
		return ErrAliasTaken
	}
	return nil
}

func (s *Rooms) persistRoom(ctx context.Context, tx *sql.Tx, room Room, in CreateInput, policyJSON string) error {
	now := s.timestamp(room.CreatedAt)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO rooms(id,alias,status,reviewer_secret_hash,created_at,last_activity_at)
VALUES($1,$2,'open',$3,$4,$4)`, room.ID, room.Alias, in.ReviewerDigest[:], now); err != nil {
		return fmt.Errorf("insert room: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO room_settings(room_id,schema_version,policy_id,policy_json,created_at)
VALUES($1,$2,$3,$4,$5)`, room.ID, in.Policy.SchemaVersion, in.Policy.PolicyID, policyJSON, now); err != nil {
		return fmt.Errorf("insert policy snapshot: %w", err)
	}
	if err := s.persistCreator(ctx, tx, room, in); err != nil {
		return err
	}
	return s.initializeDocument(ctx, tx, room, in.Language)
}

func (s *Rooms) persistCreator(ctx context.Context, tx *sql.Tx, room Room, in CreateInput) error {
	now := s.timestamp(room.CreatedAt)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO participants(id,room_id,role,initial_display_name,display_name,joined_at)
VALUES($1,$2,'reviewer',$3,$3,$4)`, room.ReviewerID, room.ID, in.DisplayName, now); err != nil {
		return fmt.Errorf("insert room creator: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO sessions(id,room_id,participant_id,token_hash,created_at,expires_at)
VALUES($1,$2,$3,$4,$5,$6)`, room.SessionID, room.ID, room.ReviewerID, in.SessionDigest[:], now,
		s.timestamp(room.SessionExpiresAt)); err != nil {
		return fmt.Errorf("insert creator session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO reviewer_grants(room_id,secret_hash,created_at) VALUES($1,$2,$3)`, room.ID, in.ReviewerDigest[:], now); err != nil {
		return fmt.Errorf("insert reviewer grant: %w", err)
	}
	return nil
}

func (s *Rooms) initializeDocument(ctx context.Context, tx *sql.Tx, room Room, language string) error {
	return s.initializeRoomDocument(ctx, tx, room, language, "")
}

func documentTotals(text string) editTotals {
	var totals editTotals
	for _, r := range text {
		totals.units += utf16.RuneLen(r)
	}
	totals.chars = utf8.RuneCountInString(text)
	totals.bytes = len(text)
	totals.lines = strings.Count(text, "\n") + 1
	return totals
}

func (s *Rooms) initializeRoomDocument(ctx context.Context, tx *sql.Tx, room Room, language, content string) error {
	now := s.timestamp(room.CreatedAt)
	totals := documentTotals(content)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO document_heads(room_id,revision,event_seq,content,language,length_utf16,char_count,size_bytes,line_count)
VALUES($1,0,1,$3,$2,$4,$5,$6,$7)`, room.ID, language, content, totals.units, totals.chars, totals.bytes, totals.lines); err != nil {
		return fmt.Errorf("insert document head: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO snapshots(room_id,revision,content,created_at) VALUES($1,0,$3,$2)`, room.ID, now, content); err != nil {
		return fmt.Errorf("insert initial snapshot: %w", err)
	}
	event, _ := json.Marshal(map[string]string{"initial_language": language})
	var participant, role any
	if room.ReviewerID != "" {
		participant, role = room.ReviewerID, "reviewer"
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO room_events(room_id,seq,event_type,participant_id,actor_role_at_event,recorded_at,payload)
VALUES($1,1,'room.created',$2,$5,$3,$4)`, room.ID, participant, now, string(event), role); err != nil {
		return fmt.Errorf("insert room creation event: %w", err)
	}
	return nil
}

// lockRoom serializes mutations beyond creation. SQLite begins its write
// transaction with the writer lock already held.
func (s *Rooms) lockRoom(ctx context.Context, tx *sql.Tx, id string) error {
	const selectRoom = "SELECT 1 FROM rooms WHERE id=$1"
	query := selectRoom + " FOR UPDATE"
	if s.driver == sqliteDriver {
		query = selectRoom
	}
	var found int
	if err := tx.QueryRowContext(ctx, query, id).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRoomNotFound
		}
		return fmt.Errorf("lock room: %w", err)
	}
	return nil
}

const sqliteTimestampLayout = "2006-01-02T15:04:05.000000Z"

func (s *Rooms) timestamp(t time.Time) any {
	if s.driver == sqliteDriver {
		return t.UTC().Format(sqliteTimestampLayout)
	}
	return t.UTC()
}

func newUUID(now time.Time) string {
	const (
		version     = 0x70
		variant     = 0x80
		versionMask = 0x0f
		variantMask = 0x3f
	)
	var id [16]byte
	_, _ = rand.Read(id[:])
	milliseconds := uint64(now.UnixMilli())
	for i := 5; i >= 0; i-- {
		id[i] = byte(milliseconds)
		milliseconds >>= 8
	}
	id[6] = id[6]&versionMask | version
	id[8] = id[8]&variantMask | variant
	raw := hex.EncodeToString(id[:])
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:]
}

func validID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	return err == nil && len(decoded) == 16
}
